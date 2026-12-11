// Claude Fast Mode is allowed per account and chosen per conversation: the
// composer toggle decides what each turn sends, and the worker passes that
// turn's choice to the Agent SDK only when the account allows Fast Mode.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import fsp from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
import { isNativeEngine } from "../server/public/engines.js";

const root = path.join(path.dirname(fileURLToPath(import.meta.url)), "..");
const assets = path.join(root, "node/internal/clauderuntime/assets");
const app = fs.readFileSync(path.join(root, "server/public/app.js"), "utf8");

function source(name) {
  const start = app.search(new RegExp(`(?:async )?function ${name}\\(`));
  assert.ok(start >= 0, name);
  const rest = app.slice(start);
  const next = rest.slice(1).search(/\n(?:async )?function /);
  return next < 0 ? rest : rest.slice(0, next + 1);
}

function composer({ engine = "claude", allowed = true, capable = true, threads = [], threadId = null, subpath = "" } = {}) {
  const node = { nodeId: "node", engine, nodeAccountId: "account", capabilities: capable ? { claudeFastModeV1: true } : {},
    reportedAppServer: { provider: { id: "anthropic", ...(allowed ? { fastMode: true } : {}) } } };
  const agent = { threads, threadId, fastChoice: null, lastAccountSettings: null, modelCatalog: null, modelCatalogKey: null };
  const context = vm.createContext({ agent, isNativeEngine, selectedAccountNode: () => node, conversationModelKey: () => "catalog",
    currentAgentThread: () => agent.threads.find(row => row.threadId === agent.threadId) ?? (subpath ? { subpath } : undefined) });
  for (const name of ["resolveCatalogModel", "modelCatalogForConversation", "lastUsedConversationSettings", "lastUsedAccountThread",
    "conversationSupportsFast", "selectedConversationTier", "conversationIsFast"]) vm.runInContext(source(name), context);
  return { context, agent };
}
const thread = (threadId, serviceTier, updatedAt) => ({ threadId, engine: "claude", nodeAccountId: "account", runtimeNodeId: "node",
  model: "claude-opus-5-5", serviceTier, updatedAt });

test("the toggle appears for a Claude account that allows Fast Mode on a Node that applies it per turn", () => {
  assert.equal(composer().context.conversationSupportsFast(), true);
  assert.equal(composer({ allowed: false }).context.conversationSupportsFast(), false, "the account does not allow Fast Mode");
  assert.equal(composer({ capable: false }).context.conversationSupportsFast(), false, "an older Node applies the account setting to every turn");
  assert.equal(composer({ engine: "antigravity" }).context.conversationSupportsFast(), false);
  assert.equal(composer({ subpath: "subagents/agent-a.jsonl" }).context.conversationSupportsFast(), false, "subagents follow their conversation");
});

test("the account setting is the default and each conversation keeps its own choice", () => {
  // No model catalog is loaded in any of these: the default must not wait for it.
  assert.equal(composer().context.conversationIsFast(), true, "a new conversation starts from the account setting");
  const existing = composer({ threads: [thread("a", null, "2026-12-01T00:00:00Z")], threadId: "a" });
  assert.equal(existing.context.conversationIsFast(), true, "a conversation without a choice follows the account");
  const off = composer({ threads: [thread("a", "default", "2026-12-01T00:00:00Z")], threadId: "a" });
  assert.equal(off.context.conversationIsFast(), false, "a conversation switched off stays off");
  off.agent.fastChoice = "priority";
  assert.equal(off.context.conversationIsFast(), true, "the pending toggle wins for the next message");
  const fresh = composer({ threads: [thread("old", "fast", "2026-12-01T00:00:00Z"), thread("recent", "default", "2026-12-02T00:00:00Z")] });
  assert.equal(fresh.context.conversationIsFast(), false, "a new conversation starts from the account's most recent one");
});

