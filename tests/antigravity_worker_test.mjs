// Exercise the shipped worker with a local ACP fixture and HTTP store.
// No Google account, model call or native AGY installation is needed.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";

const worker = new URL("../node/internal/antigravity/assets/worker.mjs", import.meta.url);
const nativeId = "00000000-0000-4000-8000-000000000001";
const permissions = [
  [{ kind: "reject_once", optionId: "deny" }, { kind: "allow_once", optionId: "once" }],
  [{ kind: "allow_always", optionId: "always" }, { kind: "allow_once", optionId: "once" }],
  [{ kind: "reject_always", optionId: "deny" }, { kind: "allow_always", optionId: "always" }],
];

const nativeSource = String.raw`
import { mkdirSync } from "node:fs";
import { DatabaseSync } from "node:sqlite";
import { createInterface } from "node:readline";
import path from "node:path";
const sessionId = "00000000-0000-4000-8000-000000000001";
const native = path.join(process.env.HOME, ".gemini", "antigravity-cli", "conversations");
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: "2.0", ...v }) + "\n");
let next = 100, prompt, index = 0;
const requests = JSON.parse(process.env.FIXTURE_PERMISSIONS);
function requestPermission() {
  send({ id: ++next, method: "session/request_permission", params: {
    sessionId, toolCall: { toolCallId: "tool-" + index, title: "Read project files" },
    options: requests[index],
  } });
}
const input = createInterface({ input: process.stdin });
input.on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") return send({ id: m.id, result: { protocolVersion: 1, agentInfo: { version: "1.5.25" } } });
  if (m.method === "authenticate") return send({ id: m.id, result: {} });
  if (m.method === "session/new" || m.method === "session/load") {
    mkdirSync(native, { recursive: true });
    const db = new DatabaseSync(path.join(native, sessionId + ".db"));
    db.exec("CREATE TABLE IF NOT EXISTS fixture (value TEXT)");
    db.close();
    send({ method: "session/update", params: { sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: m.method } } } });
    return send({ id: m.id, result: { sessionId } });
  }
  if (m.method === "session/prompt") {
    prompt = m.id;
    return requestPermission();
  }
  if (m.method === "session/cancel") {
    return send({ id: prompt, result: { stopReason: "cancelled" } });
  }
  if (m.id !== next) throw Error("Unexpected ACP response");
  if (index < requests.length) {
    if (m.result?.outcome?.outcome !== "selected") return;
    send({ method: "session/update", params: { sessionId, update: {
      sessionUpdate: "tool_call_update", toolCallId: "tool-" + index, status: "completed",
      rawOutput: m.result.outcome.optionId,
    } } });
    index++;
    if (index < requests.length) return requestPermission();
    return send({ id: ++next, method: "elicitation/create", params: {
      message: "Which layout should we use?", requestedSchema: { type: "object",
        properties: { layout: { type: "string", enum: ["Metro", "Classic"] } }, required: ["layout"],
      },
    } });
  }
  if (m.result?.action !== "accept" || m.result.content.layout !== "Metro") throw Error("Question answer was lost");
  send({ id: prompt, result: { stopReason: "end_turn" } });
});
`;

