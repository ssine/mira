import { listNodeAccountChoices } from "./conversation-batches.js";
import { engineLabel } from "./engines.js";
import { button, dialog, el, external, field, filePath, group, input, select, tabs, writer } from "./bot-ui.js";
import { mountAutomations } from "./bot-automations.js";
import { mountInbox } from "./bot-inbox.js";

const pathFor = id => "/v1/bots/" + encodeURIComponent(id);
const stateNames = { active: "运行中", paused: "已暂停", archived: "已归档" };
const sections = [["items", "事项"], ["conversations", "对话"], ["automations", "自动化"], ["config", "记忆与配置"]];
const labels = { home: "主对话", side: "专项", task: "任务", automation: "自动化" };
const nodeName = n => n?.displayName?.trim() || n?.hostname || n?.nodeId || "未知节点";
const badge = (node, count) => {
  node.hidden = !(count > 0);
  node.textContent = count > 0 ? String(count) : "";
  node.setAttribute("aria-label", count + " 项待拍板");
};

function agentChoices(node) {
  const choices = listNodeAccountChoices(node).filter(c => c.enabled && c.configured);
  for (const [engine, supported] of [["codex", node?.capabilities?.appServer], ["claude", node?.capabilities?.claudeRuntimeV1]]) {
    if (supported && !choices.some(c => c.engine === engine && !c.nodeAccountId)) {
      choices.push({ engine, nodeAccountId: "", label: engineLabel(engine) + " · 默认账号" });
    }
  }
  return choices;
}

async function editBot(ctx, bot = {}) {
  const [nodes, templates, presets] = await Promise.all([ctx.nodes(), ctx.read("/v1/collaboration/templates"), ctx.read("/v1/agent-presets")]);
  if (ctx.signal.aborted) return;
  const targets = nodes.filter(n => agentChoices(n).length);
  const agent = bot.defaultAgent || {};
  const node = select("nodeId", targets.map(n => [n.nodeId, nodeName(n)]), agent.nodeId);
  const account = select("agent", []);
  const cwd = input("cwd", bot.cwd || "", "text", true);
  const model = input("model", agent.model);
  const effort = input("effort", agent.effort);
  const fast = input("fast", agent.fast, "checkbox");
  const reset = () => { model.value = effort.value = ""; fast.checked = false; };
  let choices;
  const update = initial => {
    const n = targets.find(n => n.nodeId === node.value);
    choices = agentChoices(n);
    account.replaceChildren(...choices.map((a, i) => new Option(a.label, i)));
    if (initial && bot.id) account.selectedIndex = choices.findIndex(a => a.engine === agent.engine && a.nodeAccountId === agent.nodeAccountId);
    if (!initial || !bot.id) cwd.value = n?.desiredAppServer?.defaultCwd || "";
    if (!initial) reset();
  };
  node.onchange = () => update(false);
  account.onchange = reset;
  node.required = account.required = true;
  update(true);
  const template = select("templateId", [["", "无模板"], ...templates.data.map(t => [t.id, t.name])], bot.templateId);
  const preset = select("presetId", [["", "无团队预设"], ...presets.data.map(p => [p.presetId, p.name])], bot.presetId);
  for (const [picker, id] of [[template, bot.templateId], [preset, bot.presetId]]) {
    if (id && picker.selectedIndex < 0) picker.add(new Option("已不可用 · " + id, id, true, true));
  }
  const slug = input("slug", bot.slug, "text", true);
  slug.pattern = "[a-z0-9][a-z0-9_\\-]{0,63}";
  slug.placeholder = "office";
  const write = writer(ctx.api);
  dialog(bot.id ? "编辑配置" : "新建 Bot", [
    field("名称", input("name", bot.name, "text", true)), field("标识 · slug", slug),
    field("执行节点", node), field("Agent 与账号", account),
    ...(!targets.length ? [el("p", "muted span-all", "请先在设备页添加可运行 Agent 的节点和账号。")] : []),
    field("工作目录", cwd, true), field("模型（可选）", model), field("推理强度（可选）", effort),
    field("对话模板", template), field("Agent 团队预设", preset),
    field("简介", input("description", bot.description), true),
    field("长期指令", input("instructions", bot.instructions, "textarea"), true),
    field("记忆文件 · 每行一个路径", input("contextFiles", (bot.contextFiles || []).join("\n"), "textarea"), true),
    field("排序", input("sortOrder", bot.sortOrder || 0, "number")), group("bot-checks", field("置顶", input("pinned", bot.pinned, "checkbox")), field("快速模式", fast)),
  ], bot.id ? "保存配置" : "创建 Bot", async data => {
    const selected = choices[account.selectedIndex];
    if (!selected) throw new Error("请选择可用的执行节点和账号");
    const body = { name: data.get("name").trim(), slug: slug.value, description: data.get("description"), cwd: cwd.value,
      defaultAgent: { nodeId: node.value, engine: selected.engine, nodeAccountId: selected.nodeAccountId,
        model: model.value, effort: effort.value, fast: fast.checked },
      contextFiles: data.get("contextFiles").split("\n").map(s => s.trim()).filter(Boolean), instructions: data.get("instructions"),
      pinned: data.has("pinned"), sortOrder: Number(data.get("sortOrder")) };
    if (template.value !== (bot.templateId || "")) body.templateId = template.value;
    if (preset.value !== (bot.presetId || "")) body.presetId = preset.value;
    if (bot.id) body.expectedRevision = bot.revision;
    const saved = await write(bot.id ? pathFor(bot.id) : "/v1/bots", body, bot.id ? "PATCH" : "POST");
    ctx.go({ view: "bot", bot: saved.id, tab: bot.id ? ctx.route.tab : "" }, !!bot.id);
  });
}

