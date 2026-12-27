import { button, dialog, el, external, field, group, input, select, tabs, writer } from "./bot-ui.js";

export const buckets = [
  ["needs_you", "待我拍板"], ["suggested", "建议关注"], ["active", "进行与等待"],
  ["snoozed", "稍后提醒"], ["closed", "已结束"],
];
const labels = { suggested: "建议关注", planned: "已计划", working: "进行中", waiting: "等待中", done: "已完成", cancelled: "已忽略" };
const delivery = { queued: "已决定 · 等待执行", dispatching: "已决定 · 等待执行", running: "已决定 · 执行中",
  completed: "已完成", failed: "执行失败", cancelled: "投递已取消", unknown: "执行状态未知，请查看会话", unavailable: "原会话不可用" };
const retryable = value => ["failed", "cancelled", "unavailable"].includes(value);
const itemPath = id => "/v1/bots/items/" + encodeURIComponent(id);
const decisionPath = id => "/v1/bots/decisions/" + encodeURIComponent(id);
const time = stamp => stamp ? new Date(stamp).toLocaleString("zh-CN", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" }) : "";
const uid = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;

export function decisionStatus(d) {
  if (d.status === "withdrawn") return "已撤回";
  if (d.status === "superseded") return "已被新问题替换";
  if (d.resolveMode === "record") return d.answer?.closeItem ? "已记录 · 已结案" : "已记录";
  return delivery[d.deliveryUnavailable ? "unavailable" : d.deliveryStatus] || "已决定";
}

// Keep an independent cursor for each input stream. Re-sort the union after
// each load so long waits never disappear behind a busy working queue.
export function inboxPager(read, bot, bucket) {
  const cursors = new Map((bucket === "active" ? ["active", "waiting"] : [bucket]).map(key => [key, ""]));
  const rows = new Map();
  return async (fetchPage = read) => {
    const pages = await Promise.all([...cursors].map(async ([key, cursor]) => {
      const q = new URLSearchParams({ bucket: key, limit: "30" });
      if (bot) q.set("bot", bot);
      if (cursor) q.set("cursor", cursor);
      return [key, await fetchPage("/v1/inbox?" + q)];
    }));
    for (const [key, page] of pages) {
      for (const row of page.data || []) rows.set(row.id, row);
      if (page.nextCursor) cursors.set(key, page.nextCursor);
      else cursors.delete(key);
    }
    const items = [...rows.values()].sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt) || b.id.localeCompare(a.id));
    return { items, more: cursors.size > 0 };
  };
}

function references(ctx, item, d) {
  const links = group("bot-chips");
  const seen = new Set();
  for (const ref of [...(d?.references || []), ...(item.references || [])]) {
    const key = ref.url || [ref.nodeId, ref.path].join("/");
    if (seen.has(key)) continue;
    seen.add(key);
    const title = ref.label || ref.name || ref.title || ref.path || ref.url;
    if (ref.url) links.append(external(title, ref.url));
    else if (ref.nodeId && ref.path) links.append(button(title, () => ctx.file(ref.nodeId, ref.path), "bot-chip"));
    else if (title) links.append(el("span", "bot-chip", title));
  }
  return links;
}

function showDispatch(ctx, d) {
  const choices = ctx.threads().filter(t => !t.parentThreadId && !t.archived);
  const target = select("target", [
    ...(d.botId ? [["side", "新建专项对话"]] : []),
    ...choices.map(t => [t.threadId, t.title || t.threadId]),
    ["other", "指定其他会话 ID"],
  ]);
  const other = input("other");
  const idField = field("会话 ID", other, true);
  target.onchange = () => { idField.hidden = target.value !== "other"; other.required = !idField.hidden; };
  target.onchange();
  const write = writer(ctx.api);
  dialog("补发已保存的决定", [field("接收会话", target, true), idField], "确认补发", async () => {
    const id = target.value === "other" ? other.value.trim() : target.value;
    if (id !== "side" && !uid.test(id)) throw new Error("请输入有效的会话 ID");
    const res = await write(decisionPath(d.id) + "/dispatch", { expectedRevision: d.revision,
      ...(id === "side" ? { newSide: true } : { replyConversationId: id }) });
    ctx.toast(decisionStatus(res));
    ctx.reload();
  });
}

