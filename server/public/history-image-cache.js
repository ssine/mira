// Only the Server's immutable, typed history references are cache keys. Never
// retain local file paths, preview grants, arbitrary URLs or inline data URLs.
function coordinates(href) {
  const codex = /^\/v1\/codex\/threads\/([\da-f-]{36})\/transcript\/image\?storeId=[^&#]+&generation=([1-9]\d*)&itemSeq=[1-9]\d*&index=\d+$/i.exec(href);
  if (codex) return { threadId: codex[1], generation: Number(codex[2]) };
  const native = /^\/v1\/(?:claude|antigravity)\/sessions\/([\da-f-]{36})\/image\?(?:source=(?:history|events)&)?seq=[1-9]\d*&index=\d+(?:&subpath=[^&#]*)?$/i.exec(href);
  return native && { threadId: native[1] };
}

// Keep image eviction independent of the transcript budget. The small index
// can be scanned without cloning any image data. All changes, including the
// session check and eviction, share one transaction across tabs.
class ImageStore {
  open() {
    this.database ??= new Promise((resolve, reject) => {
      const request = indexedDB.open("mira-history-images", 1);
      request.onupgradeneeded = () => {
        const db = request.result;
        db.createObjectStore("session");
        db.createObjectStore("blobs");
        const meta = db.createObjectStore("meta", { keyPath: "key" });
        meta.createIndex("used", "used");
        meta.createIndex("threadId", "threadId");
      };
      request.onerror = () => reject(request.error);
      request.onblocked = () => reject(new Error("Image storage blocked"));
      request.onsuccess = () => {
        const db = request.result;
        db.onversionchange = () => { db.close(); this.database = null; };
        db.onclose = () => { this.database = null; };
        resolve(db);
      };
    }).catch(error => { this.database = null; throw error; });
    return this.database;
  }

  async run(scope, work, reset = false) {
    try {
      const db = await this.open();
      return await new Promise((resolve, reject) => {
        const tx = db.transaction(["session", "meta", "blobs"], "readwrite");
        const session = tx.objectStore("session"), meta = tx.objectStore("meta"), blobs = tx.objectStore("blobs");
        const current = session.get("state");
        let result;
        tx.oncomplete = () => resolve(result?.result);
        tx.onabort = tx.onerror = () => reject(tx.error);
        current.onsuccess = () => {
          const state = current.result;
          if (reset && (!scope || state?.scope !== scope)) {
            meta.clear(); blobs.clear(); session.clear();
            if (scope) session.put({ scope, sequence: 0 }, "state");
          } else if (scope && state?.scope === scope) {
            // Serialize recency across tabs, even with a coarse browser clock.
            const touch = () => {
              state.sequence++;
              session.put(state, "state");
              return state.sequence;
            };
            result = work?.(meta, blobs, touch);
          }
        };
      });
    } catch { /* Quota, private browsing or unavailable storage: use memory only. */ }
  }

  read(scope, key, touchOnly = false) {
    return this.run(scope, (meta, blobs, touch) => {
      const row = meta.get(key);
      row.onsuccess = () => { if (row.result) meta.put({ ...row.result, used: touch() }); };
      if (!touchOnly) return blobs.get(key);
    });
  }

  write(scope, row, blob, limit, count) {
    return this.run(scope, (meta, blobs, touch) => {
      const scan = meta.index("used").getAll();
      scan.onsuccess = () => {
        const rows = scan.result.filter(old => old.key !== row.key);
        let size = rows.reduce((bytes, old) => bytes + old.bytes, blob.size);
        for (let i = 0; size > limit || rows.length - i >= count; i++) {
          const old = rows[i];
          meta.delete(old.key); blobs.delete(old.key); size -= old.bytes;
        }
        meta.put({ ...row, bytes: blob.size, used: touch() });
        blobs.put(blob, row.key);
      };
    });
  }

  remove(scope, threadId, matches) {
    return this.run(scope, (meta, blobs) => {
      const scan = meta.index("threadId").getAll(threadId);
      scan.onsuccess = () => {
        for (const row of scan.result) if (matches(row)) {
          meta.delete(row.key); blobs.delete(row.key);
        }
      };
    });
  }
}

export class HistoryImageCache {
  constructor({ memoryBytes = 32 * 1024 ** 2, diskBytes = 256 * 1024 ** 2, maxEntries = 2048 } = {}) {
    this.memoryBytes = memoryBytes;
    this.diskBytes = diskBytes;
    this.maxEntries = maxEntries;
    this.memory = new Map();
    this.bytes = 0;
    this.jobs = new Map();
    this.store = new ImageStore();
    this.session = null;
  }

  // The per-session CSRF proof stays in memory. Persist only a domain-separated
  // fingerprint so a new login cannot reuse a previous session's private data.
  async authenticate(proof) {
    if (!proof) return this.clear();
    const session = {};
    this.reset();
    this.session = session;
    try {
      const hash = await crypto.subtle.digest("SHA-256", new TextEncoder().encode("mira-history-images/v1/" + proof));
      if (this.session !== session) return;
      session.scope = Array.from(new Uint8Array(hash), byte => byte.toString(16).padStart(2, "0")).join("");
      session.ready = this.store.run(session.scope, null, true);
    } catch { /* Memory only without Web Crypto. */ }
  }

  releaseMemory() {
    this.memory.clear();
    this.bytes = 0;
  }

  reset() {
    this.session = null;
    this.releaseMemory();
    for (const job of this.jobs.values()) job.controller.abort();
    this.jobs.clear();
  }

  clear() {
    this.reset();
    return this.store.run(null, null, true);
  }

  forget(threadId, generation) {
    const obsolete = row => row.threadId === threadId && (generation == null || row.generation < generation);
    for (const row of this.memory.values()) if (obsolete(row)) this.evict(row.key);
    for (const [key, job] of this.jobs) if (obsolete(job.row)) {
      job.controller.abort();
      this.jobs.delete(key);
    }
    if (this.session?.scope) return this.store.remove(this.session.scope, threadId, obsolete);
  }

  evict(key) {
    const old = this.memory.get(key);
    if (old) { this.bytes -= old.blob.size; this.memory.delete(key); }
  }

  remember(row, blob) {
    if (blob.size > this.memoryBytes) return;
    this.evict(row.key);
    this.memory.set(row.key, { ...row, blob });
    this.bytes += blob.size;
    while (this.bytes > this.memoryBytes || this.memory.size > this.maxEntries) this.evict(this.memory.keys().next().value);
  }

  async read(job, download) {
    const { row: { key }, session, controller: { signal } } = job;
    const hit = this.memory.get(key);
    if (hit) {
      if (session.scope) void this.store.read(session.scope, key, true);
      return hit.blob;
    }
    if (session.scope) {
      await session.ready;
      signal.throwIfAborted();
      const blob = await this.store.read(session.scope, key);
      if (blob instanceof Blob) return blob;
    }
    signal.throwIfAborted();
    job.downloaded = true;
    return download(signal);
  }

  // A single reader may detach while a second card still needs this image.
  // Keep the job through decoding and commit only the first successful display.
  async use(key, signal, download, display) {
    signal.throwIfAborted();
    const info = coordinates(key);
    if (!this.session || !info) return display(await download(signal), signal);
    let job = this.jobs.get(key);
    if (!job) {
      job = { row: { key, ...info }, session: this.session, controller: new AbortController(), readers: 0 };
      this.jobs.set(key, job);
      job.promise = this.read(job, download);
    }
    job.readers++;
    const release = () => {
      if (--job.readers === 0) {
        if (this.jobs.get(key) === job) this.jobs.delete(key);
        job.controller.abort();
      }
    };
    signal.addEventListener("abort", release, { once: true });
    const shared = job.controller.signal;
    try {
      const blob = await job.promise;
      signal.throwIfAborted();
      shared.throwIfAborted();
      try {
        await display(blob, shared);
      } catch (error) {
        if (!job.downloaded && !shared.aborted && !signal.aborted) {
          this.evict(key);
          if (job.session.scope) void this.store.remove(job.session.scope, info.threadId, row => row.key === key);
        }
        throw error;
      }
      if (job.saved || shared.aborted || signal.aborted) return;
      job.saved = true;
      this.remember(job.row, blob);
      if (job.downloaded && job.session.scope && blob.size <= this.diskBytes && this.maxEntries > 0) {
        void this.store.write(job.session.scope, job.row, blob, this.diskBytes, this.maxEntries);
      }
    } finally {
      signal.removeEventListener("abort", release);
      if (!signal.aborted) release();
    }
  }
}

export const historyImages = new HistoryImageCache();
