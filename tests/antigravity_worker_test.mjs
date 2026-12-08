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

test("a quota query launches AGY with background updates disabled", { timeout: 15000 }, async t => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-quota-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const profile = path.join(dir, "profile"), binary = path.join(dir, "agy");
  await fs.mkdir(profile);
  await fs.writeFile(path.join(profile, "antigravity-oauth-token"), JSON.stringify({
    token: { access_token: "fixture", expiry: new Date(Date.now() + 3600000).toISOString() },
  }));
  await fs.writeFile(binary, `#!${process.execPath}
if (process.env.AGY_CLI_DISABLE_AUTO_UPDATE !== "true" || process.argv.slice(2).join(" ") !== "usage --json") process.exit(1);
console.log(JSON.stringify({ status: "SUCCESS", command: { name: "usage", data: { groups: [] } } }));
`, { mode: 0o700 });
  const child = spawn(process.execPath, [worker.pathname], {
    env: { ...process.env, AGY_CLI_DISABLE_AUTO_UPDATE: "false" },
    stdio: ["pipe", "pipe", "inherit"],
  });
  t.after(() => child.kill());
  const closed = once(child, "close");
  let output = "";
  child.stdout.setEncoding("utf8").on("data", chunk => { output += chunk; });
  child.stdin.write(JSON.stringify({ action: "usage", dir, profile, binary, config: { authType: "google" } }) + "\n");
  const [code] = await closed;
  assert.equal(code, 0);
  assert.deepEqual(JSON.parse(output), { kind: "usage", available: false, windows: [] });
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

test("AGY worker generates one-shot titles with a fast model and rejects tools", { timeout: 15000 }, async t => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-title-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const fixture = String.raw`
import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";
import path from "node:path";
const sessionId = "00000000-0000-4000-8000-000000000001";
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: "2.0", ...v }) + "\n");
const chosen = {};
let promptId;
createInterface({ input: process.stdin }).on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") return send({ id: m.id, result: { protocolVersion: 1, agentInfo: { version: "1.5.25" } } });
  if (m.method === "authenticate") return send({ id: m.id, result: {} });
  if (m.method === "session/new") {
    const settings = JSON.parse(readFileSync(path.join(process.env.HOME, ".gemini", "antigravity-cli", "settings.json"), "utf8"));
    if (!Array.isArray(settings.permissions?.deny) || !settings.permissions.deny.includes("command(*)"))
      throw Error("title settings missing deny rules");
    return send({ id: m.id, result: {
      sessionId,
      configOptions: [
        { id: "model", category: "model", currentValue: "gemini-4-neon", options: [
          { value: "gemini-4-neon", name: "Gemini 4 Neon" },
          { value: "gemini-3.6-flash", name: "Gemini 3.6 Flash" },
        ] },
        { id: "thought_level", category: "thought_level", currentValue: "high", options: [
          { value: "low", name: "Low" },
          { value: "high", name: "High" },
        ] },
      ],
    } });
  }
  if (m.method === "session/set_config_option") {
    chosen[m.params.configId] = m.params.value;
    return send({ id: m.id, result: {} });
  }
  if (m.method === "session/prompt") {
    promptId = m.id;
    if (process.env.FIXTURE_TOOL === "1") {
      return send({ method: "session/update", params: { sessionId, update: { sessionUpdate: "tool_call", toolCallId: "t1", title: "Run command" } } });
    }
    send({ method: "session/update", params: { sessionId, update: {
      sessionUpdate: "agent_message_chunk",
      content: { type: "text", text: JSON.stringify({ title: chosen.model + "/" + chosen.thought_level }) },
    } } });
    return send({ id: m.id, result: { stopReason: "end_turn" } });
  }
  if (m.method === "session/cancel") return send({ id: promptId, result: { stopReason: "cancelled" } });
});
`;
  const binary = path.join(dir, "native-title.mjs");
  await fs.writeFile(binary, "#!" + process.execPath + "\n" + fixture, { mode: 0o700 });
  const runTitle = async (envExtra = {}, extraSpec = {}) => {
    const work = await fs.mkdtemp(path.join(dir, "run-"));
    const child = spawn(process.execPath, [worker.pathname], {
      env: { ...process.env, ...envExtra },
      stdio: ["pipe", "pipe", "pipe"],
    });
    const closed = once(child, "close");
    t.after(async () => { if (child.exitCode === null) { child.kill(); await closed; } });
    let out = "";
    child.stdout.setEncoding("utf8").on("data", chunk => { out += chunk; });
    child.stdin.write(JSON.stringify({
      action: "title", dir: work, binary, prompt: "Generate title",
      config: { authType: "api_key", apiKey: "fixture-only" }, ...extraSpec,
    }) + "\n");
    await closed;
    return JSON.parse(out.trim());
  };
  const ok = await runTitle();
  assert.deepEqual(ok, { kind: "title", text: JSON.stringify({ title: "gemini-3.6-flash/low" }) });
  const rejected = await runTitle({ FIXTURE_TOOL: "1" });
  assert.equal(rejected.kind, "title");
  assert.match(rejected.error, /tool or approval/);
});

