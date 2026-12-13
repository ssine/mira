// End-to-end browser verification of multi-agent batch send, sibling switching,
// side-by-side comparison, partial-failure retry, presets and follow-up broadcast
// against the real Web console assets and strict CSP.
import assert from "node:assert/strict";
import fs from "node:fs/promises";
import http from "node:http";
import { fileURLToPath } from "node:url";

const { WebSocketServer } = await import("ws").catch(() => import("../server/node_modules/ws/wrapper.mjs"));
const { chromium } = await import(process.argv[2] ?? "playwright");

const nodeId = "00000000-0000-4000-8000-000000000001";
const soloId = "00000000-0000-4000-8000-0000000000a1";
const codexAcct = "10000000-0000-4000-8000-000000000001";
const claudeAcct = "10000000-0000-4000-8000-000000000002";
const agyAcct = "10000000-0000-4000-8000-000000000003";

async function startBatchFixture() {
  const assetSource = await fs.readFile(new URL("../node/internal/webassets/webassets.go", import.meta.url), "utf8");
  const csp = assetSource.match(/const contentSecurityPolicy = "([^"]+)"/)[1];

  const node = {
    nodeId,
    hostname: "Batch fixture",
    platform: "linux",
    nodeMode: "wsl",
    status: "online",
    approvalStatus: "approved",
    capabilities: {
      appServer: true,
      codexAccountsV1: true,
      claudeRuntimeV1: true,
      claudeFastModeV1: true,
      antigravityRuntimeV1: true,
      files: true,
    },
    desiredAppServer: { defaultCwd: "/work" },
    reportedAppServer: { status: "running", runtimeId: "rt-1" },
    codexAccounts: [{ nodeAccountId: codexAcct, name: "Codex Pro", enabled: true, isDefault: true, reportedAppServer: { status: "running", runtimeId: "rt-1" } }],
    claudeAccounts: [{ nodeAccountId: claudeAcct, name: "Claude Max", engine: "claude", enabled: true, configured: true, isDefault: true, reportedAppServer: { status: "ready", provider: { fastMode: true } } }],
    antigravityAccounts: [{ nodeAccountId: agyAcct, name: "AGY Ultra", engine: "antigravity", enabled: true, configured: true, isDefault: true, reportedAppServer: { status: "ready" } }],
  };

  let seqCounter = 10;
  const nextUuid = () => `30000000-0000-4000-8000-${String(++seqCounter).padStart(12, "0")}`;

  const codexThreads = new Map([
    [soloId, {
      engine: "codex",
      threadId: soloId,
      cwd: "/work",
      title: "普通单发对话",
      runtimeNodeId: nodeId,
      nodeAccountId: codexAcct,
      generation: 1,
      itemCount: 2,
      model: "gpt-6.2-astra",
      activity: { state: "idle" },
      updatedAt: new Date(Date.now() - 60_000).toISOString(),
      trace: [
        { key: "u-1", kind: "user", title: "你", body: "这是普通单发对话" },
        { key: "a-1", kind: "assistant", title: "Codex", body: "普通单发回复，顶部不应该有同批对比栏。" },
      ],
    }],
  ]);
  const nativeSessions = new Map(); // sessionId -> { engine, summary, events[] }
  const batches = new Map(); // batchId -> { batchId, createdAt, members[] }
  const presets = new Map(); // presetId -> preset
  let failAntigravityOnce = false;
  const followupCalls = [];

  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://localhost");
    const path = url.pathname;
    const json = (value, status = 200) => {
      res.statusCode = status;
      res.setHeader("Content-Type", "application/json");
      res.end(JSON.stringify(value));
    };
    let body = "";
    for await (const chunk of req) body += chunk;
    const parsed = body ? (() => { try { return JSON.parse(body); } catch { return {}; } })() : {};

    if (path === "/__test/fail-agy") {
      failAntigravityOnce = Boolean(parsed.fail);
      return json({ failAntigravityOnce });
    }
    if (path === "/__test/state") {
      return json({ followupCalls, batches: [...batches.values()], presets: [...presets.values()] });
    }
    if (path === "/healthz") return json({ status: "ok", adminConfigured: true, version: "test" });
    if (path === "/v1/auth/config") return json({ adminConfigured: true });
    if (path === "/v1/admin/session") return json({ user: { username: "admin" }, csrfToken: "csrf-test" });
    if (path === "/v1/nodes") return json({ data: [node] });
    if (path === `/v1/nodes/${nodeId}`) return json(node);
    if (path === "/v1/conversations/suggest") return json({ results: [] });
    if (path === "/v1/push/config") return json({ supported: false });
    if (path === "/v1/codex/accounts/status") return json({ data: [] });

    // Batches & Presets APIs
    if (path === "/v1/conversation-batches" && req.method === "POST") {
      const existing = batches.get(parsed.batchId) || { batchId: parsed.batchId, createdAt: new Date().toISOString(), members: [] };
      for (const m of parsed.members || []) {
        if (!existing.members.some(e => e.engine === m.engine && e.threadId === m.threadId)) {
          existing.members.push({ ...m, createdAt: new Date().toISOString() });
        }
      }
      existing.members.sort((a, b) => a.slotIndex - b.slotIndex);
      batches.set(parsed.batchId, existing);
      return json(existing);
    }
    if (path === "/v1/conversation-batches" && req.method === "GET") {
      const ids = url.searchParams.getAll("threadId");
      if (ids.length) {
        const list = [...batches.values()].filter(b => b.members.some(m => ids.includes(m.threadId)));
        return json({ data: list });
      }
      return json({ data: [...batches.values()] });
    }
    if (path.startsWith("/v1/conversation-batches/") && req.method === "GET") {
      const id = path.split("/").at(-1);
      const found = batches.get(id);
      return found ? json(found) : json({ error: "not found" }, 404);
    }
    if (path === "/v1/agent-presets" && req.method === "GET") {
      return json({ data: [...presets.values()] });
    }
    if (path === "/v1/agent-presets" && req.method === "POST") {
      const presetId = parsed.presetId || nextUuid();
      const entry = { presetId, name: parsed.name, targets: parsed.targets, createdAt: new Date().toISOString(), updatedAt: new Date().toISOString() };
      presets.set(presetId, entry);
      return json(entry, 201);
    }
    if (path.startsWith("/v1/agent-presets/") && req.method === "DELETE") {
      const id = path.split("/").at(-1);
      if (!presets.delete(id)) return json({ error: "not found" }, 404);
      return json({ deleted: true, presetId: id });
    }

    // Codex routes
    if (path === "/v1/codex/threads" && req.method === "GET") {
      const data = [...codexThreads.values()].map(({ trace, ...summary }) => summary);
      return json({ paged: true, data, projects: [{ key: JSON.stringify([nodeId, "/work"]), nodeId, cwd: "/work", count: data.length, updatedAt: new Date().toISOString() }], total: data.length, nextCursor: null });
    }
    const codexMatch = /^\/v1\/codex\/threads\/([0-9a-f-]+)(?:\/(transcript|read|timeline))?$/i.exec(path);
    if (codexMatch) {
      const t = codexThreads.get(codexMatch[1]);
      if (!t) return json({ error: "not found" }, 404);
      if (!codexMatch[2]) { const { trace, ...summary } = t; return json(summary); }
      if (codexMatch[2] === "transcript") return json({ threadId: t.threadId, generation: t.generation, itemCount: t.itemCount, totalTraceItems: t.trace.length, trace: t.trace, nextCursor: null });
      if (codexMatch[2] === "read") return json({ generation: t.generation, itemCount: t.itemCount, unread: false });
      if (codexMatch[2] === "timeline") return json({ lanes: [], spans: [], edges: [] });
    }

    // Claude & Antigravity routes
    const nativeMatch = /^\/v1\/(claude|antigravity)\/(.+)$/.exec(path);
    if (nativeMatch) {
      const engine = nativeMatch[1], rest = nativeMatch[2];
      if (rest === "conversations") {
        const data = [...nativeSessions.values()].filter(s => s.engine === engine).map(s => s.summary);
        return json({ paged: true, data, projects: data.length ? [{ key: JSON.stringify([nodeId, "/work"]), nodeId, cwd: "/work", count: data.length, updatedAt: new Date().toISOString() }] : [], total: data.length, nextCursor: null });
      }
      if (rest.startsWith("conversations/")) {
        const id = rest.slice("conversations/".length);
        const s = nativeSessions.get(id);
        return s ? json(s.summary) : json({ error: "not found" }, 404);
      }
      if (rest.startsWith(`runtimes/${nodeId}/prepare`) || rest.startsWith(`runtimes/${nodeId}/status`)) {
        return json({ status: "ready" });
      }
      if (rest.startsWith(`runtimes/${nodeId}/describe`)) {
        const models = engine === "claude"
          ? [{ id: "opus", displayName: "Claude Opus", supportedEffortLevels: ["medium", "high"] }]
          : [{ id: "gemini-4-neon", displayName: "Gemini 4 Neon", supportedEffortLevels: ["high", "xhigh"] }];
        return json({ defaultModel: models[0].id, models });
      }
      if (rest.startsWith(`runtimes/${nodeId}/title`)) {
        return json({ text: "三引擎并发对比" });
      }
      if (rest === "sessions" && req.method === "POST") {
        if (engine === "antigravity" && failAntigravityOnce) {
          failAntigravityOnce = false;
          return json({ error: "simulated antigravity outage" }, 503);
        }
        const sessionId = nextUuid();
        const summary = {
          engine,
          threadId: sessionId,
          sessionId,
          cwd: parsed.cwd || "/work",
          title: parsed.title || `${engine} session`,
          runtimeNodeId: nodeId,
          nodeAccountId: parsed.nodeAccountId || "",
          model: parsed.model || (engine === "claude" ? "opus" : "gemini-4-neon"),
          reasoningEffort: "high",
          itemCount: 0,
          activity: { state: "idle" },
          costEstimate: { amount: engine === "claude" ? 0.08 : 0.04, status: "complete" },
          updatedAt: new Date().toISOString(),
        };
        nativeSessions.set(sessionId, { engine, summary, events: [] });
        return json({ sessionId });
      }
      const sessMatch = /^sessions\/([0-9a-f-]+)\/(turns|events|read|interrupt|timeline|live)$/i.exec(rest);
      if (sessMatch) {
        const s = nativeSessions.get(sessMatch[1]);
        if (!s) return json({ error: "not found" }, 404);
        const action = sessMatch[2];
        if (action === "live") {
          res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
          res.end(": ok\n\n");
          return;
        }
        if (action === "turns" && req.method === "POST") {
          const turnId = nextUuid();
          const baseSeq = s.events.length;
          if (baseSeq > 0) followupCalls.push({ engine, threadId: s.summary.threadId, text: parsed.text });
          if (engine === "claude") {
            s.events.push(
              { seq: baseSeq + 1, turnId, payload: { type: "mira_user", text: parsed.text } },
              { seq: baseSeq + 2, turnId, payload: { type: "assistant", message: { id: `m-${turnId}`, content: [{ type: "tool_use", id: `tu-${turnId}`, name: "Read", input: { file_path: "/work/README.md" } }] } } },
              { seq: baseSeq + 3, turnId, payload: { type: "user", message: { content: [{ type: "tool_result", tool_use_id: `tu-${turnId}`, content: "ok" }] } } },
              { seq: baseSeq + 4, turnId, payload: { type: "assistant", message: { id: `m2-${turnId}`, content: [{ type: "text", text: `Claude 回复（${parsed.model || "opus"}）：${parsed.text}` }] } } },
              { seq: baseSeq + 5, turnId, payload: { type: "mira_completed", failed: false } },
            );
          } else {
            s.events.push(
              { seq: baseSeq + 1, turnId, payload: { type: "user", text: parsed.text } },
              { seq: baseSeq + 2, turnId, payload: { type: "update", update: { sessionUpdate: "tool_call", toolCallId: `tc-${turnId}`, title: "read_file", status: "completed", rawInput: { Path: "/work/README.md" } } } },
              { seq: baseSeq + 3, turnId, payload: { type: "update", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: `Antigravity 回复（${parsed.model || "gemini-4-neon"}）：${parsed.text}` } } } },
              { seq: baseSeq + 4, turnId, payload: { type: "result", result: { stopReason: "end_turn" } } },
            );
          }
          s.summary.itemCount = s.events.length;
          s.summary.updatedAt = new Date().toISOString();
          return json({ turnId });
        }
        if (action === "events") {
          const after = Number(url.searchParams.get("after") || 0);
          const data = after > 0 ? s.events.filter(e => e.seq > after) : s.events;
          return json({ data, cursor: s.events.at(-1)?.seq || 0, earliest: null, more: false, session: { sessionId: s.summary.sessionId, activeTurn: null } });
        }
        if (action === "read") return json({ generation: 1, itemCount: s.summary.itemCount, unread: false });
        if (action === "interrupt") return json({ interrupted: true });
        if (action === "timeline") return json({ lanes: [], spans: [], edges: [] });
      }
    }

    // Catch-all for optional telemetry/cost/status endpoints
    if (path.startsWith("/v1/")) return json({ data: [] });

    // Serve static files (vendor assets live under node/internal/webassets/web/vendor/)
    const rel = path === "/" ? "index.html" : path.replace(/^\/+/, "");
    const baseDir = rel.startsWith("vendor/") ? "../node/internal/webassets/web/" : "../server/public/";
    const filePath = fileURLToPath(new URL(`${baseDir}${rel}`, import.meta.url));
    try {
      const content = await fs.readFile(filePath);
      const ext = rel.split(".").pop();
      const mime = { html: "text/html; charset=utf-8", css: "text/css; charset=utf-8", js: "text/javascript; charset=utf-8", mjs: "text/javascript; charset=utf-8", svg: "image/svg+xml", json: "application/json", webmanifest: "application/manifest+json" };
      res.setHeader("Content-Type", mime[ext] || "application/octet-stream");
      if (ext === "html") res.setHeader("Content-Security-Policy", csp);
      res.end(content);
    } catch {
      res.statusCode = 404;
      res.end("not found");
    }
  });

  const wss = new WebSocketServer({ noServer: true });
  server.on("upgrade", (req, socket, head) => {
    wss.handleUpgrade(req, socket, head, ws => {
      ws.on("message", raw => {
        const msg = JSON.parse(String(raw));
        if (!msg.id) return;
        const reply = result => ws.send(JSON.stringify({ id: msg.id, result }));
        const error = message => ws.send(JSON.stringify({ id: msg.id, error: { message } }));
        if (msg.method === "initialize") {
          ws.clientName = msg.params?.clientInfo?.name || "";
          return reply({ serverInfo: { name: "fixture" } });
        }
        if (ws.clientName === "mira_web_title") return error("title disabled in fixture");
        if (msg.method === "config/read") return reply({ config: { model: "gpt-6.2-astra", model_reasoning_effort: "high" } });
        if (msg.method === "model/list") {
          return reply({
            data: [{
              model: "gpt-6.2-astra",
              displayName: "GPT 6.2 Astra",
              isDefault: true,
              defaultReasoningEffort: "high",
              supportedReasoningEfforts: [{ reasoningEffort: "medium" }, { reasoningEffort: "high" }],
            }],
            nextCursor: null,
          });
        }
        if (msg.method === "thread/start") {
          const threadId = nextUuid();
          codexThreads.set(threadId, {
            engine: "codex",
            threadId,
            cwd: msg.params?.cwd || "/work",
            title: "Codex 新会话",
            runtimeNodeId: nodeId,
            nodeAccountId: codexAcct,
            generation: 1,
            itemCount: 0,
            model: msg.params?.model || "gpt-6.2-astra",
            reasoningEffort: msg.params?.config?.model_reasoning_effort || "high",
            activity: { state: "idle" },
            costEstimate: { amount: 0.06, status: "complete" },
            updatedAt: new Date().toISOString(),
            trace: [],
          });
          return reply({ thread: { id: threadId, name: "" }, cwd: msg.params?.cwd || "/work", model: msg.params?.model || "gpt-6.2-astra", reasoningEffort: "high" });
        }
        if (msg.method === "thread/resume") {
          const t = codexThreads.get(msg.params?.threadId);
          return reply({ thread: { id: t?.threadId || msg.params?.threadId, status: { type: "idle" } }, cwd: t?.cwd || "/work", model: t?.model || "gpt-6.2-astra" });
        }
        if (msg.method === "turn/start") {
          const t = codexThreads.get(msg.params?.threadId);
          const turnId = nextUuid();
          const text = msg.params?.input?.find(i => i.type === "text")?.text || "";
          if (t) {
            if (t.trace.length > 0) followupCalls.push({ engine: "codex", threadId: t.threadId, text });
            t.trace.push(
              { key: `u-${turnId}`, kind: "user", title: "你", body: text, turnId },
              { key: `tool-${turnId}`, kind: "tool", title: "read_file", body: "README.md", status: "completed", turnId, activity: { status: "completed", durationMs: 42, actions: [{ kind: "read", label: "README.md" }] } },
              { key: `a-${turnId}`, kind: "assistant", title: "Codex", body: `Codex 回复（${t.model}）：${text}`, turnId },
            );
            t.itemCount = t.trace.length;
            t.updatedAt = new Date().toISOString();
          }
          return reply({ turn: { id: turnId, status: "completed" } });
        }
        reply({});
      });
    });
  });

  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  return {
    origin: `http://127.0.0.1:${port}`,
    close: async () => { wss.close(); await new Promise(resolve => server.close(resolve)); },
  };
}

