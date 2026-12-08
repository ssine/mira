import { createHash, randomUUID } from "node:crypto";
import {
  mkdir,
  mkdtemp,
  open,
  readFile,
  readdir,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { DatabaseSync, backup } from "node:sqlite";
import { setTimeout as wait } from "node:timers/promises";
import {
  MAX_DELTA_BASE_BYTES,
  compressKeyframe,
  decodeDelta,
  decompressKeyframe,
  encodeDelta,
} from "./delta.mjs";

const partSize = 1 << 20;
const uuid = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const databaseName = new RegExp("^conversations/" + uuid + "\\.db$", "i");
const annotation = new RegExp("^annotations/" + uuid + "\\.pbtxt$", "i");
const legacyArtifact = new RegExp("^brain/" + uuid + "/", "i");
const hex64 = /^[0-9a-f]{64}$/;
const hash = (b) => createHash("sha256").update(b).digest("hex");

export const FORMAT_RAW_V1 = "raw-v1";
export const FORMAT_ZSTD_V2 = "zstd-v2";
export const FORMAT_DELTA_V2 = "delta-v2";
export const MAX_DELTA_CHAIN = 64;
export const MAX_DELTA_RATIO = 2.5;
export const CACHE_META_NAME = "cache-meta.json";

function safeName(name, { allowLegacyBrain = false } = {}) {
  const allowed =
    databaseName.test(name) ||
    annotation.test(name) ||
    (allowLegacyBrain && legacyArtifact.test(name));
  if (
    typeof name !== "string" ||
    name.includes("\\") ||
    name.includes(":") ||
    name
      .split("/")
      .some((p) => !p || p === "." || p === ".." || /[\0-\x1f]/.test(p)) ||
    !allowed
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
    if (entry.isFile() && (databaseName.test(name) || annotation.test(name)))
      yield safeName(name);
  }
}

// Pack ONLY conversations/*.db (via SQLite online backup) and annotations/*.pbtxt.
// brain/ stays strictly in the disposable local session cache and is never persisted
// to PostgreSQL checkpoints.
export async function packNativeBuffer(root, temp, nativeId) {
  let found = false;
  const segments = [];
  for (const dir of ["conversations", "annotations"]) {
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
        const data = await readFile(file);
        segments.push(Buffer.from(JSON.stringify([name, data.length]) + "\n"));
        segments.push(data);
      } finally {
        if (snapshot) await rm(snapshot, { recursive: true, force: true });
      }
    }
  }
  if (!found) throw new Error("Native session database is missing");
  return Buffer.concat(segments);
}

export async function unpackNativeBuffer(
  buf,
  root,
  expectedNativeId,
  { allowLegacyBrain = false } = {},
) {
  let at = 0;
  let found = false;
  while (at < buf.length) {
    const end = buf.indexOf(10, at);
    if (end < 0 || end - at > 8192)
      throw new Error("Invalid checkpoint header");
    const [name, size] = JSON.parse(buf.subarray(at, end).toString("utf8"));
    safeName(name, { allowLegacyBrain });
    if (!Number.isSafeInteger(size) || size < 0 || end + 1 + size > buf.length)
      throw new Error("Invalid native file size");
    const file = path.join(root, ...name.split("/"));
    await mkdir(path.dirname(file), { recursive: true, mode: 0o700 });
    const dest = await open(file, "wx", 0o600);
    try {
      if (size > 0) await dest.writeFile(buf.subarray(end + 1, end + 1 + size));
    } finally {
      await dest.close();
    }
    if (name === "conversations/" + expectedNativeId + ".db") found = true;
    at = end + 1 + size;
  }
  if (!found) throw new Error("Antigravity checkpoint failed verification");
}

export async function readCacheMeta(dir) {
  if (!dir) return null;
  try {
    const raw = await readFile(path.join(dir, CACHE_META_NAME), "utf8");
    const meta = JSON.parse(raw);
    if (!meta || meta.version !== 1 || typeof meta.turnId !== "string")
      return null;
    return meta;
  } catch {
    return null;
  }
}

export async function clearCacheMeta(dir) {
  if (!dir) return;
  await rm(path.join(dir, CACHE_META_NAME), { force: true }).catch(() => {});
}

export async function writeCacheMeta(dir, meta) {
  if (!dir) return;
  const target = path.join(dir, CACHE_META_NAME);
  const staging = target + "." + randomUUID() + ".tmp";
  try {
    await writeFile(staging, JSON.stringify(meta) + "\n", {
      mode: 0o600,
      flag: "wx",
    });
    await rename(staging, target);
  } catch (e) {
    await rm(staging, { force: true }).catch(() => {});
    throw e;
  }
}

