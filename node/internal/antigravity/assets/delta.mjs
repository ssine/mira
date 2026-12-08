import { zstdCompressSync, zstdDecompressSync } from "node:zlib";

const MAGIC = Buffer.from("MIRAAGYD1");
const ANCHOR = 64;
const STEP = 64;
const UNMATCHED_STRIDE = 16;
export const MAX_DELTA_BASE_BYTES = 256 * 1024 * 1024;
export const MAX_DELTA_OUTPUT_BYTES = 1024 * 1024 * 1024;

function hashWindow(buf, off) {
  let h = 2166136261 >>> 0;
  for (let i = 0; i < ANCHOR; i += 4) {
    h ^= buf.readUInt32LE(off + i);
    h = Math.imul(h, 16777619) >>> 0;
  }
  return h;
}

function pushVarint(arr, value) {
  if (!Number.isSafeInteger(value) || value < 0)
    throw new Error("Invalid delta varint value");
  let v = value;
  while (v >= 0x80) {
    arr.push((v & 0x7f) | 0x80);
    v = Math.floor(v / 128);
  }
  arr.push(v);
}

function readVarint(buf, state) {
  let value = 0;
  let mult = 1;
  for (let i = 0; i < 8; i++) {
    if (state.at >= buf.length) throw new Error("Truncated Antigravity delta");
    const b = buf[state.at++];
    value += (b & 0x7f) * mult;
    if (!Number.isSafeInteger(value))
      throw new Error("Overflow in Antigravity delta");
    if ((b & 0x80) === 0) return value;
    mult *= 128;
  }
  throw new Error("Malformed varint in Antigravity delta");
}

export function compressKeyframe(buf) {
  return zstdCompressSync(buf);
}

export function decompressKeyframe(compressed) {
  const out = zstdDecompressSync(compressed);
  if (out.length > MAX_DELTA_OUTPUT_BYTES)
    throw new Error("Antigravity checkpoint exceeds safety limit");
  return out;
}

// Pure-JS byte-level copy/literal delta compressed with built-in zstd.
// Completely format-agnostic: deduplicates unchanged SQLite pages and repeated
// context blobs across turns without inspecting Antigravity's private schema.
export function encodeDelta(base, target) {
  if (
    !Buffer.isBuffer(base) ||
    !Buffer.isBuffer(target) ||
    base.length > MAX_DELTA_BASE_BYTES ||
    target.length > MAX_DELTA_BASE_BYTES
  ) {
    throw new Error("Delta input exceeds maximum supported size");
  }
  const header = [];
  pushVarint(header, base.length);
  pushVarint(header, target.length);
  const out = [MAGIC, Buffer.from(header)];

  if (base.length < ANCHOR || target.length < ANCHOR) {
    if (target.length > 0) {
      const litHdr = [0];
      pushVarint(litHdr, target.length);
      out.push(Buffer.from(litHdr), target);
    }
    return zstdCompressSync(Buffer.concat(out));
  }

  const slots =
    1 <<
    Math.min(
      21,
      Math.max(12, Math.ceil(Math.log2(Math.max(1, base.length / STEP) * 2))),
    );
  const mask = slots - 1;
  const keys = new Uint32Array(slots);
  const vals = new Int32Array(slots);
  vals.fill(-1);

  for (let off = 0; off + ANCHOR <= base.length; off += STEP) {
    const h = hashWindow(base, off);
    let idx = h & mask;
    for (let p = 0; p < 4; p++) {
      if (vals[idx] === -1) break;
      idx = (idx + 1) & mask;
    }
    keys[idx] = h;
    vals[idx] = off;
  }

  let litStart = 0;
  let pos = 0;
  const flushLiteral = (end) => {
    if (end <= litStart) return;
    const hdr = [0];
    pushVarint(hdr, end - litStart);
    out.push(Buffer.from(hdr), target.subarray(litStart, end));
    litStart = end;
  };

  while (pos + ANCHOR <= target.length) {
    const h = hashWindow(target, pos);
    let idx = h & mask;
    let bestBase = -1;
    let bestLen = 0;
    for (let p = 0; p < 4; p++) {
      const bOff = vals[idx];
      if (bOff === -1) break;
      if (keys[idx] === h) {
        let ok = true;
        for (let k = 0; k < ANCHOR; k += 4) {
          if (base.readUInt32LE(bOff + k) !== target.readUInt32LE(pos + k)) {
            ok = false;
            break;
          }
        }
        if (ok) {
          let len = ANCHOR;
          const maxLen = Math.min(base.length - bOff, target.length - pos);
          while (
            len + 4 <= maxLen &&
            base.readUInt32LE(bOff + len) === target.readUInt32LE(pos + len)
          )
            len += 4;
          while (len < maxLen && base[bOff + len] === target[pos + len]) len++;
          if (len > bestLen) {
            bestLen = len;
            bestBase = bOff;
          }
        }
      }
      idx = (idx + 1) & mask;
    }
    if (bestLen >= ANCHOR) {
      let back = 0;
      while (
        pos - back > litStart &&
        bestBase - back > 0 &&
        target[pos - back - 1] === base[bestBase - back - 1]
      )
        back++;
      const matchPos = pos - back;
      const matchBase = bestBase - back;
      const matchLen = bestLen + back;
      flushLiteral(matchPos);
      const hdr = [1];
      pushVarint(hdr, matchBase);
      pushVarint(hdr, matchLen);
      out.push(Buffer.from(hdr));
      pos = matchPos + matchLen;
      litStart = pos;
    } else {
      pos += UNMATCHED_STRIDE;
    }
  }
  flushLiteral(target.length);
  return zstdCompressSync(Buffer.concat(out));
}

export function decodeDelta(base, compressed) {
  const raw = zstdDecompressSync(compressed);
  if (raw.length < MAGIC.length || !raw.subarray(0, MAGIC.length).equals(MAGIC))
    throw new Error("Invalid Antigravity delta header");
  const state = { at: MAGIC.length };
  const expectedBase = readVarint(raw, state);
  const expectedTarget = readVarint(raw, state);
  if (expectedBase !== base.length)
    throw new Error("Antigravity delta base length mismatch");
  if (expectedTarget > MAX_DELTA_OUTPUT_BYTES)
    throw new Error("Antigravity delta output exceeds safety limit");

  const parts = [];
  let written = 0;
  while (state.at < raw.length) {
    const tag = raw[state.at++];
    if (tag === 0) {
      const len = readVarint(raw, state);
      if (state.at + len > raw.length || written + len > expectedTarget)
        throw new Error("Invalid literal range in Antigravity delta");
      parts.push(raw.subarray(state.at, state.at + len));
      state.at += len;
      written += len;
    } else if (tag === 1) {
      const off = readVarint(raw, state);
      const len = readVarint(raw, state);
      if (off + len > base.length || written + len > expectedTarget)
        throw new Error("Invalid copy range in Antigravity delta");
      parts.push(base.subarray(off, off + len));
      written += len;
    } else {
      throw new Error("Unknown opcode in Antigravity delta");
    }
  }
  if (written !== expectedTarget)
    throw new Error("Antigravity delta output length mismatch");
  return Buffer.concat(parts, expectedTarget);
}