function showOutcome(ctx, d, host) {
  const live = group("bot-result");
  live.setAttribute("role", "status");
  const draw = current => {
    const retry = current.deliveryUnavailable || retryable(current.deliveryStatus);
    live.classList.toggle("attention", retry);
    live.replaceChildren(el("strong", "", decisionStatus(current)));
    if (retry) live.append(button("补发", () => showDispatch(ctx, current), "secondary"));
    if (current.replyConversationId && !current.deliveryUnavailable) {
      live.append(button("进入对话", () => ctx.thread(current.replyConversationId)));
    }
    const a = current.answer;
    if (!a) return;
    const details = el("details", "bot-fold");
    details.append(el("summary", "", "查看已提交的答案"));
    const options = current.choice?.options || [];
    const text = (a.selected || []).map(id => options.find(o => o.id === id)?.label || id).join("、");
    for (const value of [text, a.draft, a.comment]) if (value) details.append(el("p", "bot-prose", value));
    if (details.children.length > 1) live.append(details);
  };
  draw(d);
  host.append(live);
  if (["queued", "running", "dispatching"].includes(d.deliveryStatus)) {
    ctx.tick = async () => {
      const latest = await ctx.read(decisionPath(d.id));
      if (latest.deliveryStatus !== d.deliveryStatus || latest.revision !== d.revision) {
        d = latest;
        draw(latest);
        if (!["queued", "running", "dispatching"].includes(d.deliveryStatus)) ctx.tick = null;
      }
    };
  }
}