async function cleanNativeState(root) {
  for (const sub of ["conversations", "annotations", "brain"]) {
    await rm(path.join(root, sub), { recursive: true, force: true });
  }
}

async function uploadPayload(store, payload) {
  let chunks = 0;
  let bytes = 0;
  const manifest = createHash("sha256");
  for (let at = 0; at < payload.length; at += partSize) {
    const piece = payload.subarray(at, Math.min(at + partSize, payload.length));
    const r = await store.request("parts/" + chunks, "PUT", piece);
    await r.body?.cancel();
    manifest.update(hash(piece) + "\n");
    chunks++;
    bytes += piece.length;
  }
  return { chunks, bytes, hash: manifest.digest("hex") };
}

async function downloadParts(store, urlPrefix, expectedChunks, expectedBytes, expectedHash) {
  if (
    !Number.isSafeInteger(expectedChunks) ||
    expectedChunks <= 0 ||
    !Number.isSafeInteger(expectedBytes) ||
    expectedBytes <= 0
  )
    throw new Error("Incompatible Antigravity checkpoint");
  const manifest = createHash("sha256");
  const blocks = [];
  let total = 0;
  for (let i = 0; i < expectedChunks; i++) {
    const response = await store.request(urlPrefix + i);
    const block = Buffer.from(await response.arrayBuffer());
    if (!block.length || block.length > partSize)
      throw new Error("Invalid checkpoint part size");
    manifest.update(hash(block) + "\n");
    total += block.length;
    blocks.push(block);
  }
  if (total !== expectedBytes || manifest.digest("hex") !== expectedHash)
    throw new Error("Antigravity checkpoint failed verification");
  return Buffer.concat(blocks, total);
}

async function restoreLegacyRawV1(store, root, meta) {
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
          safeName(name, { allowLegacyBrain: true });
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
  } finally {
    await dest?.close();
  }
}

export async function saveCheckpoint(
  store,
  root,
  temp,
  nativeId,
  version,
  interrupted,
  baseState = null,
) {
  const nextPacked = await packNativeBuffer(root, temp, nativeId);
  const contentSha256 = hash(nextPacked);
  const fullZst = compressKeyframe(nextPacked);

  let format = FORMAT_ZSTD_V2;
  let deltaBaseTurn = "";
  let wirePayload = fullZst;

  const canDelta =
    Boolean(baseState?.basePacked) &&
    typeof baseState?.turnId === "string" &&
    Boolean(baseState.turnId) &&
    (baseState.format === FORMAT_ZSTD_V2 ||
      baseState.format === FORMAT_DELTA_V2) &&
    nextPacked.length <= MAX_DELTA_BASE_BYTES &&
    baseState.basePacked.length <= MAX_DELTA_BASE_BYTES &&
    (baseState.chainLen || 1) < MAX_DELTA_CHAIN;

  if (canDelta) {
    const deltaBuf = encodeDelta(baseState.basePacked, nextPacked);
    const projectedDeltaBytes = (baseState.chainDeltaBytes || 0) + deltaBuf.length;
    if (
      deltaBuf.length < fullZst.length &&
      projectedDeltaBytes < fullZst.length * MAX_DELTA_RATIO
    ) {
      format = FORMAT_DELTA_V2;
      deltaBaseTurn = baseState.turnId;
      wirePayload = deltaBuf;
    }
  }

  const uploaded = await uploadPayload(store, wirePayload);
  return {
    nativeId,
    version,
    chunks: uploaded.chunks,
    bytes: uploaded.bytes,
    hash: uploaded.hash,
    interrupted,
    format,
    ...(deltaBaseTurn ? { deltaBaseTurn } : {}),
    contentSha256,
  };
}

function summarizeChain(meta) {
  const chain = Array.isArray(meta.chain) ? meta.chain : [];
  let chainDeltaBytes = 0;
  for (let i = 1; i < chain.length; i++) {
    if (Number.isSafeInteger(chain[i].bytes) && chain[i].bytes > 0)
      chainDeltaBytes += chain[i].bytes;
  }
  return {
    chainLen: chain.length || 1,
    chainDeltaBytes,
  };
}