async function addView(ctx) {
  const { bot } = ctx;
  const nodes = await ctx.nodes();
  if (ctx.signal.aborted) return;
  const kind = select("kind", [["file", "文件"], ["site", "Port Site"], ["url", "外部链接"]]);
  const node = select("nodeId", nodes.map(n => [n.nodeId, nodeName(n)]), bot.defaultAgent.nodeId);
  const site = select("siteId", []);
  const path = input("path");
  const url = input("url", "", "url");
  const nodeField = field("节点", node, true), siteField = field("站点", site, true);
  const pathField = field("路径", path, true), linkField = field("链接", url, true);
  kind.onchange = () => {
    nodeField.hidden = kind.value !== "file";
    siteField.hidden = kind.value !== "site";
    pathField.hidden = kind.value === "url";
    linkField.hidden = kind.value !== "url";
    path.placeholder = kind.value === "file" ? "文件绝对路径" : "站内路径（可选）";
    path.required = node.required = !nodeField.hidden;
    site.required = !siteField.hidden;
    url.required = !linkField.hidden;
    url.disabled = linkField.hidden;
  };
  kind.onchange();
  const write = writer(ctx.api);
  dialog("挂载视图", [field("名称", input("name", "", "text", true)), field("类型", kind), nodeField, siteField, pathField, linkField],
    "挂载", async data => {
      const value = { kind: kind.value, name: data.get("name"), expectedRevision: bot.revision };
      if (value.kind === "file") Object.assign(value, { nodeId: node.value, path: path.value });
      if (value.kind === "site") Object.assign(value, { siteId: site.value, path: path.value });
      if (value.kind === "url") value.url = url.value;
      await write(pathFor(bot.id) + "/views", value);
      ctx.reload();
    });
  let after = "";
  do {
    const page = await ctx.read("/v1/sites?limit=50&after=" + encodeURIComponent(after));
    for (const s of page.data || []) site.add(new Option(s.name, s.siteId));
    after = page.hasMore && page.nextCursor;
  } while (after && site.isConnected);
  if (!site.length) site.add(new Option("暂无可用站点", ""));
}

function viewLink(ctx, view) {
  if (view.kind === "file") return button(view.name, () => ctx.file(view.nodeId, view.path), "bot-chip");
  if (view.kind === "url") return external(view.name, view.url);
  const link = el("span", "bot-chip", view.name);
  ctx.read("/v1/sites/" + encodeURIComponent(view.siteId)).then(site => {
    const url = new URL(view.path || "/", site.url);
    if (url.origin !== new URL(site.url).origin) throw new Error("无效的站点地址");
    link.replaceWith(external(view.name, url.href));
  }).catch(() => { link.textContent = view.name + "（站点不可用）"; });
  return link;
}

