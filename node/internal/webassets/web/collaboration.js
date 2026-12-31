import { engineLabel } from "./engines.js";
import { buildThreadTree } from "./thread-list.js";

const $ = selector => document.querySelector(selector);
const statusName = { queued: "排队中", dispatching: "正在投递", running: "执行中", completed: "已完成", failed: "失败", cancelled: "已取消", unknown: "待确认" };
const stateName = { active: "协作中", paused: "已暂停", stopped: "已停止" };
const base = "/v1/collaboration/";
// Keep uploaded paths only for the lifetime of the pending submission.
const stagedInputs = new WeakMap();
const make = (tag, text, css) => {
  const el = document.createElement(tag);
  el.textContent = text;
  if (css) el.className = css;
  return el;
};

// Only the sidebar projection gets the additional parent edge. Native thread
// lists, archive/fork actions and account handoff keep their original scope.
export function collaborationTree(threads, parents, unloaded) {
  if (!parents.size) return threads;
  const byID = new Map(threads.map(t => [t.threadId, t]));
  const counts = new Map(unloaded);
  for (const t of threads) {
    const parent = parents.get(t.threadId);
    if (parent && byID.has(parent) && !t.parentThreadId) counts.set(parent, (counts.get(parent) || 0) + 1);
  }
  return threads.map(t => {
    const parent = parents.get(t.threadId);
    const count = counts.get(t.threadId);
    if (!parent && !count) return t;
    return {
      ...t,
      ...(!t.parentThreadId && byID.has(parent) ? { parentThreadId: parent, listRoot: false, collaborationChild: true } : {}),
      ...(count ? { childCount: (t.childCount || 0) + count, subagentCount: undefined, collaborationParent: true } : {}),
    };
  });
}

// Engine catalogs count each delegated main session as a root in its own
// execution directory. Subtract it once, even when it is outside the page.
// A loaded child with no usable parent must remain reachable as a root.
export function sidebarTree(threads, parents, projects, edges, projectForThread) {
  const groups = new Map(projects.map(p => [p.key, { ...p, threads: [] }]));
  const loaded = new Set(threads.map(t => t.threadId));
  const links = new Map(parents);
  const missing = new Map();
  const subtract = thread => {
    const group = groups.get(projectForThread(thread).key);
    if (!group) return;
    group.count--;
    if (group.count <= 0) groups.delete(group.key);
  };
  for (const edge of edges ?? []) {
    links.set(edge.threadId, edge.parentId);
    if (loaded.has(edge.threadId)) continue;
    subtract(edge);
    missing.set(edge.parentId, (missing.get(edge.parentId) || 0) + 1);
  }
  const projected = collaborationTree(threads, links, missing);
  const { roots, parentById } = buildThreadTree(projected);
  for (const thread of projected) {
    if (thread.collaborationChild && parentById.has(thread.threadId)) subtract(thread);
  }
  for (const entry of roots) {
    const project = projectForThread(entry.thread);
    if (!groups.has(project.key)) groups.set(project.key, { ...project, threads: [] });
    groups.get(project.key).threads.push(entry);
  }
  return { groups, parentById };
}

export class Collaboration {
  parents = new Map();
  waiting = new Set();
  sources = new Map();
  pending = null;
  overview = null;
  threadId = null;
  constructor(deps) {
    Object.assign(this, deps);
    this.dialog = $("#collaborationDialog");
    this.button = $("#collaborationOpen");
    this.button.addEventListener("click", () => this.run(() => this.open()));
    $("#collabCancel").onclick = () => this.dialog.close();
    $("#collabTemplate").onchange = () => this.edit(this.templates.find(t => t.id === $("#collabTemplate").value));
    $("#collabSave").onclick = () => this.run(() => this.save());
    $("#collabDelete").onclick = () => this.run(() => this.remove());
    $("#collabApply").onclick = () => this.run(() => this.apply());
    $("#collabUpdateTargets").onclick = () => this.run(() => this.updateTargets());
    $("#collabClear").onclick = () => { this.pending = null; this.paint(); this.syncComposer(); this.dialog.close(); };
    $("#collabPause").onclick = () => this.run(() => this.control(this.overview.state === "paused" ? "active" : "paused"));
    $("#collabStop").onclick = () => this.run(() => this.control("stopped"));
    $("#collabCompare").onclick = () => this.run(() => this.compare());
  }

