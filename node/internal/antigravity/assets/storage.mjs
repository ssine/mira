import { createHash, randomUUID } from "node:crypto";
import { createReadStream } from "node:fs";
import { lstat, mkdir, mkdtemp, open, readdir, rm } from "node:fs/promises";
import path from "node:path";
import { DatabaseSync, backup } from "node:sqlite";
import { setTimeout as wait } from "node:timers/promises";

const partSize = 1 << 20;
const uuid = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const databaseName = new RegExp("^conversations/" + uuid + "\\.db$", "i");
const annotation = new RegExp("^annotations/" + uuid + "\\.pbtxt$", "i");
const artifact = new RegExp("^brain/" + uuid + "/", "i");
const hash = (b) => createHash("sha256").update(b).digest("hex");

function safeName(name) {
  if (
    typeof name !== "string" ||
    name.includes("\\") ||
    name.includes(":") ||
    name
      .split("/")
      .some((p) => !p || p === "." || p === ".." || /[\0-\x1f]/.test(p)) ||
    !(databaseName.test(name) || annotation.test(name) || artifact.test(name))
  )
    throw new Error("Invalid native checkpoint path");
  return name;
}

export function storage({ endpoint, credential, turn }) {
  const base = new URL("/v1/antigravity/storage/" + turn + "/", endpoint);
  async function request(part, method = "GET", body) {
    const options = {
      method,
      redirect: "error",
      headers: { authorization: "Bearer " + credential },
      body,
    };
    const deadline = Date.now() + 65_000;
    for (;;) {
      let response;
      try {
        response = await fetch(new URL(part, base), {
          ...options,
          signal: AbortSignal.timeout(30_000),
        });
      } catch {
        if (Date.now() >= deadline) throw new Error("Mira storage unavailable");
      }
      if (response?.ok) return response;
      if (response) {
        await response.body?.cancel();
        if (response.status < 500 || Date.now() >= deadline)
          throw new Error(
            "Mira storage rejected " +
              part.split("/")[0] +
              " (HTTP " +
              response.status +
              ")",
          );
      }
      await wait(500);
    }
  }
  const post = async (op, v) => {
    const r = await request(op, "POST", JSON.stringify(v));
    await r.body?.cancel();
  };
  return {
    request,
    event: (v, id = randomUUID()) => post("events/" + id, v),
    finish: (v) => post("finish", v),
  };
}

async function* filesAt(root, rel) {
  const dir = path.join(root, rel);
  let entries;
  try {
    entries = await readdir(dir, { withFileTypes: true });
  } catch (e) {
    if (e.code === "ENOENT") return;
    throw e;
  }
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    const name = rel + "/" + entry.name;
    if (entry.isSymbolicLink())
      throw new Error("Unexpected symlink in native conversation");
    if (entry.isDirectory()) {
      yield* filesAt(root, name);
      continue;
    }
    if (
      entry.isFile() &&
      (databaseName.test(name) || annotation.test(name) || artifact.test(name))
    )
      yield safeName(name);
  }
}

async function* pack(root, temp, nativeId) {
  let found = false;
  for (const dir of ["conversations", "annotations", "brain"]) {
    for await (const name of filesAt(root, dir)) {
      let file = path.join(root, name);
      let snapshot;
      if (databaseName.test(name)) {
        if (name === "conversations/" + nativeId + ".db") found = true;
        snapshot = await mkdtemp(path.join(temp, "sqlite-"));
        const db = new DatabaseSync(file, { readOnly: true });
        file = path.join(snapshot, "state.db");
        try {
          await backup(db, file);
        } finally {
          db.close();
        }
      }
      try {
        const { size } = await lstat(file);
        yield Buffer.from(JSON.stringify([name, size]) + "\n");
        yield* createReadStream(file, { highWaterMark: partSize });
      } finally {
        if (snapshot) await rm(snapshot, { recursive: true, force: true });
      }
    }
  }
  if (!found) throw new Error("Native session database is missing");
}

export async function saveCheckpoint(
  store,
  root,
  temp,
  nativeId,
  version,
  interrupted,
) {
  let chunks = 0,
    bytes = 0,
    used = 0;
  let block = Buffer.allocUnsafe(partSize);
  const manifest = createHash("sha256");
  async function flush() {
    const piece = block.subarray(0, used);
    const r = await store.request("parts/" + chunks, "PUT", piece);
    await r.body?.cancel();
    manifest.update(hash(piece) + "\n");
    chunks++;
    bytes += used;
    used = 0;
  }
  for await (const data of pack(root, temp, nativeId)) {
    for (let at = 0; at < data.length; ) {
      const n = Math.min(data.length - at, partSize - used);
      data.copy(block, used, at, at + n);
      at += n;
      used += n;
      if (used === partSize) await flush();
    }
  }
  if (used) await flush();
  return {
    nativeId,
    version,
    chunks,
    bytes,
    hash: manifest.digest("hex"),
    interrupted,
  };
}

export async function restoreCheckpoint(store, root, version) {
  const meta = await (await store.request("base")).json();
  if (!meta) return null;
  if (
    meta.version !== version ||
    !Number.isSafeInteger(meta.chunks) ||
    meta.chunks <= 0 ||
    !Number.isSafeInteger(meta.bytes) ||
    meta.bytes <= 0
  )
    throw new Error("Incompatible Antigravity checkpoint");
  const manifest = createHash("sha256");
  let total = 0,
    header = Buffer.alloc(0),
    remaining = 0,
    dest,
    found = false;
  try {
    for (let i = 0; i < meta.chunks; i++) {
      const response = await store.request("base/" + i);
      const block = Buffer.from(await response.arrayBuffer());
      if (!block.length || block.length > partSize)
        throw new Error("Invalid checkpoint part size");
      manifest.update(hash(block) + "\n");
      total += block.length;
      for (let at = 0; at < block.length; ) {
        if (!dest) {
          const end = block.indexOf(10, at);
          const fragment = block.subarray(at, end < 0 ? block.length : end);
          if (header.length + fragment.length > 8192)
            throw new Error("Invalid checkpoint header");
          header = Buffer.concat([header, fragment]);
          if (end < 0) break;
          const [name, size] = JSON.parse(header.toString("utf8"));
          safeName(name);
          if (!Number.isSafeInteger(size) || size < 0)
            throw new Error("Invalid native file size");
          const file = path.join(root, ...name.split("/"));
          await mkdir(path.dirname(file), { recursive: true, mode: 0o700 });
          dest = await open(file, "wx", 0o600);
          remaining = size;
          header = Buffer.alloc(0);
          at = end + 1;
          if (name === "conversations/" + meta.nativeId + ".db") found = true;
        }
        const n = Math.min(remaining, block.length - at);
        if (n) await dest.writeFile(block.subarray(at, at + n));
        at += n;
        remaining -= n;
        if (!remaining) {
          await dest.close();
          dest = null;
        }
      }
    }
    if (
      dest ||
      header.length ||
      !found ||
      total !== meta.bytes ||
      manifest.digest("hex") !== meta.hash
    )
      throw new Error("Antigravity checkpoint failed verification");
    return { nativeId: meta.nativeId, fork: Boolean(meta.fork) };
  } finally {
    await dest?.close();
  }
}
