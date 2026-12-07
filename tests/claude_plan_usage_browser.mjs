import assert from "node:assert/strict";
import { accountOverviewFixture } from "./account_overview_fixtures.mjs";
// Claude.ai subscription rows show plan windows like Codex quota; API-key
// Claude accounts keep their SDK cost estimate. Account RPCs are simulated.
const { chromium } = await import(process.argv[2] ?? "playwright");
const origin = process.env.MIRA_SERVER_URL ?? "http://127.0.0.1:8787";
const { nodes, threads, history } = accountOverviewFixture();
const subscriptionId = "30000000-0000-4000-8000-000000000001", apiId = "30000000-0000-4000-8000-000000000002";
const claude = (nodeAccountId, name, authType) => ({ engine: "claude", nodeAccountId, accountId: nodeAccountId, nodeId: nodes[0].nodeId, name, enabled: true,
  configured: true, provider: "anthropic", credentialRevision: 2, authType, email: "", desiredAppServer: {}, reportedAppServer: { provider: { id: "anthropic", model: "opus" }, status: "ready" } });
nodes[0].capabilities.claudeAccountsV1 = true;
nodes[0].claudeAccounts = [claude(subscriptionId, "Max", "subscription"), claude(apiId, "Gateway", "api_key")];
const googleId = "50000000-0000-4000-8000-000000000001";
nodes[0].antigravityAccounts = [{ ...claude(googleId, "Google", "google"), engine: "antigravity", provider: "google" }];
nodes[0].capabilities.antigravityUsageV1 = true;
const googleWindows = [
  ["gemini-weekly", "Gemini Models", "weekly", 12.5], ["gemini-5h", "Gemini Models", "5h", 0],
  ["3p-weekly", "Claude and GPT models", "weekly", 100], ["3p-5h", "Claude and GPT models", "5h", 80],
].map(([id, group, window, remaining]) => ({ id, group, window, remaining, resetsAt: null }));
// The same account on another online Node that sorts first but cannot be read.
const unreadableId = "20000000-0000-4000-8000-000000000001";
nodes[1].status = "online"; nodes[1].capabilities.claudeAccountsV1 = true;
nodes[1].claudeAccounts = [{ ...claude(unreadableId, "Max", "subscription"), nodeId: nodes[1].nodeId }];
const reset = Date.now() + 3 * 3600_000, weekly = Date.now() + 4 * 86400_000;
let usageCalls = [], failUsage = false, sevenDay = 4;
const subscribedAt = Date.now() - 2 * 86400_000;
const browser = await chromium.launch({ headless: true, ...(process.env.MIRA_BROWSER_EXECUTABLE ? { executablePath: process.env.MIRA_BROWSER_EXECUTABLE } : {}) });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, timezoneId: "Asia/Shanghai" });
  await context.route(/\/v1\/nodes(?:\?|$)/, route => route.fulfill({ json: { data: nodes } }));
  for (const node of nodes) await context.route(`**/v1/nodes/${node.nodeId}`, route => route.fulfill({ json: node }));
  await context.route("**/v1/codex/accounts/cost-history?*", route => route.fulfill({ json: history(new URL(route.request().url()).searchParams.get("range")) }));
  await context.route("**/v1/claude/accounts/cost-history?*", route => route.fulfill({ json: history(new URL(route.request().url()).searchParams.get("range")) }));
  await context.route(/\/v1\/claude\/accounts\/[^/]+\/usage(?:\?|$)/, route => {
    const url = new URL(route.request().url());
    usageCalls.push({ id: url.pathname.split("/")[4], refresh: url.searchParams.get("refresh") });
    if (url.pathname.includes(unreadableId)) return route.fulfill({ json: { nodeAccountId: unreadableId, observedAt: Date.now() - 3600_000, stale: true,
      message: "Claude runtime is not ready", usage: { subscriptionType: "max", available: true, sevenDay: { utilization: 50, resetsAt: weekly } } } });
    if (failUsage) return route.fulfill({ status: 409, json: { error: "Claude account Node is offline", code: "claude_session" } });
    return route.fulfill({ json: { nodeAccountId: subscriptionId, observedAt: Date.now(), stale: false, usage: {
      subscriptionType: "max", available: true, fiveHour: { utilization: 12.5, resetsAt: reset }, sevenDay: { utilization: sevenDay, resetsAt: weekly },
      models: [{ name: "Fable", utilization: 0, resetsAt: weekly }], extra: { enabled: false }, subscribedAt } } });
  });
  await context.route(`**/v1/antigravity/accounts/${googleId}/usage`, route => route.fulfill({ json: {
    usage: { available: true, windows: googleWindows }, stale: false, observedAt: Date.now(),
  } }));
  const googleRanges = [];
  await context.route(`**/v1/antigravity/accounts/${googleId}/usage-history?*`, route => {
    const query = new URL(route.request().url()).searchParams, id = query.get("window"), range = query.get("range");
    googleRanges.push([id, range]);
    const to = Date.now(), window = googleWindows.find(item => item.id === id);
    const day = 86400_000, hour = day / 24;
    const from = to - { "24h": day, "7d": 7 * day, "30d": 30 * day }[range];
    const resetsAt = { "gemini-weekly": to + 3.5 * day, "gemini-5h": to + hour, "3p-weekly": to + 3.5 * day }[id] ?? null;
    return route.fulfill({ json: { from, to, window: id,
      windows: Object.fromEntries(googleWindows.map(item => [item.id, item])),
      points: [{ at: to - hour, remaining: window.remaining, resetsAt }, { at: to, remaining: window.remaining, resetsAt }] } });
  });
  const historyCalls = [];
  await context.route(/\/v1\/claude\/accounts\/[^/]+\/usage-history/, route => {
    const url = new URL(route.request().url()), range = url.searchParams.get("range"), to = Date.now();
    historyCalls.push({ id: url.pathname.split("/")[4], range });
    const from = to - { "24h": 86400_000, "7d": 7 * 86400_000, "30d": 30 * 86400_000 }[range];
    const points = Array.from({ length: 289 }, (_, i) => ({ at: to - 86400_000 + i * 300_000, status: i === 100 ? "error" : "ok",
      remaining: i === 100 ? null : 100 - i * 0.014, session: 90, resetsAt: weekly }));
    return route.fulfill({ json: { nodeAccountId: subscriptionId, range, from, to, intervalMs: 300_000, points } });
  });
  const claudeThreads = [{ threadId: subscriptionId.replace(/^3/, "4"), sessionId: subscriptionId.replace(/^3/, "4"), engine: "claude", title: "Claude plan",
    cwd: "/work", runtimeNodeId: nodes[0].nodeId, nodeAccountId: subscriptionId, updatedAt: new Date().toISOString(), generation: 1, itemCount: 0 }];
  await context.route("**/v1/claude/conversations?*", route => route.fulfill({ json: { data: claudeThreads, paged: true, projects: [] } }));
  await context.route("**/v1/codex/threads?*", route => route.fulfill({ json: { data: threads } }));
  for (const thread of threads) {
    await context.route(`**/v1/codex/threads/${thread.threadId}?*`, route => route.fulfill({ json: thread }));
    await context.route(`**/v1/codex/threads/${thread.threadId}/transcript?*`, route => route.fulfill({ json: { generation: 1, itemCount: 0, trace: [] } }));
  }
  const page = await context.newPage(), errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(origin);
  await page.locator("#password").fill(process.env.MIRA_TEST_ADMIN_PASSWORD ?? "mira-local-admin-password");
  await page.locator('#loginForm button[type="submit"]').click();
  await page.locator("#dashboardView:not(.hidden)").waitFor();
  await page.goto(`${origin}/?thread=${threads[0].threadId}`);
  const rows = page.locator(".sidebar-account-row");
  await rows.first().waitFor({ state: "attached" });
  if (await page.locator("[data-account-more]").isVisible()) await page.locator("[data-account-more]").click();
  const row = rows.filter({ hasText: /^Claude · Max/ });
  await page.waitForFunction(() => [...document.querySelectorAll(".sidebar-account-row")].some(row => row.textContent === "Claude · Max剩余 5h 87.5% · 周 96%"));
  assert.match(await row.getAttribute("title"), /5 小时 .*重置；本周 · 全部模型 .*重置；本周 · Fable/);
  await page.waitForFunction(() => /7 天/.test([...document.querySelectorAll(".sidebar-account-row")].find(row => row.textContent.startsWith("Claude · Gateway"))?.textContent ?? ""));
  assert.deepEqual([...new Set(usageCalls.map(call => call.id))].sort(), [unreadableId, subscriptionId], "API-key Claude accounts never request plan usage");

  await row.click();
  const usage = page.locator("[data-account-plan-usage]");
  await usage.locator(".account-plan-row").first().waitFor();
  assert.deepEqual(await usage.locator(".account-plan-row > div").allTextContents(), ["5 小时剩余 87.5%", "本周 · 全部模型剩余 96%", "本周 · Fable剩余 100%"]);
  const period = usage.locator(".account-plan-period");
  assert.match(await period.textContent(), /^本期结束约 (?:\d{4}\/)?\d\d\/\d\d \d\d:\d\d · 还剩 (?:2[5-9]|30) 天$/, "Claude period ends are marked as estimates");
  assert.match(await period.locator(".account-period").getAttribute("title"), /每月续期推算/);
  assert.equal(await period.evaluate(row => row.getClientRects().length && row.offsetHeight < 24), true, "the period stays on one line");
  assert.equal(await usage.locator("meter").first().evaluate(meter => meter.value), 87.5);
  assert.match(await usage.locator(".account-plan-row small").first().textContent(), /^\d\d\/\d\d \d\d:\d\d 重置$/);
  assert.equal(await page.locator("[data-account-plan]").textContent(), "MAX");
  assert.doesNotMatch(await row.textContent(), /本期|还剩/, "sidebar rows do not show the period");
  assert.doesNotMatch(await row.getAttribute("title"), /本期|还剩/);
  assert.equal(await page.locator("[data-account-spend]").isVisible(), false, "subscriptions chart quota history instead of estimated cost");
  const chart = page.locator("[data-account-history] .quota-chart:not(.hidden)");
  await chart.waitFor();
  assert.equal(await page.locator("[data-account-history] .quota-line").count(), 1, "the Claude weekly quota is drawn as a step line");
  assert.ok(historyCalls.every(call => call.id === subscriptionId));
  await chart.focus(); await page.keyboard.press("End");
  assert.match(await page.locator("[data-account-history] .quota-tooltip").textContent(), /剩余 96%/);
  await page.locator("[data-account-history] .quota-chart").blur();
  await page.screenshot({ path: process.env.MIRA_SCREENSHOT ?? "/tmp/claude-plan-usage.png" });

  // Manual refresh asks the Server to bypass its cache; a failure keeps the last windows.
  failUsage = true;
  await page.locator("[data-account-refresh]").click();
  await page.waitForFunction(() => /更新失败，显示上次结果：Claude account Node is offline/.test(document.querySelector("[data-account-plan-usage]").textContent));
  assert.equal(usageCalls.findLast(call => call.id === subscriptionId).refresh, "1");
  assert.equal(await usage.locator(".account-plan-row").count(), 3);
  await page.getByRole("button", { name: "关闭账户详情", exact: true }).click();
  assert.equal(await row.textContent(), "Claude · Max剩余 5h 87.5% · 周 96% · 上次结果");

  const googleRow = rows.filter({ hasText: /^Antigravity · Google/ });
  await googleRow.click();
  await page.waitForFunction(() => document.querySelectorAll("[data-account-plan-usage] .account-plan-row").length === 4);
  assert.match(await googleRow.textContent(), /Gemini 剩余 5h 0% · 周 12.5%/);
  assert.equal(await usage.locator("small").first().textContent(), "重置时间未提供");
  const windowSelect = page.getByRole("combobox", { name: "额度窗口", exact: true });
  const reference = chart.locator(".quota-reference"), legend = page.locator("[data-account-history] [data-history-legend]");
  const rangeSelect = page.getByRole("combobox", { name: "额度历史时间范围" });
  await rangeSelect.selectOption("24h");
  async function checkReference(label, expected) {
    await reference.waitFor();
    assert.equal(await legend.textContent(), `灰线 · ${label}匀速用完`);
    assert.equal(await legend.isVisible(), true);
    assert.notEqual(await reference.evaluate(line => getComputedStyle(line).strokeDasharray), "none");
    const ends = await reference.evaluate(line => ["x1", "x2", "y1", "y2"].map(key => Number(line.getAttribute(key))));
    ends.forEach((value, i) => assert.ok(Math.abs(value - expected[i]) < 0.01, `coordinate ${i}: ${value} vs ${expected[i]}`));
  }
  // In a one-day view, the weekly line drops by 1/7 of the chart height.
  await checkReference("7 天", [42, 582, 95 - 150 / 7, 95]);
  await windowSelect.selectOption("gemini-5h");
  await checkReference("5 小时", [492, 582, 20, 140]);
  await windowSelect.selectOption("3p-weekly");
  await checkReference("7 天", [42, 582, 95 - 150 / 7, 95]);
  await windowSelect.selectOption("3p-5h");
  await chart.waitFor(); await chart.focus(); await page.keyboard.press("End");
  assert.match(await page.locator("[data-account-history] .quota-tooltip").textContent(), /剩余 80%/);
  assert.ok(googleRanges.some(([id, range]) => id === "3p-5h" && range === "24h"));
  assert.equal(await reference.count(), 0);
  assert.equal(await legend.isVisible(), false);
  await page.setViewportSize({ width: 390, height: 844 });
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  assert.deepEqual(errors, []);
  console.log("PASS: Claude subscription plan windows in the sidebar and popover, API cost estimates and refresh fallback");
} finally { await browser.close(); }