test("AGY worker captures new compaction checkpoints and projects token reduction and summary", { timeout: 15000 }, async t => {
  const { antigravityTrace } = await import("../server/public/antigravity.js");
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-compact-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const fixture = String.raw`
import { mkdirSync } from "node:fs";
import { DatabaseSync } from "node:sqlite";
import { createInterface } from "node:readline";
import path from "node:path";
const sessionId = "00000000-0000-4000-8000-000000000001";
const dbFile = path.join(process.env.HOME, ".gemini", "antigravity-cli", "conversations", sessionId + ".db");
const varint = (n) => { const b = []; do { let x = n & 0x7f; n >>>= 7; if (n) x |= 0x80; b.push(x); } while (n); return Buffer.from(b); };
const vfield = (num, n) => Buffer.concat([varint((num << 3) | 0), varint(n)]);
const bfield = (num, bytes) => Buffer.concat([varint((num << 3) | 2), varint(bytes.length), bytes]);
const makeUsageMeta = (input, output, cached) => bfield(9, Buffer.concat([vfield(2, input), vfield(3, output), vfield(5, cached)]));
const makeCheckpointPayload = (checkpointIdx, summary) => bfield(30, Buffer.concat([
  ...(checkpointIdx > 0 ? [vfield(1, checkpointIdx)] : []),
  bfield(5, Buffer.from(summary, "utf8")),
]));
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: "2.0", ...v }) + "\n");
let db;
createInterface({ input: process.stdin }).on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") return send({ id: m.id, result: { protocolVersion: 1, agentInfo: { version: "1.5.25" } } });
  if (m.method === "authenticate") return send({ id: m.id, result: {} });
  if (m.method === "session/new") {
    mkdirSync(path.dirname(dbFile), { recursive: true });
    db = new DatabaseSync(dbFile);
    db.exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL, status INTEGER NOT NULL, metadata BLOB, step_payload BLOB)");
    // Seed an earlier checkpoint that predates this turn; prime() must skip it.
    db.prepare("INSERT INTO steps VALUES(?,?,?,?,?)").run(1, 23, 3, makeUsageMeta(50000, 100, 0), makeCheckpointPayload(0, "Old turn summary"));
    db.prepare("INSERT INTO steps VALUES(?,?,?,?,?)").run(2, 15, 3, makeUsageMeta(180000, 400, 20000), Buffer.alloc(0));
    return send({ id: m.id, result: { sessionId } });
  }
  if (m.method === "session/prompt") {
    // Auto compaction finishes and emits usage_update before post-compaction assistant text.
    db.prepare("INSERT INTO steps VALUES(?,?,?,?,?)").run(3, 23, 3, makeUsageMeta(201000, 300, 0), makeCheckpointPayload(1, "Summary: kept OAuth findings."));
    send({ method: "session/update", params: { sessionId, update: { sessionUpdate: "usage_update", used: 201300, size: 1048576 } } });
    send({ method: "session/update", params: { sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Continuing after compaction." } } } });
    send({ method: "session/update", params: { sessionId, update: { sessionUpdate: "usage_update", used: 14200, size: 1048576 } } });
    db.close();
    return send({ id: m.id, result: { stopReason: "end_turn", usage: { inputTokens: 14000, outputTokens: 200, totalTokens: 14200 } } });
  }
});
`;
  const binary = path.join(dir, "native-compact.mjs");
  await fs.writeFile(binary, "#!" + process.execPath + "\n" + fixture, { mode: 0o700 });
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
    action: "start", dir, cwd: dir, binary, turn: "turn",
    endpoint: "http://127.0.0.1:" + server.address().port, credential: "fixture-only",
    config: { authType: "api_key", apiKey: "fixture-only" }, text: "Continue work",
  }) + "\n");
  const [code] = await exit;
  assert.equal(code, 0, stderr);
  assert.equal(finish.error, undefined);
  const compactions = events.filter(e => e.type === "compaction");
  assert.equal(compactions.length, 1, "must skip pre-existing checkpoint and emit only new one");
  assert.equal(compactions[0].stepIdx, 3);
  assert.equal(compactions[0].trigger, "auto");
  assert.equal(compactions[0].preTokens, 200400);
  assert.equal(compactions[0].summary, "Summary: kept OAuth findings.");

  const rows = [
    { seq: 1, turnId: "t1", payload: { type: "user", text: "Continue work" }, createdAt: "2026-12-08T16:00:00Z" },
    ...events.map((payload, idx) => ({ seq: idx + 2, turnId: "t1", payload, createdAt: "2026-12-08T16:00:05Z" })),
  ];
  const { trace } = antigravityTrace(rows);
  assert.deepEqual(trace.map(item => item.kind), ["user", "compaction", "assistant"]);
  assert.equal(trace[1].title, "上下文自动压缩");
  assert.equal(trace[1].body, "较早的上下文已自动压缩（200,400 → 14,200 tokens）。");
  assert.equal(trace[1].compactionSummary, "Summary: kept OAuth findings.");
});