function configuration(ctx, host) {
  const { bot } = ctx;
  const files = group("bot-chips");
  for (const path of bot.contextFiles) {
    files.append(button(path, () => ctx.file(bot.defaultAgent.nodeId, filePath(bot.cwd, path)), "bot-chip"));
  }
  const write = writer(ctx.api);
  const move = async (from, to) => {
    const views = [...bot.views];
    views.splice(to, 0, ...views.splice(from, 1));
    await write(pathFor(bot.id) + "/views", { views, expectedRevision: bot.revision }, "PUT");
    ctx.reload();
  };
  const remove = async view => {
    if (!confirm("移除挂载视图“" + view.name + "”？")) return;
    await write(pathFor(bot.id) + "/views", { id: view.id, expectedRevision: bot.revision }, "DELETE");
    ctx.reload();
  };
  const area = group("bot-section", el("h3", "", "工作目录"), el("code", "bot-prose", bot.cwd),
    el("h3", "", "记忆文件"), files.childElementCount ? files : el("p", "muted", "尚未指定记忆文件"),
    el("h3", "", "长期指令"), el("p", "bot-prose", bot.instructions || "尚未填写"),
    group("bot-between", el("h3", "", "挂载视图"), button("＋ 挂载视图", () => addView(ctx), "secondary")));
  bot.views.forEach((v, i) => {
    const up = button("上移", () => move(i, i - 1)), down = button("下移", () => move(i, i + 1));
    up.disabled = i === 0;
    down.disabled = i === bot.views.length - 1;
    area.append(group("bot-between bot-view-row", viewLink(ctx, v), group("bot-actions", up, down, button("移除", () => remove(v)))));
  });
  host.append(area);
}

async function conversations(ctx, host) {
  const quiet = input("quiet", false, "checkbox");
  const rows = group("bot-conversations");
  host.append(field("显示静默会话", quiet), rows);
  let epoch = 0;
  async function load(before = "") {
    const selected = ++epoch;
    const q = new URLSearchParams({ includeQuiet: quiet.checked ? "1" : "0", before });
    const page = await ctx.read(pathFor(ctx.bot.id) + "/conversations?" + q);
    if (selected !== epoch) return;
    if (!before) rows.replaceChildren();
    rows.querySelector(".bot-more")?.remove();
    const titles = new Map(ctx.threads().map(t => [t.threadId, t.title]));
    for (const c of page.data) {
      const row = button("", () => ctx.thread(c.conversationId), "bot-conversation");
      row.disabled = !c.conversationId;
      row.append(el("span", "bot-tag", labels[c.role] || c.role), group("bot-conversation-name",
        el("strong", "", titles.get(c.conversationId) || c.conversationId || "创建状态 · " + c.creationStatus),
        el("small", "muted", engineLabel(c.engine) + " · " + c.cwd)), el("time", "muted", new Date(c.createdAt).toLocaleDateString()));
      rows.append(row);
    }
    if (page.nextCursor) rows.append(button("加载更多", () => load(page.nextCursor), "ghost bot-more"));
    if (!rows.childElementCount) rows.append(el("p", "bot-empty", "还没有关联对话"));
  }
  quiet.onchange = () => load().catch(ctx.error);
  await load();
}

async function openChat(ctx, role) {
  const path = pathFor(ctx.bot.id) + "/conversations";
  async function locate(requestId) {
    let before = "";
    do {
      const page = await ctx.read(path + "?limit=100&includeQuiet=1&before=" + encodeURIComponent(before));
      const found = page.data.find(c => requestId ? c.requestId === requestId : c.role === "home" && c.conversationId);
      if (found) return found;
      before = page.nextCursor;
    } while (before && !requestId);
  }
  if (role === "home") {
    const existing = await locate();
    if (ctx.signal.aborted) return;
    if (existing) { ctx.thread(existing.conversationId); return; }
  }
  const write = writer(ctx.api);
  dialog(role === "home" ? "开启主对话" : "新建专项对话", [field("首条消息", input("message", "", "textarea", true), true)], "发送", async data => {
    const receipt = await write(path, { role, message: data.get("message"), expectedRevision: ctx.bot.revision });
    // Close the editor immediately after acceptance. Never repeat a create
    // just because the engine did not bind its conversation synchronously.
    void (async () => {
      if (receipt.targetId) return ctx.thread(receipt.targetId);
      ctx.toast("已排队，正在创建对话");
      for (let i = 0; i < 10 && !ctx.signal.aborted; i++) {
        await new Promise(resolve => setTimeout(resolve, 800));
        if (ctx.signal.aborted) return;
        const found = await locate(receipt.requestId);
        if (found?.conversationId) return ctx.thread(found.conversationId);
        if (["failed", "cancelled", "unknown"].includes(found?.creationStatus)) break;
      }
      ctx.go({ view: "bot", bot: ctx.bot.id, tab: "conversations" });
    })().catch(ctx.error);
  });
}

