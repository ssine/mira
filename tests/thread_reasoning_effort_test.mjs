import { engineLabel, isNativeEngine } from "../server/public/engines.js";
import { ClaudeRuntime } from "../server/public/claude.js";
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";
import test from "node:test";

const app = fs.readFileSync(new URL("../server/public/app.js", import.meta.url), "utf8");
function source(name) {
  const start = app.search(new RegExp(`(?:async )?function ${name}\\(`));
  assert.ok(start >= 0);
  const rest = app.slice(start);
  const next = rest.slice(1).search(/\n(?:async )?function /);
  return next < 0 ? rest : rest.slice(0, next + 1);
}
function fixture({ effort = "xhigh", cached = true, loaded = true } = {}) {
  const row = { threadId: "thread-a", cwd: "/work", model: "model", reasoningEffort: effort, runtimeNodeId: "node" };
  const controls = new Map();
  const calls = [];
  const agent = {
    threads: cached ? [row] : [], loadedThreadIds: new Set(loaded ? ["thread-a"] : []),
    threadId: null, socket: { readyState: 1 }, socketNodeId: "node", liveRevision: 0,
    selectionEpoch: 0, projectOpen: new Map(), modelCatalogKey: "catalog",
    activeTurns: new Map(), turnTimings: new Map(), untitledNewThreadIds: new Set(),
    modelCatalog: { defaultModel: "model", configuredReasoningEffort: "medium", models: [
      { model: "model", defaultReasoningEffort: "medium", supportedReasoningEfforts: [
        { reasoningEffort: "medium" }, { reasoningEffort: "xhigh" }, { reasoningEffort: "ultra" },
      ] },
    ] },
  };
  const context = vm.createContext({
    collaboration: { select() {}, pending: null },
    claudePollTimer: null, claudeRuntime: { reset() {} }, antigravityRuntime: { reset() {} }, isNativeEngine, engineLabel, conversationEngine: () => "codex", engineOf: () => "codex", readConversation: async () => structuredClone(row),
    agent, console, clearTimeout, Date, WebSocket: { OPEN: 1 },
    $: selector => {
      if (!controls.has(selector)) controls.set(selector, {
        value: "", textContent: "", options: [{ value: "node" }],
        classList: { add() {} }, append() {},
      });
      return controls.get(selector);
    },
    api: async () => structuredClone(row),
    rpc: async (method, params) => {
      calls.push({ method, params });
      if (method === "thread/resume") return {
        thread: { id: "thread-a", status: { type: "idle" } },
        model: "model", cwd: "/work", reasoningEffort: "medium",
      };
      if (method === "turn/start") return { turn: { id: "turn", status: "completed" } };
      throw Error(method);
    },
    currentAgentThread: () => agent.threads.find(row => row.threadId === agent.threadId),
    selectedAccountNode: () => ({ nodeId: "node", engine: "codex", nodeAccountId: "" }),
    selectedConversationModel: () => "model", conversationModelKey: () => "catalog",
    projectForThread: () => ({ key: "project" }),
    clear: value => value, element: () => ({}),
    upsertTrace: () => ({ dataset: {} }), prepareTurnInput: async () => ({ message: "Continue", inputs: [] }),
    replyProgress: { finish() {} },
    accountRecovery: { select() {} },
    conversationTimeline: { select() {} },
    clientCache: { flush() {}, read: async () => undefined }, transcriptCacheKey: id => id, restoreCachedTranscript: () => false,
    threadPager: () => ({ enabled: false, state: () => ({ checkedAt: 1 }) }),
  });
  for (const name of [
    "writeBrowserRoute", "selectComposerDraft", "resetAgentTranscript", "setConversationTitle",
    "renderTurnDiagnostics", "acceptThreadActivity", "setConversationMeta", "loadConversationModels",
    "syncActiveTurnUi", "renderAgentThreads", "setConversationNotice", "loadAgentTranscript",
    "startAgentRuntime", "scheduleAgentHeartbeat", "updateReplyProgress", "renderReplyProgress",
    "refreshAccountChoices", "saveOpenTranscript", "fillTranscriptHistory",
  ]) context[name] = () => {};
  for (const name of [
    "resolveCatalogModel", "modelCatalogForConversation", "conversationModelDefinition", "conversationEffortOptions", "lastUsedConversationSettings", "lastUsedAccountThread",
    "loadLastAccountSettings", "conversationSupportsFast", "selectedConversationTier", "conversationIsFast",
    "selectedConversationEffort", "resumeAgentThread", "restoreAgentThread", "sendAgentMessage",
  ]) vm.runInContext(source(name), context);
  context.resumeAgentThreadOnSocket = id => context.restoreAgentThread(id, agent.socket);
  return { context, agent, row, calls };
}