test("worker forks restored checkpoint with ACP session/fork and prunes base files before saving", async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-fork-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const oldNativeId = "11111111-1111-4111-8111-111111111111";
  const newNativeId = "22222222-2222-4222-8222-222222222222";
  // Build a real packed checkpoint containing oldNativeId DB + annotation + brain artifact.
  const seedRoot = path.join(dir, "seed");
  await fs.mkdir(path.join(seedRoot, "conversations"), { recursive: true });
  await fs.mkdir(path.join(seedRoot, "annotations"), { recursive: true });
  await fs.mkdir(path.join(seedRoot, "brain", oldNativeId), { recursive: true });
  const { DatabaseSync } = await import("node:sqlite");
  const seedDb = new DatabaseSync(path.join(seedRoot, "conversations", `${oldNativeId}.db`));
  seedDb.exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL, status INTEGER NOT NULL, metadata BLOB, step_payload BLOB)");
  seedDb.close();
  await fs.writeFile(path.join(seedRoot, "annotations", `${oldNativeId}.pbtxt`), "old-note");
  await fs.writeFile(path.join(seedRoot, "brain", oldNativeId, "artifact.md"), "old-artifact");
  // Symlinks under brain/ must never break checkpoint packing.
  await fs.mkdir(path.join(seedRoot, "brain", oldNativeId, "scratch", "node_modules", ".bin"), { recursive: true });
  await fs.symlink("../pkg/cli.js", path.join(seedRoot, "brain", oldNativeId, "scratch", "node_modules", ".bin", "cli"));
  const { saveCheckpoint } = await import(new URL("../node/internal/antigravity/assets/storage.mjs", import.meta.url));
  const { decompressKeyframe } = await import(new URL("../node/internal/antigravity/assets/delta.mjs", import.meta.url));
  const baseParts = [];
  const baseMeta = await saveCheckpoint(
    {
      request: async (_part, _method, body) => {
        baseParts.push(Buffer.from(body));
        return { body: null };
      },
    },
    seedRoot,
    dir,
    oldNativeId,
    "1.5.25",
    false,
  );
  assert.equal(baseMeta.format, "zstd-v2");
  baseMeta.fork = true;

  const fixture = String.raw`
import { copyFileSync, mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
import path from "node:path";
const oldId = ${JSON.stringify(oldNativeId)};
const newId = ${JSON.stringify(newNativeId)};
const root = path.join(process.env.HOME, ".gemini", "antigravity-cli");
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: "2.0", ...v }) + "\n");
createInterface({ input: process.stdin }).on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") return send({ id: m.id, result: { protocolVersion: 1, agentInfo: { version: "1.5.25" } } });
  if (m.method === "authenticate") return send({ id: m.id, result: {} });
  if (m.method === "session/load") return send({ id: m.id, error: { code: -1, message: "must use session/fork, not session/load" } });
  if (m.method === "session/fork") {
    if (m.params?.sessionId !== oldId) return send({ id: m.id, error: { code: -1, message: "unexpected base sessionId" } });
    copyFileSync(path.join(root, "conversations", oldId + ".db"), path.join(root, "conversations", newId + ".db"));
    mkdirSync(path.join(root, "brain", newId, "scratch"), { recursive: true });
    writeFileSync(path.join(root, "brain", newId, "fork.md"), "fork-artifact");
    symlinkSync("./fork.md", path.join(root, "brain", newId, "scratch", "link.md"));
    return send({ id: m.id, result: { sessionId: newId } });
  }
  if (m.method === "session/prompt") {
    send({ method: "session/update", params: { sessionId: newId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Fork reply" } } } });
    return send({ id: m.id, result: { stopReason: "end_turn" } });
  }
});
`;
  const binary = path.join(dir, "native-fork.mjs");
  await fs.writeFile(binary, "#!" + process.execPath + "\n" + fixture, { mode: 0o700 });
  const uploadedParts = [];
  let finish;
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const raw = Buffer.concat(chunks);
    const suffix = req.url.split("/storage/turn/")[1];
    if (suffix === "base") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(baseMeta));
      return;
    }
    if (suffix.startsWith("base/")) {
      res.writeHead(200, { "Content-Type": "application/octet-stream" });
      res.end(baseParts[Number(suffix.split("/")[1])]);
      return;
    }
    if (suffix.startsWith("parts/")) uploadedParts[Number(suffix.split("/")[1])] = raw;
    if (suffix === "finish") finish = JSON.parse(raw);
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise(resolve => server.close(resolve)));

  const child = spawn(process.execPath, [worker.pathname], { stdio: ["pipe", "pipe", "pipe"] });
  const exit = once(child, "exit");
  t.after(async () => { if (child.exitCode === null) { child.kill(); await exit; } });
  let stderr = "";
  child.stderr.on("data", d => { stderr += d; });
  child.stdout.resume();
  child.stdin.write(JSON.stringify({
    action: "start", dir, cwd: dir, binary, turn: "turn",
    endpoint: "http://127.0.0.1:" + server.address().port, credential: "fixture-only",
    config: { authType: "api_key", apiKey: "fixture-only" }, text: "Continue on fork",
  }) + "\n");
  const [code] = await exit;
  assert.equal(code, 0, stderr);
  assert.equal(finish.error, undefined);
  assert.equal(finish.nativeId, newNativeId);
  assert.equal(finish.format, "zstd-v2");
  const packed = decompressKeyframe(Buffer.concat(uploadedParts)).toString("latin1");
  assert.ok(packed.includes(`conversations/${newNativeId}.db`), "must include forked native DB");
  assert.ok(!packed.includes(`conversations/${oldNativeId}.db`), "must prune pre-fork base DB");
  assert.ok(!packed.includes(`annotations/${oldNativeId}.pbtxt`), "must prune pre-fork annotations");
  assert.ok(!packed.includes(`brain/`), "must never pack brain directory into checkpoint");
});

