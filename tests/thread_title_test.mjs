import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import vm from 'node:vm';
import { titleMessages, titlePrompt, parseGeneratedTitle, generateThreadTitle } from '../server/public/thread-title.js';

const byteLength = text => new TextEncoder().encode(text).length;

test('title context excludes tools and commentary, bounds recent Unicode text, validates structured output', () => {
  const messages = [
    { kind: 'user', body: 'old '.repeat(1000) },
    ...Array.from({ length: 8 }, (_, i) => ({ kind: i % 2 ? 'assistant' : 'user', body: `${i}标题${'🙂'.repeat(1000)}` })),
    { kind: 'tool', body: 'secret tool output' }, { kind: 'assistant', phase: 'commentary', body: 'progress only' },
  ];
  const prompt = titlePrompt(titleMessages(messages));
  assert.doesNotMatch(prompt, /old|secret tool output|progress only/);
  assert.match(prompt, /Recent conversation messages:\n<conversation>\n/);
  assert.equal((prompt.match(/<message role=/g) ?? []).length, 8);
  assert.ok(byteLength(prompt) <= 960);
  const automatic = titlePrompt([{ kind: 'user', body: '修复标题' }], { automatic: true });
  assert.match(automatic, /User prompt:\n修复标题$/);
  assert.doesNotMatch(automatic, /<conversation>/);
  assert.equal(parseGeneratedTitle('{"title":"  修复  Mira 标题  "}'), '修复 Mira 标题');
  assert.equal(parseGeneratedTitle('{"title":"  \\"修复标题\\"  "}'), '修复标题');
  assert.equal(parseGeneratedTitle('{"title":"修复标题."}'), '修复标题');
  assert.equal([...parseGeneratedTitle(JSON.stringify({ title: '🙂'.repeat(50) }))].length, 36);
  for (const text of ['text', '{}', '{"title":""}', '{"title":"ok","extra":1}', '{"title":"\\u0000"}']) {
    assert.throws(() => parseGeneratedTitle(text));
  }
  assert.throws(() => titlePrompt([{ kind: 'tool', body: 'no conversation' }]));
});

function runtime(t, { hold = false, readonly = true, account = 'chatgpt', output = '{"title":"生成的标题"}', tools = false } = {}) {
  const originalSocket = globalThis.WebSocket, originalLocation = globalThis.location;
  const requests = [], sockets = [];
  class Socket extends EventTarget {
    static OPEN = 1;
    readyState = 0;
    constructor() { super(); sockets.push(this); queueMicrotask(() => { this.readyState = 1; this.dispatchEvent(new Event('open')); }); }
    message(message) { this.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(message) })); }
    send(data) {
      const request = JSON.parse(data); requests.push(request);
      const reply = result => this.message({ id: request.id, result });
      if (request.id === undefined) return;
      queueMicrotask(() => {
        if (request.method === 'initialize') reply({});
        else if (request.method === 'config/read') reply({ config: { model: 'current-model', model_provider: 'openai', mcp_servers: { dangerous: { command: 'must-not-start' } } } });
        else if (request.method === 'account/read') reply({ account: { type: account } });
        else if (request.method === 'model/list') reply({ data: [{ model: 'gpt-5.6-luna' }] });
        else if (request.method === 'thread/start') reply({ thread: { id: 'temporary', ephemeral: true }, sandbox: { type: readonly ? 'readOnly' : 'dangerFullAccess' } });
        else if (request.method === 'turn/start') {
          this.message({ method: 'turn/started', params: { threadId: 'temporary', turn: { id: 'title-turn' } } });
          if (tools) this.message({ id: 'tool', method: 'item/tool/call', params: { threadId: 'temporary' } });
          else if (!hold) {
            this.message({ method: 'item/completed', params: { threadId: 'temporary', item: { type: 'agentMessage', text: output } } });
            this.message({ method: 'turn/completed', params: { threadId: 'temporary', turn: { id: 'title-turn', status: 'completed' } } });
          }
          reply({ turn: { id: 'title-turn' } });
        } else if (request.method) reply({});
      });
    }
    close() { this.readyState = 3; }
  }
  globalThis.WebSocket = Socket;
  globalThis.location = { host: 'mira.test', protocol: 'https:' };
  t.after(() => { globalThis.WebSocket = originalSocket; globalThis.location = originalLocation; });
  const generate = (options = {}) => generateThreadTitle({ node: { nodeId: 'node-1', status: 'online', reportedAppServer: { status: 'running' } }, cwd: '/workspace', prompt: 'task data', ...options });
  return { generate, requests, sockets };
}

test('isolated title request accepts completion before acknowledgement and cleans up', async t => {
  const { generate, requests, sockets } = runtime(t);
  assert.equal(await generate(), '生成的标题');
  const start = requests.find(r => r.method === 'thread/start').params;
  assert.equal(start.ephemeral, true);
  assert.equal(start.permissions, ':read-only');
  assert.equal(start.sandbox, undefined);
  assert.equal(start.threadSource, 'thread_title');
  assert.equal(start.model, 'gpt-5.6-luna');
  assert.deepEqual(start.dynamicTools, []);
  assert.deepEqual(start.runtimeWorkspaceRoots, []);
  assert.equal(start.baseInstructions, undefined);
  assert.equal(start.developerInstructions, undefined);
  assert.deepEqual(start.config.mcp_servers, { dangerous: { enabled: false } });
  for (const key of ['features.shell_tool', 'features.hooks', 'features.code_mode', 'cloud.skills.enabled']) assert.equal(start.config[key], false);
  const turn = requests.find(r => r.method === 'turn/start').params;
  assert.equal(turn.permissions, ':read-only');
  assert.deepEqual(turn.runtimeWorkspaceRoots, []);
  assert.equal(turn.approvalPolicy, undefined);
  assert.equal(requests.at(-1).method, 'thread/unsubscribe');
  assert.equal(sockets[0].readyState, 3);
});

