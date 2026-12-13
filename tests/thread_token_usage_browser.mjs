import assert from "node:assert/strict";
import fs from "node:fs/promises";
import { sidebarAction, closeSidebar } from "./sidebar_browser_helpers.mjs";
const { chromium } = await import(process.argv[2] ?? "playwright");
const origin = process.env.MIRA_SERVER_URL ?? "http://127.0.0.1:8787";
const ids = ["10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000003"];
const rows = ids.map((threadId, index) => ({ threadId, title: ["Large conversation", "New conversation", "Unknown usage"][index],
  cwd: "/work", generation: 1, itemCount: 1, updatedAt: new Date().toISOString(),
  activity: { state: "idle", generation: 1, itemCount: 1 }, tokenUsage: index === 2 ? null :
    { inputTokens: index ? 0 : 125000, outputTokens: index ? 0 : 8000, cachedInputTokens: index ? 0 : 100000 } }));
const estimate = (amount, status = 'complete') => ({amount,status,pricingDate:'2026-09-06',breakdown:{input:amount/2,cached:amount/4,output:amount/4}});
rows[0].costEstimate = estimate(0.75); rows[0].model = 'gpt-6-astra';
rows[1].costEstimate = estimate(0); rows[2].costEstimate = {amount:null,status:'unavailable'};
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } });
  const pricingReads = [];
  const archived = "10000000-0000-4000-8000-000000000004";
  await context.route(`**/v1/claude/conversations/${archived}`, route => route.fulfill({ json: {
    threadId: archived, engine: "claude", archived: true, generation: 1, itemCount: 8,
    tokenUsage: { inputTokens: 1500, outputTokens: 200 }, costEstimate: estimate(0.35),
  } }));
  // Aggregates are lazy statistics, not embedded in each list response.
  await context.route("**/v1/codex/threads?*", route => route.fulfill({ json: { data: rows.map(({ costEstimate, tokenUsageSummary, ...row }) => row) } }));
  await context.route(/\/v1\/codex\/threads\/[^?]+\?/, route => {
    const url = new URL(route.request().url()), path = url.pathname, row = rows.find(row => path.includes(row.threadId));
    if (path.endsWith("/costs") || url.searchParams.get("includeCost")) pricingReads.push(url.href);
    if (path.endsWith("/transcript")) {
      assert.equal(url.searchParams.get("includeCost"), null, "transcript first paint does not wait for costs");
      // A whole-conversation outline omits tool bodies just like a paged read without details.
      assert.ok(url.searchParams.get("outline") === "1" || url.searchParams.get("toolDetails") === "0", "transcript first paint defers tool details");
    }
    if (path.endsWith("/costs")) return route.fulfill({ json: {
      threadId: row.threadId, generation: row.generation, itemCount: row.itemCount, tokenUsage: row.tokenUsage, costEstimate: row.costEstimate, tokenUsageSummary: row.tokenUsageSummary,
      turnCostEstimates: { [`turn-${row.threadId}`]: { ...estimate(0.21), outputRate: { outputTokens: 1000, activeMs: 4000 } } },
    } });
    return route.fulfill({ json: path.endsWith("/transcript") ? { generation: row.generation, itemCount: row.itemCount,
      trace: [{ key: "message", kind: "assistant", body: "A persisted conversation.", sourceItemSeq: 1,
        turnId: `turn-${row.threadId}`, turnCompletedAt: new Date().toISOString(), turnElapsedMs: 6250 }], nextCursor: null } : row });
  });
  await context.route("**/v1/conversations/search?*", route => route.fulfill({ json: {
    terms: ["conversation"], results: [...rows.map(row => ({ threadId: row.threadId, title: row.title, titleMatch: true, engine: "codex" })),
      { threadId: archived, engine: "claude", title: "Archived conversation", archived: true, titleMatch: true }],
  } }));
  const page = await context.newPage(), errors = [];
  page.setDefaultTimeout(15_000); page.on("pageerror", error => errors.push(error.message));
  await page.goto(origin);
  await page.locator("#password").fill(process.env.MIRA_TEST_ADMIN_PASSWORD ?? "mira-local-admin-password");
  await page.locator('#loginForm button[type="submit"]').click();
  await page.locator("#dashboardView:not(.hidden)").waitFor();
  await page.goto(`${origin}/?thread=${ids[0]}`);
  await page.locator(".trace-card.assistant").waitFor();
  await page.locator(`[data-thread-row="${ids[0]}"]`).waitFor();
  assert.equal(await page.locator("[data-thread-token-usage]").first().isVisible(), false);
  assert.equal(await page.locator(".trace-cost").first().isVisible(), false);
  assert.deepEqual(pricingReads, [], "compact reading does not request price summaries");
  await page.locator("#agentSearchToggle").click();
  await page.locator("#agentThreadSearch").fill("conversation");
  await page.waitForFunction(() => document.querySelector(".search-result-usage")?.textContent === "125k in · 8k out · $0.75");
  await page.waitForFunction(() => document.querySelectorAll(".search-result-usage")[2]?.textContent === "Token 未提供 · 费用未知");
  assert.equal(await page.locator(".search-result-usage").nth(1).textContent(), "0 in · 0 out · $0.00");
  await page.waitForFunction(() => document.querySelectorAll(".search-result-usage")[3]?.textContent === "1.5k in · 200 out · $0.35");
  await page.locator("#agentSearchClose").click();
  await page.locator("#agentThreadList").waitFor();
  await sidebarAction(page, "agentUsageToggle");
  await page.waitForFunction(() => document.querySelector(".trace-cost")?.textContent === "费用 $0.21");
  assert.equal(await page.locator(".trace-elapsed").textContent(), "本轮总耗时 6.3 秒");
  assert.equal(await page.locator(".trace-cost").textContent(), "费用 $0.21");
  assert.equal(await page.locator(".trace-rate").textContent(), "输出 250 tok/s");
  assert.match(await page.locator(".trace-rate").getAttribute("title"), /1,000 个输出 token ÷ 模型请求耗时 4 秒/);
  assert.match(await page.locator(".trace-cost").getAttribute("title"), /Standard 公开价，非套餐实际扣费/);
  const summary = page.locator(`[data-thread-token-usage="${ids[0]}"]`);
  await summary.waitFor({ state: "visible" });
  assert.equal(await summary.textContent(), "125k in · 8k out");
  assert.match(await summary.getAttribute("title"), /缓存输入 100,000 Token/);
  assert.equal(await page.locator(`[data-thread-token-usage="${ids[1]}"]`).textContent(), "0 in · 0 out");
  assert.equal(await page.locator(`[data-thread-token-usage="${ids[2]}"]`).isVisible(), false);
  const row = page.locator(`[data-thread-row="${ids[0]}"]`);
  await page.waitForFunction(id => document.querySelector(`[data-thread-cost="${id}"]`)?.textContent === '· $0.75', ids[0]);
  const separatorSpacing = await page.evaluate(id => {
    const usage = document.querySelector(`[data-thread-token-usage="${id}"]`);
    const cost = document.querySelector(`[data-thread-cost="${id}"]`);
    const text = usage.firstChild, dot = text.textContent.indexOf('·');
    const rect = (node, start, end) => {
      const range = document.createRange(); range.setStart(node, start); range.setEnd(node, end);
      return range.getBoundingClientRect();
    };
    const innerBefore = rect(text, dot - 2, dot - 1), innerDot = rect(text, dot, dot + 1);
    const usageEnd = rect(text, text.textContent.length - 1, text.textContent.length);
    const costDot = rect(cost.firstChild, 0, 1);
    return { inner: innerDot.left - innerBefore.right, outer: costDot.left - usageEnd.right };
  }, ids[0]);
  assert.ok(Math.abs(separatorSpacing.outer - separatorSpacing.inner) < 1,
    `price separator spacing ${separatorSpacing.outer}px matches token separator spacing ${separatorSpacing.inner}px`);
  const height = (await row.boundingBox()).height;
  const button = row.locator('button[data-thread-id]');
  assert.equal(await button.evaluate(element => getComputedStyle(element).paddingLeft), '8px', 'thread content has breathing room beside the border');
  assert.equal((await button.boundingBox()).width, (await row.boundingBox()).width, 'thread content uses the full row');
  assert.equal(await row.locator('button').count(), 1, 'options do not occupy or cover the row');
  const beforeHover = await row.locator('strong').boundingBox();
  await row.hover();
  assert.deepEqual(await row.locator('strong').boundingBox(), beforeHover, 'hover does not reflow the title');
  const resize = page.locator('#agentSidebarResize');
  const handle = await resize.boundingBox();
  await page.mouse.move(handle.x + 3, 300); await page.mouse.down(); await page.mouse.move(handle.x + 123, 300, {steps:8});
  assert.equal((await page.locator('#agentThreadDrawer').boundingBox()).width, 420, 'sidebar follows mouse while resizing');
  await page.mouse.up();
  assert.equal(await page.evaluate(() => localStorage.getItem('mira.sidebar.width')), '420');
  await page.reload(); await summary.waitFor({state:'visible'});
  assert.equal((await page.locator('#agentThreadDrawer').boundingBox()).width, 420, 'width survives reload');
  await resize.focus(); await page.keyboard.press('End');
  assert.equal((await page.locator('#agentThreadDrawer').boundingBox()).width, 480);
  await page.keyboard.press('Home');
  assert.equal((await page.locator('#agentThreadDrawer').boundingBox()).width, 240);
  assert.equal(await summary.isVisible(), true, 'narrow desktop keeps a compact token summary');
  assert.match(await summary.evaluate(element => {
    const rendered = getComputedStyle(element, "::after").content;
    return rendered === "attr(data-compact)" ? element.dataset.compact : rendered;
  }), /125k↑ 8k↓/);
  await page.keyboard.press('Shift+ArrowRight'); await page.keyboard.press('ArrowRight');
  assert.equal((await page.locator('#agentThreadDrawer').boundingBox()).width, 300);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);

  const panel = page.locator("#conversationDetails");
  const settled = () => panel.evaluate(element => Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => {}))));
  const openDetails = async id => { await page.locator(`[data-thread-row="${id}"]`).click({ button: "right" }); await page.locator("#threadShowDetails").click(); await page.waitForFunction(() => document.querySelector("#conversationDetailsStatus")?.textContent === ""); await settled(); };
  await openDetails(ids[0]);
  const facts = page.locator("#conversationTokenUsageFacts");
  assert.deepEqual(await facts.locator("dd").allTextContents(), ["125,000", "100,000", "8,000"]);
  assert.match(await facts.textContent(), /含缓存/);
  assert.equal(await page.locator('#conversationCostAmount').textContent(), '$0.75');
  assert.match(await page.locator('#conversationDetailsFacts').textContent(), /最近使用的模型gpt-6-astra/);
  assert.match(await page.locator('#conversationCostPricing').textContent(), /Standard.*2026-09-06/);
  // Metadata can change before the history count advances. Both views update in place.
  rows[0].costEstimate = estimate(1.5);
  rows[0].tokenUsage = { inputTokens: 250000, cachedInputTokens: 200000, outputTokens: 16000 };
  await page.waitForFunction(id => document.querySelector(`[data-thread-token-usage="${id}"]`)?.textContent === "250k in · 16k out", ids[0]);
  assert.deepEqual(await facts.locator("dd").allTextContents(), ["250,000", "200,000", "16,000"]);
  await page.waitForFunction(() => document.querySelector('#conversationCostAmount').textContent === '$1.50');
  // A child may keep running after its parent stops writing history. Refresh
  // totals even when the parent's generation, counters and token usage match.
  rows[0].costEstimate = { ...estimate(2), includesSubagents: true, subagentCount: 2, selfAmount: 1.5, subagentAmount: 0.5 };
  rows[0].hasSubagents = true;
  rows[0].tokenUsageSummary = {
    includesSubagents: true, subagentCount: 2, scope: "thread",
    self: { ...rows[0].tokenUsage, status: "complete" },
    subagents: { inputTokens: 50000, cachedInputTokens: 40000, outputTokens: 4000, status: "complete" },
    total: { inputTokens: 300000, cachedInputTokens: 240000, outputTokens: 20000, status: "complete" },
  };
  await page.waitForFunction(() => document.querySelector('#conversationCostAmount').textContent === '$2.00');
  assert.equal(await page.locator('#conversationCostComponents').textContent(), '自身 $1.50 · 子 Agent $0.50（含下级，共 2 个）');
  assert.match(await page.locator('#conversationCostNote').textContent(), /包含此 Agent 及全部子 Agent/);
  await page.waitForFunction(id => document.querySelector(`[data-thread-cost="${id}"]`)?.textContent === '· $2.00', ids[0]);
  assert.match(await page.locator(`[data-thread-cost="${ids[0]}"]`).getAttribute('title'), /含 2 个子 Agent/);
  await page.waitForFunction(id => document.querySelector(`[data-thread-token-usage="${id}"]`)?.textContent === "300k in · 20k out", ids[0]);
  assert.deepEqual(await facts.locator("dd").allTextContents(), ["300,000", "240,000", "20,000"]);
  assert.match(await page.locator("#conversationTokenUsageComponents").textContent(), /自身用量输入 250,000/);
  assert.match(await page.locator("#conversationTokenUsageComponents").textContent(), /子 Agent 用量.*输入 50,000/);
  assert.match(await summary.getAttribute("title"), /含下级及已归档/);
  // No child rows are loaded. A child-only advance must update the parent.
  rows[0].tokenUsageSummary.total = { inputTokens: 350000, cachedInputTokens: 280000, outputTokens: 24000, status: "partial" };
  rows[0].tokenUsageSummary.subagents = { inputTokens: 100000, cachedInputTokens: 80000, outputTokens: 8000, status: "partial" };
  await page.waitForFunction(id => document.querySelector(`[data-thread-token-usage="${id}"]`)?.textContent === "350k in · 24k out*", ids[0]);
  assert.match(await page.locator("#conversationTokenUsageNote").textContent(), /已统计部分/);
  assert.equal((await row.boundingBox()).height, height, "usage stays on the existing second row");
  if (process.env.MIRA_WEB_SCREENSHOT_DIR) {
    await fs.mkdir(process.env.MIRA_WEB_SCREENSHOT_DIR, { recursive: true });
    await page.screenshot({ path: `${process.env.MIRA_WEB_SCREENSHOT_DIR}/thread-token-usage-desktop.png` });
  }
  await page.locator("#conversationDetailsClose").click();
  await openDetails(ids[1]);
  assert.equal(await page.locator('#conversationCostAmount').textContent(), '$0.00');
  await page.locator('#conversationDetailsClose').click();
  await openDetails(ids[2]);
  assert.equal(await page.locator('#conversationCostAmount').textContent(), '暂无法估算');
  assert.deepEqual(await facts.locator("dd").allTextContents(), ["未提供", "未提供", "未提供"]);
  await page.locator("#conversationDetailsClose").click();
  // Replaced history must clear the old generation, even when counters decrease.
  rows[0].costEstimate = estimate(0.02, 'partial');
  delete rows[0].tokenUsageSummary;
  rows[0].hasSubagents = false;
  rows[0].generation = 2; rows[0].tokenUsage = { inputTokens: 1000, cachedInputTokens: 0, outputTokens: 100 };
  await page.waitForFunction(id => document.querySelector(`[data-thread-token-usage="${id}"]`)?.textContent === "1k in · 100 out", ids[0]);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.locator("#agentThreadDrawerToggle").click();
  await summary.waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
  await sidebarAction(page, "agentThemeToggle");
  await openDetails(ids[0]);
  assert.deepEqual(await facts.locator("dd").allTextContents(), ["1,000", "0", "100"]);
  assert.equal(await page.locator('#conversationCostAmount').textContent(), '已估算部分 $0.02');
  if (process.env.MIRA_WEB_SCREENSHOT_DIR) await page.screenshot({ path: `${process.env.MIRA_WEB_SCREENSHOT_DIR}/thread-token-usage-mobile.png` });
  await page.locator("#conversationDetailsClose").click();
  await page.setViewportSize({ width: 320, height: 844 });
  assert.equal(await summary.isVisible(), true, "usage remains visible on narrow phones");
  assert.equal(await page.locator(`[data-thread-activity="${ids[0]}"]`).isVisible(), true);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
  await panel.waitFor({ state: "hidden" });
  await page.setViewportSize({ width: 390, height: 844 });
  await closeSidebar(page);
  await page.locator("#conversationInput").fill("Draft survives opening details");
  const toggle = page.locator("#conversationDetailsToggle");
  const openWithToggle = async () => { await toggle.click(); await panel.waitFor({ state: "visible" }); await settled(); };
  await openWithToggle();
  assert.equal(await toggle.getAttribute("aria-expanded"), "true");
  let bounds = await panel.boundingBox();
  assert.deepEqual([bounds.x, bounds.y, bounds.width, bounds.height], [50, 0, 340, 844], "mobile details fill the right edge at the same width as navigation");
  await page.keyboard.press("Tab");
  assert.equal(await page.evaluate(() => document.querySelector("#conversationDetails").contains(document.activeElement)), true, "modal drawer retains keyboard focus");
  await page.mouse.click(20, 400);
  await panel.waitFor({ state: "hidden" });
  assert.equal(await toggle.getAttribute("aria-expanded"), "false");
  await openWithToggle();
  await page.setViewportSize({ width: 1200, height: 900 });
  await page.waitForFunction(() => !document.querySelector("#conversationDetails").matches(":modal"));
  assert.equal(await panel.evaluate(element => element.matches(":modal")), false);
  bounds = await panel.boundingBox();
  const left = await page.locator("#agentThreadDrawer").boundingBox();
  assert.equal(bounds.width, left.width, "desktop navigation and details share the same width");
  const chat = await page.locator("#agentView .conversation-card").boundingBox();
  assert.ok(chat.x + chat.width <= bounds.x + 1, "desktop details reserve a separate column");
  assert.equal(await panel.evaluate(element => getComputedStyle(element).backgroundColor), "rgb(40, 32, 51)", "details follow the selected dark theme");
  assert.match(await page.locator("#agentThreadDrawer").evaluate(element => getComputedStyle(element).backgroundImage), /linear-gradient/, "navigation keeps the twilight background");
  assert.equal(await page.locator(".thread-project-summary").first().evaluate(element => getComputedStyle(element).backgroundColor), "rgba(0, 0, 0, 0)", "project headers share the sidebar material");
  await toggle.click(); await panel.waitFor({ state: "hidden" });
  await page.setViewportSize({ width: 390, height: 844 });
  const session = await context.newCDPSession(page);
  await session.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  const touch = async (type, x, y = 700) => {
    await session.send("Input.dispatchTouchEvent", { type, touchPoints: x === undefined ? [] : [{ x, y, id: 0, radiusX: 2, radiusY: 2, force: 1 }] });
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)));
  };
  for (const x of [110, 20]) {
    await openWithToggle();
    await touch("touchStart", x);
    await touch("touchMove", x + 45);
    assert.ok(Math.abs((await panel.boundingBox()).x - 95) < 2, "right drawer follows a drag on content or backdrop");
    await touch("touchMove", x + 180);
    assert.ok(Math.abs((await panel.boundingBox()).x - 230) < 2, `drag from ${x}: ${JSON.stringify(await panel.boundingBox())}`);
    await touch("touchEnd"); await panel.waitFor({ state: "hidden" });
  }
  await openWithToggle();
  await touch("touchStart", 110); await touch("touchMove", 160); await touch("touchCancel"); await settled();
  assert.equal((await panel.boundingBox()).x, 50, "cancelled drag restores the drawer");
  await touch("touchStart", 110); await touch("touchMove", 112, 620); await touch("touchEnd"); await settled();
  assert.equal((await panel.boundingBox()).x, 50, "vertical gestures preserve the open drawer");
  await page.keyboard.press("Escape"); await panel.waitFor({ state: "hidden" });
  assert.equal(await page.locator("#conversationInput").inputValue(), "Draft survives opening details");
  await page.emulateMedia({ reducedMotion: "reduce", forcedColors: "active" });
  await openWithToggle();
  assert.equal(await panel.evaluate(element => getComputedStyle(element).transitionDuration), "0s");
  await page.keyboard.press("Escape"); await panel.waitFor({ state: "hidden" });
  assert.deepEqual(errors, []);
  console.log("PASS: compact token summaries, exact details, cache inclusion, zero/unknown, metadata-only polling, generation replacement, stable row height and narrow/mobile/dark layout");
  console.log("PASS: right drawer bounds, desktop columns, shared sidebar materials, direct toggle, outside dismissal, focus, responsive mode changes, follow-finger content/backdrop drag, cancellation, vertical scrolling, reduced motion and draft preservation");
} finally { await browser.close(); }
