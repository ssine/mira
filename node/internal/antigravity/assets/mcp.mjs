import { createServer } from "node:http";
import { randomBytes } from "node:crypto";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import path from "node:path";

// A turn-local bridge keeps the durable Node credential in the parent worker.
// The MCP process only receives a short-lived loopback capability.
export async function deviceBridge(endpoint, credential) {
  const key = randomBytes(32).toString("hex");
  const server = createServer(async (req, res) => {
    try {
      if (
        req.method !== "POST" ||
        req.headers.authorization !== "Bearer " + key ||
        !["/list", "/call"].includes(req.url)
      ) {
        res.writeHead(403).end();
        return;
      }
      const data = [];
      let n = 0;
      for await (const b of req) {
        n += b.length;
        if (n > 8 << 20) {
          res.writeHead(413).end();
          return;
        }
        data.push(b);
      }
      const list = req.url === "/list";
      const response = await fetch(
        new URL(list ? "/v1/agent-tools" : "/v1/agent-tools/call", endpoint),
        {
          method: list ? "GET" : "POST",
          redirect: "error",
          headers: {
            authorization: "Bearer " + credential,
            "content-type": "application/json",
          },
          body: list ? undefined : Buffer.concat(data),
          signal: AbortSignal.timeout(125_000),
        },
      );
      if (!response.ok) {
        await response.body?.cancel();
        res.writeHead(502).end();
        return;
      }
      const dataOut = await response.json();
      res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify(list ? { tools: dataOut.tools } : dataOut));
    } catch {
      res.writeHead(502).end();
    }
  });
  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", resolve);
  });
  const spec = {
    name: "home_nodes",
    command: process.execPath,
    args: [fileURLToPath(import.meta.url)],
    env: [
      {
        name: "MIRA_AGY_BRIDGE",
        value: "http://127.0.0.1:" + server.address().port,
      },
      { name: "MIRA_AGY_TICKET", value: key },
    ],
  };
  return {
    spec,
    close() {
      server.closeAllConnections();
      server.close();
    },
  };
}

async function serve() {
  for await (const line of createInterface({
    input: process.stdin,
    crlfDelay: Infinity,
  })) {
    let msg;
    try {
      msg = JSON.parse(line);
    } catch {
      continue;
    }
    if (msg.id == null) continue;
    let result, error;
    if (msg.method === "initialize")
      result = {
        protocolVersion: [
          "2024-11-05",
          "2025-03-26",
          "2025-06-18",
          "2025-11-25",
        ].includes(msg.params?.protocolVersion)
          ? msg.params.protocolVersion
          : "2025-06-18",
        capabilities: { tools: {} },
        serverInfo: { name: "home_nodes", version: "1" },
      };
    else if (msg.method === "ping") result = {};
    else if (msg.method === "tools/list" || msg.method === "tools/call") {
      const list = msg.method === "tools/list";
      try {
        const r = await fetch(
          new URL(list ? "/list" : "/call", process.env.MIRA_AGY_BRIDGE),
          {
            method: "POST",
            redirect: "error",
            headers: { authorization: "Bearer " + process.env.MIRA_AGY_TICKET },
            body: JSON.stringify(
              list
                ? {}
                : {
                    tool: msg.params.name,
                    arguments: msg.params.arguments || {},
                  },
            ),
            signal: AbortSignal.timeout(126_000),
          },
        );
        if (!r.ok) throw new Error();
        result = await r.json();
      } catch {
        if (list)
          error = { code: -32603, message: "Mira device catalog unavailable" };
        else
          result = {
            isError: true,
            content: [
              {
                type: "text",
                text: "Mira device request failed. Execution outcome may be unknown.",
              },
            ],
          };
      }
    } else error = { code: -32601, message: "Unsupported MCP method" };
    process.stdout.write(
      JSON.stringify({
        jsonrpc: "2.0",
        id: msg.id,
        ...(error ? { error } : { result }),
      }) + "\n",
    );
  }
}
if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
)
  await serve();
