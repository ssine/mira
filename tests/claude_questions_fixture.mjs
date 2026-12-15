// Disposable question/answer API, serving the real Web assets and CSP.
import http from "node:http";
import fs from "node:fs/promises";
import { fileURLToPath } from "node:url";

export const questionThread = "00000000-0000-4000-8000-0000000000a1";
export const siblingThread = "00000000-0000-4000-8000-0000000000a2";
export async function startQuestionFixture({ cacheHistory = false, images = false, compaction = false, longHistory = 0, engine = "claude" } = {}) {
  const nodeId = "00000000-0000-4000-8000-000000000001", accountId = "00000000-0000-4000-8000-000000000002";
  const turnId = "00000000-0000-4000-8000-000000000003", questionId = "00000000-0000-4000-8000-000000000004";
  const session = { sessionId: questionThread, nodeId, nodeAccountId: accountId, title: "Claude 问答回归", cwd: "/work", model: "opus", persistence: "pending", activeTurn: turnId };
  const node = { nodeId, hostname: "Question fixture", status: "online", platform: "linux", approvalStatus: "approved",
    capabilities: { claudeRuntimeV1: true, claudeAccountsV1: true }, desiredAppServer: { defaultCwd: "/work" },
    claudeAccounts: [{ nodeAccountId: accountId, name: "Claude fixture", enabled: true, configured: true, engine: "claude", reportedAppServer: { status: "ready" } }] };
  const events = [], answers = [], turns = [];
  let failAnswer = false, delayAnswer = false, heldAnswer;
  const startedAt = Date.now() - 40_000;
  let sessionUpdatedAt = new Date(startedAt).toISOString();
  const emit = payload => {
    if (engine === "antigravity") {
      if (payload.type === "mira_user") payload = { ...payload, type: "user" };
      if (payload.type === "mira_answer") payload = { ...payload, type: "answer" };
      if (payload.type === "mira_completed") payload = { ...payload, type: "finished" };
      if (payload.type === "mira_question") payload = {
        type: "question", questionId: payload.questionId, method: "elicitation/create",
        params: { requestedSchema: { type: "object",
          properties: Object.fromEntries(payload.questions.map(q => [q.question, {
            type: "string", description: q.question, ...(q.options?.length ? { enum: q.options.map(o => o.label) } : {}),
          }])),
          required: payload.questions.map(q => q.question),
        } },
      };
    }
    sessionUpdatedAt = new Date(startedAt + events.length * 1000).toISOString();
    events.push({ seq: events.length + 1, turnId, payload, createdAt: sessionUpdatedAt });
  };
  const fixturePng = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
  if (engine === "antigravity") {
    node.capabilities.antigravityRuntimeV1 = true;
    node.antigravityAccounts = node.claudeAccounts.map(account => ({ ...account, engine, name: "Antigravity fixture" }));
    node.claudeAccounts = [];
    session.title = "Antigravity 问答回归";
    session.autoTitleStatus = "";
    emit({ type: "permission", method: "session/request_permission", params: { toolCall: { title: "Read project files" } },
      result: { outcome: { outcome: "selected", optionId: "allow" } } });
  }
  emit({ type: "mira_user", text: "请先让我选择，再继续。" });
  const questions = [
    { header: "部署位置", question: "这次部署到哪里？", multiSelect: false, options: [{ label: "Home Server", description: "只更新服务端" }, { label: "WSL", description: "更新当前执行节点" }] },
    { header: "验证项目", question: "需要执行哪些检查？", multiSelect: true, options: [{ label: "单元测试", description: "检查逻辑" }, { label: "浏览器测试", description: "检查页面交互" }] },
    { header: "补充", question: "还有哪些要求？", options: [] },
  ];
  emit({ type: "mira_question", questionId, questions });
  emit({ type: "assistant", uuid: "tool-message", message: { id: "m", content: [{ type: "tool_use", id: "tool-question", name: "AskUserQuestion", input: { questions } }] } });
  if (cacheHistory) {
    events.length = 0;
    for (let i = 0; i < 80; i++) emit({ type: "assistant", uuid: `saved-${i}`, message: { id: `saved-${i}`, content: [{ type: "text", text: `已保存的回复 ${i}\n\n${"竖屏对话内容。".repeat(40)}` }] } });
  }
  if (images) {
    // A 1×1 PNG sent by the user and returned by a screenshot tool.
    const png = { type: "image", source: { type: "base64", media_type: "image/png", data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==" } };
    events.length = 0;
    session.activeTurn = null;
    emit({ type: "mira_user", text: "看这张图", attachments: [{ name: "a.png", path: "/work/a.png" }], message: { role: "user", content: [{ type: "text", text: "看这张图" }, png] } });
    emit({ type: "assistant", uuid: "shot-use", message: { id: "shot", content: [{ type: "tool_use", id: "shot", name: "mcp__home_nodes__screen", input: { action: "screenshot" } }] } });
    emit({ type: "user", uuid: "shot-result", message: { role: "user", content: [{ type: "tool_result", tool_use_id: "shot", content: [png] }] } });
    emit({ type: "assistant", uuid: "reply", message: { id: "reply", content: [{ type: "text", text: "看到了。" }] } });
    emit({ type: "mira_completed" });
  }
  if (compaction) {
    events.length = 0;
    session.activeTurn = null;
    emit({ type: "mira_user", text: "继续发版" });
    emit({ type: "system", subtype: "status", status: "compacting" });
    emit({ type: "system", subtype: "compact_boundary", uuid: "boundary", compact_metadata: { trigger: "auto", pre_tokens: 167625, post_tokens: 5554, preserved_messages: { anchor_uuid: "summary" } } });
    emit({ type: "user", uuid: "summary", isSynthetic: true, message: { role: "user", content: [{ type: "text", text: "Summary:\n1. 推送 main 并发布新版本。" }] } });
    emit({ type: "assistant", uuid: "reply", message: { id: "reply", content: [{ type: "text", text: "继续处理。" }] } });
    emit({ type: "mira_completed" });
  }
  if (longHistory) {
    // Many completed turns, served in small transcript pages like the Server.
    events.length = 0;
    session.activeTurn = null;
    for (let i = 0; i < longHistory; i++) {
      emit({ type: "mira_user", text: `第 ${i + 1} 个问题` });
      emit({ type: "assistant", uuid: `long-${i}`, message: { id: `long-${i}`, content: [{ type: "text", text: `第 ${i + 1} 个回答\n\n${"较长的回答内容。".repeat(30)}` }] } });
      emit({ type: "mira_completed" });
    }
  }
  const pageRequests = [], timelineRequests = [], wrongEngineTimelineRequests = [], costRequests = [], imageRequests = [], siblingSummaryRequests = [];
  let holdHistory = false;
  const heldHistory = new Set();
  const timeline = () => ({
    engine, rootThreadId: questionThread, delta: false, partial: false, truncated: false,
    lanes: [{
      threadId: questionThread, parentThreadId: null, title: session.title, depth: 0,
      turns: [{ id: turnId, start: startedAt, end: Date.now() - 1000, open: !!session.activeTurn, status: session.activeTurn ? "running" : "completed" }],
      tools: events.filter(e => e.payload?.update?.sessionUpdate === "tool_call").map((e, i) => ({
        id: e.payload.update.toolCallId || `tool-${i}`, name: e.payload.update.title || "Tool",
        start: startedAt + (i + 1) * 1000, end: startedAt + (i + 1) * 1500, open: false, kind: "tool", seq: e.seq, turnId,
      })),
      messages: [{ at: startedAt, seq: 1, role: "user", preview: "请先让我选择，再继续。" }],
    }],
  });
  const siblingUpdatedAt = new Date(startedAt - 60_000).toISOString();
  const siblingSummary = (withUsage = false) => ({
    sessionId: siblingThread, threadId: siblingThread, engine, nodeId, runtimeNodeId: nodeId, sourceNodeId: nodeId, nodeAccountId: accountId,
    title: "Antigravity 历史对话", cwd: "/work", model: "gemini-4-neon", generation: 1, listRoot: true, childCount: 0, subagentCount: 0, hasSubagents: false,
    itemCount: 6, activeTurn: null, updatedAt: siblingUpdatedAt,
    activity: { state: "idle", turnId: null, generation: 1, itemCount: 6 },
    ...(withUsage ? {
      tokenUsage: { inputTokens: 45000, outputTokens: 4000, cachedInputTokens: 30000, status: "complete" },
      costEstimate: {
        currency: "USD", basis: "standard", pricingDate: "2026-12-06",
        pricingSource: "https://ai.google.dev/gemini-api/docs/pricing",
        status: "complete", amount: 0.14,
        breakdown: { input: 0.045, cached: 0.0045, write: 0, output: 0.0905 },
        models: ["gemini-4-neon"], pricedRequests: 1, unpricedRequests: 0, reasons: [],
      },
      tokenUsageSummary: {
        total: { inputTokens: 45000, outputTokens: 4000, cachedInputTokens: 30000, status: "complete" },
        self: { inputTokens: 45000, outputTokens: 4000, cachedInputTokens: 30000, status: "complete" },
        includesSubagents: false, subagentCount: 0, scope: "antigravity_session",
      },
    } : {}),
  });
  const agyCompletedUsage = () => {
    const costEstimate = {
      currency: "USD", basis: "standard", pricingDate: "2026-12-06",
      pricingSource: "https://ai.google.dev/gemini-api/docs/pricing",
      status: "complete", amount: 0.087,
      breakdown: { input: 0.03, cached: 0.003, write: 0, output: 0.054 },
      models: ["gemini-4-neon-xhigh"], pricedRequests: 1, unpricedRequests: 0, reasons: [],
      outputRate: { outputTokens: 3600, activeMs: 20000 },
    };
    const tokenUsage = { inputTokens: 30000, outputTokens: 3600, cachedInputTokens: 20000, status: "complete" };
    return {
      costEstimate,
      tokenUsage,
      tokenUsageSummary: { total: tokenUsage, self: tokenUsage, includesSubagents: false, subagentCount: 0, scope: "antigravity_session" },
    };
  };
  const summary = (withAgyUsage = false) => ({
    ...session, threadId: questionThread, engine, runtimeNodeId: nodeId, generation: 1, listRoot: true, childCount: 0,
    itemCount: events.length, updatedAt: sessionUpdatedAt,
    activity: { state: session.activeTurn ? "running" : "idle", turnId: session.activeTurn, generation: 1, itemCount: events.length },
    ...(withAgyUsage && engine === "antigravity" ? (session.activeTurn ? {
      costEstimate: { currency: "USD", basis: "standard", pricingDate: "2026-12-06", status: "unavailable", amount: null, reasons: [] },
      tokenUsage: { inputTokens: null, outputTokens: null, cachedInputTokens: null, status: "unavailable" },
      tokenUsageSummary: { total: { inputTokens: null, outputTokens: null, cachedInputTokens: null, status: "unavailable" }, self: { inputTokens: null, outputTokens: null, cachedInputTokens: null, status: "unavailable" }, includesSubagents: false, subagentCount: 0, scope: "antigravity_session" },
    } : agyCompletedUsage()) : {}),
  });
  const source = await fs.readFile(new URL("../node/internal/webassets/webassets.go", import.meta.url), "utf8");
  const csp = source.match(/const contentSecurityPolicy = "([^"]+)"/)[1];
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://localhost"), path = url.pathname;
    const json = (value, status = 200) => { res.writeHead(status, { "Content-Type": "application/json", "Cache-Control": "no-store" }); res.end(JSON.stringify(value)); };
    let raw = ""; for await (const chunk of req) raw += chunk;
    const body = raw ? JSON.parse(raw) : {};
    if (path === "/__test/state") return json({ answers, turns, activeTurn: session.activeTurn, held: !!heldAnswer, pageRequests, timelineRequests, wrongEngineTimelineRequests, costRequests, imageRequests, siblingSummaryRequests });
    if (path === "/__test/control") {
      if (body.action === "title") {
        session.autoTitleStatus = body.status;
        if (body.title) session.title = body.title;
      }
      if (body.action === "hold-history") holdHistory = true;
      if (body.action === "release-history") { holdHistory = false; for (const release of heldHistory) release(); heldHistory.clear(); }
      if (body.action === "append-history") emit({ type: "assistant", uuid: "new-saved", message: { id: "new-saved", content: [{ type: "text", text: "新保存的回复，缓存也应更新。" }] } });
      if (body.action === "fail") failAnswer = true;
      if (body.action === "hold") delayAnswer = true;
      if (body.action === "release") { delayAnswer = false; heldAnswer?.(); heldAnswer = null; }
      if (body.action === "poll") emit({ type: "system", subtype: "status", status: "waiting" });
      if (body.action === "steps") {
        const id = `steps-${events.length + 1}`;
        emit({ type: "acp", update: { sessionUpdate: "tool_call", toolCallId: id, title: "Run update_steps", rawInput: { steps: body.steps } } });
        emit({ type: "acp", update: { sessionUpdate: "tool_call_update", toolCallId: id, status: "completed", rawOutput: {} } });
      }
      if (body.action === "read-image") {
        const id = `img-${events.length + 1}`;
        emit({ type: "acp", update: { sessionUpdate: "tool_call", toolCallId: id, kind: "read", title: "File preview.png", rawInput: { Path: "/work/preview.png" } } });
        const imgSeq = events.length + 1;
        emit({ type: "acp", update: {
          sessionUpdate: "tool_call_update", toolCallId: id, status: "completed",
          rawOutput: "Showing binary file of type image/png",
          content: [
            { type: "content", content: { type: "text", text: "Showing binary file of type image/png" } },
            { type: "content", content: { type: "image", mimeType: "image/png", href: `/v1/${engine}/sessions/${questionThread}/image?seq=${imgSeq}&index=0` } },
          ],
        } });
      }
      if (body.action === "reply") {
        emit({ type: "acp", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: body.text || "已完成检查。" } } });
      }
      if (body.action === "question") emit({ type: "mira_question", questionId: `${questionId.slice(0, -1)}5`, questions: [questions[0]] });
      if (body.action === "legacy-permission") emit({ type: "question", questionId: "legacy-permission", method: "session/request_permission",
        params: { toolCall: { title: "Legacy read" }, options: [{ kind: "allow_once", optionId: "allow", name: "Allow" }] } });
      // No terminal event: reconciliation can clear the turn independently.
      if (body.action === "end") { session.activeTurn = null; session.persistence = "incomplete"; session.historyAcknowledgementRequired = true; }
      if (body.action === "complete") { session.activeTurn = null; emit({ type: "mira_completed" }); }
      return json({});
    }
    if (path === "/healthz") return json({ version: "test", adminConfigured: true });
    if (path === "/v1/admin/session") return json({ csrfToken: "fixture" });
    if (path === "/v1/nodes") return json({ data: [node] });
    if (path === `/v1/nodes/${nodeId}`) return json(node);
    if (path === "/v1/codex/threads") return json({ data: [], projects: [], paged: true });
    if (path.startsWith("/v1/codex/threads/")) {
      if (path.endsWith("/timeline")) wrongEngineTimelineRequests.push(path);
      return json({ error: "missing" }, 404);
    }
    if (path === `/v1/${engine}/sessions/${questionThread}/timeline`) {
      timelineRequests.push(path);
      return json(timeline());
    }
    if (path === `/v1/${engine}/conversations`) {
      const list = engine === "antigravity" ? [summary(true), siblingSummary(true)] : [summary()];
      return json({ data: list, projects: [{ key: JSON.stringify([nodeId, "/work"]), nodeId, cwd: "/work", count: list.length }], paged: true });
    }
    if (path === `/v1/${engine}/conversations/${questionThread}`) return json(summary(true));
    if (engine === "antigravity" && path === `/v1/${engine}/conversations/${siblingThread}`) {
      siblingSummaryRequests.push(path);
      return json(siblingSummary(true));
    }
    if (/^\/v1\/(claude|antigravity)\/conversations\//.test(path)) return json({ error: "missing" }, 404);
    if (path.includes("/runtimes/")) return json(path.endsWith("describe") ? { models: [{ value: "opus", displayName: "Claude" }] } : { status: "ready" });
    if (path.endsWith("/events")) {
      if (holdHistory) await new Promise(resolve => { heldHistory.add(resolve); res.once("close", () => { heldHistory.delete(resolve); resolve(); }); });
      const before = Number(url.searchParams.get("before")), after = Number(url.searchParams.get("after"));
      if (longHistory && url.searchParams.get("view") === "transcript") {
        pageRequests.push(before);
        const older = events.filter(e => !before || e.seq < before), data = older.slice(-30);
        return json({ data, cursor: events.at(-1)?.seq || 0, earliest: data[0]?.seq || 0, hasMore: data.length > 0, more: older.length > data.length, session });
      }
      const data = events.filter(e => e.seq > after && (!before || e.seq < before));
      if (images && url.searchParams.get("images") === "lazy") {
        const projected = data.map(row => JSON.parse(JSON.stringify(row, (key, value) =>
          key === "source" && value?.type === "base64"
            ? { type: "mira_image", href: `/v1/claude/sessions/${questionThread}/image?source=events&seq=${row.seq}&index=0` }
            : value)));
        return json({ data: projected, cursor: events.at(-1)?.seq || 0, earliest: data[0]?.seq || 0, hasMore: false, session });
      }
      return json({ data, cursor: events.at(-1)?.seq || 0, earliest: data[0]?.seq || 0, hasMore: false, session });
    }
    if (path.endsWith("/answer")) {
      answers.push(body);
      if (failAnswer) { failAnswer = false; return json({ error: "测试连接失败" }, 503); }
      if (delayAnswer) await new Promise(resolve => { heldAnswer = resolve; });
      if (!session.activeTurn) return json({ error: "No active question" }, 409);
      emit({ type: "mira_answer", questionId: body.questionId, answers: body.answers });
      return json({ accepted: true });
    }
    if (path.endsWith("/turns")) {
      if (session.historyAcknowledgementRequired && !body.continueAcknowledgedHistory) return json({ error: "History acknowledgement required" }, 409);
      if (body.continueAcknowledgedHistory) session.historyAcknowledgementRequired = false;
      turns.push(body); session.activeTurn = body.requestId;
      // The Server records the prompt as a durable mira_user event (long-history fixture only).
      if (longHistory) emit({ type: "mira_user", text: body.text });
      return json({ turnId: body.requestId });
    }
    if (path.endsWith("/image")) {
      imageRequests.push(url.search);
      return json({ url: `data:image/png;base64,${fixturePng}` });
    }
    if (path.endsWith("/costs")) {
      costRequests.push(path + url.search);
      if (engine === "antigravity" && !session.activeTurn) {
        const costEstimate = {
          currency: "USD", basis: "standard", pricingDate: "2026-12-06",
          pricingSource: "https://ai.google.dev/gemini-api/docs/pricing",
          status: "complete", amount: 0.087,
          breakdown: { input: 0.03, cached: 0.003, write: 0, output: 0.054 },
          models: ["gemini-4-neon-xhigh"], pricedRequests: 1, unpricedRequests: 0, reasons: [],
          outputRate: { outputTokens: 3600, activeMs: 20000 },
        };
        const tokenUsage = { inputTokens: 30000, outputTokens: 3600, cachedInputTokens: 20000, status: "complete" };
        return json({
          generation: 1,
          turnCostEstimates: { [turnId]: costEstimate },
          turnTimings: { [turnId]: { elapsedMs: 30000, completedAt: new Date(startedAt + 30000).toISOString() } },
          costEstimate,
          tokenUsage,
          tokenUsageSummary: { total: tokenUsage, self: tokenUsage, includesSubagents: false, scope: "antigravity_session" },
        });
      }
      return json({ generation: 1, turnCostEstimates: {} });
    }
    if (path.startsWith("/v1/")) return json({ data: [] });
    try {
      if (cacheHistory && path === "/__test/portrait") {
        res.writeHead(200, { "Content-Type": "text/html" });
        return res.end(`<iframe style="width:390px;height:844px;border:0" src="/?thread=${questionThread}&cacheTest=1"></iframe>`);
      }
      const resource = path === "/" ? "index.html" : path.slice(1);
      if (resource.includes("..")) throw Error("Invalid path");
      const file = path === "/__test/cache-scenarios.mjs" ? new URL("./claude_cache_scenarios.mjs", import.meta.url)
        : path === "/__test/scenarios.mjs" ? new URL("./claude_questions_scenarios.mjs", import.meta.url)
        : new URL(resource.startsWith("vendor/") ? `../node/internal/webassets/web/${resource}` : `../server/public/${resource}`, import.meta.url);
      res.writeHead(200, { "Content-Type": resource.endsWith(".css") ? "text/css" : /\.(js|mjs)$/.test(resource) ? "text/javascript" : "text/html",
        // The optional same-origin frame gives camoufoxctl a narrow viewport;
        // the normal question suite still validates the production CSP.
        "Content-Security-Policy": cacheHistory ? csp.replace("frame-ancestors 'none'", "frame-ancestors 'self'") : csp, "Cache-Control": "no-store" });
      let content = await fs.readFile(file);
      if (resource === "index.html" && url.searchParams.has("cacheTest")) content = content.toString().replace("</body>", '<script type="module" src="/__test/cache-scenarios.mjs"></script></body>');
      res.end(content);
    } catch { res.end(); }
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  return { origin: `http://127.0.0.1:${server.address().port}`, close: () => new Promise(resolve => server.close(resolve)) };
}
if (process.argv[1] === fileURLToPath(import.meta.url)) console.log((await startQuestionFixture({ cacheHistory: process.argv.includes("--cache"), engine: process.argv.includes("--antigravity") ? "antigravity" : "claude" })).origin);
