import { lstatSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";

const MAX_IMAGE_BYTES = 10 * 1024 * 1024;
const MAX_STEP_BYTES = 24 * 1024 * 1024;

const MIME_BY_EXT = {
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".webp": "image/webp",
  ".gif": "image/gif",
  ".bmp": "image/bmp",
  ".avif": "image/avif",
};

function normalizeImageMime(value) {
  if (typeof value !== "string") return "";
  const lower = value.trim().toLowerCase();
  if (lower === "image/jpg") return "image/jpeg";
  return /^image\/(png|jpeg|webp|gif|bmp|avif)$/.test(lower) ? lower : "";
}

function readVarint(buf, offset) {
  let value = 0n;
  let shift = 0n;
  let i = offset;
  while (i < buf.length) {
    const byte = buf[i++];
    value |= BigInt(byte & 0x7f) << shift;
    if ((byte & 0x80) === 0) return [Number(value), i];
    shift += 7n;
    if (shift > 63n) return null;
  }
  return null;
}

// Minimal protobuf wire scanner for Antigravity native step blobs.
function scanFields(buf) {
  if (!buf?.length) return [];
  const bytes = Buffer.isBuffer(buf) ? buf : Buffer.from(buf);
  const out = [];
  let i = 0;
  while (i < bytes.length) {
    const tag = readVarint(bytes, i);
    if (!tag) return out;
    const [rawTag, next] = tag;
    i = next;
    const field = rawTag >>> 3;
    const wire = rawTag & 7;
    if (field === 0) return out;
    if (wire === 0) {
      const val = readVarint(bytes, i);
      if (!val) return out;
      i = val[1];
    } else if (wire === 1) {
      if (i + 8 > bytes.length) return out;
      i += 8;
    } else if (wire === 2) {
      const len = readVarint(bytes, i);
      if (!len || len[0] < 0) return out;
      const start = len[1];
      const end = start + len[0];
      if (end > bytes.length) return out;
      out.push([field, bytes.subarray(start, end)]);
      i = end;
    } else if (wire === 5) {
      if (i + 4 > bytes.length) return out;
      i += 4;
    } else {
      return out;
    }
  }
  return out;
}

function extractToolCallId(metadata) {
  for (const [field, value] of scanFields(metadata)) {
    if (field !== 4) continue;
    for (const [subField, subValue] of scanFields(value)) {
      if (subField === 1 && subValue.length) return subValue.toString("utf8");
    }
  }
  return "";
}

function extractPayloadImages(payload) {
  const images = [];
  let total = 0;
  for (const [field, generic] of scanFields(payload)) {
    if (field !== 140) continue;
    for (const [gField, result] of scanFields(generic)) {
      if (gField !== 2) continue;
      for (const [rField, media] of scanFields(result)) {
        if (rField !== 4) continue;
        let mimeType = "";
        let data = null;
        for (const [mField, mValue] of scanFields(media)) {
          if (mField === 1) mimeType = normalizeImageMime(mValue.toString("utf8"));
          else if (mField === 2 && mValue.length) data = mValue;
        }
        if (
          mimeType &&
          data &&
          data.length > 0 &&
          data.length <= MAX_IMAGE_BYTES &&
          total + data.length <= MAX_STEP_BYTES
        ) {
          total += data.length;
          images.push({ mimeType, data: data.toString("base64") });
        }
      }
    }
  }
  return images;
}

function extractLogMediaImages(nativeDir, sessionId, stepIdx) {
  const mediaDir = path.join(
    nativeDir,
    "brain",
    sessionId,
    ".system_generated",
    "logs",
    "media",
  );
  let entries;
  try {
    entries = readdirSync(mediaDir);
  } catch {
    return [];
  }
  const pattern = new RegExp(
    `^step_${stepIdx}_media_(\\d+)(\\.(?:png|jpe?g|webp|gif|bmp|avif))$`,
    "i",
  );
  const matches = [];
  for (const name of entries) {
    const m = pattern.exec(name);
    if (!m) continue;
    const mimeType = MIME_BY_EXT[m[2].toLowerCase()] || "";
    if (!mimeType) continue;
    matches.push({ order: Number(m[1]), name, mimeType });
  }
  matches.sort((a, b) => a.order - b.order);
  const images = [];
  let total = 0;
  for (const item of matches) {
    const file = path.join(mediaDir, item.name);
    try {
      const stat = lstatSync(file);
      if (
        !stat.isFile() ||
        stat.isSymbolicLink() ||
        stat.size <= 0 ||
        stat.size > MAX_IMAGE_BYTES ||
        total + stat.size > MAX_STEP_BYTES
      )
        continue;
      const bytes = readFileSync(file);
      total += bytes.length;
      images.push({ mimeType: item.mimeType, data: bytes.toString("base64") });
    } catch {
      // Optional preview; skip unreadable files.
    }
  }
  return images;
}

export function hasImageContent(parts) {
  if (!Array.isArray(parts)) return false;
  return parts.some(
    (part) => part?.type === "image" || part?.content?.type === "image",
  );
}

// Reads model-facing image media persisted by Antigravity inside the isolated
// native session directory, keyed strictly by ACP toolCallId.
export function createMediaReader(nativeDir, sessionId) {
  const dbPath = path.join(nativeDir, "conversations", sessionId + ".db");
  let scanFrom = 0;
  const doneIdxs = new Set();
  const byCallId = new Map();
  const emitted = new Set();

  function refresh() {
    let db;
    try {
      db = new DatabaseSync(dbPath, { readOnly: true, timeout: 500 });
      const rows = db
        .prepare(
          "SELECT idx, status, metadata, step_payload FROM steps WHERE idx >= ? ORDER BY idx",
        )
        .all(scanFrom);
      let minPending = null;
      let maxIdx = scanFrom - 1;
      for (const row of rows) {
        if (typeof row.idx !== "number") continue;
        if (row.idx > maxIdx) maxIdx = row.idx;
        if (doneIdxs.has(row.idx)) continue;
        const terminal = row.status === 3 || row.status === 4 || row.status === 5;
        const callId = extractToolCallId(row.metadata);
        if (callId && !emitted.has(callId)) {
          let images = extractPayloadImages(row.step_payload);
          if (!images.length) {
            images = extractLogMediaImages(nativeDir, sessionId, row.idx);
          }
          if (images.length) byCallId.set(callId, images);
        }
        if (terminal) {
          doneIdxs.add(row.idx);
        } else if (minPending === null) {
          minPending = row.idx;
        }
      }
      scanFrom = minPending !== null ? minPending : maxIdx + 1;
    } catch {
      // Older fixtures or transient SQLite states may not have a steps table.
    } finally {
      try {
        db?.close();
      } catch {
        // Ignore close errors.
      }
    }
  }

  return {
    forToolCall(toolCallId) {
      if (typeof toolCallId !== "string" || !toolCallId || emitted.has(toolCallId))
        return [];
      if (!byCallId.has(toolCallId)) refresh();
      const images = byCallId.get(toolCallId);
      if (!images?.length) return [];
      emitted.add(toolCallId);
      byCallId.delete(toolCallId);
      return images.map(({ mimeType, data }) => ({
        type: "content",
        content: { type: "image", mimeType, data },
      }));
    },
  };
}
