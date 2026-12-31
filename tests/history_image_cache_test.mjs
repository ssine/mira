import assert from "node:assert/strict";
import test from "node:test";
import { HistoryImageCache } from "../server/public/history-image-cache.js";

const thread = "00000000-0000-4000-8000-0000000000a1";
const href = (seq, generation = 1, index = 0) =>
  `/v1/codex/threads/${thread}/transcript/image?storeId=personal&generation=${generation}&itemSeq=${seq}&index=${index}`;
const render = async () => {};
const blob = new Blob(["abcd"]);
async function fixture(options) {
  const cache = new HistoryImageCache(options);
  await cache.authenticate("fixture");
  let downloads = 0;
  const read = (key, display = render) => cache.use(key, new AbortController().signal,
    async () => { downloads++; return blob; }, display);
  return { cache, read, count: () => downloads };
}

test("cache validated history only, bounded by bytes and least recent use", async () => {
  const { cache, read, count } = await fixture({ memoryBytes: 8 });
  for (const seq of [1, 2, 1, 3, 1]) await read(href(seq));
  assert.equal(count(), 3);
  assert.equal(cache.bytes, 8);
  await read(href(2));
  assert.equal(count(), 4);
  await read(href(2, 1, 1));
  await read(href(2, 2));
  assert.equal(count(), 6);
  await cache.forget(thread, 2);
  assert.deepEqual([...cache.memory.keys()], [href(2, 2)]);
  await cache.forget(thread);
  assert.equal(cache.bytes, 0);
  for (const key of ["/v1/file/preview", null, href(1).replace("&generation=1", "")]) {
    await read(key); await read(key);
  }
  assert.equal(cache.bytes, 0);
  const small = await fixture({ memoryBytes: 3 });
  await small.read(href(1));
  assert.equal(small.cache.bytes, 0);
});

test("same coordinates share a download until the last reader detaches", async () => {
  const { cache } = await fixture();
  const first = new AbortController(), next = new AbortController();
  let finish, start, shared, requests = 0, displays = 0;
  const began = new Promise(resolve => { start = resolve; });
  const download = signal => new Promise(resolve => {
    shared = signal; requests++; finish = resolve; start();
  });
  const read = controller => cache.use(href(1), controller.signal, download, () => { displays++; });
  const a = read(first), b = read(next);
  await began;
  first.abort();
  assert.equal(shared.aborted, false);
  finish(blob);
  await assert.rejects(a, { name: "AbortError" });
  await b;
  assert.equal(displays, 1);
  assert.equal(requests, 1);
  assert.equal(cache.jobs.size, 0);
  assert.equal(cache.bytes, 4);
});

test("failed decodes never persist, logout and deletion cancel late completions", async () => {
  const { cache, read, count } = await fixture();
  await assert.rejects(read(href(1), () => { throw Error("bad image"); }), /bad image/);
  await read(href(1));
  assert.equal(count(), 2);
  for (const invalidate of [() => cache.forget(thread), () => cache.clear()]) {
    let start, finish;
    const began = new Promise(resolve => { start = resolve; });
    const pending = cache.use(href(2), new AbortController().signal, () => new Promise(resolve => {
      finish = resolve; start();
    }), () => assert.fail("stale render"));
    await began;
    await invalidate();
    finish(blob);
    await assert.rejects(pending, { name: "AbortError" });
    assert.equal(cache.bytes, 0);
  }
  await read(href(1));
  assert.equal(cache.bytes, 0, "no session cannot fill the cache");
});