async function sentBody({ allowed = true, capable = true, serviceTier = null, toggle = false } = {}) {
  const row = { ...thread("a", serviceTier, "2026-12-01T00:00:00Z"), sessionId: "a" };
  const { context, agent } = composer({ allowed, capable, threads: [row], threadId: "a" });
  let sent;
  const runtime = { engine: "claude", cursor: 0, turnRequests: new Map(), steerRequests: new Map(), prepare: async () => {},
    send: async (_thread, body) => { sent = body; return { turnId: "turn" }; } };
  Object.assign(agent, { activeTurns: new Map(), untitledNewThreadIds: new Set() });
  Object.assign(context, { nativeRuntime: () => runtime, conversationEngine: () => "claude", engineLabel: () => "Claude",
    claudeHistoryAcknowledgementRequired: () => false, selectedConversationModel: () => "claude-opus-5-5", selectedConversationEffort: () => "high",
    prepareTurnInput: async () => ({ nativeAttachments: [] }), loadClaudeTranscript: async () => {}, loadAgentThreads: async () => {},
    $: () => ({ value: "/work", checked: false, focus() {}, addEventListener() {} }) });
  Object.assign(context.selectedAccountNode(), { status: "online" });
  for (const name of ["stopAgentRecovery", "closeAgentSocket", "updateReplyProgress"]) context[name] = () => {};
  vm.runInContext(source("sendClaudeMessage"), context);
  if (toggle) agent.fastChoice = context.conversationIsFast() ? "default" : "priority";
  await context.sendClaudeMessage("hi", [], null);
  return { sent, row, agent };
}

test("a message carries the conversation's choice and the conversation remembers it", async () => {
  assert.equal((await sentBody()).sent.fastMode, true, "the account default is sent explicitly");
  const off = await sentBody({ toggle: true });
  assert.equal(off.sent.fastMode, false);
  assert.deepEqual([off.row.serviceTier, off.agent.fastChoice], ["default", "default"]);
  assert.equal((await sentBody({ serviceTier: "default", toggle: true })).sent.fastMode, true, "switching back on");
  assert.equal("fastMode" in (await sentBody({ allowed: false })).sent, false, "accounts without Fast Mode send no choice");
  assert.equal("fastMode" in (await sentBody({ capable: false })).sent, false, "an older Node would reject a per-conversation choice");
});

test("a new conversation preserves the inherited Fast Mode off choice across session creation", async () => {
  const prior = { ...thread("prior", "default", "2026-12-02T00:00:00Z"), sessionId: "prior" };
  const { context, agent } = composer({ allowed: true, capable: true, threads: [prior], threadId: null });
  let sent;
  const runtime = {
    engine: "claude", cursor: 0, turnRequests: new Map(), steerRequests: new Map(),
    prepare: async () => {},
    call: async () => ({ sessionId: "fresh" }),
    reset() {},
    send: async (_thread, body) => { sent = body; return { turnId: "turn" }; },
  };
  Object.assign(agent, { activeTurns: new Map(), untitledNewThreadIds: new Set(), projectOpen: new Map() });
  Object.assign(context, {
    crypto, composerDraftKey: "personal:new", composerDraftRemoveKey: null,
    nativeRuntime: () => runtime, conversationEngine: () => "claude", engineLabel: () => "Claude",
    conversationPath: () => "/v1/claude/conversations",
    api: async () => ({ threadId: "fresh", sessionId: "fresh", engine: "claude", nodeAccountId: "account", runtimeNodeId: "node", model: "claude-opus-5-5", serviceTier: null }),
    acceptClaudeSummary: row => { agent.threads.push(row); },
    claudeHistoryAcknowledgementRequired: () => false, selectedConversationModel: () => "claude-opus-5-5", selectedConversationEffort: () => "high",
    prepareTurnInput: async () => ({ nativeAttachments: [] }), projectForThread: () => ({ key: "project" }),
    conversationTimeline: { select() {} }, loadClaudeTranscript: async () => {}, loadAgentThreads: async () => {},
    $: () => ({ value: "/work", checked: false, focus() {}, addEventListener() {} }),
  });
  Object.assign(context.selectedAccountNode(), { status: "online" });
  for (const name of ["stopAgentRecovery", "closeAgentSocket", "updateReplyProgress", "saveComposerDraft", "writeBrowserRoute", "refreshAccountChoices", "renderAgentThreads", "regenerateThreadTitle"]) context[name] = () => {};
  vm.runInContext(source("sendClaudeMessage"), context);
  assert.equal(context.conversationIsFast(), false);
  await context.sendClaudeMessage("hi", [], null);
  assert.equal(sent.fastMode, false, "creating the session must not flip inherited Fast Mode back to the account default");
});