async function botHome(ctx, host) {
  const { bot } = ctx;
  const target = bot.defaultAgent;
  const title = el("h1", "", bot.name);
  const identity = group("bot-identity", title, el("span", "muted", "@" + bot.slug), el("span", "bot-tag", stateNames[bot.status]));
  const agent = el("span", "muted", engineLabel(target.engine) + " · " + target.nodeId);
  ctx.nodes().then(nodes => {
    const node = nodes.find(n => n.nodeId === target.nodeId);
    const account = agentChoices(node).find(c => c.engine === target.engine && c.nodeAccountId === target.nodeAccountId);
    agent.textContent = [account?.label || engineLabel(target.engine) + " · " + (target.nodeAccountId || "默认账号"),
      node ? nodeName(node) : target.nodeId, target.model, target.effort].filter(Boolean).join(" · ");
  }).catch(ctx.error);
  const tab = sections.some(([key]) => key === ctx.route.tab) ? ctx.route.tab : "items";
  const write = writer(ctx.api);
  const change = async status => {
    if (status === "archived" && !confirm("归档“" + bot.name + "”？归档后仍可在收件箱筛选该 Bot。")) return;
    await write(pathFor(bot.id), { status, expectedRevision: bot.revision }, "PATCH");
    ctx.reload();
  };
  const actions = group("bot-actions", button("编辑配置", () => editBot(ctx, bot)));
  if (bot.status !== "archived") {
    actions.prepend(button("进入主对话", () => openChat(ctx, "home"), "primary"),
      button("新建专项对话", () => openChat(ctx, "side"), "secondary"));
    actions.append(bot.status === "active" ? button("暂停", () => change("paused")) : button("恢复", () => change("active")),
      button("归档", () => change("archived")));
  } else actions.append(button("取消归档", () => change("paused")));
  const links = group("bot-chips", ...bot.views.map(v => viewLink(ctx, v)));
  host.append(group("bot-header", identity, agent, bot.description && el("p", "", bot.description), actions, links),
    tabs(sections, tab, key => ctx.go({ view: "bot", bot: bot.id, tab: key }), "Bot 页面"));
  const area = group("bot-content");
  host.append(area);
  if (tab === "config") configuration(ctx, area);
  else if (tab === "conversations") await conversations(ctx, area);
  else if (tab === "automations") await mountAutomations(ctx, area, { nodeName, agentChoices });
  else await mountInbox(ctx, area);
}

