import path from "node:path";
import { DatabaseSync } from "node:sqlite";

const MAX_SUMMARY_BYTES = 256 * 1024;
const STEP_TYPE_CHECKPOINT = 23;
const STEP_STATUS_DONE = 3;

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

// Minimal protobuf wire scanner preserving both varint (wire 0) and
// length-delimited (wire 2) fields for Antigravity native checkpoint blobs.
function scanWire(buf) {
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
      out.push([field, 0, val[0]]);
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
      out.push([field, 2, bytes.subarray(start, end)]);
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

function extractStepTokens(metadata, { includeOutput = false } = {}) {
  for (const [field, wire, value] of scanWire(metadata)) {
    if (field !== 9 || wire !== 2) continue;
    let input = 0,
      cached = 0,
      output = 0;
    for (const [subField, subWire, subVal] of scanWire(value)) {
      if (subWire !== 0 || !Number.isSafeInteger(subVal) || subVal < 0) continue;
      if (subField === 2) input = subVal;
      else if (subField === 3) output = subVal;
      else if (subField === 5) cached = subVal;
    }
    const total = input + cached + (includeOutput ? output : 0);
    if (total > 0) return total;
  }
  return 0;
}

function extractCheckpoint(stepPayload) {
  for (const [field, wire, value] of scanWire(stepPayload)) {
    if (field !== 30 || wire !== 2) continue;
    let summary = "";
    for (const [subField, subWire, subVal] of scanWire(value)) {
      if (subField === 5 && subWire === 2 && subVal.length) {
        const sliced =
          subVal.length > MAX_SUMMARY_BYTES
            ? subVal.subarray(0, MAX_SUMMARY_BYTES)
            : subVal;
        summary = sliced.toString("utf8").replaceAll("\0", "").trim();
      }
    }
    return { summary };
  }
  return { summary: "" };
}

// Reads completed Antigravity context compaction checkpoints (step_type = 23)
// from the isolated native conversation SQLite database. `prime()` advances
// past restored turns so session/load history is never re-emitted.
export function createCompactionReader(nativeDir, sessionId) {
  const dbPath = path.join(nativeDir, "conversations", sessionId + ".db");
  let scanFrom = 0;
  const emitted = new Set();

  function prime() {
    let db;
    let lastTokens = 0;
    try {
      db = new DatabaseSync(dbPath, { readOnly: true, timeout: 500 });
      const row = db
        .prepare("SELECT COALESCE(MAX(idx), -1) AS maxIdx FROM steps")
        .get();
      if (typeof row?.maxIdx === "number" && row.maxIdx >= 0) {
        scanFrom = row.maxIdx + 1;
      }
      const recent = db
        .prepare(
          "SELECT metadata FROM steps WHERE metadata IS NOT NULL ORDER BY idx DESC LIMIT 12",
        )
        .all();
      for (const item of recent) {
        const tokens = extractStepTokens(item.metadata, { includeOutput: true });
        if (tokens > 0) {
          lastTokens = tokens;
          break;
        }
      }
    } catch {
      // Fresh sessions or fixtures without a steps table start from 0.
    } finally {
      try {
        db?.close();
      } catch {
        // Ignore close errors.
      }
    }
    return { lastTokens };
  }

  function poll() {
    let db;
    const found = [];
    try {
      db = new DatabaseSync(dbPath, { readOnly: true, timeout: 500 });
      const rows = db
        .prepare(
          "SELECT idx, status, metadata, step_payload FROM steps WHERE idx >= ? AND step_type = ? ORDER BY idx",
        )
        .all(scanFrom, STEP_TYPE_CHECKPOINT);
      let minPending = null;
      let maxDone = scanFrom - 1;
      for (const row of rows) {
        if (typeof row.idx !== "number" || emitted.has(row.idx)) continue;
        if (row.status === STEP_STATUS_DONE) {
          emitted.add(row.idx);
          if (row.idx > maxDone) maxDone = row.idx;
          const { summary } = extractCheckpoint(row.step_payload);
          const inputTokens = extractStepTokens(row.metadata);
          found.push({
            stepIdx: row.idx,
            summary,
            inputTokens,
          });
        } else if (row.status === 4 || row.status === 5) {
          emitted.add(row.idx);
          if (row.idx > maxDone) maxDone = row.idx;
        } else if (minPending === null) {
          minPending = row.idx;
        }
      }
      if (minPending !== null) {
        scanFrom = minPending;
      } else if (maxDone >= scanFrom) {
        scanFrom = maxDone + 1;
      }
    } catch {
      // Fixtures or transient SQLite states may omit step_type or steps.
    } finally {
      try {
        db?.close();
      } catch {
        // Ignore close errors.
      }
    }
    return found;
  }

  return { prime, poll };
}
