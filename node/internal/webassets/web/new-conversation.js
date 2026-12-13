import { engineLabel } from "./engines.js";
// Directory candidates and likely continuations for the draft of a new
// conversation. The Server matches the draft against earlier root
// conversations (lexical, no model); this module orders the directories,
// explains each one and draws the panel. It never changes the draft itself.

export const suggestionDelayMs = 250;
// Enough to match on, and short enough for a query string once percent-encoded.
export const suggestionDraftLimit = 600;
// Backtested on real history: at least three similar conversations with 70% of
// their weight in one directory moved the selection 69 times, 83% correctly.
const confidentShare = 0.7, confidentHits = 3, candidateLimit = 3, continuationLimit = 4;

const clip = (text, length) => text.length > length ? `${text.slice(0, length)}…` : text;

export const directoryName = cwd => String(cwd || "").replace(/[\\/]+$/, "").split(/[\\/]/).at(-1) || String(cwd || "");

// Orders directory candidates for a draft. `hits` are the Server's similar
// conversations, each carrying the `project` it ran in; `origin` is where the
// user came from (or the directory they picked themselves), `fallback` the
// default directory, `projects` every known directory, newest first. Returns at most three candidates with the reasons
// shown to the user, and `auto`: the directory worth selecting unasked.
export function rankDirectories({ hits = [], projects = [], origin = null, originReason = "刚才所在的目录", fallback = null, usable = () => true } = {}) {
  const sums = new Map();
  let total = 0;
  for (const hit of hits) {
    if (!hit.project || !usable(hit.project)) continue;
    const sum = sums.get(hit.project.key) ?? { project: hit.project, score: 0, count: 0, sample: hit };
    sum.score += hit.score;
    sum.count++;
    sums.set(hit.project.key, sum);
    total += hit.score;
  }
  const similar = [...sums.values()].sort((a, b) => b.score - a.score);
  const best = similar[0];
  const confident = Boolean(best) && hits.length >= confidentHits && best.score / total >= confidentShare;
  const order = [confident ? best.project : null, origin, ...similar.map(item => item.project), fallback, ...projects];
  const candidates = [];
  for (const project of order) {
    if (!project || !usable(project) || candidates.some(candidate => candidate.project.key === project.key)) continue;
    const reasons = [];
    const sum = sums.get(project.key);
    if (sum) {
      const title = clip(sum.sample.title || "未命名对话", 20);
      reasons.push(sum.count > 1 ? `和《${title}》等 ${sum.count} 个对话相似` : `和《${title}》相似`);
    }
    if (project.key === origin?.key) reasons.push(originReason);
    if (project.key === fallback?.key) reasons.push("默认目录");
    if (!reasons.length) reasons.push("最近用过");
    candidates.push({ project, reasons });
    if (candidates.length === candidateLimit) break;
  }
  return { candidates, auto: confident ? best.project : null };
}

const relativeTime = value => {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  const days = Math.floor((Date.now() - date.getTime()) / 86400000);
  if (days < 1) return date.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false });
  if (days < 365) return date.toLocaleDateString("zh-CN", { month: "numeric", day: "numeric" });
  return date.toLocaleDateString("zh-CN", { year: "numeric", month: "numeric", day: "numeric" });
};

const element = (tag, className = "", text = null) => {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== null) node.textContent = text;
  return node;
};

