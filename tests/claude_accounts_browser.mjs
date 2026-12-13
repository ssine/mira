import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
const { chromium } = await import(process.argv[2] ?? "playwright");
const origin = process.env.MIRA_SERVER_URL ?? "http://127.0.0.1:8787";
const nodeId = randomUUID(), ids = [randomUUID(), randomUUID(), randomUUID()];
const account = (id, name, provider, authType = "api_key", email = "") => ({ engine: "claude", nodeAccountId: id, accountId: id, nodeId, name,
  enabled: true, configured: true, provider, authType, email, reportedAppServer: { status: "ready", provider: {
    id: provider, baseUrl: "https://api.example.test", region: "us-east-1", model: provider === "bedrock" ? "anthropic.claude-example" : "claude-example",
    ...(provider === "anthropic" ? { effort: "xhigh" } : {}) } } });
const node = { nodeId, hostname: "WSL fixture", platform: "linux", status: "online", approvalStatus: "approved",
  capabilities: { appServer: true, codexAccountsV1: true, claudeRuntimeV1: true, claudeAccountsV1: true, claudeSessionCacheV1: true, claudeSteerV1: true, accountEgressV1: true },
  desiredAppServer: { defaultCwd: "/work" }, reportedAppServer: { status: "stopped" }, codexAccounts: [],
  claudeAccounts: [account(ids[0], "Messages account", "anthropic"), account(ids[1], "AWS account", "bedrock"), account(ids[2], "Max subscription", "anthropic", "subscription", "person@example.test")] };
