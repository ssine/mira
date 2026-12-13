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
const prodBatchId = "00000000-0000-4000-8000-0000000000b0";
const prodCodexId = "00000000-0000-4000-8000-0000000000b1";
const prodClaudeId = "00000000-0000-4000-8000-0000000000b2";
const prodAgyId = "00000000-0000-4000-8000-0000000000b3";
const soloInterleavedId = "00000000-0000-4000-8000-0000000000b9";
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

  // Seed realistic production regression batch:
  // - Codex: outline=1 + 3 functions.exec tools (no activity) + 2 tool-output screenshots + duplicate narratives + lazy tool detail
  // - Claude: finished 10 minutes earlier (separated by soloInterleavedId in timestamp order!)
  // - Antigravity: paginated events (seq 1 prompt on older page, seq 3..5 tail with update_steps todo list)
  const nowMs = Date.now();
  const iso = offsetMs => new Date(nowMs + offsetMs).toISOString();
  const tinyPng = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=";
  codexThreads.set(soloInterleavedId, {
    engine: "codex",
    threadId: soloInterleavedId,
    cwd: "/work",
    title: "中间穿插的普通对话",
    runtimeNodeId: nodeId,
    nodeAccountId: codexAcct,
    generation: 1,
    itemCount: 2,
    model: "gpt-6.2-astra",
    activity: { state: "idle" },
    updatedAt: iso(-120_000),
    trace: [
      { key: "si-u", kind: "user", title: "你", body: "穿插消息", turnId: "t-si", sourceItemSeq: 1 },
      { key: "si-a", kind: "assistant", title: "Codex", body: "穿插回复", turnId: "t-si", sourceItemSeq: 2 },
    ],
  });
  codexThreads.set(prodCodexId, {
    engine: "codex",
    threadId: prodCodexId,
    cwd: "/work",
    title: "调研企微规则",
    runtimeNodeId: nodeId,
    nodeAccountId: codexAcct,
    generation: 1,
    itemCount: 624,
    model: "gpt-6.3-astra",
    reasoningEffort: "high",
    activity: { state: "idle" },
    costEstimate: { amount: 0.12, status: "complete" },
    updatedAt: iso(-10_000),
    useOutline: true,
    trace: [
      { key: "pc-u-13", kind: "user", title: "你", body: "调研腾讯企微规则", turnId: "t-pc", sourceItemSeq: 13 },
      { key: "pc-u-14", kind: "user", title: "你", body: "调研腾讯企微规则", turnId: "t-pc", sourceItemSeq: 14 },
      { key: "pc-c-15", kind: "assistant", title: "Codex", phase: "commentary", body: "我会先查内部制度库。", turnId: "t-pc", sourceItemSeq: 15 },
      { key: "pc-c-16", kind: "assistant", title: "Codex", phase: "commentary", body: "我会先查内部制度库。", turnId: "t-pc", sourceItemSeq: 16 },
      {
        key: "pc-t-1", kind: "tool", title: "functions.exec", status: "完成", body: "", turnId: "t-pc", sourceItemSeq: 308,
        toolFragment: { materialized: false, hasInput: true, hasOutput: true },
        toolDetail: { pages: [{ cursor: "t2:1:312:624", from: 308, limit: 200, loaded: false }] },
      },
      { key: "pc-img-1", kind: "image", title: "图片", body: "", turnId: "t-pc", sourceItemSeq: 311, imageIndex: 0, image: { url: tinyPng } },
      {
        key: "pc-t-2", kind: "tool", title: "functions.exec", status: "完成", body: "", turnId: "t-pc", sourceItemSeq: 320,
        toolFragment: { materialized: false, hasInput: true, hasOutput: true },
        toolDetail: { pages: [{ cursor: "t2:1:324:624", from: 320, limit: 200, loaded: false }] },
      },
      { key: "pc-img-2", kind: "image", title: "图片", body: "", turnId: "t-pc", sourceItemSeq: 323, imageIndex: 0, image: { url: tinyPng } },
      {
        key: "pc-t-3", kind: "tool", title: "functions.exec", status: "完成", body: "", turnId: "t-pc", sourceItemSeq: 332,
        toolFragment: { materialized: false, hasInput: true, hasOutput: true },
        toolDetail: { pages: [{ cursor: "t2:1:336:624", from: 332, limit: 200, loaded: false }] },
      },
      { key: "pc-a-620", kind: "assistant", title: "Codex", phase: "final_answer", body: "Codex 最终调研结论", turnId: "t-pc", sourceItemSeq: 620 },
      { key: "pc-a-621", kind: "assistant", title: "Codex", phase: "final_answer", body: "Codex 最终调研结论", turnId: "t-pc", sourceItemSeq: 621 },
    ],
    detailBodies: {
      "pc-t-1": "输出\nloaded-codex-tool-output",
    },
  });
  nativeSessions.set(prodClaudeId, {
    engine: "claude",
    summary: {
      engine: "claude",
      threadId: prodClaudeId,
      sessionId: prodClaudeId,
      cwd: "/work",
      title: "调研企微规则",
      runtimeNodeId: nodeId,
      nodeAccountId: claudeAcct,
      model: "opus",
      reasoningEffort: "high",
      itemCount: 3,
      activity: { state: "idle" },
      costEstimate: { amount: 0.05, status: "complete" },
      updatedAt: iso(-600_000),
    },
    events: [
      { seq: 1, turnId: "t-cl", payload: { type: "mira_user", text: "调研腾讯企微规则" } },
      { seq: 2, turnId: "t-cl", payload: { type: "assistant", message: { id: "m-cl-1", content: [{ type: "text", text: "Claude 最终调研结论" }] } } },
      { seq: 3, turnId: "t-cl", payload: { type: "mira_completed", failed: false } },
    ],
  });
  nativeSessions.set(prodAgyId, {
    engine: "antigravity",
    summary: {
      engine: "antigravity",
      threadId: prodAgyId,
      sessionId: prodAgyId,
      cwd: "/work",
      title: "调研企微规则",
      runtimeNodeId: nodeId,
      nodeAccountId: agyAcct,
      model: "gemini-4-neon",
      reasoningEffort: "high",
      itemCount: 5,
      activity: { state: "idle" },
      costEstimate: { amount: 0.04, status: "complete" },
      updatedAt: iso(-20_000),
    },
    pageSize: 3,
    events: [
      { seq: 1, turnId: "t-ag", payload: { type: "user", text: "调研腾讯企微规则" } },
      { seq: 2, turnId: "t-ag", payload: { type: "acp", update: { sessionUpdate: "tool_call", toolCallId: "tc-ag-1", title: "read_file", status: "completed", rawInput: { Path: "/work/policy.md" } } } },
      { seq: 3, turnId: "t-ag", payload: { type: "acp", update: { sessionUpdate: "tool_call", toolCallId: "tc-ag-steps", title: "Run update_steps", status: "completed", rawInput: { steps: [{ status: "done", title: "检索司内制度文档" }, { status: "in_progress", title: "核对合规红线" }] } } } },
      { seq: 4, turnId: "t-ag", payload: { type: "acp", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "AGY 最终调研结论" } } } },
      { seq: 5, turnId: "t-ag", payload: { type: "turn_completed", stopReason: "end_turn" } },
    ],
  });
  batches.set(prodBatchId, {
    batchId: prodBatchId,
    createdAt: iso(-600_000),
    members: [
      { engine: "codex", threadId: prodCodexId, slotIndex: 0, createdAt: iso(-600_000) },
      { engine: "claude", threadId: prodClaudeId, slotIndex: 1, createdAt: iso(-600_000) },
      { engine: "antigravity", threadId: prodAgyId, slotIndex: 2, createdAt: iso(-600_000) },
    ],
  });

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
      if (codexMatch[2] === "transcript") {
        if (t.useOutline && url.searchParams.get("toolDetails") === "1") {
          const from = Number(url.searchParams.get("from") || 0);
          const detailed = t.trace
            .filter(item => item.kind === "tool" && item.sourceItemSeq >= from)
            .map(item => ({
              ...item,
              body: t.detailBodies?.[item.key] || "输出\nloaded-detail",
              toolFragment: { materialized: false, hasInput: true, hasOutput: true, output: "loaded-codex-tool-output" },
              toolDetail: { pages: (item.toolDetail?.pages || []).map(p => ({ ...p, loaded: true })) },
            }));
          return json({ threadId: t.threadId, generation: t.generation, itemCount: t.itemCount, trace: detailed, nextCursor: null });
        }
        if (t.useOutline && url.searchParams.get("outline") === "1") {
          const after = Number(url.searchParams.get("after") || 0);
          const trace = after > 0 ? t.trace.filter(item => (item.sourceItemSeq || 0) > after) : t.trace;
          return json({ threadId: t.threadId, generation: t.generation, itemCount: t.itemCount, totalTraceItems: t.trace.length, outline: true, trace, nextCursor: null });
        }
        return json({ threadId: t.threadId, generation: t.generation, itemCount: t.itemCount, totalTraceItems: t.trace.length, trace: t.trace, nextCursor: null });
      }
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
              { seq: baseSeq + 2, turnId, payload: { type: "acp", update: { sessionUpdate: "tool_call", toolCallId: `tc-${turnId}`, title: "read_file", status: "completed", rawInput: { Path: "/work/README.md" } } } },
              { seq: baseSeq + 3, turnId, payload: { type: "acp", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: `Antigravity 回复（${parsed.model || "gemini-4-neon"}）：${parsed.text}` } } } },
              { seq: baseSeq + 4, turnId, payload: { type: "turn_completed", stopReason: "end_turn" } },
            );
          }
          s.summary.itemCount = s.events.length;
          s.summary.updatedAt = new Date().toISOString();
          return json({ turnId });
        }
        if (action === "events") {
          const after = Number(url.searchParams.get("after") || 0);
          const before = Number(url.searchParams.get("before") || 0);
          if (after > 0) {
            const data = s.events.filter(e => e.seq > after);
            return json({ data, cursor: s.events.at(-1)?.seq || 0, earliest: null, more: false, session: { sessionId: s.summary.sessionId, activeTurn: null } });
          }
          if (s.pageSize && s.events.length > s.pageSize) {
            const pool = before > 0 ? s.events.filter(e => e.seq < before) : s.events;
            const slice = pool.slice(-s.pageSize);
            const earliest = slice[0]?.seq ?? null;
            const hasMore = earliest !== null && s.events.some(e => e.seq < earliest);
            return json({
              data: slice,
              cursor: s.events.at(-1)?.seq || 0,
              earliest: hasMore ? earliest : null,
              more: hasMore,
              session: { sessionId: s.summary.sessionId, activeTurn: null },
            });
          }
          return json({ data: s.events, cursor: s.events.at(-1)?.seq || 0, earliest: null, more: false, session: { sessionId: s.summary.sessionId, activeTurn: null } });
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
  await page.locator("#conversationMultiSend").click();
  await page.locator("#multiSendTray:not([hidden])").waitFor();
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

  // 10. Regression verification for production batch bugs:
  //   (a) Sidebar binds all 3 members of prodBatchId into one cluster in slotIndex order
  //       despite soloInterleavedId having an updatedAt between them.
  //   (b) Opening AGY single view shows #conversationSteps; entering Compare View hides
  //       #conversationSteps in the bottom composer and renders steps inside AGY's column only.
  //   (c) Both Codex (outline=1) and AGY (paginated older pages) retain their initial prompt.
  //   (d) Codex groups 3 functions.exec tools + 2 tool-output screenshots into 1 collapsed
  //       tool-group, deduplicates paired messages, and lazily loads tool body on expand.
  await page.goto(`${fixture.origin}/?thread=${prodAgyId}`);
  await page.locator("#conversationSteps:not([hidden])").waitFor({ timeout: 10_000 });
  const cluster = page.locator(`.sidebar-batch-cluster[data-batch-id="${prodBatchId}"]`);
  await cluster.waitFor({ timeout: 10_000 });
  const clusterIds = await cluster.locator("[data-thread-id]").evaluateAll(nodes => nodes.map(n => n.dataset.threadId));
  assert.deepEqual(clusterIds, [prodCodexId, prodClaudeId, prodAgyId], "sidebar strongly binds batch members in slotIndex order despite interleaved solo thread");

  await page.locator(".batch-compare-toggle").click();
  await page.locator(`.compare-column[data-thread-id="${prodAgyId}"] .trace-card.assistant`).waitFor({ timeout: 10_000 });
  assert.equal(await page.locator("#conversationSteps").isHidden(), true, "shared bottom #conversationSteps must stay hidden in Compare View");

  const agyCol = page.locator(`.compare-column[data-thread-id="${prodAgyId}"]`);
  const claudeCol = page.locator(`.compare-column[data-thread-id="${prodClaudeId}"]`);
  const codexCol = page.locator(`.compare-column[data-thread-id="${prodCodexId}"]`);

  assert.equal(await agyCol.locator(".compare-column-steps").count(), 1, "AGY column renders its own steps/todo panel");
  assert.match(await agyCol.locator(".compare-column-steps").textContent(), /核对合规红线/);
  assert.equal(await claudeCol.locator(".compare-column-steps").count(), 0, "Claude column must not show AGY steps");
  assert.equal(await codexCol.locator(".compare-column-steps").count(), 0, "Codex column must not show AGY steps");

  // Prompts preserved on both AGY (paginated) and Codex (outline), and deduplicated on Codex.
  assert.equal(await agyCol.locator(".trace-card.user").count(), 1, "AGY drained older page to keep initial prompt");
  assert.match(await agyCol.locator(".trace-card.user").textContent(), /调研腾讯企微规则/);
  assert.equal(await codexCol.locator(".trace-card.user").count(), 1, "Codex keeps initial prompt and deduplicates paired user records");
  assert.match(await codexCol.locator(".trace-card.user").textContent(), /调研腾讯企微规则/);
  assert.equal(await codexCol.locator(".trace-card.assistant").count(), 2, "Codex deduplicates paired commentary + final_answer records");

  // Codex tools + screenshots collapse into ONE tool-group with functions.exec fallback counts,
  // and expanding a tool lazily fetches its full output.
  assert.equal(await codexCol.locator(".tool-group").count(), 1, "Codex tool-output images do not split consecutive tools into separate groups");
  assert.match(await codexCol.locator(".tool-group-total").textContent(), /工具调用 · 3 次 · 2 图/);
  assert.match(await codexCol.locator(".tool-group-counts").textContent(), /functions\.exec × 3/);
  await codexCol.locator(".tool-group-summary").click();
  await codexCol.locator(".trace-detail .trace-head").first().click();
  await codexCol.locator(".trace-detail .trace-body", { hasText: "loaded-codex-tool-output" }).waitFor({ timeout: 10_000 });

  // 仅看结论 hides Codex commentary when final_answer exists, keeping prompt + final answer.
  await page.getByRole("button", { name: "仅看结论" }).click();
  assert.equal(await codexCol.locator(".tool-group").count(), 0);
  assert.equal(await codexCol.locator(".trace-card.assistant").count(), 1);
  assert.match(await codexCol.locator(".trace-card.assistant").textContent(), /Codex 最终调研结论/);

  assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
  await context.close();
  console.log("conversation_batches_browser.mjs: OK");
} finally {
  await browser?.close();
  await fixture.close();
}
