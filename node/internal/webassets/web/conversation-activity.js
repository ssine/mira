import { engineLabel } from "./engines.js";
import { formatDuration, drawnSpans, modelPhases } from "./conversation-timeline.js";

const priorities = ["waiting", "failed", "unknown", "unread", "running", "interrupted", "idle"];
const labels = { waiting: "等你回答", failed: "失败", unknown: "待确认", unread: "未读", running: "进行中", interrupted: "已中断", idle: "最近" };

export function activityGroup(state, unread, question) {
  if (question && state === "running") return "waiting";
  if (["unknown", "failed", "running", "interrupted"].includes(state)) return state;
  return unread ? "unread" : "idle";
}

const el = (tag, name, text = "") => {
  const item = document.createElement(tag);
  item.className = name;
  item.textContent = text;
  return item;
};

// Only the selected preview reads a timeline. Never open a runtime or acknowledge
// a message on the basis of a preview, including while a poll changes its order.
export class ActivityView {
  constructor({ root, toggle, getRows, load, openThread, compare, newThread, formatReply }) {
    Object.assign(this, { root, toggle, getRows, load, openThread, compare, formatReply });
    const find = selector => root.querySelector(selector);
    this.list = find("#agentActivityList");
    this.preview = find("#activityPreview");
    this.query = find("#activityQuery");
    this.action = find("#activityCompare");
    this.scope = "all";
    this.selected = new Map();
    this.tabs = [...find("#activityFilters").children];
    for (const tab of this.tabs) {
      tab.append(el("small", "activity-count"));
      tab.addEventListener("click", () => {
        this.scope = tab.dataset.scope;
        this.render(true);
      });
    }
    this.query.addEventListener("input", () => this.render(true));
    toggle.addEventListener("click", () => this.open());
    find("[data-close-popover]").addEventListener("click", () => root.close());
    find("#activityNew").addEventListener("click", () => { root.close(); newThread(); });
    find("#activityReturn").addEventListener("click", () => {
      root.classList.remove("previewing");
      this.list.querySelector('[aria-current="true"]')?.focus();
    });
    find("#activityClear").addEventListener("click", () => {
      this.selected.clear();
      for (const input of this.list.querySelectorAll("input")) input.checked = false;
      this.syncSelection();
    });
    this.action.addEventListener("click", () => {
      if (this.action.disabled) return;
      const members = [...this.selected.values()];
      root.close();
      this.compare(members);
    });
    root.addEventListener("close", () => {
      this.request?.abort();
      this.previewKey = null;
      this.preview.replaceChildren();
      this.list.replaceChildren();
      this.rows = [];
      this.selected.clear();
      toggle.setAttribute("aria-expanded", "false");
    });
    this.list.addEventListener("change", event => {
      const input = event.target;
      const row = this.rows.find(r => r.id === input.value);
      if (!row) return;
      if (input.checked) this.selected.set(row.id, { threadId: row.id, engine: row.engine });
      else this.selected.delete(row.id);
      this.syncSelection();
    });
    this.list.addEventListener("click", event => {
      const id = event.target.closest("[data-activity-id]")?.dataset.activityId;
      if (!id) return;
      if (this.current === id && find(".activity-preview").getClientRects().length) return this.visit(id);
      this.current = id;
      root.classList.add("previewing");
      this.showPreview();
      if (find("#activityReturn").getClientRects().length) find("#activityReturn").focus();
    });
  }

  visit(id, message) {
    this.root.close();
    this.openThread(id, message?.seq, message?.role);
  }

  open() {
    if (this.root.open) return;
    this.scope = "all";
    this.query.value = "";
    this.current = null;
    this.signature = "";
    this.root.classList.remove("previewing");
    this.root.showModal();
    this.toggle.setAttribute("aria-expanded", "true");
    this.render(true);
  }

  syncSelection() {
    const count = this.selected.size;
    this.action.disabled = count < 2;
    this.root.querySelector("#activityClear").hidden = count === 0;
    this.root.querySelector("#activitySelection").textContent = count ? `已选 ${count} / 6` : "勾选 2 至 6 段对话并排比较";
    for (const input of this.list.querySelectorAll("input")) input.disabled = input.hasAttribute("data-child") || (!input.checked && count >= 6);
  }