test("switching away and back restores canonical effort and submits it on a loaded thread", async () => {
  const { context, agent, calls } = fixture();
  await context.resumeAgentThread("thread-a");
  assert.equal(context.selectedConversationEffort(), "xhigh");
  agent.threadId = "thread-b";
  agent.effortChoice = "medium";
  await context.resumeAgentThread("thread-a");
  assert.equal(context.selectedConversationEffort(), "xhigh");
  await context.sendAgentMessage("Continue");
  assert.equal(calls.at(-1).params.effort, "xhigh");
  assert.equal(calls.some(call => call.method === "thread/resume"), false);
});

test("a direct reload fetches effort before sending and a fresh runtime default cannot replace it", async () => {
  const { context, agent, calls } = fixture({ cached: false, loaded: false });
  await context.resumeAgentThread("thread-a");
  assert.equal(context.selectedConversationEffort(), "xhigh");
  await context.restoreAgentThread("thread-a", agent.socket);
  assert.equal(calls.at(-1).params.config.model_reasoning_effort, "xhigh");
  assert.equal(context.selectedConversationEffort(), "xhigh");
  await context.sendAgentMessage("Continue");
  assert.equal(calls.at(-1).params.effort, "xhigh");
});

test("explicit next-turn choices win and the accepted choice survives reopening", async () => {
  const { context, agent, calls } = fixture({ loaded: false });
  await context.resumeAgentThread("thread-a");
  agent.effortChoice = "ultra";
  await context.sendAgentMessage("Change effort");
  assert.equal(calls.at(-1).params.effort, "ultra");
  await context.resumeAgentThread("thread-a");
  assert.equal(context.selectedConversationEffort(), "ultra");
});

test("legacy threads without effort retain the configured default", async () => {
  const { context } = fixture({ effort: null });
  await context.resumeAgentThread("thread-a");
  assert.equal(context.selectedConversationEffort(), "medium");
});

test("a new draft starts from the account's most recently used model and effort", () => {
  const { context, agent, row } = fixture();
  agent.threads = [
    { ...row, threadId: "older", reasoningEffort: "medium", updatedAt: "2026-09-01T00:00:00Z" },
    { ...row, threadId: "newer", reasoningEffort: "xhigh", updatedAt: "2026-09-02T00:00:00Z" },
    { ...row, threadId: "child", reasoningEffort: "ultra", parentThreadId: "newer", updatedAt: "2026-09-03T00:00:00Z" },
    { ...row, threadId: "other", reasoningEffort: "ultra", nodeAccountId: "another", updatedAt: "2026-09-04T00:00:00Z" },
  ];
  assert.equal(context.selectedConversationEffort(), "xhigh");
  agent.threads = agent.threads.map(value => ({ ...value, model: "retired" }));
  assert.equal(context.selectedConversationEffort(), "medium", "an unavailable model falls back to the catalog default");
});

test("legacy Nodes without an account binding use history without a cached account settings result", () => {
  const { context, agent } = fixture();
  context.selectedAccountNode = () => ({ nodeId: "node" });
  agent.lastAccountSettings = null;
  assert.equal(context.selectedConversationEffort(), "xhigh");
  assert.equal(context.selectedConversationTier(), "default");
});

test("Antigravity catalog parses per-model effort levels and normalizes legacy variant defaults", async () => {
  const api = async path => {
    if (path.endsWith("/prepare")) return { status: "ready" };
    if (path.endsWith("/describe")) {
      return {
        defaultModel: "gemini-4-neon",
        defaultEffort: "high",
        models: [
          { id: "gemini-4-neon", displayName: "Gemini 4 Neon", supportsEffort: true, supportedEffortLevels: ["low", "medium", "high", "xhigh"], defaultEffort: "high" },
          { id: "gemini-4-carbon", displayName: "Gemini 4 Carbon", supportsEffort: true, supportedEffortLevels: ["low", "medium", "high"], defaultEffort: "high" },
          { id: "gemini-pro-orchestrator-neon", displayName: "Orchestrator (Neon)", supportsEffort: false, supportedEffortLevels: [] },
        ],
      };
    }
    throw new Error(path);
  };
  const runtime = new ClaudeRuntime(api, "antigravity");
  const catalog = await runtime.models({ nodeId: "node", nodeAccountId: "agy-b", reportedAppServer: { provider: { model: "gemini-4-neon-xhigh" } } });
  assert.equal(catalog.defaultModel, "gemini-4-neon");
  assert.equal(catalog.configuredReasoningEffort, "xhigh");
  assert.equal(catalog.models.length, 3);
  assert.equal(catalog.models[0].defaultReasoningEffort, "high");
  assert.equal(catalog.models[2].supportsEffort, false);
  assert.deepEqual(catalog.models[2].supportedReasoningEfforts, []);
});