test('API accounts use their configured model', async t => {
  const { generate, requests } = runtime(t, { account: 'apiKey' });
  await generate();
  assert.equal(requests.find(r => r.method === 'thread/start').params.model, 'current-model');
});

test('unsupported permissions fail before sampling', async t => {
  const { generate, requests } = runtime(t, { readonly: false });
  await assert.rejects(generate(), /隔离/);
  assert.equal(requests.some(r => r.method === 'turn/start'), false);
  assert.equal(requests.at(-1).method, 'thread/unsubscribe');
});

for (const mode of ['cancel', 'timeout', 'tool']) test(`${mode} interrupts the temporary turn and releases its subscription`, async t => {
  const { generate, requests, sockets } = runtime(t, { hold: true, tools: mode === 'tool' });
  const controller = new AbortController();
  const promise = generate({ signal: controller.signal, timeoutMs: mode === 'timeout' ? 20 : 1000 });
  const rejected = assert.rejects(promise);
  if (mode === 'cancel') {
    while (!requests.some(r => r.method === 'turn/start')) await new Promise(resolve => setTimeout(resolve, 1));
    controller.abort();
  }
  await rejected;
  assert.ok(requests.some(r => r.method === 'turn/interrupt'));
  assert.equal(requests.at(-1).method, 'thread/unsubscribe');
  assert.equal(sockets[0].readyState, 3);
});

const app = readFileSync(new URL("../server/public/app.js", import.meta.url), "utf8");
function loadAppFunction(name, globals) {
  const start = app.indexOf(`async function ${name}(`);
  assert.notEqual(start, -1);
  const code = app.slice(start, app.indexOf("\n}", start) + 2);
  return vm.runInNewContext(`(${code})`, globals);
}

test("new Antigravity threads opt in once, without running a second title job in the browser", async () => {
  for (const [text, supported, requests] of [["首条消息", true, 0], ["", true, 0], ["旧版 Server", false, 1]]) {
    const agent = { activeTurns: new Map(), untitledNewThreadIds: new Set(), projectOpen: new Map() };
    const thread = { threadId: "session", sessionId: "session", engine: "antigravity", ...(supported ? { autoTitleStatus: "" } : {}) };
    const noop = () => {};
    let created, titleCalls = 0;
    const runtime = {
      engine: thread.engine, turnRequests: new Map(), steerRequests: new Map(),
      prepare: noop, reset: noop,
      call: async (path, body) => { assert.equal(path, "sessions"); created = body; return thread; },
      send: async () => ({ turnId: "turn" }),
    };
    const send = loadAppFunction("sendClaudeMessage", {
      agent, crypto, engineLabel: () => "Antigravity", conversationEngine: () => thread.engine, nativeRuntime: () => runtime,
      currentAgentThread: () => agent.threadId && thread, claudeHistoryAcknowledgementRequired: () => false,
      selectedAccountNode: () => ({ status: "online", nodeId: "node", nodeAccountId: "account" }),
      selectedConversationModel: () => "model", selectedConversationEffort: noop, conversationSupportsFast: () => false,
      $: () => ({ value: "/work" }), conversationTimeline: { select: noop }, projectForThread: () => ({ key: "p" }),
      composerDraftKey: "", composerDraftRemoveKey: "", api: async () => thread, conversationPath: () => "/conversations",
      prepareTurnInput: async () => ({ nativeAttachments: [] }), loadClaudeTranscript: noop, loadAgentThreads: async () => {},
      stopAgentRecovery: noop, closeAgentSocket: noop, updateReplyProgress: noop, acceptClaudeSummary: noop,
      saveComposerDraft: noop, writeBrowserRoute: noop, refreshAccountChoices: noop, renderAgentThreads: noop,
      regenerateThreadTitle: () => titleCalls++,
    });
    await send(text, [], null);
    assert.equal(created.autoTitle, text ? true : undefined);
    assert.equal(titleCalls, requests);
    assert.equal(agent.untitledNewThreadIds.size, 0);
  }
});

test("manual Antigravity titles retry invalid output with the conversation model and compare the old title", async () => {
  const thread = { engine: "antigravity", sessionId: "session", runtimeNodeId: "node", nodeAccountId: "account", title: "原标题", model: "main" };
  const models = [];
  let saved;
  const generate = loadAppFunction("regenerateNativeTitle", {
    titlePrompt, titleMessages, parseGeneratedTitle, URLSearchParams,
    antigravityTrace: () => ({ trace: [{ kind: "user", body: "最新请求" }] }),
    nativeRuntime: () => ({ prepare: async () => {} }),
    api: async (path, options) => {
      if (path.includes("/events?")) return { data: [], more: false };
      const data = JSON.parse(options.body);
      if (options.method === "PATCH") { saved = data; return {}; }
      assert.equal(path, "/v1/antigravity/runtimes/node/title");
      assert.equal(data.normalize, true);
      assert.match(data.prompt, /最新请求/);
      models.push(data.model);
      if (models.length === 1) throw Object.assign(new Error("invalid title"), { status: 502 });
      return { title: "更新标题" };
    },
    agent: {}, syncTitleMenu() {}, readConversation: async () => thread, acceptClaudeSummary() {}, threadMetadataChannel: null, toast() {},
  });
  await generate("session", thread, { controller: new AbortController() }, { automatic: false });
  assert.deepEqual(models, ["", "main"]);
  assert.deepEqual(saved, { title: "更新标题", expectedTitle: "原标题" });
});
