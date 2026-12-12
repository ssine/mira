import assert from "node:assert/strict";
import fs from "node:fs/promises";
import vm from "node:vm";
import test from "node:test";

const source = await fs.readFile(new URL("../server/public/service-worker.js", import.meta.url), "utf8");
const origin = "https://beta.example.test";
function worker(shell) {
  const handlers = {}, stored = new Map(), deleted = [];
  const cache = {
    async addAll(requests) {
      for (const request of requests) stored.set(new URL(request.url).pathname, request);
    },
    async match(key) { return stored.get(key); },
  };
  const worker = source.replace("null /* SHELL_MANIFEST */", JSON.stringify(shell))
    .replace("__SHELL_VERSION__", "current");
  vm.runInNewContext(worker, {
    URL, Request: class extends Request { constructor(path, options) { super(new URL(path, origin), options); } },
    self: { location: { origin }, clients: { claim() {} }, skipWaiting() { assert.fail("must wait for existing clients"); },
      addEventListener: (name, handler) => { handlers[name] = handler; } },
    caches: { open: async () => cache, keys: async () => ["mira-pwa-offline-old", "other", "mira-pwa-offline-current"],
      delete: async key => deleted.push(key) },
    fetch() { assert.fail("offline"); },
  });
  function dispatch(type, request) {
    let result;
    handlers[type]({ request, waitUntil(promise) { result = promise; }, respondWith(promise) { result = promise; } });
    return result;
  }
  return { stored, deleted, dispatch };
}

test("the routed shell reopens offline without caching routes, credentials or private responses", async () => {
  const shell = { "/": "sha256-test", "/files.html": "sha256-test", "/app.js": "sha256-test" };
  const { dispatch, stored, deleted } = worker(shell);
  await dispatch("install");
  await dispatch("activate");
  assert.deepEqual(deleted, ["mira-pwa-offline-old"]);
  assert.deepEqual([...stored.keys()], Object.keys(shell));
  for (const request of stored.values()) {
    assert.equal(request.credentials, "omit");
    assert.equal(request.redirect, "error");
    assert.equal(request.integrity, "sha256-test");
  }
  const request = (path, method = "GET") => dispatch("fetch", { url: new URL(path, origin).href, method, mode: "navigate" });
  assert.equal(await request("/?launch=pwa"), stored.get("/"));
  assert.equal(await request("/files.html?path=sensitive"), stored.get("/files.html"));
  for (const path of ["/v1/admin/session", "/v1/files/content", "/healthz", "https://other.example.test/", "/service-worker.js"]) {
    assert.equal(request(path), undefined, path);
  }
  assert.equal(request("/", "POST"), undefined);
});