  render(reset = false) {
    if (!this.root.open) return;
    const rows = this.getRows();
    const term = this.query.value.trim().toLocaleLowerCase();
    const signature = JSON.stringify([this.scope, term, rows]);
    if (signature === this.signature) return;
    this.signature = signature;
    const known = new Set(rows.map(row => row.id));
    for (const id of this.selected.keys()) if (!known.has(id)) this.selected.delete(id);
    const matching = rows.filter(row => !term || [row.title, row.project, row.machine, row.model, engineLabel(row.engine)]
      .some(value => value?.toLocaleLowerCase().includes(term)));
    const matches = (row, scope) => scope === "all" || (scope === "attention"
      ? ["waiting", "failed", "unknown"].includes(row.group) : scope === "unread" ? row.unread : row.group === "running");
    this.root.querySelector("#activityScope").textContent = `已加载 ${rows.length} 段对话`;
    for (const tab of this.tabs) {
      tab.lastElementChild.textContent = matching.filter(row => matches(row, tab.dataset.scope)).length;
      tab.setAttribute("aria-pressed", String(this.scope === tab.dataset.scope));
    }
    this.rows = matching.filter(row => matches(row, this.scope))
      .sort((a, b) => priorities.indexOf(a.group) - priorities.indexOf(b.group) || b.time - a.time);
    if (!this.rows.some(row => row.id === this.current)) {
      this.current = this.rows[0]?.id;
      this.root.classList.remove("previewing");
    }
    const focus = this.list.contains(document.activeElement) ? document.activeElement : null;
    const fragment = document.createDocumentFragment();
    let restore = null;
    for (const row of this.rows) {
      const line = el("div", "activity-row");
      line.dataset.group = row.group;
      const check = el("input", "activity-check");
      check.type = "checkbox";
      check.value = row.id;
      if (row.child) {
        check.dataset.child = "";
        check.title = "子对话可以单独阅读";
      }
      check.checked = this.selected.has(row.id);
      check.setAttribute("aria-label", `选择${row.title}参与比较`);
      const label = el("label", "activity-pick");
      label.append(check);
      const button = el("button", "activity-thread");
      button.type = "button";
      button.dataset.activityId = row.id;
      button.title = row.title;
      const status = row.group === "idle" ? "" : labels[row.group] + (row.unread && row.group !== "unread" ? " · 未读" : "");
      button.append(el("strong", "", row.title), el("time", "", row.when),
        el("small", "", [row.project, engineLabel(row.engine), row.model, row.machine].filter(Boolean).join("  ·  ")),
        el("span", "activity-state", status));
      if (focus?.dataset.activityId === row.id) restore = button;
      if (focus?.value === row.id) restore = check;
      line.append(label, button);
      fragment.append(line);
    }
    if (!this.rows.length) fragment.append(el("p", "activity-empty", term ? "没有匹配的对话" : "这里暂时没有对话"));
    const top = this.list.scrollTop;
    this.list.replaceChildren(fragment);
    this.list.scrollTop = reset ? 0 : top;
    this.syncSelection();
    this.showPreview();
    restore?.focus({ preventScroll: true });
  }

  showPreview() {
    for (const button of this.list.querySelectorAll("button")) button.setAttribute("aria-current", String(button.dataset.activityId === this.current));
    const row = this.rows.find(r => r.id === this.current);
    const key = JSON.stringify(row && [row.id, row.title, row.group, row.question, row.model, row.machine, row.project, row.revision]);
    if (this.previewKey === key) return;
    this.previewKey = key;
    this.request?.abort();
    this.preview.replaceChildren();
    this.preview.parentElement.scrollTop = 0;
    if (!row) {
      this.preview.append(el("p", "activity-empty", "当前筛选没有匹配的对话"));
      return;
    }
    const open = el("button", "activity-open", "打开对话 →");
    open.type = "button";
    open.addEventListener("click", () => this.visit(row.id));
    const info = el("p", "activity-kicker", [labels[row.group], engineLabel(row.engine), row.model].filter(Boolean).join("   /   "));
    const body = el("div", "activity-sample", "正在读取最近消息…");
    this.preview.append(info, el("h2", "", row.title), el("p", "activity-origin", [row.machine, row.project].filter(Boolean).join("  ·  ")), body, open);
    const controller = this.request = new AbortController();
    this.load(row, controller.signal).then(data => {
      if (controller.signal.aborted) return;
      const lane = data.lanes?.find(l => l.threadId === row.id);
      const messages = lane?.messages || [];
      const user = messages.findLast(m => m.role === "user");
      const reply = messages.findLast(m => m.role === "assistant" && (!user || m.at >= user.at));
      body.replaceChildren();
      const turn = lane?.turns?.at(-1);
      if (turn && turn.end > turn.start) body.append(turnStrip(lane, turn));
      for (const message of [user, reply]) {
        if (!message?.preview) continue;
        const button = el("button", "activity-message");
        button.type = "button";
        const text = el("span", "");
        text.append(message === reply && this.formatReply ? this.formatReply(message.preview) : message.preview);
        button.append(el("small", "", message === user ? "最近提问  ↗" : "最近回复  ↗"), text);
        button.addEventListener("click", () => this.visit(row.id, message));
        body.append(button);
      }
      if (row.question) body.append(el("p", "", row.question));
      if (!user?.preview && !reply?.preview && !row.question) body.append(el("p", "muted", "暂无可预览的消息"));
    }).catch(() => {
      if (!controller.signal.aborted) body.textContent = row.question || "暂时无法预览，可打开对话查看记录。";
    });
  }
}

function turnStrip(lane, turn) {
  const tools = (lane.tools || []).filter(t => t.start >= turn.start && t.start <= turn.end && (!t.turnId || t.turnId === turn.id));
  const x = t => Math.min(100, Math.max(0, (t - turn.start) * 100 / (turn.end - turn.start)));
  const strip = el("div", "activity-strip");
  strip.append(el("small", "", `最近一轮 · ${turn.open ? "已观测 " : ""}${formatDuration(turn.end - turn.start)} · ${tools.length} 次工具调用`));
  const track = el("div", "activity-track");
  for (const [type, items] of [["model", modelPhases({ turns: [turn], tools }).map(([start, end]) => ({ start, end }))], ["tool", tools]]) {
    for (const span of drawnSpans(items, x, { narrow: .5, gap: .2 })) {
      const region = el("i", type);
      region.style.left = `${span.left}%`;
      region.style.width = `${Math.max(.3, span.right - span.left)}%`;
      track.append(region);
    }
  }
  const legend = el("small", "activity-legend");
  legend.append(el("span", "", "模型阶段"), el("span", "", "工具调用"));
  strip.append(track, legend);
  return strip;
}