test("delta codec roundtrips binary edits and rejects corrupted streams", async () => {
  const { encodeDelta, decodeDelta } = await import(new URL("../node/internal/antigravity/assets/delta.mjs", import.meta.url));
  const base = Buffer.from(Array.from({ length: 4000 }, (_, i) => `step_${i}_payload_${(i * 131) % 997}\n`).join(""));
  const target = Buffer.concat([
    Buffer.from("HDR_UPDATED_"),
    base.subarray(12, 15000),
    Buffer.from("MID_INSERTED_DATA"),
    base.subarray(15020),
    Buffer.from("\nNEW_APPENDED_TURN_STEPS_987654321"),
  ]);
  const delta = encodeDelta(base, target);
  assert.ok(delta.length < target.length / 4, `expected compact delta, got ${delta.length} vs ${target.length}`);
  const restored = decodeDelta(base, delta);
  assert.ok(restored.equals(target));
  assert.throws(() => decodeDelta(base.subarray(1), delta), /base length mismatch/i);
  assert.throws(() => decodeDelta(base, Buffer.from("not-zstd")));
});

test("storage delta chain, local cache hit preserving brain/, dirty recovery, legacy raw-v1 and symlink rejection", async (t) => {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), "mira-agy-cache-"));
  t.after(() => fs.rm(root, { recursive: true, force: true }));
  const { DatabaseSync } = await import("node:sqlite");
  const { createHash } = await import("node:crypto");
  const { saveCheckpoint, restoreCheckpoint, writeCacheMeta, readCacheMeta } = await import(
    new URL("../node/internal/antigravity/assets/storage.mjs", import.meta.url)
  );
  const sha = (b) => createHash("sha256").update(b).digest("hex");

  const nativeId = "33333333-3333-4333-8333-333333333333";
  const turn1 = "aaaaaaaa-1111-4111-8111-111111111111";
  const turn2 = "bbbbbbbb-2222-4222-8222-222222222222";
  const turn3 = "cccccccc-3333-4333-8333-333333333333";

  // In-memory store implementing base/chain/parts.
  const turns = new Map();
  let downloads = 0;
  function makeStore(currentTurnId, baseTurnId) {
    const staged = [];
    return {
      staged,
      async request(part, method = "GET", body) {
        if (method === "PUT" && part.startsWith("parts/")) {
          staged[Number(part.split("/")[1])] = Buffer.from(body);
          return { body: null };
        }
        if (part === "base") {
          if (!baseTurnId) return { json: async () => null };
          const chain = [];
          let cur = baseTurnId;
          while (cur) {
            const rec = turns.get(cur);
            chain.push({
              turnId: cur,
              format: rec.meta.format,
              chunks: rec.meta.chunks,
              bytes: rec.meta.bytes,
              hash: rec.meta.hash,
              contentSha256: rec.meta.contentSha256,
            });
            cur = rec.meta.deltaBaseTurn || "";
          }
          chain.reverse();
          const head = turns.get(baseTurnId).meta;
          return { json: async () => ({ ...head, turnId: baseTurnId, fork: false, chain }) };
        }
        if (part.startsWith("chain/")) {
          downloads++;
          const [, tid, ord] = part.split("/");
          const buf = turns.get(tid).parts[Number(ord)];
          return { arrayBuffer: async () => buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) };
        }
        if (part.startsWith("base/")) {
          downloads++;
          const ord = Number(part.split("/")[1]);
          const buf = turns.get(baseTurnId).parts[ord];
          return { arrayBuffer: async () => buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) };
        }
        throw new Error("unexpected part " + part);
      },
    };
  }

  // Turn 1 on cached session dir: creates DB + brain/scratch file + brain symlink.
  const cacheDir = path.join(root, "sess-cache");
  const native1 = path.join(cacheDir, "home", ".gemini", "antigravity-cli");
  await fs.mkdir(path.join(native1, "conversations"), { recursive: true });
  await fs.mkdir(path.join(native1, "annotations"), { recursive: true });
  await fs.mkdir(path.join(native1, "brain", nativeId, "scratch"), { recursive: true });
  const db1 = new DatabaseSync(path.join(native1, "conversations", `${nativeId}.db`));
  db1.exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, body TEXT)");
  const ins = db1.prepare("INSERT INTO steps VALUES (?, ?)");
  for (let i = 0; i < 60; i++) ins.run(i, `turn1-row-${i}-` + "x".repeat(500));
  db1.close();
  await fs.writeFile(path.join(native1, "annotations", `${nativeId}.pbtxt`), "ann-v1");
  await fs.writeFile(path.join(native1, "brain", nativeId, "scratch", "keep.txt"), "local-brain-preserved");
  await fs.symlink("./keep.txt", path.join(native1, "brain", nativeId, "scratch", "link.txt"));

  const s1 = makeStore(turn1, "");
  const m1 = await saveCheckpoint(s1, native1, cacheDir, nativeId, "1.5.25", false, null);
  assert.equal(m1.format, "zstd-v2");
  turns.set(turn1, { meta: m1, parts: s1.staged });
  await writeCacheMeta(cacheDir, {
    version: 1, sessionId: "sess", turnId: turn1, nativeId, runtimeVersion: "1.5.25",
    format: m1.format, manifestHash: m1.hash, contentSha256: m1.contentSha256,
  });

  // Turn 2 on SAME cacheDir: must be a ZERO-DOWNLOAD cache hit preserving brain/keep.txt, and save delta-v2!
  downloads = 0;
  const s2 = makeStore(turn2, turn1);
  const base2 = await restoreCheckpoint(s2, native1, "1.5.25", { cacheDir, cacheEnabled: true });
  assert.equal(base2.cacheHit, true);
  assert.equal(downloads, 0, "verified local cache hit must not download any chunks");
  assert.equal(await readCacheMeta(cacheDir), null, "cache-meta must be cleared before turn starts");
  assert.equal(await fs.readFile(path.join(native1, "brain", nativeId, "scratch", "keep.txt"), "utf8"), "local-brain-preserved");

  const db2 = new DatabaseSync(path.join(native1, "conversations", `${nativeId}.db`));
  db2.prepare("INSERT INTO steps VALUES (?, ?)").run(60, "turn2-new-step-secret-999");
  db2.close();
  const m2 = await saveCheckpoint(s2, native1, cacheDir, nativeId, "1.5.25", false, base2);
  assert.equal(m2.format, "delta-v2");
  assert.equal(m2.deltaBaseTurn, turn1);
  assert.ok(m2.bytes < m1.bytes, `expected delta (${m2.bytes}) smaller than keyframe (${m1.bytes})`);
  turns.set(turn2, { meta: m2, parts: s2.staged });
  await writeCacheMeta(cacheDir, {
    version: 1, sessionId: "sess", turnId: turn2, nativeId, runtimeVersion: "1.5.25",
    format: m2.format, manifestHash: m2.hash, contentSha256: m2.contentSha256,
  });

  // Turn 3 on a COLD empty directory (simulating cache eviction or another Node): replays chain [turn1, turn2]!
  downloads = 0;
  const coldDir = path.join(root, "cold-restore");
  const nativeCold = path.join(coldDir, "home", ".gemini", "antigravity-cli");
  await fs.mkdir(nativeCold, { recursive: true });
  const s3 = makeStore(turn3, turn2);
  const base3 = await restoreCheckpoint(s3, nativeCold, "1.5.25", { cacheDir: coldDir, cacheEnabled: true });
  assert.equal(base3.cacheHit, false);
  assert.equal(downloads, 2, "cold restore must download keyframe + delta");
  const dbCold = new DatabaseSync(path.join(nativeCold, "conversations", `${nativeId}.db`), { readOnly: true });
  const row60 = dbCold.prepare("SELECT body FROM steps WHERE idx = 60").get();
  dbCold.close();
  assert.equal(row60?.body, "turn2-new-step-secret-999");

  // Dirty local cache: tamper with local DB while cache-meta still claims turn2 -> must reject cache & restore cleanly.
  const dbTamper = new DatabaseSync(path.join(native1, "conversations", `${nativeId}.db`));
  dbTamper.prepare("INSERT INTO steps VALUES (?, ?)").run(999, "corrupt-uncommitted-turn");
  dbTamper.close();
  downloads = 0;
  const baseDirty = await restoreCheckpoint(makeStore(turn3, turn2), native1, "1.5.25", { cacheDir, cacheEnabled: true });
  assert.equal(baseDirty.cacheHit, false);
  assert.equal(downloads, 2);
  const dbClean = new DatabaseSync(path.join(native1, "conversations", `${nativeId}.db`), { readOnly: true });
  assert.equal(dbClean.prepare("SELECT body FROM steps WHERE idx = 999").get(), undefined);
  assert.equal(dbClean.prepare("SELECT body FROM steps WHERE idx = 60").get()?.body, "turn2-new-step-secret-999");
  dbClean.close();

  // Legacy raw-v1 restore (including brain/ entry) still succeeds and next save upgrades to zstd-v2 without brain/.
  const rawDbBytes = await fs.readFile(path.join(nativeCold, "conversations", `${nativeId}.db`));
  const rawBrainBytes = Buffer.from("legacy-brain-artifact");
  const rawStream = Buffer.concat([
    Buffer.from(JSON.stringify([`conversations/${nativeId}.db`, rawDbBytes.length]) + "\n"),
    rawDbBytes,
    Buffer.from(JSON.stringify([`brain/${nativeId}/old.md`, rawBrainBytes.length]) + "\n"),
    rawBrainBytes,
  ]);
  const rawPartHash = sha(rawStream);
  const rawManifestHash = sha(Buffer.from(rawPartHash + "\n"));
  const legacyTurn = "dddddddd-4444-4444-8444-444444444444";
  turns.set(legacyTurn, {
    meta: { nativeId, version: "1.5.25", chunks: 1, bytes: rawStream.length, hash: rawManifestHash, format: "raw-v1" },
    parts: [rawStream],
  });
  const legacyDir = path.join(root, "legacy-restore");
  const legacyNative = path.join(legacyDir, "home", ".gemini", "antigravity-cli");
  await fs.mkdir(legacyNative, { recursive: true });
  const baseLegacy = await restoreCheckpoint(makeStore("eeeeeeee-5555-4555-8555-555555555555", legacyTurn), legacyNative, "1.5.25", { cacheDir: legacyDir, cacheEnabled: false });
  assert.equal(baseLegacy.format, "raw-v1");
  assert.equal(await fs.readFile(path.join(legacyNative, "brain", nativeId, "old.md"), "utf8"), "legacy-brain-artifact");
  const upgraded = await saveCheckpoint(makeStore("eeeeeeee-5555-4555-8555-555555555555", legacyTurn), legacyNative, legacyDir, nativeId, "1.5.25", false, baseLegacy);
  assert.equal(upgraded.format, "zstd-v2");

  // Symlink directly under conversations/ must still be rejected.
  const badDir = path.join(root, "bad-symlink");
  await fs.mkdir(path.join(badDir, "conversations"), { recursive: true });
  await fs.symlink("/etc/hosts", path.join(badDir, "conversations", `${nativeId}.db`));
  await assert.rejects(
    saveCheckpoint(makeStore(turn1, ""), badDir, root, nativeId, "1.5.25", false),
    /Unexpected symlink in native conversation/,
  );
});