function decisionForm(ctx, item, d, next) {
  const form = el("form", "bot-answer");
  const draft = ctx.edits.get(d.id) || { selected: d.choice?.recommended || [], text: d.draft?.text, comment: "" };
  const options = [];
  if (d.choice) {
    const list = el("fieldset", "bot-options");
    const multiple = d.choice.mode === "multiple";
    list.append(el("legend", "", multiple ? "可多选" : "请选择一项"));
    for (const option of d.choice.options) {
      const label = el("label", "bot-option");
      const check = input("choice", option.id, multiple ? "checkbox" : "radio");
      check.value = option.id;
      check.checked = draft.selected.includes(option.id);
      const desc = group("bot-option-text", el("strong", "", option.label));
      if (option.description) desc.append(el("small", "muted", option.description));
      label.append(check, desc);
      if (d.choice.recommended?.includes(option.id)) label.append(el("small", "bot-star", "★ 推荐"));
      options.push(check);
      list.append(label);
    }
    form.append(list);
  }
  let editor, comment;
  if (d.draft) {
    editor = input("draft", draft.text, "textarea");
    editor.readOnly = !d.draft.editable;
    editor.rows = Math.max(3, Math.min(12, editor.value.split("\n").length + 1));
    editor.setAttribute("aria-label", d.draft.label || "草稿");
    const count = el("small", "muted");
    const update = () => { count.textContent = Array.from(editor.value).length + " 字"; };
    update();
    editor.oninput = update;
    const copy = button("复制", async () => {
      try { await navigator.clipboard.writeText(editor.value); ctx.toast("已复制草稿"); }
      catch { editor.select(); ctx.toast("已选中草稿，请手动复制"); }
    });
    form.append(group("bot-draft-head", el("strong", "", (d.draft.label || "草稿") + (editor.readOnly ? " · 只读" : "")), count, copy), editor);
  }
  if (d.allowComment) {
    comment = input("comment", draft.comment, "textarea");
    comment.rows = 2;
    comment.placeholder = "补充意见（选填）";
    comment.setAttribute("aria-label", "补充意见");
    form.append(comment);
  }
  const selected = () => options.filter(o => o.checked).map(o => o.value);
  form.oninput = () => ctx.edits.set(d.id, { selected: selected(), text: editor?.value, comment: comment?.value });
  const record = d.resolveMode === "record";
  const submit = el("button", "primary", d.submitLabel || (record ? "记录并结案" : "确认并继续"));
  submit.type = "submit";
  const error = el("p", "bot-error");
  error.setAttribute("role", "alert");
  const write = writer(ctx.api);
  const actions = group("bot-actions", submit);
  const thread = d.replyConversationId || item.ownerConversationId || item.sourceConversationId;
  actions.append(button("稍后 24h", () => run("snooze")), button("忽略", () => run("cancel")));
  if (thread) actions.append(button("进入对话", () => ctx.thread(thread)));
  form.append(error, actions);
  async function run(action) {
    if (ctx.busy) return;
    if (action === "answer" && d.choice && !selected().length) { error.textContent = "请先选择一项"; return; }
    if (action === "cancel" && !confirm("忽略这个事项并撤回当前拍板提醒？")) return;
    ctx.busy = true;
    form.inert = true;
    error.textContent = "";
    try {
      let result;
      if (action === "answer") {
        const body = { expectedRevision: d.revision, selected: selected() };
        // A textarea normalizes CRLF. Omit unchanged drafts to retain exact bytes.
        if (d.draft?.editable && editor.value !== d.draft.text.replace(/\r\n?/g, "\n")) body.draft = editor.value;
        if (comment?.value) body.comment = comment.value;
        if (record) body.closeItem = "done";
        result = await write(decisionPath(d.id) + "/answer", body);
        ctx.toast(decisionStatus(result));
      } else {
        await write(itemPath(item.id), { expectedRevision: item.revision, ...(action === "snooze"
          ? { snoozeUntil: new Date(Date.now() + 86400000).toISOString() } : { state: "cancelled" }) }, "PATCH");
        ctx.toast(action === "snooze" ? "已推迟 24 小时" : "已忽略");
      }
      ctx.edits.delete(d.id);
      next(result);
    } catch (e) {
      if (e.status === 409 && e.current) {
        ctx.edits.delete(d.id);
        ctx.toast("其他设备已更新此决定");
        ctx.go({ ...ctx.route, decision: e.current.id, item: "" }, true);
      } else error.textContent = e.status === 409 ? "事项已更新，请刷新后再试。" : e.message;
    } finally { ctx.busy = false; form.inert = false; }
  }
  form.onsubmit = e => { e.preventDefault(); void run("answer"); };
  return form;
}