test("Antigravity composer switches per-model efforts cleanly and resolves legacy variant threads", async () => {
  const catalog = {
    defaultModel: "gemini-4-neon",
    configuredReasoningEffort: "high",
    models: [
      { model: "gemini-4-neon", displayName: "Gemini 4 Neon", supportsEffort: true, defaultReasoningEffort: "high", supportedReasoningEfforts: [{ reasoningEffort: "low" }, { reasoningEffort: "medium" }, { reasoningEffort: "high" }, { reasoningEffort: "xhigh" }] },
      { model: "gemini-4-carbon", displayName: "Gemini 4 Carbon", supportsEffort: true, defaultReasoningEffort: "high", supportedReasoningEfforts: [{ reasoningEffort: "low" }, { reasoningEffort: "medium" }, { reasoningEffort: "high" }] },
      { model: "gemini-pro-orchestrator-neon", displayName: "Orchestrator (Neon)", supportsEffort: false, supportedReasoningEfforts: [] },
    ],
  };
  const node = { nodeId: "node", engine: "antigravity", nodeAccountId: "agy-b", status: "online" };
  const legacyThread = { threadId: "legacy-1", sessionId: "legacy-1", engine: "antigravity", nodeAccountId: "agy-b", runtimeNodeId: "node", model: "gemini-4-neon-xhigh", reasoningEffort: "", updatedAt: "2026-12-11T10:00:00Z" };
  const agent = {
    threads: [legacyThread], threadId: "legacy-1", modelChoice: null, effortChoice: null, fastChoice: null,
    threadReasoningEffort: null, lastAccountSettings: null, modelCatalog: catalog, modelCatalogKey: "catalog",
    activeTurns: new Map(), untitledNewThreadIds: new Set(), projectOpen: new Map(),
  };
  let sentBody = null;
  const runtime = {
    engine: "antigravity", cursor: 0, turnRequests: new Map(), steerRequests: new Map(),
    prepare: async () => {},
    call: async () => ({ sessionId: "new-1" }),
    reset() {},
    send: async (_thread, body) => { sentBody = body; return { turnId: "turn-1" }; },
  };
  const context = vm.createContext({
    agent, isNativeEngine, engineLabel, crypto, composerDraftKey: "personal:new", composerDraftRemoveKey: null,
    selectedAccountNode: () => node, conversationEngine: () => "antigravity", conversationModelKey: () => "catalog",
    currentAgentThread: () => agent.threads.find(row => row.threadId === agent.threadId),
    nativeRuntime: () => runtime, claudeHistoryAcknowledgementRequired: () => false,
    conversationPath: () => "/v1/antigravity/conversations",
    api: async () => ({ threadId: "new-1", sessionId: "new-1", engine: "antigravity", nodeAccountId: "agy-b", runtimeNodeId: "node", model: "gemini-4-neon", reasoningEffort: "" }),
    acceptClaudeSummary: thread => { agent.threads.push(thread); agent.threadReasoningEffort = thread.reasoningEffort || null; },
    prepareTurnInput: async () => ({ nativeAttachments: [] }),
    projectForThread: () => ({ key: "project" }),
    conversationTimeline: { select() {} },
    loadClaudeTranscript: async () => {},
    loadAgentThreads: async () => {},
    $: () => ({ value: "/work", checked: false, focus() {}, addEventListener() {} }),
  });
  for (const name of ["stopAgentRecovery", "closeAgentSocket", "updateReplyProgress", "saveComposerDraft", "writeBrowserRoute", "refreshAccountChoices", "renderAgentThreads", "regenerateThreadTitle"]) context[name] = () => {};
  for (const name of [
    "resolveCatalogModel", "modelCatalogForConversation", "conversationModelDefinition", "conversationEffortOptions",
    "lastUsedConversationSettings", "lastUsedAccountThread", "selectedConversationModel", "selectedConversationEffort",
    "chooseConversationModel", "conversationSupportsFast", "selectedConversationTier", "conversationIsFast", "sendClaudeMessage",
  ]) vm.runInContext(source(name), context);

  // Opening a legacy thread with a variant model ID resolves base model + inferred xhigh.
  assert.equal(context.selectedConversationModel(), "gemini-4-neon");
  assert.equal(context.selectedConversationEffort(), "xhigh");

  // Switching to gemini-4-carbon drops unsupported xhigh and does not leak it back from the thread.
  context.chooseConversationModel("gemini-4-carbon");
  assert.deepEqual([...context.conversationEffortOptions().map(o => o.reasoningEffort)], ["low", "medium", "high"]);
  assert.equal(context.selectedConversationEffort(), "high");

  // Switching to Orchestrator disables thinking effort completely.
  context.chooseConversationModel("gemini-pro-orchestrator-neon");
  assert.deepEqual([...context.conversationEffortOptions()], []);
  assert.equal(context.selectedConversationEffort(), null);

  // A brand-new conversation inherits base model + xhigh from the legacy thread and keeps xhigh across session creation.
  agent.threadId = null;
  agent.modelChoice = null;
  agent.effortChoice = null;
  assert.equal(context.selectedConversationModel(), "gemini-4-neon");
  assert.equal(context.selectedConversationEffort(), "xhigh");
  await context.sendClaudeMessage("hello", [], null);
  assert.equal(sentBody.model, "gemini-4-neon");
  assert.equal(sentBody.effort, "xhigh");
});