// The panel shown above the composer while a new conversation is unsent.
// `context()` supplies { selected, origin, originReason, fallback, projects,
// usable(project), describe(project) -> { name, location }, projectOf(hit) }.
export class NewConversationSuggestions {
  constructor({ root, api, context, onPick, onContinue, onRecent }) {
    Object.assign(this, { root, api, context, onPick, onContinue });
    this.text = "";
    this.hits = [];
    this.timer = null;
    this.controller = null;
    this.manual = false;
    this.moved = false;
    this.candidates = [];
    this.painted = "";
    root.addEventListener("click", event => {
      const pick = event.target.closest("[data-suggest-project]");
      if (pick) { this.pick(this.candidates.find(candidate => candidate.project.key === pick.dataset.suggestProject)?.project); return; }
      const recent = event.target.closest("[data-recent-thread]");
      if (recent) { onRecent?.(recent.dataset.recentThread); return; }
      const open = event.target.closest("[data-suggest-thread]");
      if (open) this.onContinue?.(this.hits.find(hit => hit.threadId === open.dataset.suggestThread));
    });
    root.addEventListener("change", event => {
      if (!event.target.matches("[data-suggest-other]") || !event.target.value) return;
      this.pick(this.context().projects.find(project => project.key === event.target.value));
    });
  }

  get visible() { return !this.root.hidden; }

  // A new unsent conversation begins. An explicitly chosen directory is a
  // manual choice and is never replaced by a suggestion.
  begin({ manual = false } = {}) {
    this.manual = manual;
    this.moved = false;
  }

  pick(project) {
    if (!project) return;
    this.manual = true;
    this.moved = false;
    if (this.onPick(project, { auto: false }) !== false) this.render();
  }

  // Alt+1…3 while the panel is visible.
  pickIndex(index) {
    if (!this.visible || !this.candidates[index]) return false;
    this.pick(this.candidates[index].project);
    return true;
  }

  // `typed` marks the user's own edits: only those may move the selection.
  sync({ visible, text = "", typed = false }) {
    // The scroller drops its full-height empty state while the panel shows.
    this.root.parentElement?.classList.toggle("suggesting", visible);
    if (!visible) {
      this.root.hidden = true;
      this.cancel();
      return;
    }
    const first = this.root.hidden;
    this.root.hidden = false;
    if (first) this.hits = []; // never show another draft's matches
    const draft = text.trim().slice(0, suggestionDraftLimit);
    if (draft === this.text && !first) { this.render(); return; }
    this.text = draft;
    this.cancel();
    if (!draft) { this.hits = []; this.moved = false; this.render(); return; }
    this.render();
    this.timer = setTimeout(() => void this.load(draft, typed), first ? 0 : suggestionDelayMs);
  }

  cancel() {
    clearTimeout(this.timer);
    this.timer = null;
    this.controller?.abort();
    this.controller = null;
  }

  async load(draft, typed) {
    const controller = this.controller = new AbortController();
    try {
      const response = await this.api(`/v1/conversations/suggest?${new URLSearchParams({ storeId: "personal", q: draft })}`, { signal: controller.signal });
      if (controller !== this.controller || draft !== this.text) return;
      const { projectOf } = this.context();
      this.hits = (response.results ?? []).map(hit => ({ ...hit, project: projectOf(hit) }));
    } catch (error) {
      // Suggestions are optional: older Servers and failed reads leave the
      // plain candidates, and sending never waits for them.
      if (controller !== this.controller || error.name === "AbortError") return;
      this.hits = [];
    } finally {
      if (controller === this.controller) this.controller = null;
    }
    const context = this.context();
    const { auto } = rankDirectories({ ...context, hits: this.hits });
    if (typed && !this.manual && auto && auto.key !== context.selected?.key && this.onPick(auto, { auto: true }) !== false) this.moved = true;
    this.render();
  }