async function scenario(t, { rejectPermission = false, options = permissions } = {}) {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-permission-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const native = path.join(dir, "native.mjs");
  await fs.writeFile(native, "#!" + process.execPath + "\n" + nativeSource, { mode: 0o700 });
  const events = [], parts = new Map();
  let finish, child, question, requestBeforeApproval = false;
  let resolveQuestion;
  const asked = new Promise(resolve => { resolveQuestion = resolve; });
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const raw = Buffer.concat(chunks);
    const suffix = req.url.split("/storage/turn/")[1];
    let body = {};
    if (suffix === "base") body = null;
    if (suffix.startsWith("events/")) {
      const event = JSON.parse(raw);
      if (rejectPermission && event.type === "permission") {
        res.writeHead(409); res.end(); return;
      }
      events.push(event);
      if (event.type === "question") { question = event; resolveQuestion(event); }
      if (event.update?.sessionUpdate === "tool_call_update") {
        const index = Number(event.update.toolCallId.split("-")[1]);
        if (!events.some(e => e.type === "permission" && e.params.toolCall.toolCallId === "tool-" + index))
          requestBeforeApproval = true;
      }
    }
    if (suffix.startsWith("parts/")) parts.set(suffix, raw);
    if (suffix === "finish") { finish = JSON.parse(raw); resolveQuestion(null); }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify(body));
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise(resolve => server.close(resolve)));
  child = spawn(process.execPath, [worker.pathname], {
    env: { ...process.env, FIXTURE_PERMISSIONS: JSON.stringify(options) },
    stdio: ["pipe", "pipe", "pipe"],
  });
  const exit = once(child, "exit");
  t.after(async () => { if (child.exitCode === null) { child.kill(); await exit; } });
  let stderr = "";
  child.stderr.on("data", data => { stderr += data; });
  child.stdout.resume();
  child.stdin.write(JSON.stringify({
    action: "start", dir, cwd: dir, binary: native, turn: "turn",
    endpoint: "http://127.0.0.1:" + server.address().port, credential: "fixture-only",
    config: { authType: "api_key", apiKey: "fixture-only" }, text: "Review the portal",
  }) + "\n");
  const q = await asked;
  if (q) {
    assert.equal(q.method, "elicitation/create", "only user questions should require input");
    assert.equal(events.filter(e => e.type === "question").length, 1);
    assert.deepEqual(events.filter(e => e.type === "permission").map(e => e.result.outcome.optionId), ["once", "once", "always"]);
    assert.deepEqual(events.filter(e => e.update?.sessionUpdate === "tool_call_update").map(e => e.update.rawOutput), ["once", "once", "always"]);
    assert.equal(child.exitCode, null, "the worker must wait for the user's answer");
    child.stdin.write(JSON.stringify({ id: "answer", control: "answer", questionId: q.questionId, answers: { layout: "Metro" } }) + "\n");
  }
  const [code] = await exit;
  assert.equal(code, 0, stderr);
  assert.equal(requestBeforeApproval, false, "persist permission before running the tool");
  return { events, finish, parts, question };
}

test("AGY automatically permits tools and waits only for elicitation", { timeout: 15000 }, async t => {
  const { events, finish, parts, question } = await scenario(t);
  assert.ok(question);
  assert.equal(finish.error, undefined);
  assert.equal(finish.nativeId, nativeId);
  assert.equal(finish.interrupted, false);
  assert.ok(parts.size > 0, "normal checkpoint saving must still complete");
  assert.deepEqual(events.find(e => e.type === "answer").answers, { layout: "Metro" });
});

test("AGY does not execute when automatic permission persistence fails", { timeout: 15000 }, async t => {
  const { events, finish, question } = await scenario(t, { rejectPermission: true });
  assert.equal(question, undefined);
  assert.match(finish.error, /Mira storage rejected events/);
  assert.equal(events.some(e => e.update?.sessionUpdate === "tool_call_update"), false);
});

test("AGY fails explicitly for an unsupported permission request", { timeout: 15000 }, async t => {
  const { events, finish } = await scenario(t, { options: [[{ kind: "reject_once", optionId: "deny" }]] });
  assert.match(finish.error, /no allow option/);
  assert.equal(events.some(e => e.type === "question"), false);
});