let browser;
const fixture = await startBatchFixture();
try {
  browser = await chromium.launch({ headless: true });
  const context = await browser.newContext({ viewport: { width: 1440, height: 960 } });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", err => errors.push(`PAGEERROR: ${err.message}`));

  // 1. Standalone thread shows NO batch bar.
  await page.goto(`${fixture.origin}/?thread=${soloId}`);
  await page.locator(".trace-card.assistant").waitFor();
  assert.equal(await page.locator("#conversationBatchBar").isHidden(), true, "solo conversation must not show batch bar");

  // 2. Open New Conversation -> type draft -> click ＋ 多发 -> draft preserved & 3 default targets loaded.
  await page.keyboard.press("Alt+n");
  await page.locator("#conversationMultiSend:not(.hidden)").waitFor();
  await page.locator("#conversationInput").fill("比较三个引擎的并发策略");
  await page.locator("#newEnvironment").click();
  await page.locator("#newEnvironmentPicker input").fill("Max");
  const binding = page.locator("#newEnvironmentChoices button");
  assert.equal(await binding.count(), 1);
  await binding.click();
  assert.match(await page.locator("#newAccount").innerText(), /Claude Max/);
  assert.equal(await page.locator("#conversationInput").inputValue(), "比较三个引擎的并发策略");
  await page.locator("#newMultiple").click();
  await page.locator("#multiSendTray:not([hidden])").waitFor();
  assert.equal(await page.locator("#newMultiple").getAttribute("aria-pressed"), "true");
  assert.equal(await page.locator("#conversationInput").inputValue(), "比较三个引擎的并发策略", "toggling multi-send preserves typed draft");
  assert.equal(await page.locator(".multi-target-row").count(), 3, "defaults to 3 distinct engines");

  // 3. Save a preset and verify it renders in the preset bar.
  await page.getByRole("button", { name: "＋ 存为常用" }).click();
  await page.locator("#agentPresetDialog[open]").waitFor();
  await page.locator("#agentPresetName").fill("三引擎测试组");
  await page.locator("#agentPresetForm button[type=submit]").click();
  await page.locator(".multi-preset-btn", { hasText: "三引擎测试组" }).waitFor();

  // 4. Send prompt concurrently to Codex + Claude + Antigravity -> enters Compare View with 3 columns!
  await page.locator("#conversationSend").click();
  await page.locator(".compare-column").nth(2).waitFor({ timeout: 15_000 });
  assert.equal(await page.locator(".compare-column").count(), 3);
  assert.equal(new URL(page.url()).searchParams.get("compare"), "1");
  await page.locator(".compare-column .trace-card.assistant").nth(2).waitFor({ timeout: 10_000 });

  assert.equal(await page.locator(".compare-question").count(), 1, "the common user question appears only once");
  assert.equal(await page.locator(".compare-column .trace-card.user").count(), 0);

  // 5. Filter toggle (仅看结论 hides tool groups; 完整过程 shows them).
  assert.equal(await page.locator(".compare-column .tool-group").count(), 3);
  await page.getByRole("button", { name: "仅看结论" }).click();
  assert.equal(await page.locator(".compare-column .tool-group").count(), 0);
  await page.getByRole("button", { name: "完整过程" }).click();
  assert.equal(await page.locator(".compare-column .tool-group").count(), 3);

  // 6. Follow-up broadcast in Compare View: uncheck 3rd member and send -> only 2 receive follow-up!
  await page.locator(".compare-target-check input").nth(2).uncheck();
  await page.locator("#conversationInput").fill("再补充一下失败重试细节");
  await page.locator("#conversationSend").click();
  for (let i = 0; i < 50; i++) {
    const st = await (await fetch(`${fixture.origin}/__test/state`)).json();
    if (st.followupCalls.length === 2) break;
    await page.waitForTimeout(100);
  }
  const stateAfterFollowup = await (await fetch(`${fixture.origin}/__test/state`)).json();
  assert.deepEqual(stateAfterFollowup.followupCalls.map(c => c.engine).sort(), ["claude", "codex"]);

  // 7. Click 单独打开 -> exits Compare View, keeps sibling bar with 3 pills, Alt+2 switches sibling!
  await page.locator(".compare-col-btn.primary-link").first().click();
  await page.locator("#conversationComparePane").waitFor({ state: "hidden" });
  assert.equal(await page.locator("#conversationBatchBar:not([hidden]) .batch-sibling-pill").count(), 3);
  const firstThreadId = new URL(page.url()).searchParams.get("thread");
  await page.keyboard.press("Alt+2");
  for (let i = 0; i < 50 && new URL(page.url()).searchParams.get("thread") === firstThreadId; i++) {
    await page.waitForTimeout(100);
  }
  assert.notEqual(new URL(page.url()).searchParams.get("thread"), firstThreadId, "Alt+2 switches to second sibling");

  // 8. Re-enter Compare View and reload page -> compare=1 restores Compare View cleanly!
  await page.locator(".batch-compare-toggle").click();
  await page.locator(".compare-column").nth(2).waitFor();
  await page.reload();
  await page.locator(".compare-column").nth(2).waitFor({ timeout: 15_000 });
  assert.equal(await page.locator(".compare-column").count(), 3);

  // Compare independent conversations without changing their original persisted batch.
  await page.locator("#agentActivityToggle").click();
  const picks = page.locator(".activity-check:enabled");
  await picks.nth(0).check();
  await picks.nth(1).check();
  await page.locator("#activityCompare").click();
  await page.locator(".batch-bar-label").filter({ hasText: "自由对比" }).waitFor();
  await page.locator(".compare-column .trace-card.assistant").nth(1).waitFor();
  assert.equal(await page.locator(".compare-column").count(), 2);
  const recipients = () => page.locator(".compare-target-check input").evaluateAll(inputs => inputs.map(input => input.checked));
  assert.deepEqual(await recipients(), [true, false]);
  await page.locator("#conversationInput").fill("Check the difference");
  await page.getByRole("button", { name: "引用其他回答" }).nth(1).click();
  const quoted = await page.locator("#conversationInput").inputValue();
  assert.match(quoted, /^Check the difference\n\n\[1 · .*\]\n> /);
  assert.deepEqual(await recipients(), [false, true]);
  await page.waitForFunction(() => document.querySelector("#conversationDraftStatus").getAttribute("aria-busy") === "false");
  assert.equal(new URL(page.url()).searchParams.get("peers")?.split(",").length, 2);
  await page.reload();
  await page.locator(".compare-column").nth(1).waitFor();
  await page.waitForFunction(text => document.querySelector("#conversationInput").value === text, quoted);
  assert.deepEqual(await recipients(), [false, true]);
  const afterQuote = await (await fetch(`${fixture.origin}/__test/state`)).json();
  assert.equal(afterQuote.batches.length, stateAfterFollowup.batches.length);
  assert.equal(afterQuote.followupCalls.length, 2, "quoting never sends");
  await page.locator(".compare-col-btn.primary-link").first().click();
  await page.locator("#conversationInput:enabled").waitFor();
  assert.equal(await page.locator("#conversationInput").inputValue(), "", "ordinary drafts remain independent");
  assert.equal(await page.locator(".batch-sibling-pill").count(), 3);

  // 9. Partial failure + inline retry in Compare View!
  await fetch(`${fixture.origin}/__test/fail-agy`, { method: "POST", body: JSON.stringify({ fail: true }) });
  await page.keyboard.press("Alt+Shift+N");
  await page.locator("#multiSendTray:not([hidden])").waitFor();
  await page.locator("#conversationInput").fill("测试单成员失败与重试");
  await page.locator("#conversationSend").click();
  await page.locator(".compare-column-failed").waitFor({ timeout: 15_000 });
  assert.equal(await page.locator(".compare-column").count(), 3, "2 succeeded + 1 failed retry column");
  await page.getByRole("button", { name: "↻ 重试此 Agent" }).click();
  await page.locator(".compare-column-failed").waitFor({ state: "detached", timeout: 10_000 });
  await page.locator(".compare-column .trace-card.assistant").nth(2).waitFor({ timeout: 10_000 });
  assert.equal(await page.locator(".compare-column .trace-card.assistant").count(), 3);

  assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
  await context.close();
  console.log("conversation_batches_browser.mjs: OK");
} finally {
  await browser?.close();
  await fixture.close();
}