  render() {
    if (this.root.hidden) return;
    const context = this.context();
    const { candidates } = rankDirectories({ ...context, hits: this.hits });
    const selected = context.selected;
    if (selected && !candidates.some(candidate => candidate.project.key === selected.key)) candidates.unshift({ project: selected, reasons: ["已选择"], chosen: true });
    this.candidates = candidates;
    let shortcut = 0;
    const view = {
      moved: this.moved,
      directories: candidates.map(candidate => ({ key: candidate.project.key, ...context.describe(candidate.project), why: candidate.reasons.join("；"),
        checked: candidate.project.key === selected?.key, shortcut: candidate.chosen ? 0 : ++shortcut })),
      others: context.projects.filter(project => context.usable(project) && !candidates.some(candidate => candidate.project.key === project.key))
        .map(project => ({ key: project.key, ...context.describe(project) })),
      recent: this.text ? [] : (context.recent ?? []).map(thread => ({
        threadId: thread.threadId, title: thread.title || "未命名对话",
        meta: [directoryName(thread.cwd), engineLabel(thread.engine), relativeTime(thread.updatedAt)].filter(Boolean).join(" · "),
      })),
      continuations: (this.text ? this.hits.slice(0, continuationLimit) : []).map(hit => ({ threadId: hit.threadId, title: hit.title || "未命名对话",
        meta: [hit.project ? context.describe(hit.project).name : "", engineLabel(hit.engine), relativeTime(hit.updatedAt)].filter(Boolean).join(" · ") })),
    };
    // Routine state refreshes call this often; repaint only when something
    // shown has changed, so an open directory menu or hover is left alone.
    const painted = JSON.stringify(view);
    if (painted === this.painted && this.root.childElementCount) return;
    this.painted = painted;

    const directories = element("section", "suggest-block");
    const heading = element("h3", "", "选择项目");
    if (view.moved) heading.append(element("span", "suggest-note", "已根据输入自动切换"));
    const group = element("div", "suggest-directories");
    group.setAttribute("role", "radiogroup");
    group.setAttribute("aria-label", "新对话的目录");
    for (const item of view.directories) {
      const button = element("button", "suggest-directory");
      button.type = "button";
      button.setAttribute("role", "radio");
      button.setAttribute("aria-checked", String(item.checked));
      button.dataset.suggestProject = item.key;
      if (item.shortcut) button.setAttribute("aria-keyshortcuts", `Alt+${item.shortcut}`);
      const title = element("span", "suggest-directory-name", item.name);
      title.append(element("small", "", item.location));
      button.append(element("kbd", "", item.shortcut ? `Alt+${item.shortcut}` : ""), title, element("span", "suggest-directory-why", item.why));
      group.append(button);
    }
    directories.append(heading, group);
    if (view.others.length) {
      const label = element("label", "suggest-other", "其他目录");
      const select = element("select");
      select.dataset.suggestOther = "";
      select.append(new Option(`共 ${view.others.length} 个，选一个…`, ""));
      for (const item of view.others) select.append(new Option(`${item.name} — ${item.location}`, item.key));
      label.append(select);
      directories.append(label);
    }
    const blocks = [directories];
    if (view.recent.length || view.continuations.length) {
      const block = element("section", "suggest-block");
      block.append(element("h3", "", view.recent.length ? "最近对话" : "带着草稿继续"));
      const list = element("ul", "suggest-continuations");
      for (const item of view.recent.length ? view.recent : view.continuations) {
        const entry = element("li");
        const open = element("button", view.recent.length ? "recent-thread" : "suggest-continuation");
        open.type = "button";
        if (view.recent.length) {
          open.dataset.recentThread = item.threadId;
          open.title = item.title;
        } else {
          open.dataset.suggestThread = item.threadId;
          open.title = "打开这个对话，并把已输入的内容放进它的输入框（不发送）";
        }
        open.append(element("span", "suggest-continuation-title", item.title), element("span", "suggest-continuation-meta", item.meta));
        entry.append(open);
        list.append(entry);
      }
      block.append(list);
      blocks.push(block);
    }
    // Keep keyboard focus on a re-rendered control.
    const active = this.root.contains(document.activeElement) ? document.activeElement : null;
    const focusKey = active?.dataset.suggestProject ?? active?.dataset.suggestThread ?? active?.dataset.recentThread ?? null;
    this.root.replaceChildren(...blocks);
    if (focusKey) [...this.root.querySelectorAll("button")].find(button => (button.dataset.suggestProject ?? button.dataset.suggestThread ?? button.dataset.recentThread) === focusKey)?.focus();
  }
}
