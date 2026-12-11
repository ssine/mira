import { connect } from "node:http2";
import { Duplex, PassThrough, Readable } from "node:stream";

// Only the inherited pipes reach the Node. HTTP/2 flow control bounds large
// transcript reads without blocking the independent control or event streams.
export function openNodeStore() {
  const pipe = Duplex.from({ readable: process.stdin, writable: process.stdout });
  const session = connect("http://mira-node", { createConnection: () => pipe });
  const control = session.request({ ":method": "POST", ":path": "/control" }, { endStream: false });
  session.on("error", () => control.destroy());
  control.on("error", () => control.destroy());
  async function request(path, options) {
    const stream = session.request({ ":method": options.method, ":path": path }, {
      endStream: options.body === undefined, signal: options.signal,
    });
    return new Promise((resolve, reject) => {
      stream.on("error", reject);
      stream.once("close", () => reject(new Error("Mira Node closed the storage stream")));
      stream.once("response", headers => {
        const { ":status": status, ...fields } = headers;
        // Writes only need the acknowledged status. Drain their small replies
        // without exposing a cancellable HTTP/2 stream to the event queue.
        const hasBody = options.method === "GET" && status >= 200 && status < 300 && status !== 204 && status !== 205;
        let body = null;
        if (hasBody) {
          // Some Node versions close both halves of an HTTP/2 GET before
          // toWeb observes EOF. Give the response body its own readable EOF.
          const reply = new PassThrough();
          stream.on("error", error => reply.destroy(error));
          stream.once("aborted", () => reply.destroy(new Error("Mira Node interrupted the response")));
          reply.once("close", () => { if (!stream.readableEnded) stream.close(); });
          body = Readable.toWeb(reply);
          stream.pipe(reply);
        } else {
          stream.resume();
        }
        resolve(new Response(body, { status, headers: Object.entries(fields) }));
      });
      if (options.body !== undefined) stream.end(options.body);
    });
  }
  return { control, request, close() { control.close(); session.destroy(); pipe.destroy(); } };
}