function renderItem(ctx, item, d, next) {
  const section = el("article", "bot-detail");
  const back = button("‹ 返回列表", () => ctx.go({ ...ctx.route, item: "", decision: "" }), "ghost bot-back");
  const badge = item.bot ? button(item.bot.name, () => ctx.go({ view: "bot", bot: item.bot.id }), "bot-chip") : el("span", "bot-chip", "普通对话");
  const meta = group("bot-chips", badge, ...(d?.badges || []).map(b => el("span", "bot-tag", b)), el("time", "muted", time(d?.createdAt || item.updatedAt)));
  section.append(back, meta, el("h2", "", d?.title || item.title));
  if (item.summary && item.summary !== d?.context) section.append(el("p", "bot-prose", item.summary));
  if (d?.recommendation) section.append(group("bot-recommend", el("strong", "", "推荐"), el("span", "bot-prose", d.recommendation)));
  if (d?.context) {
    const fold = el("details", "bot-fold");
    fold.open = !d.recommendation && (!item.summary || item.summary === d.context);
    fold.append(el("summary", "", "详细背景"), el("p", "bot-prose", d.context));
    section.append(fold);
  }
  section.append(references(ctx, item, d));
  if (d?.status === "open") section.append(decisionForm(ctx, item, d, next));
  else {
    if (d) showOutcome(ctx, d, section);
    if (item.openDecision) section.append(button("查看当前拍板", () => ctx.go({ ...ctx.route, item: "", decision: item.openDecision.id }), "secondary"));
    if (item.ownerConversationId && !d) section.append(button("进入对话", () => ctx.thread(item.ownerConversationId)));
  }
  for (const [name, value] of [["完成标准", item.doneMeans], ["等待原因", item.waitingReason], ["结案记录", item.resultNote], ["提醒时间", time(item.snoozeUntil)]]) {
    if (value) section.append(group("bot-fact", el("span", "muted", name), el("span", "bot-prose", value)));
  }
  if (ctx.bot && !item.openDecision) {
    const write = writer(ctx.api);
    const act = async (state) => {
      if (state === "work") await write(itemPath(item.id) + "/work", { expectedRevision: item.revision });
      else await write(itemPath(item.id), { expectedRevision: item.revision, state }, "PATCH");
      ctx.toast(state === "work" ? "已排队推进" : state === "done" ? "已结案" : "已重新打开");
      ctx.go({ ...ctx.route, item: item.id, decision: "", bucket: state === "done" ? "closed" : "active" }, true);
    };
    section.append(group("bot-actions", ...(item.closedAt ? [button("重新打开", () => act("planned"), "secondary")] :
      [button("开始推进", () => act("work"), "primary"), button("结案", () => act("done"), "secondary")])));
  }
  const history = (item.decisionHistory || []).filter(entry => entry.id !== d?.id);
  if (history.length) {
    const list = el("details", "bot-fold");
    list.append(el("summary", "", "其他决定 · " + history.length));
    for (const entry of history) list.append(button(entry.title + " · " + decisionStatus(entry), () => ctx.go({ ...ctx.route, decision: entry.id, item: "" })));
    section.append(list);
  }
  return section;
}

function createItem(ctx) {
  const write = writer(ctx.api);
  dialog("新建事项", [
    field("标题", input("title", "", "text", true), true),
    field("摘要", input("summary", "", "textarea"), true),
    field("完成标准", input("doneMeans"), true),
    field("状态", select("state", [["planned", "已计划"], ["suggested", "建议关注"], ["waiting", "等待中"]]), true),
  ], "创建", async data => {
    const item = await write(itemPath("upsert"), { botId: ctx.bot.id, ...Object.fromEntries(data) });
    ctx.go({ ...ctx.route, item: item.id, decision: "", bucket: item.bucket === "waiting" ? "active" : item.bucket });
  });
}