export async function restoreCheckpoint(
  store,
  root,
  version,
  { cacheDir = "", cacheEnabled = false } = {},
) {
  const meta = await (await store.request("base")).json();
  if (!meta) {
    if (cacheEnabled && cacheDir) {
      await clearCacheMeta(cacheDir);
      await cleanNativeState(root);
    }
    return null;
  }
  if (
    meta.version !== version ||
    !Number.isSafeInteger(meta.chunks) ||
    meta.chunks <= 0 ||
    !Number.isSafeInteger(meta.bytes) ||
    meta.bytes <= 0
  )
    throw new Error("Incompatible Antigravity checkpoint");

  const format = meta.format || FORMAT_RAW_V1;
  const cached =
    cacheEnabled && cacheDir && !meta.fork ? await readCacheMeta(cacheDir) : null;
  if (cacheDir) await clearCacheMeta(cacheDir);

  // Verify local session cache cryptographically against Server's authoritative
  // contentSha256. A hit preserves brain/ on disk and skips all chunk downloads.
  if (
    cached &&
    typeof meta.turnId === "string" &&
    meta.turnId &&
    cached.turnId === meta.turnId &&
    cached.nativeId === meta.nativeId &&
    cached.runtimeVersion === version &&
    (format === FORMAT_ZSTD_V2 || format === FORMAT_DELTA_V2) &&
    hex64.test(meta.contentSha256 || "") &&
    cached.contentSha256 === meta.contentSha256
  ) {
    try {
      const localPacked = await packNativeBuffer(root, cacheDir, meta.nativeId);
      if (hash(localPacked) === meta.contentSha256) {
        const { chainLen, chainDeltaBytes } = summarizeChain(meta);
        return {
          turnId: meta.turnId,
          nativeId: meta.nativeId,
          fork: false,
          format,
          basePacked:
            localPacked.length <= MAX_DELTA_BASE_BYTES ? localPacked : null,
          chainLen,
          chainDeltaBytes,
          cacheHit: true,
        };
      }
    } catch {
      // Fall through to clean authoritative restore from Server.
    }
  }

  if (cacheDir) await cleanNativeState(root);

  if (format === FORMAT_ZSTD_V2 || format === FORMAT_DELTA_V2) {
    const chain =
      Array.isArray(meta.chain) && meta.chain.length > 0
        ? meta.chain
        : [
            {
              turnId: meta.turnId || "",
              format,
              chunks: meta.chunks,
              bytes: meta.bytes,
              hash: meta.hash,
              contentSha256: meta.contentSha256,
            },
          ];
    if (chain[0].format !== FORMAT_ZSTD_V2)
      throw new Error("Antigravity checkpoint chain is missing a keyframe");

    let current = null;
    let chainDeltaBytes = 0;
    for (let i = 0; i < chain.length; i++) {
      const link = chain[i];
      const useChainEndpoint =
        Array.isArray(meta.chain) &&
        meta.chain.length > 0 &&
        typeof link.turnId === "string" &&
        link.turnId.length > 0;
      const prefix = useChainEndpoint ? `chain/${link.turnId}/` : "base/";
      const wire = await downloadParts(
        store,
        prefix,
        link.chunks,
        link.bytes,
        link.hash,
      );
      if (i === 0) {
        current = decompressKeyframe(wire);
      } else {
        if (link.format !== FORMAT_DELTA_V2)
          throw new Error("Unexpected non-delta link in Antigravity chain");
        current = decodeDelta(current, wire);
        chainDeltaBytes += link.bytes;
      }
      if (!hex64.test(link.contentSha256 || "") || hash(current) !== link.contentSha256)
        throw new Error("Antigravity checkpoint failed verification");
    }
    await unpackNativeBuffer(current, root, meta.nativeId);
    return {
      turnId: meta.turnId || "",
      nativeId: meta.nativeId,
      fork: Boolean(meta.fork),
      format,
      basePacked: current.length <= MAX_DELTA_BASE_BYTES ? current : null,
      chainLen: chain.length,
      chainDeltaBytes,
      cacheHit: false,
    };
  }

  if (format !== FORMAT_RAW_V1)
    throw new Error("Incompatible Antigravity checkpoint");

  await restoreLegacyRawV1(store, root, meta);
  return {
    turnId: meta.turnId || "",
    nativeId: meta.nativeId,
    fork: Boolean(meta.fork),
    format: FORMAT_RAW_V1,
    basePacked: null,
    chainLen: 0,
    chainDeltaBytes: 0,
    cacheHit: false,
  };
}