const fakeSdk = `
import { appendFileSync } from "node:fs";
export function query({ prompt, options }) {
  appendFileSync(process.env.FAKE_LOG, JSON.stringify({ settings: options.settings ?? null }) + "\\n");
  const input = prompt[Symbol.asyncIterator]();
  async function* run() {
    await input.next();
    yield { type: "system", subtype: "session_state_changed", state: "running" };
    yield { type: "result", is_error: false };
    yield { type: "system", subtype: "session_state_changed", state: "idle" };
    await input.next(); // The CLI exits once its input ends.
  }
  return Object.assign(run(), { interrupt: async () => {}, close() {}, [Symbol.asyncDispose]: async () => {} });
}
`;
const fakeStore = `
export function serverClient() {
  return { store: {}, event: async () => {}, emit: async () => {}, backlog: () => 0, failure: () => null, close() {} };
}
`;

async function workerSettings({ allowed, fastMode }) {
  const dir = await fsp.mkdtemp(path.join(os.tmpdir(), "mira-claude-fast-"));
  try {
    for (const file of ["worker.mjs", "turn-lifecycle.mjs", "question-credentials.mjs", "credential-mirror.mjs"])
      await fsp.copyFile(path.join(assets, file), path.join(dir, file));
    await fsp.writeFile(path.join(dir, "store.mjs"), fakeStore);
    const sdk = path.join(dir, "node_modules/@anthropic-ai/claude-agent-sdk");
    await fsp.mkdir(sdk, { recursive: true });
    await fsp.writeFile(path.join(sdk, "package.json"), JSON.stringify({ name: "@anthropic-ai/claude-agent-sdk", type: "module", exports: "./index.mjs" }));
    await fsp.writeFile(path.join(sdk, "index.mjs"), fakeSdk);
    const home = path.join(dir, "account");
    await fsp.mkdir(home);
    const logPath = path.join(dir, "log.jsonl");
    await fsp.writeFile(logPath, "");
    const env = { ...process.env, FAKE_LOG: logPath, MIRA_NODE_CLAUDE_CONFIG_DIR: home };
    delete env.MIRA_NODE_CLAUDE_FAST_MODE;
    if (allowed) env.MIRA_NODE_CLAUDE_FAST_MODE = "1";
    const child = spawn(process.execPath, [path.join(dir, "worker.mjs")], { cwd: dir, env, stdio: ["pipe", "ignore", "inherit"] });
    const exited = new Promise(resolve => child.on("exit", resolve));
    child.stdin.write(JSON.stringify({ action: "start", sessionId: "00000000-0000-4000-8000-0000000000fa", cwd: dir, text: "hi", credential: "secret",
      ...(fastMode === undefined ? {} : { fastMode }) }) + "\n");
    let timer;
    const code = await Promise.race([exited, new Promise((_, reject) => { timer = setTimeout(() => reject(new Error("worker did not exit")), 10_000); })])
      .finally(() => { clearTimeout(timer); child.kill(); });
    assert.equal(code, 0);
    const queries = (await fsp.readFile(logPath, "utf8")).split("\n").filter(Boolean).map(line => JSON.parse(line));
    assert.equal(queries.length, 1);
    return queries[0].settings;
  } finally {
    await fsp.rm(dir, { recursive: true, force: true });
  }
}

test("the worker applies each turn's choice only when the account allows Fast Mode", async () => {
  assert.deepEqual(await workerSettings({ allowed: true, fastMode: true }), { fastMode: true });
  assert.deepEqual(await workerSettings({ allowed: true, fastMode: false }), { fastMode: false }, "a conversation switched off must not run fast");
  assert.deepEqual(await workerSettings({ allowed: true }), { fastMode: true }, "an older Server sends no choice and keeps the account setting");
  assert.equal(await workerSettings({ allowed: false, fastMode: true }), null, "an account without Fast Mode never requests it");
});