export function installBots(ui) {
  const workspace = document.querySelector("#botWorkspace");
  const nav = document.querySelector("#botNav");
  const inbox = nav.querySelector("#botInboxLink"), list = nav.querySelector("#botNavList");
  const expand = nav.querySelector("#botExpand"), create = nav.querySelector("#botCreate");
  let active, pendingEditor, visible = false, bots = [], summary, timer, generation = 0, catalogEpoch = 0;
  const edits = new Map();
  const fail = error => { if (error.name !== "AbortError") ui.toast(error.message); };
  const navigate = (route, replace) => ui.navigate(route, !!replace);
  document.addEventListener("bot-error", e => fail(e.detail));
  inbox.onclick = () => navigate({ view: "inbox" });
  create.onclick = () => {
    pendingEditor?.abort();
    pendingEditor = new AbortController();
    const { signal } = pendingEditor;
    const ctx = { ...ui, signal, route: {}, go: route => { if (!signal.aborted) navigate(route); },
      read: path => ui.api(path, { signal }) };
    void editBot(ctx).catch(fail);
  };
  try { list.hidden = localStorage.getItem("mira.bots.collapsed") === "1"; } catch { /* optional */ }
  expand.setAttribute("aria-expanded", String(!list.hidden));
  expand.onclick = () => {
    list.hidden = !list.hidden;
    expand.setAttribute("aria-expanded", String(!list.hidden));
    try { localStorage.setItem("mira.bots.collapsed", list.hidden ? "1" : "0"); } catch { /* optional */ }
  };

  function paintCounts() {
    const counts = new Map((summary?.byBot || []).map(b => [b.botId, b.needsYou]));
    badge(inbox.querySelector(".bot-count"), summary?.global?.needsYou || 0);
    inbox.setAttribute("aria-current", active?.route.view === "inbox" ? "page" : "false");
    for (const row of list.children) {
      badge(row.querySelector(".bot-count"), counts.get(row.dataset.botId) || 0);
      row.setAttribute("aria-current", active?.bot?.id === row.dataset.botId ? "page" : "false");
    }
  }
  function drawNav() {
    const rows = new Map([...list.children].map(r => [r.dataset.botId, r]));
    let index = 0;
    for (const bot of bots) {
      if (bot.status === "archived") continue;
      const row = rows.get(bot.id) || button("", () => navigate({ view: "bot", bot: bot.id }), "bot-nav-link");
      row.dataset.botId = bot.id;
      if (row.title !== bot.name || row.dataset.status !== bot.status) {
        row.title = bot.name;
        row.dataset.status = bot.status;
        row.replaceChildren(el("span", "bot-monogram", Array.from(bot.name)[0]), el("span", "bot-nav-name", bot.name), el("span", "bot-count"));
        if (bot.status === "paused") row.append(el("small", "muted", "已暂停"));
      }
      if (list.children[index] !== row) list.insertBefore(row, list.children[index] || null);
      index++;
    }
    while (list.children.length > index) list.lastElementChild.remove();
    paintCounts();
  }
  async function refreshCounts() {
    if (!visible || document.hidden) return;
    const seq = ++generation;
    const result = await ui.api("/v1/inbox/summary");
    if (seq !== generation) return;
    summary = result;
    paintCounts();
  }
  async function refreshNav() {
    if (!visible || document.hidden) return;
    // A slow or unavailable summary must not block opening a decision.
    void refreshCounts().catch(() => {});
    const seq = ++catalogEpoch;
    try {
      const result = await ui.api("/v1/bots?includeArchived=1");
      if (seq !== catalogEpoch) return;
      bots = result.data || [];
      drawNav();
    } catch { /* Retain the last successful catalog. */ }
  }
  function schedule() {
    clearTimeout(timer);
    if (visible && !document.hidden) timer = setTimeout(async () => {
      await Promise.allSettled([refreshCounts(), active?.tick?.()]);
      schedule();
    }, 15000);
  }
  document.addEventListener("visibilitychange", () => {
    schedule();
    if (visible && !document.hidden) {
      if (active && !document.querySelector("dialog[open]") && !active.busy) active.reload();
      else void refreshNav();
    }
  });
  function leave() {
    pendingEditor?.abort();
    pendingEditor = null;
    document.querySelector("dialog.bot-dialog[open]")?.close();
    if (!active) return;
    active.controller.abort();
    active = null;
    workspace.replaceChildren();
    workspace.hidden = true;
    workspace.closest("#agentView").classList.remove("bot-open");
    paintCounts();
  }
  function setVisible(on, authenticated, opening) {
    if (!on) leave();
    if (!authenticated) { bots = []; summary = null; edits.clear(); drawNav(); }
    if (on === visible) return;
    visible = on;
    generation++;
    catalogEpoch++;
    if (on && !opening) void refreshNav();
    schedule();
  }
  async function open(route, force = false) {
    const selecting = route.item || route.decision;
    const previousList = !force && (selecting || active?.route.item || active?.route.decision) && active?.listState?.();
    leave();
    const controller = new AbortController(), { signal } = controller;
    const ctx = { ...ui, controller, signal, route, edits, previousList,
      api: (path, options) => {
        if (options?.method && path !== "/v1/inbox/read") ctx.listState = null;
        return ui.api(path, options);
      },
      read: path => ui.api(path, { signal }),
      go: (next, replace) => { if (!signal.aborted) navigate(next, replace); },
      thread: id => { if (!signal.aborted) ui.thread(id); },
      reload: () => { if (!signal.aborted) void open(route, true); },
      error: err => { if (!signal.aborted) fail(err); },
    };
    active = ctx;
    workspace.hidden = false;
    workspace.closest("#agentView").classList.add("bot-open");
    workspace.scrollTop = 0;
    const host = group("bot-page");
    const refresh = button("刷新", ctx.reload, "ghost bot-refresh");
    workspace.replaceChildren(host);
    host.append(el("p", "bot-empty", "正在加载…"));
    try {
      const [, bot] = await Promise.all([previousList && selecting ? null : refreshNav(),
        route.view === "bot" ? ctx.read(pathFor(route.bot)) : null]);
      if (signal.aborted) return;
      Object.assign(ctx, { bot, bots });
      paintCounts();
      host.replaceChildren(refresh);
      document.title = (bot?.name || "待我处理") + " · Mira";
      if (bot) await botHome(ctx, host);
      else {
        const header = group("bot-header", el("h1", "", "待我处理"));
        host.append(header);
        if (route.bot && route.bot !== "unbound") {
          const selected = bots.find(b => route.bot === b.id || route.bot === b.slug);
          if (selected) header.append(button("打开 " + selected.name, () => ctx.go({ view: "bot", bot: selected.id }), "bot-chip"));
        }
        await mountInbox(ctx, host);
      }
    } catch (error) {
      if (!signal.aborted) host.replaceChildren(group("bot-empty", el("p", "error", error.message), button("重新加载", ctx.reload, "secondary"),
        button("返回收件箱", () => ctx.go({ view: "inbox" }))));
    }
  }
  return { setVisible, open, leave, get active() { return !!active; } };
}