  async run(fn) {
    try { $("#collabError").textContent = ""; await fn(); }
    catch (e) {
      if (this.dialog.open) $("#collabError").textContent = e.message;
      else this.toast(e.message);
    }
  }
  post(path, body) {
    return this.api(base + path, { method: "POST", body: JSON.stringify(body) });
  }
  async open() {
    const id = this.getThreadId();
    const templates = await this.api(base + "templates" + (id ? "?threadId=" + encodeURIComponent(id) : ""));
    if (id !== this.getThreadId()) return;
    this.templates = templates.data;
    this.picker();
    const initialTargets = this.pending?.targets || this.templates[0]?.targets || this.overview?.targets || [];
    this.participantPicker.open(initialTargets);
    this.edit(this.pending || this.templates[0]);
    $("#collabClear").hidden = !this.pending;
    $("#collabUpdateTargets").hidden = !id;
    $("#collabHost").textContent = "当前对话负责主持。每位参与者会各自收到完整原文，主持人按需安排独立工作目录。";
    this.paint();
    this.dialog.showModal();
    if (id) await this.refresh(true);
  }

  picker() {
    $("#collabTemplate").replaceChildren(...this.templates.map(t => new Option(t.id === "current" ? t.name + "（当前版本）" : t.name, t.id)));
  }
  edit(template) {
    if (!template) return;
    $("#collabTemplate").value = template.id;
    $("#collabName").value = template.name;
    $("#collabPrompt").value = template.prompt;
    const copy = template.id === "auto" || template.id === "current";
    $("#collabDelete").hidden = copy;
    $("#collabSave").textContent = copy ? "另存为模板" : "保存模板";
    $("#collabUseAgents").checked = template.targets?.length > 0 || template.prompt.includes("{{selected_agents}}");
    const sync = () => {
      $("#collabTargets").hidden = !$("#collabUseAgents").checked;
      $("#collabHost").hidden = !$("#collabUseAgents").checked;
    };
    $("#collabUseAgents").onchange = sync;
    sync();
  }
  template() {
    const template = this.templates.find(t => t.id === $("#collabTemplate").value);
    return { id: template?.id || "", revision: template?.revision || 0, name: $("#collabName").value.trim(), prompt: $("#collabPrompt").value };
  }
  async save() {
    const data = this.template();
    if (data.id === "auto" && data.name === "自动协作") data.name = "我的自动协作";
    const saved = await this.post("templates", data);
    this.templates = [...this.templates.filter(t => t.id !== saved.id), saved];
    this.picker();
    this.edit(saved);
    $("#collabError").textContent = "模板已保存。已启用的对话继续使用原版本。";
  }
  async remove() {
    const t = this.template();
    if (t.id === "auto" || !confirm("删除这个自定义模板？已启用的对话不受影响。")) return;
    await this.post("templates", { id: t.id, revision: t.revision, action: "delete" });
    this.templates = this.templates.filter(v => v.id !== t.id);
    this.picker();
    this.edit(this.templates[0]);
  }
  async updateTargets() {
    const id = this.getThreadId();
    if (!id) throw new Error("请先打开一个对话");
    const targets = $("#collabUseAgents").checked ? this.participantPicker.selection() : [];
    const res = await this.post("targets", { threadId: id, targets });
    const count = (res.targets || []).length;
    $("#collabError").textContent = count > 0
      ? `已更新调研 Agent 组（共 ${count} 位，下轮生效）`
      : "已清空参与者组，切换为单 Agent 执行";
    await this.refresh(true);
  }
  async apply() {
    const data = this.template();
    if (!data.name || !data.prompt.trim()) throw new Error("请填写模板名称和指令");
    const targets = $("#collabUseAgents").checked ? this.participantPicker.selection() : [];
    if (!targets.length && data.prompt.includes("{{selected_agents}}")) throw new Error("单 Agent 模板请移除参与者变量");
    this.pending = { ...data, targets };
    this.dialog.close();
    this.paint();
    this.syncComposer();
    $("#conversationInput").focus();
  }
  async prepare() {
    if (!this.pending) return null;
    if (this.pending.targets.some(t => t.nodeId !== this.getNode()?.nodeId)) throw new Error("执行节点已切换，请在模板中重新确认参与者");
    // Codex needs the ID before thread/start. A lost response must reuse it at bind.
    if (this.pending.targets.length) this.pending.topicId ??= crypto.randomUUID();
    const config = { ...this.pending, cwd: $("#conversationCwd").value.trim(), threadId: this.getThreadId() || "" };
    const { instructions } = await this.post("render", config);
    return { config, instructions };
  }
  async stageInput(nodeId, text, files, upload) {
    const pending = this.pending;
    if (!pending?.topicId || !files.length) return upload();
    // A lost configure response must replay the same references. Uploading
    // again would create a fresh directory and violate the topic digest.
    const saved = stagedInputs.get(pending);
    if (saved && saved.nodeId === nodeId && saved.text === text &&
        saved.files.length === files.length && files.every((file, i) => saved.files[i] === file)) {
      return saved.input;
    }
    const input = await upload();
    stagedInputs.set(pending, { nodeId, text, files: [...files], input });
    return input;
  }
  async bind(prepared, threadId, text, attachments = []) {
    if (!prepared) return;
    const topic = prepared.config.targets.length ? {
      text, attachments: attachments.map(f => ({ ...f, image: this.isImage(f) })),
    } : undefined;
    await this.post("configure", { ...prepared.config, threadId, topic });
    this.pending = null;
    this.select(threadId);
  }
  select(id, keep = false) {
    if (!keep) this.pending = null;
    this.threadId = id;
    this.sources.clear();
    this.overview = null;
    this.paint();
    if (id) void this.refresh(true).catch(() => {});
  }
  lookedUp = new Set();
  async loadParents(threads) {
    const ids = threads.map(t => t.threadId).filter(id =>
      /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(id) && !this.lookedUp.has(id));
    for (let i = 0; i < ids.length; i += 100) {
      const threadIds = ids.slice(i, i + 100);
      for (const id of threadIds) this.lookedUp.add(id);
      try {
        const { parents } = await this.post("parents", { threadIds });
        const entries = Object.entries(parents);
        for (const [child, parent] of entries) this.parents.set(child, parent);
        if (entries.length) this.rerender();
      } catch {
        for (const id of threadIds) this.lookedUp.delete(id);
        return;
      }
    }
  }
  // One snapshot for the whole sidebar, including collapsed and off-page
  // branches. Keep it separate from the selected conversation's overview.
  async refreshActivity() {
    if (this.checkingActivity) return;
    this.checkingActivity = true;
    let waiting;
    try {
      const data = await this.api(base + "activity", { signal: AbortSignal.timeout(5000) });
      waiting = data.waiting;
      this.activityChecked = Date.now();
    } catch {
      if (Date.now() - this.activityChecked < 20_000) return;
      waiting = [];
    } finally {
      this.checkingActivity = false;
    }
    const next = new Set(waiting);
    if (next.size === this.waiting.size && [...next].every(id => this.waiting.has(id))) return;
    this.waiting = next;
    this.activityChanged();
  }
  async refresh(force = false) {
    const id = this.threadId;
    if (!id || this.getThreadId() !== id) return;
    if (!force && Date.now() - this.checked < (this.overview?.state ? 3000 : 15000)) return;
    this.checked = Date.now();
    const request = this.latest = Symbol();
    const data = await this.api(base + "overview?threadId=" + encodeURIComponent(id));
    if (this.getThreadId() !== id || this.threadId !== id || request !== this.latest) return;
    const changed = JSON.stringify(data) !== JSON.stringify(this.overview);
    this.overview = data;
    if (!changed) return;
    this.sources.clear();
    for (const r of data.data) {
      if (r.kind !== "steer" && r.targetId === id && r.turnId && (r.sourceId || r.kind === "completion")) this.sources.set(r.turnId, r);
      if (r.kind === "create" && r.sourceId && r.targetId) this.parents.set(r.targetId, r.sourceId);
    }
    this.paint();
    if (data.data.length) {
      this.rerender();
      this.markSources();
    }
  }
  markSources() {
    if (!this.sources.size || this.markPending) return;
    // Renderers may build the cards detached or prepend earlier pages. Only
    // the first input in each turn belongs to its origin. Agent steers carry
    // their own sender in the message and must not relabel the initial input.
    this.markPending = true;
    queueMicrotask(() => {
      this.markPending = false;
      const seen = new Set();
      for (const card of document.querySelectorAll("#conversationTrace .trace-card.user[data-turn-id]")) {
        const id = card.dataset.turnId;
        const source = this.sources.get(id);
        if (!source || seen.has(id) || card._miraItem?.steerState) {
          card.querySelector(".collab-origin")?.remove();
          card.classList.remove("collab-notice", "collab-sourced");
          continue;
        }
        seen.add(id);
        if (!card.querySelector(".collab-origin")) this.markSource(card, source);
      }
    });
  }
  markSource(card, source) {
    const system = source.kind === "completion";
    const label = make("button", system ? "Mira · 完成通知" : "来自 Agent · " + source.sourceId.slice(0, 8), "ghost collab-origin");
    label.type = "button";
    label.disabled = !source.sourceId;
    label.onclick = () => this.openThread(source.sourceId);
    card.classList.toggle("collab-notice", system);
    card.classList.add("collab-sourced");
    (card.querySelector(".trace-head") || card).prepend(label);
  }
  paint() {
    const o = this.overview;
    const active = o?.state && o.state !== "stopped";
    const single = active && o.name && !o.collaborative;
    this.button.textContent = this.pending ? this.pending.name : single ? o.name : active ? (stateName[o.state] || "协作") : "模板";
    this.button.setAttribute("aria-pressed", String(Boolean(this.pending || active)));
    const area = $("#collabActivity");
    area.hidden = !o?.state && !o?.data?.length;
    if (area.hidden) return;
    const teamTag = o.targets?.length ? `参与者 ${o.targets.length} 位` : "";
    $("#collabState").textContent = [o.name, stateName[o.state], teamTag].filter(Boolean).join(" · ") || "消息来源";
    $("#collabStop").hidden = !active;
    $("#collabStop").textContent = single ? "停用模板" : "停止协作";
    $("#collabPause").hidden = !active || single;
    $("#collabPause").textContent = o.state === "paused" ? "恢复派工" : "暂停派工";
    const list = $("#collabRequests");
    list.replaceChildren();
    const rows = o.data.filter(r => r.kind !== "completion");
    const count = rows.filter(r => r.kind === "create" && r.targetId).length;
    $("#collabCompare").hidden = count < 2;
    $("#collabCompare").textContent = count > 8 ? "并排看最近 8 条" : "并排看";
    for (const r of rows) {
      const kind = r.kind === "create" ? "新建" : r.kind === "steer" ? "回合内追加" : "追问";
      const el = make("button", [engineLabel(r.engine), kind, r.targetId?.slice(0,8), statusName[r.status], r.reason].filter(Boolean).join(" · "), "ghost");
      el.type = "button";
      el.disabled = !r.targetId;
      el.onclick = () => { this.dialog.close(); this.openThread(r.targetId); };
      list.append(el);
    }
  }
  async control(action) {
    if (action === "stopped" && !confirm(this.overview.collaborative ? "停止主持对话的当前回合和仍在执行的委派任务？" : "下次继续对话时停用模板？")) return;
    await this.post("control", { threadId: this.overview.rootId, action });
    if (action === "stopped") this.onStop(this.overview.rootId);
    void this.refreshActivity();
    await this.refresh(true);
  }
  async compare(updateRoute = true) {
    if (!this.overview) return;
    const members = this.overview.data.filter(r => r.kind === "create" && r.targetId).slice(0, 8).reverse()
      .map((r, slotIndex) => ({ engine: r.engine, threadId: r.targetId, slotIndex }));
    const key = "collaboration-" + this.overview.rootId;
    if (members.length < 2) return;
    this.dialog.close();
    await this.batches.enterCompare(key, members, { focusThreadId: this.threadId, updateRoute });
  }
}