test("overlapping Google workers share one expired-login refresh and fence obsolete rotations", async t => {
  const { googleLogin } = await import("../node/internal/antigravity/assets/google-login.mjs");
  const root = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-login-"));
  t.after(() => fs.rm(root, { recursive: true, force: true }));
  const dirs = await Promise.all(["profile", "first", "second"].map(name => fs.mkdir(path.join(root, name)).then(() => path.join(root, name))));
  const file = dir => path.join(dir, "antigravity-oauth-token");
  const write = (dir, access, refresh, expires) => fs.writeFile(file(dir), JSON.stringify({
    token: { access_token: access, refresh_token: refresh, expiry: new Date(expires).toISOString() },
    auth_method: "consumer", nativeField: 7,
  }));
  const [profile, first, second] = dirs, now = Date.now();
  await write(profile, "old", "old-refresh", now - 1000);
  const a = googleLogin(profile, first), b = googleLogin(profile, second);
  try {
    let refreshes = 0;
    await Promise.all([[a, first], [b, second]].map(([worker, dir]) => worker.refreshExpired(async () => {
      refreshes++;
      await new Promise(resolve => setTimeout(resolve, 40));
      await write(dir, "new", "rotated", now + 3_600_000);
    })));
    assert.equal(refreshes, 1);
    await write(second, "late", "old-refresh", now + 4_000_000);
    b.sync();
    const read = async dir => JSON.parse(await fs.readFile(file(dir)));
    assert.equal((await read(profile)).token.access_token, "new");
    assert.equal((await read(second)).token.refresh_token, "rotated");
    assert.equal((await read(profile)).nativeField, 7);
    await write(first, "access-only", undefined, now + 7_200_000);
    a.sync();
    assert.equal((await read(profile)).token.access_token, "access-only");
    assert.equal((await read(first)).token.refresh_token, "rotated");
  } finally { a.close(); b.close(); }
  await fs.writeFile(file(profile), "{private-fixture");
  assert.throws(() => googleLogin(profile, first), /^Error: Invalid Antigravity Google login$/);
});

