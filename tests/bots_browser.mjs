// Run against a disposable Server with the same Playwright setup as sidebar_layout_browser.
import assert from "node:assert/strict";
import { accountOverviewFixture } from "./account_overview_fixtures.mjs";

const { chromium } = await import(process.argv[2] ?? "playwright");
const origin = process.env.MIRA_SERVER_URL ?? "http://127.0.0.1:8787";
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 940 } });
  const { nodes, threads: [thread] } = accountOverviewFixture();
  const id = n => "00000000-0000-4000-8000-" + String(n).padStart(12, "0");
  const bot = { id: id(1), slug: "office", name: "办公助手", status: "active", cwd: "/work", revision: 3,
    defaultAgent: { nodeId: nodes[0].nodeId, engine: "codex", nodeAccountId: thread.nodeAccountId },
    contextFiles: ["MEMORY.md"], views: [{ id: id(7), name: "项目页", kind: "url", url: "https://example.test/" }] };
  const archived = { ...bot, id: id(2), slug: "previous", name: "已归档助手", status: "archived" };
  const items = [1, 2, 3].map(index => {
    const itemId = id(10 + index);
    const card = { id: id(20 + index), itemId, botId: bot.id, title: "方案 " + index, status: "open", revision: 2,
      resolveMode: index === 1 ? "reply" : "record", replyConversationId: index === 1 ? thread.threadId : "",
      allowComment: true, recommendation: "建议批准", draft: { text: "草稿\r\n第二行", editable: index === 1 },
      references: [{ label: "文档", url: "https://example.test/doc" }], badges: ["研发"],
      choice: { mode: index === 1 ? "multiple" : "single", recommended: ["yes"],
        options: [{ id: "yes", label: "批准" }, { id: "no", label: "调整" }] } };
    return { id: itemId, botId: bot.id, bot, title: card.title, state: "planned", revision: 4, unread: true,
      bucket: "needs_you", openDecision: card, decisionHistory: [card], updatedAt: new Date(Date.now() - index * 1000).toISOString() };
  });
  const writes = [], errors = [], previews = [];
  const site = { siteId: id(8), name: "report", url: "https://p-report.preview.example.test/" };
  const reportPath = "/work/report.html";
  const preview = "https://report.preview.example.test/";
  // Stay entirely inside this fixture, including new windows on other origins.
  await context.route(/^https:\/\/(?:example|(?:p-)?report\.preview\.example)\.test\//, route => route.fulfill({ contentType: "text/html", body: "<h1>fixture</h1>" }));
  await context.route("**/v1/sites?*", route => route.fulfill({ json: { data: [site] } }));
  await context.route("**/v1/sites/" + site.siteId, route => route.fulfill({ json: site }));
  await context.route("**/v1/nodes/" + nodes[0].nodeId, route => route.fulfill({ json: nodes[0] }));
  await context.route("**/v1/files/meta?*", route => {
    const q = new URL(route.request().url()).searchParams;
    if (q.get("nodeId") !== nodes[0].nodeId || q.get("path") !== reportPath) errors.push("wrong file identity");
    return route.fulfill({ json: { path: reportPath, type: "file", size: 6 } });
  });
  await context.route("**/v1/files/content?*", route => route.fulfill({ contentType: "text/plain", body: "report" }));
  await context.route("**/v1/file-previews", route => {
    if (!route.request().headers()["x-mira-csrf"]) errors.push("missing preview CSRF");
    previews.push(route.request().postDataJSON());
    return route.fulfill({ status: 201, json: { id: id(9), url: preview + "start#fixture" } });
  });
  let rule = null;
  const runs = [];
  await context.route("**/v1/nodes", route => route.fulfill({ json: { data: nodes } }));
  await context.route("**/v1/codex/threads?*", route => route.fulfill({ json: { data: [thread] } }));
  await context.route(/\/v1\/codex\/threads\/[^?]+\?/, route => {
    const path = new URL(route.request().url()).pathname;
    return route.fulfill({ json: path.endsWith("/transcript") ? { generation: 1, storeVersion: 1, itemCount: 1,
      trace: [{ key: "message", turnId: "turn", kind: "assistant", body: "关联会话内容" }] } : thread });
  });
  await context.route(/\/v1\/(?:inbox|bots)(?:\/|\?|$)/, route => {
    const req = route.request(), { pathname: path, searchParams: q } = new URL(req.url());
    const send = (json, status = 200) => route.fulfill({ status, json });
    const body = req.method() === "GET" ? null : req.postDataJSON();
    if (body) {
      writes.push({ path, body });
      if (!req.headers()["x-mira-csrf"] || !body.requestId) errors.push("missing CSRF or request ID");
    }
    if (path === "/v1/bots") return send({ data: [bot, archived] });
    if (path === "/v1/bots/" + bot.id + "/views") {
      const { expectedRevision, requestId, ...view } = body;
      assert.equal(expectedRevision, bot.revision);
      if (req.method() === "POST") bot.views.push({ ...view, id: id(50 + bot.views.length) });
      else if (req.method() === "PUT") bot.views = view.views;
      else if (req.method() === "DELETE") bot.views = bot.views.filter(v => v.id !== view.id);
      else return send({}, 405);
      bot.revision++;
      return send(bot);
    }
    if (path === "/v1/inbox/summary") return send({ global: { needsYou: 4, unreadItems: 12, suggested: 9 }, byBot: [{ botId: bot.id, needsYou: 3 }] });
    if (path === "/v1/inbox") return send({ data: items.filter(i => i.bucket === q.get("bucket") && q.get("bot") !== "unbound") });
    if (path === "/v1/inbox/read") return send({ ok: true });
    if (path.endsWith("/stats")) return send({ triggers: 4, skipped: 2, modelRuns: 2, quiet: 1, newItems: 1, decisions: 1, failures: 0,
      cost: { covered: 1, sessions: 1, usd: 0.25, coverage: "已归集" } });
    if (path.endsWith("/automations")) {
      if (!body) return send({ data: rule ? [rule] : [] });
      rule = { ...body, id: id(31), revision: 1, consecutiveFailures: 0, pausedReason: "manual" };
      return send(rule);
    }
    if (path.endsWith("/runs")) return send({ data: runs });
    if (path.endsWith("/run") || path.endsWith("/rerun")) {
      const run = { id: id(40 + runs.length), automationId: rule.id, name: rule.name, status: runs.length ? "quiet" : "skipped_precheck",
        precheckOutput: "<b>no changes</b>", createdAt: thread.updatedAt, scheduledFor: thread.updatedAt, triggerKind: "manual" };
      runs.unshift(run);
      return send(run);
    }
    if (path.includes("/automations/")) {
      assert.equal(body.expectedRevision, rule.revision);
      rule = req.method() === "DELETE" ? null : { ...rule, ...body, revision: rule.revision + 1 };
      return send(rule || {});
    }
    if (path.endsWith("/conversations")) {
      const home = { role: "home", conversationId: thread.threadId, engine: "codex", cwd: "/work", createdAt: thread.updatedAt };
      return send({ data: q.get("includeQuiet") === "1" ? [home, { ...home, role: "task", quiet: true }] : [home] });
    }
    if (path === "/v1/bots/" + bot.id || path === "/v1/bots/office") {
      if (body) { bot.status = body.status; bot.revision++; }
      return send(bot);
    }
    if (path.startsWith("/v1/bots/items/")) return send(items.find(i => path.endsWith(i.id)));
    const item = items.find(i => path.includes(i.decisionHistory[0].id));
    if (!item) return send({ error: path }, 404);
    const d = item.decisionHistory[0];
    if (path.endsWith("/answer")) {
      d.status = "answered";
      d.answer = body;
      d.revision++;
      item.openDecision = null;
      item.bucket = d.resolveMode === "reply" ? "active" : "closed";
      if (item === items[2]) return send({ current: d, error: "decision_conflict" }, 409);
      d.deliveryUnavailable = d.resolveMode === "reply";
    }
    if (path.endsWith("/dispatch")) {
      d.deliveryUnavailable = false;
      d.deliveryStatus = "queued";
    }
    return send(d);
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  page.on("pageerror", e => errors.push(e.message));
  const find = selector => page.locator(selector);
  const click = name => page.getByRole("button", { name, exact: true }).click();
  const title = text => find(".bot-detail h2").filter({ hasText: text }).waitFor();
  await page.goto(origin);
  await find("#password").fill(process.env.MIRA_TEST_ADMIN_PASSWORD ?? "mira-local-admin-password");
  await find("#loginForm button[type=submit]").click();
  await find("#dashboardView:not(.hidden)").waitFor();
  await find("#globalAgent").click();
  await find("#botNavList .bot-count").waitFor();
  assert.equal(await find("#botInboxLink .bot-count").innerText(), "4");
  assert.equal(await find("#botNavList .bot-count").innerText(), "3");
  await find("#botExpand").click();
  assert.equal(await find("#botNavList").isVisible(), false);
  await find("#botExpand").click();
  await find("#botInboxLink").click();
  await title("方案 1");
  assert.equal(await find(".bot-tab").count(), 5);
  await find(".bot-item.unread").first().waitFor();
  await find(".bot-item[aria-current=true]:not(.unread)").waitFor();
  assert.equal(writes[0].path, "/v1/inbox/read");
  assert.equal(writes[0].body.decisionRevision, 2);
  assert.equal(writes.some(w => w.path.endsWith("/answer")), false);
  assert.equal(await find('.bot-detail a').getAttribute("target"), "_blank");
  assert.equal(await find('[name=choice][value=yes]').isChecked(), true);
  assert.equal(await find('[name=draft]').inputValue(), "草稿\n第二行");
  await find('[name=draft]').fill("新稿\n确认");
  await click("进入对话");
  await page.getByText("关联会话内容", { exact: true }).waitFor();
  assert.equal(new URL(page.url()).search, "?thread=" + thread.threadId);
  await page.evaluate(() => history.back());
  await title("方案 1");
  assert.equal(await find('[name=draft]').inputValue(), "新稿\n确认");
  await page.evaluate(() => history.forward());
  await page.getByText("关联会话内容", { exact: true }).waitFor();
  await find("#botInboxLink").click();
  await title("方案 1");
  await find(".bot-toolbar select").selectOption("unbound");
  await find(".bot-item-list .bot-empty").waitFor();
  assert.equal(new URL(page.url()).searchParams.get("bot"), "unbound");
  await find(".bot-toolbar select").selectOption(bot.id);
  await title("方案 1");
  assert.equal(new URL(page.url()).searchParams.get("bot"), bot.id);
  await find('[name=choice][value=no]').check();
  await find('[name=comment]').fill("补充");
  await click("确认并继续");
  await click("补发");
  assert.equal(await find(".bot-form select").inputValue(), "side");
  await click("确认补发");
  await find(".bot-result").filter({ hasText: "等待执行" }).waitFor();
  const answer = writes.find(w => w.path.endsWith("/answer")).body;
  assert.deepEqual(answer.selected, ["yes", "no"]);
  assert.equal(answer.draft, "新稿\n确认");
  assert.equal(answer.comment, "补充");
  assert.equal(writes.find(w => w.path.endsWith("/dispatch")).body.newSide, true);

  await find("#botNavList button").click();
  await find(".bot-identity").waitFor();
  await click("暂停");
  await find(".bot-identity").filter({ hasText: "已暂停" }).waitFor();
  await click("恢复");
  await find(".bot-identity").filter({ hasText: "运行中" }).waitFor();
  await click("记忆与配置");
  await click("编辑配置");
  assert.equal(await find(".bot-form [name=contextFiles]").inputValue(), "MEMORY.md");
  assert.equal(await find(".bot-form [name=nodeId]").inputValue(), bot.defaultAgent.nodeId);
  assert.match(await find(".bot-form [name=agent] option:checked").innerText(), /Shared/);
  await click("取消");
  assert.equal(await find(".bot-view-row a").getAttribute("href"), "https://example.test/");
  const rows = find(".bot-view-row");
  const mount = async (kind, name, path) => {
    await click("＋ 挂载视图");
    await find(".bot-form [name=name]").fill(name);
    await find(".bot-form [name=kind]").selectOption(kind);
    if (kind === "site") await find(".bot-form [name=siteId]").selectOption(site.siteId);
    await find(".bot-form [name=path]").fill(path);
    await click("挂载");
    await rows.filter({ hasText: name }).waitFor();
  };
  await mount("site", "仪表盘", "/dash/?team=a#today");
  await mount("file", "报告", reportPath);
  const openWindow = async (link, expected) => {
    assert.equal(await link.getAttribute("target"), "_blank");
    assert.match(await link.getAttribute("rel"), /noopener/);
    const [tab] = await Promise.all([context.waitForEvent("page", { timeout: 10000 }), link.click()]);
    try {
      await tab.waitForURL(expected, { timeout: 10000 });
      await tab.getByRole("heading", { name: "fixture" }).waitFor({ timeout: 10000 });
      assert.equal(await tab.evaluate(() => window.opener === null), true);
    } finally { await tab.close(); }
  };
  await openWindow(rows.nth(0).locator("a"), "https://example.test/");
  await openWindow(rows.nth(1).locator("a"), site.url + "dash/?team=a#today");
  await rows.nth(2).getByRole("button", { name: "报告" }).click();
  await find("#nodeFileReader").filter({ hasText: "report" }).waitFor();
  assert.equal(previews.length, 0);
  await openWindow(find('#nodeFileActions [data-file-action="site"]'), preview + "start#fixture");
  assert.equal(previews.length, 1);
  assert.equal(previews[0].nodeId, bot.defaultAgent.nodeId);
  assert.equal(previews[0].root, "/work");
  assert.equal(previews[0].entry, "report.html");
  await find("#nodeFileClose").click();
  await rows.nth(2).getByRole("button", { name: "上移" }).click();
  await rows.nth(1).filter({ hasText: "报告" }).waitFor();
  assert.deepEqual(bot.views.map(v => v.kind), ["url", "file", "site"]);
  page.once("dialog", dialog => dialog.accept());
  await rows.nth(2).getByRole("button", { name: "移除" }).click();
  await rows.nth(2).waitFor({ state: "detached" });
  assert.deepEqual(bot.views.map(v => v.kind), ["url", "file"]);
  await click("自动化");
  await find(".bot-auto-stats").filter({ hasText: "$0.25" }).waitFor();
  await click("新建规则");
  assert.equal(await find(".bot-form [name=enabled]").isChecked(), false);
  await find(".bot-form [name=name]").fill("每日检查");
  await find(".bot-form [name=triggerKind]").selectOption("interval");
  await find(".bot-form [name=periodSeconds]").fill("300");
  await find(".bot-form [name=prompt]").fill("检查 {{precheck_output}}");
  await find(".bot-form [name=useCheck]").check();
  await find(".bot-form [name=command]").fill("/work/check");
  await find(".bot-form [name=args]").fill('["--check","a b"]');
  await find(".bot-form [name=passStdout]").check();
  await click("创建规则");
  await find(".bot-auto-row").filter({ hasText: "每 5 分钟" }).waitFor();
  assert.equal(rule.enabled, false);
  assert.deepEqual(rule.precheck.args, ["--check", "a b"]);
  await click("启用");
  await click("暂停规则");
  await find(".bot-auto-row").filter({ hasText: "手动暂停" }).waitFor();
  await click("编辑");
  await find(".bot-form [name=mode]").selectOption("reuse");
  await click("保存规则");
  await find(".bot-auto-row").filter({ hasText: "复用会话" }).waitFor();
  await click("立即运行");
  await find(".bot-auto-run summary").filter({ hasText: "预检跳过" }).click();
  assert.equal(await find(".bot-auto-run pre").innerText(), "<b>no changes</b>");
  assert.equal(await find(".bot-auto-run pre b").count(), 0);
  await click("跳过预检重跑");
  await find(".bot-auto-run summary").filter({ hasText: "静默" }).waitFor();
  assert.equal(writes.find(w => w.path.endsWith("/rerun")).body.skipPrecheck, true);
  await page.setViewportSize({ width: 390, height: 844 });
  assert.ok(await find("#botWorkspace").evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  await click("删除");
  await click("确认删除");
  await find(".bot-auto").filter({ hasText: "新建规则后默认暂停" }).waitFor();
  await page.setViewportSize({ width: 1440, height: 940 });
  await find('[data-key=conversations]').click();
  await find(".bot-conversation").waitFor();
  await find(".bot-field [name=quiet]").check();
  await find(".bot-conversation").nth(1).waitFor();
  await click("进入主对话");
  await page.getByText("关联会话内容", { exact: true }).waitFor();
  assert.equal(writes.some(w => w.path.endsWith("/conversations")), false);
  await page.evaluate(() => history.back());
  await find(".bot-conversation").first().waitFor();
  await find("#agentNewThread").click();
  await find("#conversationInput").waitFor();
  assert.equal(new URL(page.url()).search, "?view=agent");

  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(origin + "/?view=bot&bot=office&item=" + items[1].id);
  await title("方案 2");
  await page.goto(origin + "/?view=inbox&decision=" + items[1].openDecision.id);
  await title("方案 2");
  await page.reload();
  await title("方案 2");
  assert.equal(await find("[name=draft]").evaluate(el => el.readOnly), true);
  assert.equal(await find(".bot-item-list").isVisible(), false);
  assert.ok(await find("#botWorkspace").evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  await click("记录并结案");
  await title("方案 3");
  assert.equal(writes.filter(w => w.path.endsWith("/answer")).at(-1).body.closeItem, "done");
  assert.equal(new URL(page.url()).searchParams.get("decision"), items[2].openDecision.id);
  await click("记录并结案");
  await find(".bot-result").filter({ hasText: "已记录" }).waitFor();
  assert.equal(await find(".bot-answer").count(), 0);
  assert.deepEqual(errors, []);
  console.log("PASS: Bot navigation, unread vs. pending, drafts, dispatch, config, mounted views, automations, quiet threads, mobile next and 409");
} finally {
  await browser.close();
}