const codexId = randomUUID();
node.codexAccounts = [{ nodeAccountId: codexId, name: "Messages account", enabled: true, isDefault: true, reportedAppServer: {status:"stopped"} }];
const calls = [], sessions = [];
const record = (session, payload) => { const events = session.events ||= []; events.push({ seq: events.length + 1, turnId: session.activeTurn, payload }); };
let cacheBytes = 4 * 1024 ** 3;
const summary = s => ({ ...s, threadId:s.sessionId, engine:"claude", runtimeNodeId:s.nodeId, generation:1, itemCount:1, listRoot:true, childCount:0,
 updatedAt: new Date().toISOString(), activity:{state:s.activeTurn?"running":"idle",turnId:s.activeTurn || s.lastTurn,generation:1,itemCount:1,
 ...(s.activeTurn ? {costEstimate:{amount:.12,status:"complete",basis:"claude_sdk",running:true,note:"运行中估算"}} : {})}, costEstimate:{amount:.4,status:"complete",basis:"claude_sdk"} });
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1200, height: 900 }, bypassCSP: true });
  await context.route(/\/v1\/nodes(?:\?.*)?$/, route => route.fulfill({ json: { data: [node] } }));
  await context.route(`**/v1/nodes/${nodeId}`, route => route.fulfill({ json: node }));
  await context.route("**/v1/codex/threads?*", route => route.fulfill({ json: { data:[],projects:[],paged:true } }));
  await context.route("**/v1/codex/threads/*?*", route => route.fulfill({status:404,json:{error:"missing"}}));
  await context.route("**/v1/accounts/**", route => {
    const req = route.request(), path = new URL(req.url()).pathname;
    calls.push({ path, body: req.postData() ? req.postDataJSON() : null, query: "" });
    return route.fulfill({ json: { configured: req.method() !== "DELETE" } });
  });
  await context.route("**/v1/claude/**", route => {
    const req = route.request(), path = new URL(req.url()).pathname, body = req.postData() ? req.postDataJSON() : null;
    calls.push({ path, body, query: new URL(req.url()).search });
    if (path.endsWith("cost-history")) {
      const at = Date.parse("2026-09-30T00:00:00Z"), date = "2026-09-30";
      return route.fulfill({json:{basis:"claude_sdk",estimate:{amount:.4,status:"complete"},from:at,to:at+3600000,
        days:[{date,at,end:at+86400000,amount:.4,status:"complete"}],
        points:[{date,at:at+600000,amount:.1,turnCount:1},{date,at:at+1200000,amount:.3,turnCount:1}]}});
    }
    if (path === "/v1/claude/conversations") return route.fulfill({json:{data:sessions.map(summary),paged:true,projects:sessions.length?[{key:JSON.stringify([nodeId,"/work"]),nodeId,cwd:"/work",count:sessions.length}]:[]}});
    if (path.startsWith("/v1/claude/conversations/")) return route.fulfill({json:summary(sessions.find(s=>s.sessionId===path.split("/")[4]))});
    if (path.endsWith("/login") && req.method() === "POST") return route.fulfill({ json: { sessionId: "fixture-session", status: "pending", verificationUrl: "https://claude.com/cai/oauth/authorize?code=true" } });
    if (path.endsWith("/login") && req.method() === "GET") return route.fulfill({ json: { sessionId: "fixture-session", status: "pending" } });
    if (path.endsWith("/login/complete")) return route.fulfill({ json: { sessionId: "fixture-session", status: "completed" } });
    if (path.endsWith("/login/cancel")) return route.fulfill({ json: { sessionId: "fixture-session", status: "cancelled" } });
    if (path.includes("/accounts/")) return route.fulfill({ json: { configured: true } });
    if (path.endsWith("/cache-status") || path.endsWith("/cache-configure")) {
      if (path.endsWith("/cache-configure")) cacheBytes = body.maxBytes;
      return route.fulfill({ json: { maxBytes: cacheBytes, usedBytes: 0, entries: 0, cleanupPending: false } });
    }
    if (path.includes("/runtimes/")) return route.fulfill({ json: path.endsWith("describe") ? { models: [{ value: "opus[1m]", resolvedModel: "claude-example", displayName: "Claude", supportedEffortLevels: ["low", "high", "xhigh"] }] } : { status: "ready" } });
    if (path === "/v1/claude/sessions") {
      if (req.method() === "POST") { const session = { ...body, sessionId: randomUUID(), persistence: "saved", activeTurn: null }; sessions.push(session); return route.fulfill({ json: session }); }
      return route.fulfill({ json: { data: sessions, nextOffset: null } });
    }
    const session = sessions.find(s => s.sessionId === path.split("/")[4]);
    if (path.endsWith("/turns")) { session.nodeAccountId = body.nodeAccountId; session.model = body.model; session.activeTurn = session.lastTurn = randomUUID(); return route.fulfill({ json: { turnId: session.activeTurn } }); }
    if (path.endsWith("/steer")) {
      // A turn that finished before the steer arrived rejects it; the Web sends it as the next turn.
      if (body.text === "Too late") { session.activeTurn = null; return route.fulfill({ status: 409, json: { error: "finished", code: "turn_not_steerable" } }); }
      record(session, { type: "mira_steer", steerId: body.requestId, text: body.text, attachments: [] });
      record(session, { type: "command_lifecycle", command_uuid: body.requestId, state: "queued" });
      return route.fulfill({ json: { accepted: true, turnId: body.expectedTurnId } });
    }
    if (path.endsWith("/costs")) return route.fulfill({json:{generation:1,turnCostEstimates:{[session.lastTurn]:{amount:.4,status:"complete",basis:"claude_sdk"}}}});
    if (path.endsWith("/children")) return route.fulfill({ json: { data: [] } });
    if (path.endsWith("/events")) {
      const after = Number(new URL(req.url()).searchParams.get("after") || 0), events = session.events || [];
      return route.fulfill({ json: { data: events.filter(e => e.seq > after), cursor: events.at(-1)?.seq || 0, earliest: events.length ? 1 : 0, session, hasMore: false } });
    }
    return route.fulfill({ json: session });
  });
  const page = await context.newPage(), errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(12000);
  await context.addInitScript(() => { try { localStorage.setItem("mira.usage", "show"); } catch { /* sandbox */ } });
  await page.goto(origin);
  await page.locator("#password").fill(process.env.MIRA_TEST_ADMIN_PASSWORD ?? "mira-local-admin-password");
  await page.locator("#loginForm button[type=submit]").click();
  await page.locator("#dashboardView:not(.hidden)").waitFor();
  await page.locator(`[data-action="workspace"][data-id="${nodeId}"]`).click();
  await page.locator("#claudeCacheSave:not([disabled])").waitFor();
  assert.equal(await page.locator("#claudeCacheLimit").inputValue(), "4");
  await page.locator("#claudeCacheLimit").fill("1.5");
  await page.locator("#claudeCacheSave").click();
  await page.waitForFunction(() => document.querySelector("#claudeCacheStatus").textContent.includes("已用"));
  assert.equal(cacheBytes, 1.5 * 1024 ** 3);
  await page.locator("#claudeCacheLimit").fill("0");
  await page.locator("#claudeCacheSave").click();
  await page.waitForFunction(() => document.querySelector("#claudeCacheStatus").textContent.includes("已关闭"));
  await page.locator("#workspaceBack").click();
  await page.locator(".codex-account-row").filter({ hasText: "AWS account" }).click();
  const dialog = page.locator("#codexAccountDialog");
  assert.equal(await dialog.locator("[name=engine]").inputValue(), "claude");
  assert.equal(await dialog.locator("[data-account-login]").isVisible(), false);
  assert.equal(await dialog.locator("[name=planPeriodEndsOn]").isVisible(), false, "API accounts have no plan period");
  assert.equal(await dialog.locator("[name=claudeEffort]").inputValue(), "");
  await dialog.locator("[name=claudeEffort]").selectOption("high");
  await dialog.locator("[name=apiKey]").fill("synthetic-claude-browser-secret");
  assert.equal(await dialog.locator("[data-account-egress]").isVisible(), true);
  await dialog.locator("[data-account-egress] summary").click();
  await dialog.locator("[name=egressEnabled]").locator("..").click();
  await dialog.locator("[name=egressServer]").fill("proxy.example.test");
  await dialog.locator("[name=egressPort]").fill("8022");
  await dialog.locator("[name=egressUsername]").fill("proxy-user");
  await dialog.locator("[name=egressPassword]").fill("proxy-secret");
  await dialog.locator("button[type=submit]").click();
  await dialog.getByText("Claude 账号已保存，可在对话的账号列表中选择使用。", { exact: true }).waitFor();
  assert.equal(calls.find(c => c.path.endsWith("/configure")).body.apiKey, "synthetic-claude-browser-secret");
  assert.equal(calls.find(c => c.path.endsWith("/configure")).body.provider.effort, "high");
  const egressCall = calls.find(c => c.path === `/v1/accounts/claude/${ids[1]}/egress`);
  assert.deepEqual(egressCall.body, { type: "socks5", server: "proxy.example.test", port: 8022, username: "proxy-user", password: "proxy-secret", profile: "claude" });
  assert.equal(await dialog.locator("[name=apiKey]").inputValue(), "");
  assert.equal(await page.evaluate(() => JSON.stringify(localStorage).includes("synthetic-claude-browser-secret")), false);
  await dialog.locator("[data-account-close]").click();
  await page.locator("[data-accounts-new]").click();
  assert.equal(await dialog.locator("[name=engine]").inputValue(), "codex");
  assert.equal(await dialog.locator("[name=egressProfile]").inputValue(), "openai", "new ChatGPT accounts default to the OpenAI route profile");
  await dialog.locator("[data-account-close]").click();
  await page.locator(".codex-account-row").filter({ hasText: "Max subscription" }).click();
  assert.equal(await dialog.locator("[name=mode]").inputValue(), "subscription");
  assert.equal(await dialog.locator("[name=apiKey]").isVisible(), false);
  assert.equal(await dialog.locator("[name=loginEmail]").isVisible(), true);
  await dialog.locator("[name=planPeriodEndsOn]").fill("2026-12-08");
  await dialog.locator("button[type=submit]").click();
  await dialog.getByText("账号配置已保存。点击「登录 Claude.ai」完成官方 OAuth 登录。", { exact: true }).waitFor();
  assert.deepEqual(calls.find(c => c.path === `/v1/claude/accounts/${ids[2]}`).body, { name: "Max subscription", planPeriodEndsOn: "2026-12-08" });
  await dialog.locator("[data-account-login]").click();
  await dialog.locator(".account-login-code input").waitFor();
  assert.equal(calls.some(c => c.path === `/v1/claude/runtimes/${nodeId}/prepare`), true);
  assert.equal(calls.find(c => c.path === `/v1/claude/accounts/${ids[2]}/login`).body.email, "person@example.test");
  await dialog.locator(".account-login-code input").fill("code#state");
  await dialog.locator(".account-login-code button").click();
  await dialog.getByText("Claude 登录完成", { exact: true }).waitFor();
  assert.equal(calls.find(c => c.path === `/v1/claude/accounts/${ids[2]}/login/complete`).body.code, "code#state");
  await dialog.locator("[data-account-close]").click();
  await page.locator("#globalAgent").click();
  const view = page.locator("#agentView");
  assert.equal(await page.locator("#claudeView").count(), 0);
  await view.locator("#conversationAccount").selectOption(ids[1]);
  await view.locator("#conversationInput").fill("Remember this account");
  await view.locator("#conversationSend").click();
  await page.waitForFunction(() => document.querySelector("#conversationInput").value === "");
  await page.waitForFunction(() => document.querySelector("#conversationAccount").disabled);
  assert.equal(calls.find(c => c.path === "/v1/claude/sessions" && c.body).body.nodeAccountId, ids[1]);
  assert.equal(calls.find(c => c.path.endsWith("/turns")).body.nodeAccountId, ids[1]);
  assert.equal(await view.locator(`#conversationAccount option[value="${codexId}"]`).count(),0,"existing Claude session offers same-engine accounts only");
  await page.reload();
  await page.waitForFunction(() => document.querySelector("#conversationTitle").textContent === "Remember this account");
  assert.equal(await view.locator("#conversationAccount").inputValue(), ids[1]);
  await view.locator("#conversationStatus:not(.hidden)").waitFor();
  assert.match(await view.locator("#conversationActivityText").textContent(), /^Claude /);
  await page.waitForFunction(() => document.querySelector("#conversationActivityCost").textContent === "本轮约 $0.12");
  assert.equal(await view.locator("#conversationComposer #claudeReconcile").count(), 0);
  assert.equal(await view.locator(`[data-thread-activity="${sessions[0].sessionId}"]`).getAttribute("title"), "Claude 正在运行");
  await view.locator("#conversationDetailsToggle").click();
  await view.locator("#conversationDetails #claudeReconcile").waitFor({ state: "visible" });
  const emit = payload => record(sessions[0], payload);
  const group = view.locator("#conversationTrace > .tool-group");
  emit({ type: "stream_event", event: { type: "message_start", message: { id: "live-tool" } } });
  emit({ type: "assistant", uuid: "thinking", message: { id: "live-tool", content: [{ type: "thinking", thinking: "Consider the question" }] } });
  await group.locator(".tool-group-total").filter({ hasText: /^思考$/ }).waitFor();
  assert.equal(await group.locator(".tool-group-latest").textContent(), "Consider the question");
  assert.equal(await group.locator(".tool-group-items > *").count(), 0, "folded thoughts have no child DOM");
  await group.locator(".tool-group-summary").click();
  await group.locator(".trace-card.reasoning").waitFor();
  await page.evaluate(() => { window.miraFirstThought = document.querySelector("#conversationTrace .trace-card.reasoning"); });
  emit({ type: "assistant", uuid: "run", message: { id: "live-tool", content: [{ type: "tool_use", id: "run-tests", name: "Bash", input: { command: "go test ./..." } }] } });
  emit({ type: "stream_event", event: { type: "message_stop" } });
  await group.locator(".tool-group-latest").filter({ hasText: "正在执行 go test ./..." }).waitFor();
  emit({ type: "user", uuid: "ran", message: { content: [{ type: "tool_result", tool_use_id: "run-tests", content: "ok" }] } });
  await group.locator(".tool-group-latest").filter({ hasText: "已执行 go test ./..." }).waitFor();
  emit({ type: "stream_event", event: { type: "message_start", message: { id: "live-reply" } } });
  emit({ type: "assistant", uuid: "thinking-2", message: { id: "live-reply", content: [{ type: "thinking", thinking: "Check the output" }] } });
  await page.waitForFunction(() => document.querySelectorAll("#conversationTrace .tool-group .trace-card.reasoning").length === 2);
  assert.deepEqual([await group.count(), await group.locator(".tool-group-total").textContent()],
    [1, "工具调用 · 1 次"], "thinking and tool calls between replies share one group");
  assert.notEqual(await group.getAttribute("open"), null, "polls preserve the user's expanded group");
  emit({ type: "stream_event", event: { type: "content_block_delta", index: 1, delta: { type: "text_delta", text: "One live answer" } } });
  await view.locator("#conversationTrace .trace-card.assistant").filter({ hasText: "One live answer" }).waitFor();
  emit({ type: "assistant", uuid: "answer", timestamp: "2026-09-30T01:02:03.456Z", message: { id: "live-reply", content: [{ type: "text", text: "One live answer" }] } });
  emit({ type: "stream_event", event: { type: "message_stop" } });
  const running = sessions[0].activeTurn;
  assert.equal(calls.some(c => c.path.endsWith("/costs") && c.query.includes(running)), false, "the summary prices a running turn");
  emit({ type: "result", duration_ms: 100 });
  sessions[0].activeTurn = null;
  await page.waitForFunction(() => !document.querySelector("#conversationAccount").disabled);
  assert.equal(await view.locator("#conversationTrace .trace-card.assistant").count(), 1, "the final reply replaces streamed prose without requiring a reload");
  assert.equal(await page.evaluate(() => window.miraFirstThought === document.querySelector("#conversationTrace .trace-card.reasoning")), true,
    "polls update changed cards instead of rebuilding the transcript");
  const clock = view.locator("#conversationTrace .trace-card.assistant .trace-completed");
  assert.equal(await clock.isVisible(), true, "Claude messages retain their native record time");
  assert.match(await clock.textContent(), /\d{2}:\d{2}:\d{2}/);
  assert.equal(await clock.getAttribute("title"), "消息记录时间");
  await page.waitForFunction(() => /0\.40/.test(document.querySelector("#conversationTrace .trace-card.assistant .trace-cost").textContent));
  assert.equal(await view.locator("#conversationActivityCost").isVisible(), false);
  await view.locator("#claudeReconcile").waitFor({ state: "hidden" });
  await view.locator("#conversationDetailsClose").click();
  await view.locator("#conversationAccount").selectOption(ids[0]);
  await view.locator("#conversationInput").fill("Switch the idle conversation");
  await view.locator("#conversationSend").click();
  await page.waitForFunction(() => document.querySelector("#conversationInput").value === "");
  assert.equal(calls.filter(c => c.path.endsWith("/turns")).at(-1).body.nodeAccountId, ids[0]);
  // Enter adds a message to the running turn, as with Codex.
  const steered = sessions[0].activeTurn;
  await page.waitForFunction(() => document.querySelector("#conversationSend").classList.contains("hidden"));
  await view.locator("#conversationInput").fill("Add this note");
  await view.locator("#conversationInput").press("Enter");
  await page.waitForFunction(() => document.querySelector("#conversationInput").value === "");
  const steer = calls.find(c => c.path.endsWith("/steer")).body;
  assert.deepEqual([steer.expectedTurnId, steer.text], [steered, "Add this note"]);
  assert.equal(calls.filter(c => c.path.endsWith("/turns")).length, 2, "a steer does not start another turn");
  const note = view.locator("#conversationTrace .trace-card.user").filter({ hasText: "Add this note" });
  await note.locator(".trace-steer-state").filter({ hasText: "等待加入本轮" }).waitFor();
  emit({ type: "command_lifecycle", command_uuid: steer.requestId, state: "started" });
  await note.locator(".trace-steer-state").waitFor({ state: "hidden" });
  assert.equal(await note.getAttribute("data-steer-state"), null);
  await view.locator("#conversationInput").fill("Too late");
  await view.locator("#conversationInput").press("Enter");
  await page.waitForFunction(() => document.querySelector("#conversationInput").value === "");
  const late = calls.filter(c => c.path.endsWith("/turns")).at(-1).body;
  assert.deepEqual([late.text, late.attachments], ["Too late", []], "a finished turn takes the message as the next turn");
  assert.notEqual(sessions[0].activeTurn, steered);
  assert.equal(await view.locator('.sidebar-account-row[data-account-engine="codex"]').count(),1);
  assert.equal(await view.locator('.sidebar-account-row[data-account-engine="claude"]').count(),3);
  const awsRow = view.locator('.sidebar-account-row[data-account-engine="claude"]').filter({hasText:"AWS account"});
  assert.equal(await awsRow.isVisible(), false, "accounts outside the recent conversations stay folded");
  await view.locator("[data-account-more]").click();
  await awsRow.click();
  const curve = view.locator("#agentAccountDetails .spend-line");
  await curve.waitFor();
  assert.equal((await curve.getAttribute("d")).match(/L/g).length, 3, "each same-hour turn contributes a separate curve point");
  await page.evaluate(() => document.querySelector("#agentAccountDetails").hidePopover());
  await view.locator("#agentNewThread").click();
  assert.equal(await view.locator(`#conversationAccount option[value="${codexId}"]`).count(),1,"new sessions can select Codex again");
  await view.locator("#conversationAccount").selectOption(ids[0]);
  await page.waitForFunction(() => document.querySelector("#conversationEffortLabel").textContent === "思考 · 很高");
  assert.equal(await view.locator("#conversationModelLabel").textContent(), "Claude", "the account model ID uses its SDK alias capabilities");
  await view.locator("#conversationModelSelect").click();
  assert.equal(await view.locator('#conversationModelMenu [data-model-choice="opus"]').count(), 1, "the CLI receives the base alias without the 1M capability suffix");
  assert.equal(await view.locator('#conversationModelMenu [data-model-choice="opus[1m]"]').count(), 0);
  await page.keyboard.press("Escape");
  await view.locator("#conversationInput").fill("Use the account default effort");
  await view.locator("#conversationSend").click();
  await page.waitForFunction(() => document.querySelector("#conversationInput").value === "");
  const defaultTurn = calls.filter(c => c.path.endsWith("/turns")).at(-1).body;
  assert.deepEqual([defaultTurn.nodeAccountId, defaultTurn.model, defaultTurn.effort], [ids[0], "claude-example", "xhigh"]);
  assert.deepEqual(errors, []);
  console.log("PASS: shared Claude account management, secret clearing, provider models, binding reload and idle account switch");
} finally { await browser.close(); }
