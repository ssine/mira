import assert from "node:assert/strict";
import test from "node:test";
import { EndpointRouter, routes } from "../server/public/endpoint-router.js";
import { MiraSocket } from "../server/public/mira-socket.js";

const ordinary = "https://beta.example.test";
const direct = "https://direct.beta.example.test:24443";
const origins = [ordinary, direct];
const router = request => new EndpointRouter(origins, ordinary, request);
function samples(r, pairs) {
  const queue = pairs.flat();
  r.measure = async i => {
    assert.equal(queue.length % 2, i);
    const ms = queue.shift();
    if (!Number.isFinite(ms)) throw new TypeError("offline");
    return ms;
  };
  return r.check();
}

test("no configuration or an untrusted page keeps the original request unchanged", async () => {
  for (const [pair, page] of [[[], ordinary], [origins, "https://unlisted.test"], [[ordinary, "http://beta.example.test"], ordinary]]) {
    const r = new EndpointRouter(pair, page, (path, options) => [path, options]);
    assert.equal(r.enabled, false);
    assert.deepEqual(await r.fetch("/v1/admin/session", { credentials: "same-origin" }),
      ["/v1/admin/session", { credentials: "same-origin" }]);
  }
});

test("a slow DNS lookup never delays startup and probes never include cookies", async () => {
  let release;
  const slow = new Promise(resolve => { release = resolve; });
  const r = router(async (path, options) => {
    assert.equal(options.redirect, "error");
    if (path.endsWith("/healthz")) {
      assert.equal(options.credentials, "omit");
      return path.startsWith(ordinary) ? slow : Response.json({ status: "ok" });
    }
    assert.equal(options.credentials, "include");
    return path;
  });
  const result = await r.fetch("/v1/admin/session", { credentials: "same-origin" });
  assert.equal(result, direct + "/v1/admin/session");
  release(Response.json({ status: "down" }));
  await r.checking;
  assert.equal(r.active, 1);
  assert.equal(r.times[0], Infinity);
  assert.equal(r.url("wss://beta.example.test/v1/nodes/app-server?storeId=a"),
    "wss://direct.beta.example.test:24443/v1/nodes/app-server?storeId=a");
  for (const target of ["https://other.test/v1/admin/login", "//other.test/v1/a", "/v1/../files.html", "https://x@beta.example.test/v1/admin"]) {
    assert.throws(() => r.url(target), TypeError);
  }
});

test("two warm samples are required, with both an absolute and a relative margin", async () => {
  const r = router();
  await samples(r, [[2, 2], [2, 2], [2, 2]]);
  assert.equal(r.active, 0);
  await samples(r, [[10, 340], [119, 32], [99, 35]]);
  assert.equal(r.active, 1);
  for (const pair of [[42, 45], [80, 100], [10, 25]]) {
    await samples(r, [pair, pair, pair]);
    assert.equal(r.active, 1);
  }
  await samples(r, [[4, 90], [4, 90], [88, 90]]);
  assert.equal(r.active, 1);
  await samples(r, [[4, 90], [4, 90], [4, 90]]);
  assert.equal(r.active, 0);
  r.measure = async i => i ? 80 : 5;
  await r.prefer("direct");
  assert.equal(r.active, 1);
  await samples(r, [[50, Infinity]]);
  assert.equal(r.active, 0);
  await samples(r, [[50, 80]]);
  assert.equal(r.active, 1);
});

test("offline recovery is signalled once and the alternate can be the page origin", async () => {
  const r = new EndpointRouter(origins, direct);
  let recovered = 0;
  r.addEventListener("recovered", () => recovered++);
  await samples(r, [[Infinity, Infinity]]);
  await samples(r, [[30, Infinity]]);
  await samples(r, [[30, Infinity]]);
  assert.equal(recovered, 1);
  assert.equal(r.url(direct + "/v1/files/content?path=a%2Fb"), ordinary + "/v1/files/content?path=a%2Fb");
});

test("read failover is bounded, never replays writes, cancellations, transport or auth failures", async t => {
  for (const [method, failure, count, changed, path = "/v1/nodes"] of [
    ["GET", 502, 2, true], ["HEAD", "network", 2, true], ["GET", 401, 1, false],
    ["GET", 403, 1, false], ["GET", 429, 1, false], ["GET", "abort", 1, false],
    ["POST", "network", 1, true], ["PATCH", 503, 1, true], ["DELETE", 504, 1, true],
    ["GET", "network", 1, true, "/v1/transports/session/receive?after=5"],
  ]) {
    const calls = [];
    const r = router(async url => {
      calls.push(url);
      if (failure === "network") throw new TypeError("offline");
      if (failure === "abort") throw new DOMException("cancelled", "AbortError");
      return new Response(null, { status: failure });
    });
    t.after(() => clearTimeout(r.recheck));
    await samples(r, [[2, 3], [2, 3], [2, 3]]);
    const result = r.fetch(path, { method });
    if (typeof failure === "string") await assert.rejects(result);
    else assert.equal((await result).status, failure);
    assert.equal(r.active, Number(changed));
    assert.deepEqual(calls, origins.slice(0, count).map(origin => origin + path));
  }
});

test("a stale health check cannot undo a newer request failure", async t => {
  const r = router();
  t.after(() => clearTimeout(r.recheck));
  const checking = samples(r, [[3, 50], [3, 50], [3, 50]]);
  r.failed(0);
  await checking;
  assert.equal(r.active, 1);
});

test("a failed opening handshake tries the other origin, an established socket stays pinned", async t => {
  const previous = globalThis.WebSocket;
  const sockets = [];
  globalThis.WebSocket = class extends EventTarget {
    constructor(url) { super(); this.url = url; sockets.push(this); }
    close() {}
  };
  const saved = { origins: routes.origins, enabled: routes.enabled, active: routes.active };
  Object.assign(routes, { origins, enabled: true, active: 1 });
  t.after(() => { globalThis.WebSocket = previous; Object.assign(routes, saved); });
  const endpoint = "wss://beta.example.test/v1/nodes/app-server";
  const client = new MiraSocket(endpoint, ["mira-client-v1"]);
  t.after(() => client.close());
  assert.equal(sockets[0].url, "wss://direct.beta.example.test:24443/v1/nodes/app-server");
  sockets[0].dispatchEvent(new Event("error"));
  assert.equal(sockets[1].url, endpoint);
  sockets[1].dispatchEvent(new Event("open"));
  routes.select(1);
  assert.equal(client.readyState, 1);
  assert.equal(client.native, sockets[1]);
  assert.equal(sockets.length, 2);
});