test("AGY worker extracts native read_file image media, model, and usage even across parallel steps", { timeout: 15000 }, async t => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-media-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const pngB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
  const mediaFixture = String.raw`
import { mkdirSync, writeFileSync } from "node:fs";
import { DatabaseSync } from "node:sqlite";
import { createInterface } from "node:readline";
import path from "node:path";
const sessionId = "00000000-0000-4000-8000-000000000001";
const root = path.join(process.env.HOME, ".gemini", "antigravity-cli");
const dbFile = path.join(root, "conversations", sessionId + ".db");
const mediaDir = path.join(root, "brain", sessionId, ".system_generated", "logs", "media");
const png = Buffer.from(${JSON.stringify(pngB64)}, "base64");
const varint = (n) => { const b = []; do { let x = n & 0x7f; n >>>= 7; if (n) x |= 0x80; b.push(x); } while (n); return Buffer.from(b); };
const field = (num, bytes) => Buffer.concat([varint((num << 3) | 2), varint(bytes.length), bytes]);
const makeMeta = (callId) => field(4, field(1, Buffer.from(callId)));
const makePayload = (mime, data) => field(140, field(2, field(4, Buffer.concat([field(1, Buffer.from(mime)), field(2, data)]))));
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: "2.0", ...v }) + "\n");
const input = createInterface({ input: process.stdin });
let db;
input.on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") return send({ id: m.id, result: { protocolVersion: 1, agentInfo: { version: "1.5.25" } } });
  if (m.method === "authenticate") return send({ id: m.id, result: {} });
  if (m.method === "session/new") {
    mkdirSync(path.dirname(dbFile), { recursive: true });
    mkdirSync(mediaDir, { recursive: true });
    db = new DatabaseSync(dbFile);
    db.exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, status INTEGER, metadata BLOB, step_payload BLOB)");
    return send({ id: m.id, result: { sessionId, models: { currentModelId: "gemini-4-neon-xhigh" } } });
  }
  if (m.method === "session/prompt") {
    // Simulate two parallel read_file steps: step 1 starts running while step 2 completes first.
    db.prepare("INSERT INTO steps(idx, status, metadata, step_payload) VALUES(?,?,?,?)").run(1, 2, makeMeta("call_slow"), Buffer.alloc(0));
    db.prepare("INSERT INTO steps(idx, status, metadata, step_payload) VALUES(?,?,?,?)").run(2, 3, makeMeta("call_fast"), makePayload("image/png", png));
    send({ method: "session/update", params: { sessionId, update: {
      sessionUpdate: "tool_call_update", toolCallId: "call_fast", status: "completed",
      rawOutput: "Showing binary file of type image/png",
      content: [{ type: "content", content: { type: "text", text: "Showing binary file of type image/png" } }],
    } } });
    // Now step 1 completes using the logs/media fallback.
    writeFileSync(path.join(mediaDir, "step_1_media_0.png"), png);
    db.prepare("UPDATE steps SET status=3 WHERE idx=1").run();
    send({ method: "session/update", params: { sessionId, update: {
      sessionUpdate: "tool_call_update", toolCallId: "call_slow", status: "completed",
      rawOutput: "Showing binary file of type image/png",
      content: [{ type: "content", content: { type: "text", text: "Showing binary file of type image/png" } }],
    } } });
    db.close();
    return send({ id: m.id, result: {
      stopReason: "end_turn",
      usage: { inputTokens: 1200, cachedReadTokens: 3400, outputTokens: 560, thoughtTokens: 200, totalTokens: 5160 },
    } });
  }
});
`;
  const native = path.join(dir, "native-media.mjs");
  await fs.writeFile(native, "#!" + process.execPath + "\n" + mediaFixture, { mode: 0o700 });
  const events = [];
  let finish;
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const raw = Buffer.concat(chunks);
    const suffix = req.url.split("/storage/turn/")[1];
    let body = {};
    if (suffix === "base") body = null;
    if (suffix.startsWith("events/")) events.push(JSON.parse(raw));
    if (suffix === "finish") finish = JSON.parse(raw);
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify(body));
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise(resolve => server.close(resolve)));
  const child = spawn(process.execPath, [worker.pathname], { stdio: ["pipe", "pipe", "pipe"] });
  const exit = once(child, "exit");
  t.after(async () => { if (child.exitCode === null) { child.kill(); await exit; } });
  let stderr = "";
  child.stderr.on("data", data => { stderr += data; });
  child.stdout.resume();
  child.stdin.write(JSON.stringify({
    action: "start", dir, cwd: dir, binary: native, turn: "turn",
    endpoint: "http://127.0.0.1:" + server.address().port, credential: "fixture-only",
    config: { authType: "api_key", apiKey: "fixture-only" }, text: "Check screenshots",
  }) + "\n");
  const [code] = await exit;
  assert.equal(code, 0, stderr);
  assert.equal(finish.error, undefined);
  const fast = events.find(e => e.update?.toolCallId === "call_fast");
  const slow = events.find(e => e.update?.toolCallId === "call_slow");
  assert.equal(fast?.update.content.find(c => c.content?.type === "image")?.content.data, pngB64);
  assert.equal(slow?.update.content.find(c => c.content?.type === "image")?.content.data, pngB64);
  const result = events.find(e => e.type === "result");
  assert.equal(result?.model, "gemini-4-neon-xhigh");
  assert.equal(result?.result.usage.outputTokens, 560);
});

test("Google quota keeps zero, unknowns and distinct model groups while discarding private fields", async () => {
  const { planUsage } = await import("../node/internal/antigravity/assets/usage.mjs");
  const { googlePlanQuota } = await import("../server/public/account-quota.js");
  const bucket = (id, remaining_fraction, reset_time) => ({ id, window: "weekly", name: "Weekly", remaining_fraction, reset_time, ignored: "private-fixture" });
  const usage = planUsage({ status: "SUCCESS", command: { name: "usage", data: { groups: [
    { name: "Gemini Models", buckets: [bucket("gemini-weekly", 0, "2026-12-13T12:00:00Z")] },
    { name: "Claude and GPT models", buckets: [bucket("3p-weekly", 1, "1970-01-01T00:00:00Z"), bucket("new", undefined, null)] },
  ] } } });
  assert.equal(JSON.stringify(usage).includes("private-fixture"), false);
  const quota = googlePlanQuota(usage);
  assert.deepEqual(quota.windows.map(w => w.remaining), [0, 100, null]);
  assert.deepEqual(quota.windows.map(w => w.resetsAt), [Date.parse("2026-12-13T12:00:00Z"), null, null]);
  assert.equal(quota.remaining, 0);
});