export async function mountInbox(ctx, host) {
  const { bot, route } = ctx;
  const bucket = buckets.some(([key]) => key === route.bucket) ? route.bucket : "needs_you";
  const filter = bot?.id || route.bot || "";
  const base = { view: route.view, bot: filter, bucket };
  const controls = group("bot-toolbar");
  if (bot) controls.append(button("＋ 新建事项", () => createItem(ctx), "secondary"));
  else {
    const source = select("bot", [["", "全部 Bot"], ...ctx.bots.map(b => [b.id, b.name]), ["unbound", "普通对话"]], ctx.bots.find(b => b.slug === filter)?.id || filter);
    source.setAttribute("aria-label", "按 Bot 筛选");
    source.onchange = () => ctx.go({ ...base, bot: source.value });
    controls.append(source);
  }
  const bar = tabs(buckets, bucket, key => ctx.go({ ...base, bucket: key }), "事项分组");
  const list = group("bot-item-list");
  const detail = group("bot-inspector");
  const split = group("bot-split", list, detail);
  const compact = () => getComputedStyle(split).display === "block";
  const explicit = route.decision || route.item;
  split.classList.toggle("detail-open", !!explicit);
  host.append(controls, bar, split);
  // A selection should not drop the loaded pages or move a long list back to
  // the beginning. Only carry rows across navigation within the same bucket.
  const key = JSON.stringify([route.view, filter, bucket]);
  const previous = ctx.previousList?.key === key ? ctx.previousList : null;
  ctx.previousList = null;
  const page = previous?.page || inboxPager(null, filter, bucket);
  let items = [], selected;
  function showRows(more) {
    list.replaceChildren();
    for (const item of items) {
      const pending = item.openDecision;
      const title = pending?.title || item.title;
      const row = button("", () => ctx.go({ ...base, ...(pending ? { decision: pending.id } : { item: item.id }) }), "bot-item");
      row.dataset.item = item.id;
      if (item.id === selected) row.setAttribute("aria-current", "true");
      row.classList.toggle("unread", item.unread);
      const status = pending ? (item.bucket === "snoozed" ? "稍后提醒" : "待拍板") : labels[item.state];
      const stamp = item.bucket === "snoozed" ? item.snoozeUntil : item.updatedAt;
      row.append(group("bot-row-meta", el("span", "", bot ? status : item.bot?.name || "普通对话"), el("time", "", time(stamp))),
        el("strong", "", title));
      const hint = retryable(item.replyRequestStatus) ? delivery[item.replyRequestStatus] :
        (pending?.recommendation || item.waitingReason || item.summary || status);
      if (hint && hint !== title) row.append(el("small", retryable(item.replyRequestStatus) ? "error" : "", hint));
      list.append(row);
    }
    if (more) list.append(button("加载更多", loadRows, "ghost bot-more"));
    if (!items.length) list.append(el("p", "bot-empty", bucket === "needs_you" ? "没有待拍板的事项" : "此分组暂无事项"));
  }
  let more = false;
  async function loadRows() {
    const state = await page(ctx.read);
    items = state.items;
    more = state.more;
    const top = list.scrollTop;
    showRows(more);
    list.scrollTop = top;
  }
  function next(result) {
    const following = compact() && bucket === "needs_you" && !result?.deliveryUnavailable && !retryable(result?.deliveryStatus)
      ? items.find(item => item.id !== selected && item.openDecision) : null;
    // Keep the last receipt visible, including the action to repair a failed delivery.
    ctx.go({ ...base, decision: following?.openDecision.id || result?.id || "" }, true);
  }
  const getDecision = route.decision ? ctx.read(decisionPath(route.decision)) : null;
  const fetchItem = async () => {
    const requested = await getDecision;
    const id = requested?.itemId || route.item;
    return { requested, item: id ? await ctx.read(itemPath(id)) : null };
  };
  if (previous) {
    ({ items, more } = previous);
    showRows(more);
    list.scrollTop = previous.top;
  }
  const [, data] = await Promise.all([previous ? null : loadRows(), fetchItem()]);
  ctx.listState = () => ({ key, page, items, more, top: list.scrollTop });
  let { requested, item } = data;
  if (!explicit && items.length && !compact()) {
    item = await ctx.read(itemPath(items[0].id));
  }
  if (item && bot && item.botId !== bot.id) throw new Error("该事项属于其他 Bot");
  if (!item) {
    detail.append(el("p", "bot-empty", items.length ? "选择事项查看详情" : "这里会显示事项详情与可用操作"));
    return;
  }
  selected = item.id;
  const d = (requested && item.decisionHistory?.find(entry => entry.id === requested.id)) || requested || item.openDecision || item.decisionHistory?.[0];
  const row = list.querySelector('[data-item="' + item.id + '"]');
  row?.setAttribute("aria-current", "true");
  detail.append(renderItem(ctx, item, d, next));
  if (document.hidden || ctx.signal.aborted || (!item.unread && !d?.unread)) return;
  const body = { itemId: item.id, itemRevision: item.revision };
  if (d) Object.assign(body, { decisionId: d.id, decisionRevision: d.revision });
  writer(ctx.api)("/v1/inbox/read", body).then(() => {
    if (!item.openDecision || item.openDecision.id === d?.id) {
      row?.classList.remove("unread");
      const entry = items.find(entry => entry.id === item.id);
      if (entry) entry.unread = false;
    }
  }).catch(() => { /* A later detail read will retry the observed revision. */ });
}
