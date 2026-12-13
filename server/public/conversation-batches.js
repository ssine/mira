import { summarizeSteps } from "./antigravity.js";
import { accountNode, accountQuery } from "./codex-accounts.js";
import { ClaudeRuntime } from "./claude.js";
import { conversationPath, engineLabel, isNativeEngine } from "./engines.js";
import { MiraSocket } from "./mira-socket.js";
import { readModelCatalog } from "./thread-model.js";
import { compactCost, compactTokenUsage } from "./thread-usage.js";
import { activityStatus, activitySummary, formatActivityDuration, formatOutputRate, reasoningHeading, summarizeActivities } from "./trace-activity.js";
import { TraceImages } from "./trace-images.js";

const LAST_TARGETS_STORAGE_KEY = "mira.multiSend.lastTargets.v1";
const PRESETS_STORAGE_KEY = "mira.multiSend.presets.v1";
const FILTER_MODE_STORAGE_KEY = "mira.batchCompare.filterMode";
const MAX_MULTI_TARGETS = 6;
const MIN_MULTI_TARGETS = 2;

const EFFORT_LABELS = {
  minimal: "最低",
  low: "低",
  medium: "中",
  high: "高",
  xhigh: "极高",
  max: "最高",
};

function el(tag, className = "", text = null) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== null) node.textContent = text;
  return node;
}

function readLocalJSON(key, fallback) {
  try {
    const raw = localStorage.getItem(key);
    return raw ? JSON.parse(raw) : fallback;
  } catch {
    return fallback;
  }
}

function writeLocalJSON(key, value) {
  try {
    localStorage.setItem(key, JSON.stringify(value));
  } catch {
    /* optional browser storage */
  }
}

function normalizedEngine(engine) {
  return engine === "claude" || engine === "antigravity" ? engine : "codex";
}

function effortDisplay(effort) {
  return EFFORT_LABELS[effort] || effort;
}

// Pure helper: indexes GET /v1/conversation-batches payloads into fast lookup maps.
export function indexBatches(batches = []) {
  const byThread = new Map();
  const byBatch = new Map();
  for (const batch of batches) {
    if (!batch?.batchId || !Array.isArray(batch.members) || !batch.members.length) continue;
    const members = [...batch.members]
      .filter(m => m && typeof m.threadId === "string" && m.threadId)
      .map(m => ({
        engine: normalizedEngine(m.engine),
        threadId: m.threadId,
        slotIndex: Number.isFinite(m.slotIndex) ? m.slotIndex : 0,
        createdAt: m.createdAt || batch.createdAt || "",
      }))
      .sort((a, b) => a.slotIndex - b.slotIndex || String(a.createdAt).localeCompare(String(b.createdAt)) || a.threadId.localeCompare(b.threadId));
    if (!members.length) continue;
    byBatch.set(batch.batchId, members);
    for (const member of members) byThread.set(member.threadId, batch.batchId);
  }
  return { byThread, byBatch };
}

// Pure helper: groups adjacent sidebar entries belonging to the same batch (2+)
// without altering recency order or pagination semantics.
export function groupAdjacentBatchEntries(entries = [], batchOf = () => null) {
  const result = [];
  let index = 0;
  while (index < entries.length) {
    const current = entries[index];
    const batchId = batchOf(current.threadId);
    if (batchId) {
      const cluster = [current];
      while (index + 1 < entries.length && batchOf(entries[index + 1].threadId) === batchId) {
        cluster.push(entries[++index]);
      }
      if (cluster.length >= 2) {
        result.push({ type: "cluster", batchId, entries: cluster });
        index++;
        continue;
      }
    }
    result.push({ type: "single", entry: current });
    index++;
  }
  return result;
}

function entryRecencyMs(entry) {
  const value = Date.parse(entry?.updatedAt);
  return Number.isFinite(value) ? value : 0;
}

// Pure helper: strongly binds same-batch conversations within a project into one
// cluster positioned by the newest member's updatedAt, ordered internally by slotIndex,
// and never split across visible/hidden project boundaries.
export function clusterProjectBatchEntries(
  entries = [],
  batchOf = () => null,
  slotOf = () => 0,
  { visibleLimit = 4, cutoff = 0 } = {},
) {
  const byBatch = new Map();
  const solos = [];
  for (const entry of entries) {
    const batchId = batchOf(entry.threadId);
    if (batchId) {
      if (!byBatch.has(batchId)) byBatch.set(batchId, []);
      byBatch.get(batchId).push(entry);
    } else {
      solos.push(entry);
    }
  }

  const units = [];
  for (const [batchId, group] of byBatch) {
    if (group.length >= 2) {
      const ordered = [...group].sort((left, right) => {
        const ls = slotOf(left.threadId);
        const rs = slotOf(right.threadId);
        return (Number.isFinite(ls) ? ls : 0) - (Number.isFinite(rs) ? rs : 0)
          || String(left.threadId ?? "").localeCompare(String(right.threadId ?? ""));
      });
      let maxUpdatedAt = "";
      let maxMs = -Infinity;
      for (const entry of ordered) {
        const ms = entryRecencyMs(entry);
        if (ms > maxMs || (ms === maxMs && String(entry.updatedAt || "") > maxUpdatedAt)) {
          maxMs = ms;
          maxUpdatedAt = entry.updatedAt || "";
        }
      }
      units.push({
        type: "cluster",
        batchId,
        entries: ordered,
        updatedAt: maxUpdatedAt,
        sortId: ordered[0]?.threadId || batchId,
      });
    } else {
      solos.push(group[0]);
    }
  }
  for (const entry of solos) {
    units.push({
      type: "single",
      entry,
      updatedAt: entry.updatedAt || "",
      sortId: entry.threadId || "",
    });
  }

  units.sort((left, right) =>
    entryRecencyMs(right) - entryRecencyMs(left)
    || String(right.sortId).localeCompare(String(left.sortId)));

  const visible = [];
  const hidden = [];
  for (const unit of units) {
    const updatedAt = Date.parse(unit.updatedAt);
    if (visible.length < visibleLimit && Number.isFinite(updatedAt) && updatedAt >= cutoff) {
      visible.push(unit);
    } else {
      hidden.push(unit);
    }
  }
  return { visible, hidden };
}

const codexToolRangeEnd = page => /^t2:\d+:(\d+):\d+$/.exec(page?.cursor ?? "")?.[1] ?? page?.cursor;

// Pure helper: merges Codex outline / paged / tool-detail transcript slices in
// canonical order, preserving loaded tool details and deduplicating paired narratives.
export function mergeCodexTranscriptItems(current = [], updates = []) {
  const merged = new Map();
  for (const item of [...current, ...updates]) {
    if (!item?.key) continue;
    const previous = merged.get(item.key);
    if (previous?.toolFragment && item.toolFragment) {
      const pageMap = new Map();
      for (const page of [...(previous.toolDetail?.pages ?? []), ...(item.toolDetail?.pages ?? [])]) {
        const outline = pageMap.get("outline");
        const outlined = Number.isSafeInteger(page.from) || outline?.cursor === page.cursor;
        const id = outlined ? "outline" : page.cursor;
        const existing = pageMap.get(id);
        const same = existing && (!outlined || codexToolRangeEnd(existing) === codexToolRangeEnd(page));
        pageMap.set(id, same ? { ...existing, ...page, cursor: existing.cursor, loaded: Boolean(existing.loaded || page.loaded) } : page);
      }
      const previousHasInput = previous.toolFragment.hasInput ?? previous.toolFragment.input != null;
      const itemHasInput = item.toolFragment.hasInput ?? item.toolFragment.input != null;
      const previousHasOutput = previous.toolFragment.hasOutput ?? previous.toolFragment.output != null;
      const itemHasOutput = item.toolFragment.hasOutput ?? item.toolFragment.output != null;
      const materialized = item.toolFragment.materialized && item.body ? item
        : previous.toolFragment.materialized && previous.body ? previous
          : item.toolFragment.materialized ? item : previous.toolFragment.materialized ? previous : null;
      const fragments = {
        input: item.toolFragment.input ?? previous.toolFragment.input,
        output: item.toolFragment.output ?? previous.toolFragment.output,
        hasInput: itemHasInput || previousHasInput,
        hasOutput: itemHasOutput || previousHasOutput,
        materialized: Boolean(item.toolFragment.materialized || previous.toolFragment.materialized),
      };
      const next = {
        ...previous,
        ...item,
        ...(materialized ?? {}),
        sourceItemSeq: Math.min(previous.sourceItemSeq ?? Number.MAX_SAFE_INTEGER, item.sourceItemSeq ?? Number.MAX_SAFE_INTEGER),
        toolDetail: pageMap.size ? { pages: [...pageMap.values()] } : undefined,
        ...(!materialized ? {
          title: fragments.hasInput ? (itemHasInput ? item.title : previous.title) : item.title,
          activity: item.activity ?? previous.activity,
          status: fragments.hasOutput ? "完成" : item.status,
          toolFragment: fragments,
          body: [fragments.input ? `输入\n${fragments.input}` : "", fragments.output ? `输出\n${fragments.output}` : ""].filter(Boolean).join("\n\n")
            || item.body || previous.body || "",
        } : {}),
      };
      merged.set(item.key, next);
    } else if (previous) {
      const mergedPages = [...(previous.toolDetail?.pages ?? []), ...(item.toolDetail?.pages ?? [])];
      const next = {
        ...previous,
        ...item,
        body: item.body || previous.body || "",
        ...(mergedPages.length ? { toolDetail: item.toolDetail ?? previous.toolDetail } : {}),
      };
      merged.set(item.key, next);
    } else {
      merged.set(item.key, item);
    }
  }
  const narratives = new Map();
  return [...merged.values()]
    .sort((left, right) =>
      (left.sourceItemSeq ?? Number.MAX_SAFE_INTEGER) - (right.sourceItemSeq ?? Number.MAX_SAFE_INTEGER)
      || (left.kind === "image") - (right.kind === "image")
      || (left.imageIndex ?? 0) - (right.imageIndex ?? 0))
    .filter(item => {
      if (!["user", "assistant", "reasoning"].includes(item.kind)) return true;
      const signature = `${item.turnId ?? ""}\n${item.kind}\n${item.phase ?? ""}\n${item.body ?? ""}`;
      const previous = narratives.get(signature);
      if (previous && (item.turnId || (item.sourceItemSeq ?? 0) - (previous.sourceItemSeq ?? 0) <= 3)) return false;
      narratives.set(signature, item);
      return true;
    });
}

// Pure helper: builds selectable account choices for one Node across all three engines.
export function listNodeAccountChoices(node) {
  if (!node) return [];
  const choices = [];
  if (node.capabilities?.appServer) {
    const codexAccounts = (node.codexAccounts?.length
      ? node.codexAccounts
      : node.capabilities?.codexAccountsV1
        ? []
        : [{ name: "默认账号", nodeAccountId: "", enabled: true, isDefault: true }]
    ).filter(a => !a.deletedAt);
    for (const account of codexAccounts) {
      choices.push({
        engine: "codex",
        nodeId: node.nodeId,
        nodeAccountId: account.nodeAccountId || "",
        name: account.name || "默认账号",
        label: `Codex · ${account.name || "默认账号"}`,
        enabled: account.enabled !== false,
        configured: true,
        isDefault: account.isDefault === true,
        supportsFast: true,
        account,
      });
    }
  }
  if (node.capabilities?.claudeRuntimeV1) {
    for (const account of node.claudeAccounts || []) {
      if (account.deletedAt) continue;
      choices.push({
        engine: "claude",
        nodeId: node.nodeId,
        nodeAccountId: account.nodeAccountId || "",
        name: account.name || "Claude",
        label: `Claude · ${account.name || "Claude"}`,
        enabled: account.enabled !== false,
        configured: account.configured !== false,
        isDefault: account.isDefault === true,
        supportsFast: Boolean(node.capabilities?.claudeFastModeV1 && account.reportedAppServer?.provider?.fastMode === true),
        account,
      });
    }
  }
  if (node.capabilities?.antigravityRuntimeV1) {
    for (const account of node.antigravityAccounts || []) {
      if (account.deletedAt) continue;
      choices.push({
        engine: "antigravity",
        nodeId: node.nodeId,
        nodeAccountId: account.nodeAccountId || "",
        name: account.name || "Antigravity",
        label: `Antigravity · ${account.name || "Antigravity"}`,
        enabled: account.enabled !== false,
        configured: account.configured !== false,
        isDefault: account.isDefault === true,
        supportsFast: false,
        account,
      });
    }
  }
  return choices;
}

// Pure helper: chooses sensible default targets (distinct engines first) for first-time multi-send.
export function defaultMultiTargets(choices = []) {
  const usable = choices.filter(c => c.enabled && c.configured);
  if (!usable.length) return [];
  const picked = [];
  for (const engine of ["codex", "claude", "antigravity"]) {
    const match = usable.find(c => c.engine === engine && c.isDefault) || usable.find(c => c.engine === engine);
    if (match) picked.push(match);
  }
  if (picked.length < MIN_MULTI_TARGETS) {
    for (const choice of usable) {
      if (picked.length >= MIN_MULTI_TARGETS) break;
      if (!picked.some(p => p.engine === choice.engine && p.nodeAccountId === choice.nodeAccountId)) picked.push(choice);
    }
  }
  while (picked.length < MIN_MULTI_TARGETS) picked.push(usable[0]);
  return picked.slice(0, 3).map(choice => ({
    engine: choice.engine,
    nodeId: choice.nodeId,
    nodeAccountId: choice.nodeAccountId,
    model: "",
    effort: "",
    fast: false,
  }));
}

function accountChoiceKey(engine, nodeAccountId) {
  return `${normalizedEngine(engine)}:${nodeAccountId || ""}`;
}

function codexServiceTierParam(fast) {
  return fast ? "priority" : null;
}

// Opens a short-lived isolated App Server WebSocket for one Codex operation,
// independent of the page's primary single-conversation socket.
async function withCodexSocket({ nodeId, nodeAccountId, timeoutMs = 120_000 }, fn) {
  const scheme = location.protocol === "https:" ? "wss:" : "ws:";
  const url = `${scheme}//${location.host}/v1/nodes/${encodeURIComponent(nodeId)}/app-server?storeId=personal${accountQuery(nodeAccountId)}`;
  const socket = new MiraSocket(url, ["mira-client-v1"]);
  const pending = new Map();
  let nextId = 0, rejectOpen = null, failure = null;
  const fail = error => {
    failure ??= error;
    rejectOpen?.(failure);
    for (const req of pending.values()) req.reject(failure);
    pending.clear();
  };
  const call = (method, params = {}, callTimeout = timeoutMs) => new Promise((resolve, reject) => {
    if (failure || socket.readyState !== WebSocket.OPEN) {
      reject(failure ?? new Error("Codex 连接已关闭"));
      return;
    }
    const id = ++nextId;
    const timer = callTimeout == null ? null : setTimeout(() => {
      pending.delete(id);
      reject(new Error(`${method} 请求超时`));
    }, callTimeout);
    pending.set(id, {
      resolve: value => { clearTimeout(timer); resolve(value); },
      reject: error => { clearTimeout(timer); reject(error); },
    });
    try {
      socket.send(JSON.stringify({ id, method, params }));
    } catch (error) {
      clearTimeout(timer);
      pending.delete(id);
      reject(error);
    }
  });
  socket.addEventListener("message", event => {
    let msg;
    try { msg = JSON.parse(event.data); } catch { return; }
    if (!Object.hasOwn(msg, "result") && !Object.hasOwn(msg, "error")) return;
    const req = pending.get(msg.id);
    if (!req) return;
    pending.delete(msg.id);
    msg.error ? req.reject(new Error(msg.error.message || "Codex 请求失败")) : req.resolve(msg.result);
  });
  socket.addEventListener("close", () => fail(new Error("Codex 连接已关闭")));
  socket.addEventListener("error", () => fail(new Error("无法连接到 Codex 运行节点")));
  const openTimer = setTimeout(() => fail(new Error("连接 Codex 运行节点超时")), 20_000);
  try {
    await new Promise((resolve, reject) => {
      rejectOpen = reject;
      socket.addEventListener("open", resolve, { once: true });
    });
    clearTimeout(openTimer);
    await call("initialize", { clientInfo: { name: "mira_web_batch", version: "1" }, capabilities: { experimentalApi: true } }, 30_000);
    socket.send(JSON.stringify({ method: "initialized" }));
    return await fn(call);
  } finally {
    clearTimeout(openTimer);
    try { socket.close(1000, "batch dispatch complete"); } catch { /* ignore */ }
  }
}

export class ConversationBatches {
  constructor(deps) {
    this.api = deps.api;
    this.getNode = deps.getNode;
    this.setNode = deps.setNode;
    this.getCurrentNodeId = deps.getCurrentNodeId;
    this.getCurrentCwd = deps.getCurrentCwd;
    this.getCurrentThreadId = deps.getCurrentThreadId;
    this.getThread = deps.getThread;
    this.upsertThread = deps.upsertThread;
    this.readConversation = deps.readConversation;
    this.threadActivityState = deps.threadActivityState;
    this.prepareTurnInput = deps.prepareTurnInput;
    this.interruptCodexThread = deps.interruptCodexThread;
    this.renderMarkdown = deps.renderMarkdown;
    this.previewImage = deps.previewImage;
    this.onOpenThread = deps.onOpenThread;
    this.onCompareChange = deps.onCompareChange;
    this.onMultiModeChange = deps.onMultiModeChange;
    this.onRenderThreads = deps.onRenderThreads;
    this.onThreadCreated = deps.onThreadCreated;
    this.onMarkRead = deps.onMarkRead;
    this.onAfterBatchSend = deps.onAfterBatchSend;
    this.toast = deps.toast;

    // DOM anchors
    this.cardEl = deps.cardEl;
    this.batchBarEl = deps.batchBarEl;
    this.comparePaneEl = deps.comparePaneEl;
    this.multiTrayEl = deps.multiTrayEl;
    this.multiToggleBtn = deps.multiToggleBtn;
    this.followupBarEl = deps.followupBarEl;
    this.presetDialog = deps.presetDialog;
    this.presetForm = deps.presetForm;
    this.presetNameInput = deps.presetNameInput;
    this.presetPreviewEl = deps.presetPreviewEl;

    // State
    this.byThread = new Map();
    this.byBatch = new Map();
    this.lookedUpThreads = new Set();
    this.batchesUnsupported = false;
    this.presetsUnsupported = false;
    this.presets = readLocalJSON(PRESETS_STORAGE_KEY, []);

    this.multiEnabled = false;
    this.targets = [];
    this.selectedPresetId = null;
    this.catalogs = new Map();
    this.catalogLoading = new Set();
    this.catalogErrors = new Map();
    this.runtimeStarts = new Map();
    this.nativePrepares = new Map();

    // Compare mode state
    this.comparing = false;
    this.compareBatchId = null;
    this.compareEpoch = 0;
    this.comparePollTimer = null;
    this.compareColumns = new Map(); // threadId -> column state
    this.compareFollowupTargets = new Set();
    this.failedSlots = new Map(); // batchId -> Map<slotIndex, failedEntry>
    this.filterMode = readLocalJSON(FILTER_MODE_STORAGE_KEY, "full") === "final" ? "final" : "full";
    this.compareImages = (this.comparePaneEl && typeof IntersectionObserver === "function")
      ? new TraceImages(this.comparePaneEl, (href, signal) => this.api(href, { signal }), () => {}, (blob, path) => this.previewImage?.(blob, path))
      : null;

    this.#bindStaticEvents();
  }

  #bindStaticEvents() {
    this.multiToggleBtn?.addEventListener("click", () => {
      this.setMultiEnabled(!this.multiEnabled);
    });
    this.presetDialog?.querySelector("[data-preset-cancel]")?.addEventListener("click", () => {
      this.presetDialog.close();
    });
    this.presetForm?.addEventListener("submit", event => {
      event.preventDefault();
      void this.#submitPresetDialog();
    });
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden && this.comparing && this.compareBatchId) {
        void this.refreshCompare({ force: true });
      }
    });
  }

  // ---- Batch metadata cache ----

  batchIdOf(threadId) {
    return threadId ? this.byThread.get(threadId) || null : null;
  }

  slotIndexOf(threadId) {
    const batchId = this.batchIdOf(threadId);
    if (!batchId) return 0;
    const member = this.membersOfBatch(batchId).find(m => m.threadId === threadId);
    return Number.isFinite(member?.slotIndex) ? member.slotIndex : 0;
  }

  membersOfBatch(batchId) {
    return batchId ? this.byBatch.get(batchId) || [] : [];
  }

  siblingsOf(threadId) {
    const batchId = this.batchIdOf(threadId);
    return batchId ? this.membersOfBatch(batchId) : [];
  }

  #mergeBatches(batches = []) {
    const indexed = indexBatches(batches);
    for (const [batchId, members] of indexed.byBatch) {
      this.byBatch.set(batchId, members);
      for (const m of members) this.byThread.set(m.threadId, batchId);
    }
  }

  async loadRecent() {
    if (this.batchesUnsupported) return;
    try {
      const response = await this.api("/v1/conversation-batches?storeId=personal&limit=100");
      this.#mergeBatches(response?.data || []);
      this.renderBatchBar();
    } catch (error) {
      if (error?.status === 404) this.batchesUnsupported = true;
    }
  }

  async ensureForThread(threadId) {
    if (!threadId || this.batchesUnsupported) return null;
    const existing = this.byThread.get(threadId);
    if (existing) {
      await this.#hydrateBatchSummaries(existing);
      return existing;
    }
    if (this.lookedUpThreads.has(threadId)) return null;
    this.lookedUpThreads.add(threadId);
    try {
      const response = await this.api(`/v1/conversation-batches?storeId=personal&threadId=${encodeURIComponent(threadId)}`);
      this.#mergeBatches(response?.data || []);
      const batchId = this.byThread.get(threadId) || null;
      if (batchId) await this.#hydrateBatchSummaries(batchId);
      return batchId;
    } catch (error) {
      if (error?.status === 404) this.batchesUnsupported = true;
      return null;
    }
  }

  async #hydrateBatchSummaries(batchId) {
    const members = this.membersOfBatch(batchId);
    const missing = members.filter(m => !this.getThread(m.threadId));
    if (!missing.length) return;
    await Promise.allSettled(missing.map(async member => {
      try {
        const path = member.engine === "codex"
          ? `/v1/codex/threads/${encodeURIComponent(member.threadId)}?storeId=personal`
          : `${conversationPath(member.engine)}/${encodeURIComponent(member.threadId)}`;
        const summary = await this.api(path);
        if (summary?.threadId) this.upsertThread(summary);
      } catch { /* ignore individual read failures */ }
    }));
  }

  async registerMember(batchId, member) {
    const existing = this.membersOfBatch(batchId);
    const merged = [...existing.filter(m => m.threadId !== member.threadId), member]
      .sort((a, b) => a.slotIndex - b.slotIndex);
    this.byBatch.set(batchId, merged);
    this.byThread.set(member.threadId, batchId);
    if (this.batchesUnsupported) return;
    try {
      const saved = await this.api("/v1/conversation-batches?storeId=personal", {
        method: "POST",
        body: JSON.stringify({ batchId, members: [member] }),
      });
      if (saved?.batchId) this.#mergeBatches([saved]);
    } catch (error) {
      if (error?.status === 404) this.batchesUnsupported = true;
    }
  }

  // ---- Presets ----

  async loadPresets() {
    if (this.presetsUnsupported) return this.presets;
    try {
      const response = await this.api("/v1/agent-presets");
      this.presets = Array.isArray(response?.data) ? response.data : [];
      writeLocalJSON(PRESETS_STORAGE_KEY, this.presets);
    } catch (error) {
      if (error?.status === 404) this.presetsUnsupported = true;
    }
    if (this.multiEnabled) this.renderMultiTray();
    return this.presets;
  }

  async savePreset(name, targets) {
    const payload = {
      name: name.trim(),
      targets: targets.map(t => ({
        engine: normalizedEngine(t.engine),
        nodeId: t.nodeId || "",
        nodeAccountId: t.nodeAccountId || "",
        model: t.model || "",
        effort: t.effort || "",
        fast: Boolean(t.fast),
      })),
    };
    let saved = null;
    if (!this.presetsUnsupported) {
      try {
        saved = await this.api("/v1/agent-presets", {
          method: "POST",
          body: JSON.stringify(payload),
        });
      } catch (error) {
        if (error?.status === 404) this.presetsUnsupported = true;
        else throw error;
      }
    }
    saved ??= { presetId: crypto.randomUUID(), ...payload, createdAt: new Date().toISOString() };
    this.presets = [...this.presets.filter(p => p.presetId !== saved.presetId), saved];
    writeLocalJSON(PRESETS_STORAGE_KEY, this.presets);
    this.selectedPresetId = saved.presetId;
    this.renderMultiTray();
    return saved;
  }

  async deletePreset(presetId) {
    if (!this.presetsUnsupported) {
      try {
        await this.api(`/v1/agent-presets/${encodeURIComponent(presetId)}`, { method: "DELETE" });
      } catch (error) {
        if (error?.status === 404) this.presetsUnsupported = true;
        else throw error;
      }
    }
    this.presets = this.presets.filter(p => p.presetId !== presetId);
    writeLocalJSON(PRESETS_STORAGE_KEY, this.presets);
    if (this.selectedPresetId === presetId) this.selectedPresetId = null;
    this.renderMultiTray();
  }

  // ---- Multi-send tray (New Conversation) ----

  syncNewConversationAvailability({ isNew, busy = false } = {}) {
    if (!this.multiToggleBtn) return;
    const node = this.getNode(this.getCurrentNodeId());
    const choices = listNodeAccountChoices(node).filter(c => c.enabled && c.configured);
    const available = Boolean(isNew && node?.status === "online" && choices.length > 0);
    this.multiToggleBtn.classList.toggle("hidden", !available);
    this.multiToggleBtn.disabled = busy;
    if (!isNew && this.multiEnabled) {
      this.multiEnabled = false;
      this.multiTrayEl.hidden = true;
      this.onMultiModeChange?.(false);
    }
    if (this.multiEnabled) {
      this.#reconcileTargetsForNode(node);
      this.renderMultiTray();
    } else if (this.multiTrayEl) {
      this.multiTrayEl.hidden = true;
    }
    this.#updateMultiButtonLabel();
  }

  #updateMultiButtonLabel() {
    if (!this.multiToggleBtn) return;
    this.multiToggleBtn.setAttribute("aria-pressed", String(this.multiEnabled));
    this.multiToggleBtn.textContent = this.multiEnabled ? `多发 · ${this.targets.length}` : "＋ 多发";
  }

  setMultiEnabled(enabled) {
    const next = Boolean(enabled);
    if (next && this.getCurrentThreadId()) return;
    this.multiEnabled = next;
    if (next) {
      const node = this.getNode(this.getCurrentNodeId());
      this.#initTargetsForNode(node);
      void this.loadPresets();
      for (const target of this.targets) void this.#ensureCatalog(target);
    }
    this.renderMultiTray();
    this.#updateMultiButtonLabel();
    this.onMultiModeChange?.(this.multiEnabled);
  }

  #initTargetsForNode(node) {
    if (!node) { this.targets = []; return; }
    const choices = listNodeAccountChoices(node).filter(c => c.enabled && c.configured);
    const savedByNode = readLocalJSON(LAST_TARGETS_STORAGE_KEY, {});
    const remembered = savedByNode[node.nodeId];
    if (Array.isArray(remembered) && remembered.length >= MIN_MULTI_TARGETS) {
      const mapped = remembered
        .map(t => this.#matchTargetToChoices(t, choices, node.nodeId))
        .filter(Boolean)
        .slice(0, MAX_MULTI_TARGETS);
      if (mapped.length >= MIN_MULTI_TARGETS) {
        this.targets = mapped;
        return;
      }
    }
    this.targets = defaultMultiTargets(choices);
  }

  #reconcileTargetsForNode(node) {
    if (!node) return;
    if (!this.targets.length || this.targets[0]?.nodeId !== node.nodeId) {
      this.#initTargetsForNode(node);
      for (const target of this.targets) void this.#ensureCatalog(target);
      return;
    }
    const choices = listNodeAccountChoices(node).filter(c => c.enabled && c.configured);
    if (!choices.length) return;
    this.targets = this.targets.map(t => this.#matchTargetToChoices(t, choices, node.nodeId) || {
      engine: choices[0].engine,
      nodeId: node.nodeId,
      nodeAccountId: choices[0].nodeAccountId,
      model: "",
      effort: "",
      fast: false,
    });
  }

  #matchTargetToChoices(target, choices, nodeId) {
    const engine = normalizedEngine(target.engine);
    const exact = choices.find(c => c.engine === engine && c.nodeAccountId === (target.nodeAccountId || ""));
    const fallback = exact || choices.find(c => c.engine === engine) || choices[0];
    if (!fallback) return null;
    return {
      engine: fallback.engine,
      nodeId,
      nodeAccountId: fallback.nodeAccountId,
      model: exact ? (target.model || "") : "",
      effort: exact ? (target.effort || "") : "",
      fast: Boolean(fallback.supportsFast && target.fast),
    };
  }

  #rememberTargets() {
    const nodeId = this.getCurrentNodeId();
    if (!nodeId || this.targets.length < MIN_MULTI_TARGETS) return;
    const saved = readLocalJSON(LAST_TARGETS_STORAGE_KEY, {});
    saved[nodeId] = this.targets.map(t => ({
      engine: t.engine,
      nodeAccountId: t.nodeAccountId,
      model: t.model,
      effort: t.effort,
      fast: t.fast,
    }));
    writeLocalJSON(LAST_TARGETS_STORAGE_KEY, saved);
  }

  #catalogKey(target) {
    return `${target.nodeId}:${target.engine}:${target.nodeAccountId || ""}`;
  }

  async #ensureCatalog(target, { refresh = false } = {}) {
    const key = this.#catalogKey(target);
    if (!refresh && this.catalogs.has(key)) return this.catalogs.get(key);
    if (this.catalogLoading.has(key)) return null;
    const node = this.getNode(target.nodeId);
    if (!node || node.status !== "online") return null;
    const acctNode = accountNode(node, target.nodeAccountId);
    if (!acctNode) return null;
    if (!isNativeEngine(target.engine) && acctNode.reportedAppServer?.status !== "running") return null;

    this.catalogLoading.add(key);
    this.catalogErrors.delete(key);
    if (this.multiEnabled) this.renderMultiTray();
    try {
      let catalog;
      if (isNativeEngine(target.engine)) {
        const runtime = new ClaudeRuntime(this.api, target.engine);
        catalog = await runtime.models(acctNode);
      } else {
        catalog = await readModelCatalog(target.nodeId, this.getCurrentCwd(), {
          refresh,
          nodeAccountId: target.nodeAccountId,
          accountRevision: acctNode.accountRevision,
          runtimeId: acctNode.reportedAppServer?.runtimeId,
        });
      }
      this.catalogs.set(key, catalog);
      return catalog;
    } catch (error) {
      this.catalogErrors.set(key, error.message || "读取模型失败");
      return null;
    } finally {
      this.catalogLoading.delete(key);
      if (this.multiEnabled) this.renderMultiTray();
    }
  }

  #openPresetDialog() {
    if (!this.presetDialog || this.targets.length < MIN_MULTI_TARGETS) return;
    this.presetNameInput.value = "";
    this.presetPreviewEl.replaceChildren();
    const node = this.getNode(this.getCurrentNodeId());
    const choices = listNodeAccountChoices(node);
    this.targets.forEach((t, idx) => {
      const choice = choices.find(c => c.engine === t.engine && c.nodeAccountId === t.nodeAccountId);
      const line = el("div", "preset-preview-line");
      line.textContent = `${idx + 1}. ${choice?.label || engineLabel(t.engine)}${t.model ? ` · ${t.model}` : " · 默认模型"}${t.effort ? ` (${effortDisplay(t.effort)})` : ""}${t.fast ? " · Fast" : ""}`;
      this.presetPreviewEl.append(line);
    });
    this.presetDialog.showModal();
    this.presetNameInput.focus();
  }

  async #submitPresetDialog() {
    const name = this.presetNameInput.value.trim();
    if (!name) return;
    try {
      await this.savePreset(name, this.targets);
      this.presetDialog.close();
      this.toast(`已保存常用组合「${name}」`);
    } catch (error) {
      this.toast(`保存组合失败：${error.message}`);
    }
  }

  renderMultiTray() {
    if (!this.multiTrayEl) return;
    if (!this.multiEnabled || this.getCurrentThreadId()) {
      this.multiTrayEl.hidden = true;
      return;
    }
    this.multiTrayEl.hidden = false;
    this.multiTrayEl.replaceChildren();

    const node = this.getNode(this.getCurrentNodeId());
    const choices = listNodeAccountChoices(node);
    const usable = choices.filter(c => c.enabled && c.configured);

    const head = el("div", "multi-tray-head");
    const title = el("strong", "multi-tray-title", `同时发给 ${this.targets.length} 个 Agent`);
    const presetStrip = el("div", "multi-preset-strip");

    for (const preset of this.presets) {
      const wrap = el("span", "multi-preset-chip");
      const btn = el("button", "multi-preset-btn", preset.name);
      btn.type = "button";
      btn.setAttribute("aria-pressed", String(this.selectedPresetId === preset.presetId));
      btn.addEventListener("click", () => {
        if (!usable.length) return;
        const mapped = (preset.targets || [])
          .map(t => this.#matchTargetToChoices(t, usable, node.nodeId))
          .filter(Boolean)
          .slice(0, MAX_MULTI_TARGETS);
        if (mapped.length >= MIN_MULTI_TARGETS) {
          this.targets = mapped;
          this.selectedPresetId = preset.presetId;
          this.#rememberTargets();
          for (const target of this.targets) void this.#ensureCatalog(target);
          this.#updateMultiButtonLabel();
          this.renderMultiTray();
        }
      });
      const del = el("button", "multi-preset-del", "×");
      del.type = "button";
      del.title = `删除组合「${preset.name}」`;
      del.setAttribute("aria-label", del.title);
      del.addEventListener("click", () => {
        void this.deletePreset(preset.presetId).catch(err => this.toast(err.message));
      });
      wrap.append(btn, del);
      presetStrip.append(wrap);
    }

    const saveBtn = el("button", "ghost multi-tray-link", "＋ 存为常用");
    saveBtn.type = "button";
    saveBtn.addEventListener("click", () => this.#openPresetDialog());

    const closeBtn = el("button", "ghost multi-tray-link", "× 切回单发");
    closeBtn.type = "button";
    closeBtn.addEventListener("click", () => this.setMultiEnabled(false));

    presetStrip.append(saveBtn, closeBtn);
    head.append(title, presetStrip);
    this.multiTrayEl.append(head);

    if (!usable.length) {
      this.multiTrayEl.append(el("p", "muted", "当前节点没有已就绪的可用账号。"));
      return;
    }

    const rows = el("div", "multi-target-rows");
    this.targets.forEach((target, index) => {
      const row = el("div", "multi-target-row");
      const num = el("span", "multi-slot-num", String(index + 1));

      const acctSelect = document.createElement("select");
      acctSelect.className = "multi-target-account";
      acctSelect.setAttribute("aria-label", `第 ${index + 1} 个 Agent 账号`);
      for (const choice of choices) {
        const option = new Option(choice.label, accountChoiceKey(choice.engine, choice.nodeAccountId));
        option.disabled = !choice.enabled || !choice.configured;
        if (choice.engine === target.engine && choice.nodeAccountId === target.nodeAccountId) option.selected = true;
        acctSelect.append(option);
      }
      acctSelect.addEventListener("change", () => {
        const chosen = choices.find(c => accountChoiceKey(c.engine, c.nodeAccountId) === acctSelect.value);
        if (!chosen) return;
        target.engine = chosen.engine;
        target.nodeAccountId = chosen.nodeAccountId;
        target.model = "";
        target.effort = "";
        target.fast = false;
        this.selectedPresetId = null;
        this.#rememberTargets();
        void this.#ensureCatalog(target);
        this.renderMultiTray();
      });

      const key = this.#catalogKey(target);
      const catalog = this.catalogs.get(key);
      const loading = this.catalogLoading.has(key);
      const acctNode = accountNode(node, target.nodeAccountId);
      const codexStopped = !isNativeEngine(target.engine) && acctNode?.reportedAppServer?.status !== "running";

      const modelSelect = document.createElement("select");
      modelSelect.className = "multi-target-model";
      modelSelect.setAttribute("aria-label", `第 ${index + 1} 个模型`);
      const defaultModelLabel = loading
        ? "正在读取模型…"
        : codexStopped
          ? "默认模型（发送时启动）"
          : catalog?.defaultModel
            ? `默认（${catalog.defaultModel}）`
            : "默认模型";
      modelSelect.append(new Option(defaultModelLabel, "", false, !target.model));
      const models = catalog?.models || [];
      if (target.model && !models.some(m => m.model === target.model)) {
        modelSelect.append(new Option(target.model, target.model, false, true));
      }
      for (const model of models) {
        modelSelect.append(new Option(model.displayName || model.model, model.model, false, model.model === target.model));
      }
      modelSelect.addEventListener("change", () => {
        target.model = modelSelect.value;
        target.effort = "";
        this.selectedPresetId = null;
        this.#rememberTargets();
        this.renderMultiTray();
      });

      const effectiveModelId = target.model || catalog?.defaultModel || "";
      const modelDef = models.find(m => m.model === effectiveModelId);
      const efforts = modelDef?.supportedReasoningEfforts || [];
      const effortSelect = document.createElement("select");
      effortSelect.className = "multi-target-effort";
      effortSelect.setAttribute("aria-label", `第 ${index + 1} 个思考强度`);
      const defaultEffort = modelDef?.defaultReasoningEffort || (effectiveModelId === catalog?.defaultModel ? catalog?.configuredReasoningEffort : "");
      effortSelect.append(new Option(defaultEffort ? `思考 · 默认(${effortDisplay(defaultEffort)})` : "思考 · 默认", "", false, !target.effort));
      if (target.effort && !efforts.some(e => e.reasoningEffort === target.effort)) {
        effortSelect.append(new Option(`思考 · ${effortDisplay(target.effort)}`, target.effort, false, true));
      }
      for (const opt of efforts) {
        effortSelect.append(new Option(`思考 · ${effortDisplay(opt.reasoningEffort)}`, opt.reasoningEffort, false, opt.reasoningEffort === target.effort));
      }
      effortSelect.disabled = efforts.length === 0 && !target.effort;
      effortSelect.addEventListener("change", () => {
        target.effort = effortSelect.value;
        this.selectedPresetId = null;
        this.#rememberTargets();
      });

      const choiceObj = choices.find(c => c.engine === target.engine && c.nodeAccountId === target.nodeAccountId);
      const supportsFast = Boolean(choiceObj?.supportsFast) && modelDef?.supportsFastMode !== false;
      const fastBtn = el("button", "multi-fast-toggle", target.fast ? "Fast · 开" : "Fast");
      fastBtn.type = "button";
      fastBtn.setAttribute("aria-pressed", String(Boolean(target.fast)));
      fastBtn.disabled = !supportsFast;
      fastBtn.classList.toggle("hidden", !choiceObj?.supportsFast);
      fastBtn.addEventListener("click", () => {
        target.fast = !target.fast;
        this.selectedPresetId = null;
        this.#rememberTargets();
        this.renderMultiTray();
      });

      const removeBtn = el("button", "chat-icon-button multi-remove-btn", "×");
      removeBtn.type = "button";
      removeBtn.title = "移除此目标";
      removeBtn.disabled = this.targets.length <= MIN_MULTI_TARGETS;
      removeBtn.addEventListener("click", () => {
        this.targets.splice(index, 1);
        this.selectedPresetId = null;
        this.#rememberTargets();
        this.#updateMultiButtonLabel();
        this.renderMultiTray();
      });

      row.append(num, acctSelect, modelSelect, effortSelect, fastBtn, removeBtn);
      rows.append(row);
    });
    this.multiTrayEl.append(rows);

    const foot = el("div", "multi-tray-foot");
    const addBtn = el("button", "secondary multi-add-btn", "＋ 添加 Agent");
    addBtn.type = "button";
    addBtn.disabled = this.targets.length >= MAX_MULTI_TARGETS;
    addBtn.addEventListener("click", () => {
      const usedEngines = new Set(this.targets.map(t => t.engine));
      const pick = ["codex", "claude", "antigravity"]
        .map(engine => !usedEngines.has(engine) && usable.find(c => c.engine === engine))
        .find(Boolean) || usable[0];
      const added = {
        engine: pick.engine,
        nodeId: node.nodeId,
        nodeAccountId: pick.nodeAccountId,
        model: "",
        effort: "",
        fast: false,
      };
      this.targets.push(added);
      this.selectedPresetId = null;
      this.#rememberTargets();
      void this.#ensureCatalog(added);
      this.#updateMultiButtonLabel();
      this.renderMultiTray();
    });
    const note = el("span", "multi-tray-note", "将在同一目录并发创建普通对话（共享目录适合问答 / 设计 / 评审）");
    foot.append(addBtn, note);
    this.multiTrayEl.append(foot);
  }

  // ---- Concurrent Multi-Engine Dispatch ----

  async #ensureCodexRunning(nodeId, nodeAccountId, onPhase) {
    const key = `${nodeId}:${nodeAccountId || ""}`;
    if (this.runtimeStarts.has(key)) return this.runtimeStarts.get(key);
    const job = (async () => {
      let raw = await this.api(`/v1/nodes/${encodeURIComponent(nodeId)}`);
      this.setNode(raw);
      let target = accountNode(raw, nodeAccountId);
      if (!target) throw new Error("所选 Codex 账号不可用");
      if (target.reportedAppServer?.status === "running") return target;
      onPhase?.(`正在启动 Codex（${target.accountName || "默认账号"}）…`);
      await this.api(`/v1/codex/runtimes/${encodeURIComponent(nodeId)}/start`, {
        method: "POST",
        body: JSON.stringify({ storeId: "personal", nodeAccountId: nodeAccountId || "" }),
      });
      const deadline = Date.now() + (raw.capabilities?.codexRuntimeDownload ? 21 * 60_000 : 30_000);
      while (Date.now() < deadline) {
        raw = await this.api(`/v1/nodes/${encodeURIComponent(nodeId)}`);
        this.setNode(raw);
        target = accountNode(raw, nodeAccountId);
        if (!target) throw new Error("所选 Codex 账号不可用");
        if (target.reportedAppServer?.status === "running") return target;
        await new Promise(resolve => setTimeout(resolve, target.reportedAppServer?.runtimePreparing ? 2000 : 500));
      }
      throw new Error("Codex App Server 启动超时");
    })();
    this.runtimeStarts.set(key, job);
    try { return await job; } finally { this.runtimeStarts.delete(key); }
  }

  async #ensureNativePrepared(engine, nodeId, onPhase) {
    const key = `${engine}:${nodeId}`;
    if (this.nativePrepares.has(key)) return this.nativePrepares.get(key);
    const runtime = new ClaudeRuntime(this.api, engine);
    const job = runtime.prepare(nodeId, phase => onPhase?.(phase));
    this.nativePrepares.set(key, job);
    try { return await job; } finally { this.nativePrepares.delete(key); }
  }

  async #dispatchNewSlot({ batchId, slotIndex, target, nodeId, cwd, text, prepared, memberRequestId, turnRequestId, onPhase }) {
    if (isNativeEngine(target.engine)) {
      await this.#ensureNativePrepared(target.engine, nodeId, onPhase);
      const runtime = new ClaudeRuntime(this.api, target.engine);
      const session = await runtime.call("sessions", {
        requestId: memberRequestId,
        nodeId,
        nodeAccountId: target.nodeAccountId || "",
        cwd,
        title: text.slice(0, 100),
        model: target.model || "",
      });
      const threadId = session.sessionId;
      const turnBody = {
        requestId: turnRequestId,
        text: text || "请查看附件。",
        attachments: prepared.nativeAttachments,
        nodeId,
        nodeAccountId: target.nodeAccountId || "",
        cwd,
        model: target.model || "",
        effort: target.effort || "",
        continueAcknowledgedHistory: false,
        ...(target.engine === "claude" && target.fast ? { fastMode: true } : {}),
      };
      const turn = await runtime.call(`sessions/${threadId}/turns`, turnBody);
      await this.registerMember(batchId, { engine: target.engine, threadId, slotIndex });
      const summary = await this.api(`${conversationPath(target.engine)}/${encodeURIComponent(threadId)}`);
      this.upsertThread(summary);
      this.onThreadCreated?.(summary, text, turn?.turnId || null);
      return { engine: target.engine, threadId, turnId: turn?.turnId || null, summary };
    }

    // Codex slot via isolated App Server WebSocket
    await this.#ensureCodexRunning(nodeId, target.nodeAccountId, onPhase);
    return withCodexSocket({ nodeId, nodeAccountId: target.nodeAccountId }, async call => {
      const tier = target.fast ? codexServiceTierParam(true) : undefined;
      const startParams = {
        approvalPolicy: "never",
        sandbox: "danger-full-access",
        threadSource: "user",
        ...(cwd ? { cwd } : {}),
        ...(target.model ? { model: target.model } : {}),
        ...(tier !== undefined ? { serviceTier: tier } : {}),
        ...(target.effort ? { config: { model_reasoning_effort: target.effort } } : {}),
        miraRequestId: memberRequestId,
      };
      const started = await call("thread/start", startParams, 120_000);
      const threadId = started.thread.id;
      const turnResult = await call("turn/start", {
        threadId,
        input: prepared.inputs,
        approvalPolicy: "never",
        turnTrigger: "user",
        ...(target.model ? { model: target.model } : {}),
        ...(tier !== undefined ? { serviceTier: tier } : {}),
        ...(target.effort ? { effort: target.effort } : {}),
      }, 120_000);
      await this.registerMember(batchId, { engine: "codex", threadId, slotIndex });
      const summary = {
        engine: "codex",
        threadId,
        title: started.thread.name || started.thread.preview || text.trim().replace(/\s+/g, " ").slice(0, 160) || "新会话",
        cwd: started.cwd ?? cwd,
        runtimeNodeId: nodeId,
        model: target.model || started.model || "",
        reasoningEffort: target.effort || (typeof started.reasoningEffort === "string" ? started.reasoningEffort : null),
        serviceTier: tier === undefined ? (started.serviceTier ?? null) : tier ?? "default",
        nodeAccountId: target.nodeAccountId || "",
        updatedAt: new Date().toISOString(),
        archived: false,
      };
      this.upsertThread(summary);
      this.onThreadCreated?.(summary, text, turnResult?.turn?.id || null);
      return { engine: "codex", threadId, turnId: turnResult?.turn?.id || null, summary };
    });
  }

  async sendNewBatch(text, attachments, progress, updatePhase) {
    const nodeId = this.getCurrentNodeId();
    const node = this.getNode(nodeId);
    if (!node || node.status !== "online") throw new Error("请选择在线的执行节点");
    const cwd = this.getCurrentCwd();
    if (!cwd) throw new Error("请填写执行节点上的项目目录");
    if (this.targets.length < MIN_MULTI_TARGETS) throw new Error("请至少选择 2 个 Agent");

    this.#rememberTargets();
    updatePhase?.(attachments.length ? "正在上传附件（同节点共享一份）…" : `正在并发启动 ${this.targets.length} 个 Agent…`);
    const prepared = await this.prepareTurnInput(text, attachments, progress, { nodeId });
    const batchId = crypto.randomUUID();
    const slotSpecs = this.targets.map((target, slotIndex) => ({
      batchId,
      slotIndex,
      target: { ...target, nodeId },
      nodeId,
      cwd,
      text,
      prepared,
      memberRequestId: crypto.randomUUID(),
      turnRequestId: crypto.randomUUID(),
      onPhase: updatePhase,
    }));

    updatePhase?.(`正在同时发给 ${slotSpecs.length} 个 Agent…`);
    const settled = await Promise.allSettled(slotSpecs.map(spec => this.#dispatchNewSlot(spec)));
    const succeeded = [];
    const failed = new Map();
    settled.forEach((result, index) => {
      if (result.status === "fulfilled") {
        succeeded.push(result.value);
      } else {
        failed.set(index, {
          spec: slotSpecs[index],
          error: result.reason?.message || String(result.reason || "启动失败"),
          retrying: false,
        });
      }
    });

    if (!succeeded.length) {
      const firstErr = [...failed.values()][0]?.error || "所有 Agent 启动失败";
      throw new Error(`未能启动任何 Agent：${firstErr}`);
    }

    if (failed.size) {
      this.failedSlots.set(batchId, failed);
      this.toast(`已启动 ${succeeded.length}/${slotSpecs.length} 个 Agent；${failed.size} 个失败可在对比列中单独重试`);
    } else {
      this.failedSlots.delete(batchId);
      this.toast(`已同时向 ${succeeded.length} 个 Agent 发送消息`);
    }

    this.multiEnabled = false;
    this.multiTrayEl.hidden = true;
    this.#updateMultiButtonLabel();
    this.onMultiModeChange?.(false);

    const primaryId = succeeded[0].threadId;
    await this.onAfterBatchSend?.({ batchId, primaryThreadId: primaryId, succeeded });
    if (succeeded.length + failed.size >= 2) {
      await this.enterCompare(batchId, { focusThreadId: primaryId, updateRoute: true });
    }
    return { batchId, succeeded, failedCount: failed.size };
  }

  async retryFailedSlot(batchId, slotIndex) {
    const failedMap = this.failedSlots.get(batchId);
    const entry = failedMap?.get(slotIndex);
    if (!entry || entry.retrying) return;
    entry.retrying = true;
    this.renderComparePane();
    try {
      const result = await this.#dispatchNewSlot(entry.spec);
      failedMap.delete(slotIndex);
      if (!failedMap.size) this.failedSlots.delete(batchId);
      this.compareFollowupTargets.add(result.threadId);
      this.onRenderThreads?.();
      this.renderBatchBar();
      this.renderFollowupBar();
      await this.refreshCompare({ force: true });
      this.toast(`${engineLabel(result.engine)} 重试成功`);
    } catch (error) {
      entry.error = error.message || "重试失败";
      this.toast(`重试失败：${entry.error}`);
    } finally {
      entry.retrying = false;
      this.renderComparePane();
    }
  }

  async sendCompareFollowup(text, attachments, progress, updatePhase) {
    const targetIds = [...this.compareFollowupTargets].filter(id => this.membersOfBatch(this.compareBatchId).some(m => m.threadId === id));
    if (!targetIds.length) throw new Error("请先勾选至少 1 个要追问的对话");

    const threads = targetIds.map(id => this.getThread(id) || this.compareColumns.get(id)?.summary).filter(Boolean);
    if (!threads.length) throw new Error("未找到选中的对话信息，请稍后重试");

    // Upload attachments once per unique execution Node
    const preparedByNode = new Map();
    for (const thread of threads) {
      const nodeId = thread.runtimeNodeId || thread.sourceNodeId || this.getCurrentNodeId();
      if (!preparedByNode.has(nodeId)) {
        updatePhase?.(attachments.length ? "正在上传附件…" : `正在向 ${threads.length} 个对话并发追问…`);
        preparedByNode.set(nodeId, await this.prepareTurnInput(text, attachments, progress, { nodeId, cwd: thread.cwd || "" }));
      }
    }

    const settled = await Promise.allSettled(threads.map(async thread => {
      const engine = normalizedEngine(thread.engine);
      const nodeId = thread.runtimeNodeId || thread.sourceNodeId || this.getCurrentNodeId();
      const cwd = thread.cwd || this.getCurrentCwd();
      const prepared = preparedByNode.get(nodeId);
      if (isNativeEngine(engine)) {
        await this.#ensureNativePrepared(engine, nodeId, updatePhase);
        const runtime = new ClaudeRuntime(this.api, engine);
        const activeTurn = this.compareColumns.get(thread.threadId)?.session?.activeTurn || null;
        if (activeTurn) {
          try {
            await runtime.call(`sessions/${thread.sessionId || thread.threadId}/steer`, {
              requestId: crypto.randomUUID(),
              expectedTurnId: activeTurn,
              text: text || "请查看附件。",
              attachments: prepared.nativeAttachments,
            });
            return thread.threadId;
          } catch (error) {
            if (error.code !== "turn_not_steerable") throw error;
          }
        }
        await runtime.call(`sessions/${thread.sessionId || thread.threadId}/turns`, {
          requestId: crypto.randomUUID(),
          text: text || "请查看附件。",
          attachments: prepared.nativeAttachments,
          nodeId,
          nodeAccountId: thread.nodeAccountId || "",
          cwd,
          model: thread.model || "",
          effort: thread.reasoningEffort || "",
          continueAcknowledgedHistory: false,
        });
        return thread.threadId;
      }

      // Codex follow-up
      await this.#ensureCodexRunning(nodeId, thread.nodeAccountId || "", updatePhase);
      await withCodexSocket({ nodeId, nodeAccountId: thread.nodeAccountId || "" }, async call => {
        await call("thread/resume", {
          threadId: thread.threadId,
          excludeTurns: true,
          ...(cwd ? { cwd } : {}),
          ...(thread.model ? { model: thread.model } : {}),
          ...(thread.reasoningEffort ? { config: { model_reasoning_effort: thread.reasoningEffort } } : {}),
        }, null);
        await call("turn/start", {
          threadId: thread.threadId,
          input: prepared.inputs,
          approvalPolicy: "never",
          turnTrigger: "user",
          ...(thread.model ? { model: thread.model } : {}),
          ...(thread.reasoningEffort ? { effort: thread.reasoningEffort } : {}),
        }, 120_000);
      });
      return thread.threadId;
    }));

    const ok = settled.filter(r => r.status === "fulfilled").length;
    const errs = settled.filter(r => r.status === "rejected").map(r => r.reason?.message || "发送失败");
    if (!ok) throw new Error(errs[0] || "追问发送失败");
    if (errs.length) this.toast(`已向 ${ok}/${threads.length} 个对话发送追问（${errs.length} 个失败：${errs[0]}）`);
    else this.toast(`已向 ${ok} 个对话并发追问`);
    await this.refreshCompare({ force: true });
  }

  // ---- Sibling Bar + Compare View ----

  pickSiblingIndex(index) {
    const threadId = this.getCurrentThreadId();
    const batchId = this.comparing ? this.compareBatchId : this.batchIdOf(threadId);
    if (!batchId) return false;
    const members = this.membersOfBatch(batchId);
    if (!members[index]) return false;
    if (this.comparing) this.exitCompare({ updateRoute: false });
    void this.onOpenThread?.(members[index].threadId);
    return true;
  }

  renderBatchBar() {
    if (!this.batchBarEl) return;
    const currentId = this.getCurrentThreadId();
    const batchId = this.comparing ? this.compareBatchId : this.batchIdOf(currentId);
    const members = batchId ? this.membersOfBatch(batchId) : [];
    const failedCount = batchId ? (this.failedSlots.get(batchId)?.size || 0) : 0;

    if (!batchId || members.length + failedCount < 2) {
      this.batchBarEl.hidden = true;
      this.batchBarEl.replaceChildren();
      return;
    }

    this.batchBarEl.hidden = false;
    this.batchBarEl.replaceChildren();

    const pills = el("div", "batch-bar-pills");
    pills.append(el("span", "batch-bar-label", `同批 (${members.length + failedCount})`));

    let runningCount = 0;
    members.forEach((member, idx) => {
      const thread = this.getThread(member.threadId) || this.compareColumns.get(member.threadId)?.summary;
      const activity = this.threadActivityState?.(member.threadId) || { state: "idle", unread: false };
      if (activity.state === "running") runningCount++;

      const pill = el("button", `batch-sibling-pill${activity.unread && currentId !== member.threadId ? " unread" : ""}`);
      pill.type = "button";
      pill.dataset.batchSibling = member.threadId;
      if (!this.comparing && currentId === member.threadId) pill.setAttribute("aria-current", "true");
      pill.title = `Alt+${idx + 1} 切换到 ${engineLabel(member.engine)}${thread?.model ? ` · ${thread.model}` : ""}`;

      const dot = el("span", "batch-status-dot");
      dot.dataset.status = activity.state === "running" ? "running"
        : activity.state === "failed" ? "failed"
          : activity.state === "unknown" ? "waiting" : "idle";
      const name = el("span", "batch-sibling-name", `${engineLabel(member.engine)}${thread?.model ? ` · ${thread.model}` : ""}`);
      const metaParts = [];
      if (activity.state === "running") metaParts.push("运行中");
      else if (activity.state === "failed") metaParts.push("失败");
      else if (activity.state === "unknown") metaParts.push("待确认");
      const costText = thread?.costEstimate?.amount != null ? compactCost(thread.costEstimate) : "";
      if (costText) metaParts.push(costText);
      const meta = el("span", "batch-sibling-meta", metaParts.join(" · "));

      pill.append(dot, name);
      if (metaParts.length) pill.append(meta);
      pill.addEventListener("click", () => {
        if (this.comparing) this.exitCompare({ updateRoute: false });
        void this.onOpenThread?.(member.threadId);
      });
      pills.append(pill);
    });

    const actions = el("div", "batch-bar-actions");

    if (this.comparing) {
      const seg = el("div", "batch-segmented");
      seg.setAttribute("role", "group");
      seg.setAttribute("aria-label", "对比内容过滤");
      for (const [mode, label] of [["full", "完整过程"], ["final", "仅看结论"]]) {
        const btn = el("button", "batch-seg-btn", label);
        btn.type = "button";
        btn.setAttribute("aria-pressed", String(this.filterMode === mode));
        btn.addEventListener("click", () => {
          this.filterMode = mode;
          writeLocalJSON(FILTER_MODE_STORAGE_KEY, mode);
          this.renderBatchBar();
          this.renderComparePane();
        });
        seg.append(btn);
      }
      actions.append(seg);
    }

    if (runningCount > 0) {
      const stopAll = el("button", "batch-stop-all", `■ 全部停止 (${runningCount})`);
      stopAll.type = "button";
      stopAll.addEventListener("click", () => { void this.#stopBatchRunning(batchId); });
      actions.append(stopAll);
    }

    const compareBtn = el("button", "batch-compare-toggle", this.comparing ? "退出并排" : "并排看");
    compareBtn.type = "button";
    compareBtn.setAttribute("aria-pressed", String(this.comparing));
    compareBtn.addEventListener("click", () => {
      if (this.comparing) {
        const targetId = this.getCurrentThreadId() || members[0]?.threadId;
        this.exitCompare({ updateRoute: true });
        if (targetId && this.getCurrentThreadId() !== targetId) void this.onOpenThread?.(targetId);
      } else {
        void this.enterCompare(batchId, { focusThreadId: currentId || members[0]?.threadId, updateRoute: true });
      }
    });
    actions.append(compareBtn);

    this.batchBarEl.append(pills, actions);
  }

  async #stopOneMember(member) {
    const thread = this.getThread(member.threadId) || this.compareColumns.get(member.threadId)?.summary;
    if (isNativeEngine(member.engine)) {
      await this.api(`/v1/${member.engine}/sessions/${encodeURIComponent(member.threadId)}/interrupt`, {
        method: "POST",
        body: JSON.stringify({}),
      });
      return;
    }
    const summary = thread || await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}?storeId=personal`);
    const turnId = summary?.activity?.turnId;
    if (!turnId) return;
    await this.interruptCodexThread({
      nodeId: summary.runtimeNodeId || summary.sourceNodeId,
      nodeAccountId: summary.nodeAccountId || "",
      threadId: member.threadId,
      turnId,
    });
  }

  async #stopBatchRunning(batchId) {
    const members = this.membersOfBatch(batchId).filter(m => this.threadActivityState?.(m.threadId)?.state === "running");
    if (!members.length) return;
    const settled = await Promise.allSettled(members.map(m => this.#stopOneMember(m)));
    const ok = settled.filter(r => r.status === "fulfilled").length;
    this.toast(`已请求停止 ${ok}/${members.length} 个运行中的对话`);
    if (this.comparing) void this.refreshCompare({ force: true });
  }

  #createColumnState(member) {
    return {
      member,
      summary: this.getThread(member.threadId) || null,
      runtime: isNativeEngine(member.engine) ? new ClaudeRuntime(this.api, member.engine) : null,
      session: null,
      items: [],
      questions: new Map(),
      steps: null,
      generation: null,
      itemCount: null,
      outline: false,
      loadedAllPages: false,
      loading: true,
      error: "",
      openTools: new Set(),
      openToolDetails: new Set(),
      stepsOpen: new Map(),
      toolDetailRequests: new Map(),
    };
  }

  async enterCompare(batchId, { focusThreadId = null, updateRoute = true } = {}) {
    if (!batchId) return;
    await this.#hydrateBatchSummaries(batchId);
    const members = this.membersOfBatch(batchId);
    const failedCount = this.failedSlots.get(batchId)?.size || 0;
    if (members.length + failedCount < 2) return;

    const sameBatch = this.comparing && this.compareBatchId === batchId;
    this.comparing = true;
    this.compareBatchId = batchId;
    const epoch = ++this.compareEpoch;
    clearTimeout(this.comparePollTimer);

    if (!sameBatch) {
      this.compareColumns.clear();
      this.compareFollowupTargets = new Set(members.map(m => m.threadId));
      for (const m of members) {
        this.compareColumns.set(m.threadId, this.#createColumnState(m));
      }
    }

    this.cardEl?.classList.add("comparing");
    if (this.comparePaneEl) this.comparePaneEl.hidden = false;
    this.renderBatchBar();
    this.renderFollowupBar();
    this.renderComparePane();
    this.onCompareChange?.(true, focusThreadId || members[0]?.threadId || null, { updateRoute });

    await this.refreshCompare({ force: true, epoch });
  }

  exitCompare({ updateRoute = false } = {}) {
    if (!this.comparing) return;
    this.comparing = false;
    this.compareEpoch++;
    clearTimeout(this.comparePollTimer);
    this.comparePollTimer = null;
    this.cardEl?.classList.remove("comparing");
    if (this.comparePaneEl) {
      this.comparePaneEl.hidden = true;
      this.comparePaneEl.replaceChildren();
    }
    if (this.followupBarEl) {
      this.followupBarEl.hidden = true;
      this.followupBarEl.replaceChildren();
    }
    this.renderBatchBar();
    this.onCompareChange?.(false, this.getCurrentThreadId(), { updateRoute });
  }

  renderFollowupBar() {
    if (!this.followupBarEl) return;
    if (!this.comparing || !this.compareBatchId) {
      this.followupBarEl.hidden = true;
      this.followupBarEl.replaceChildren();
      return;
    }
    const members = this.membersOfBatch(this.compareBatchId);
    this.followupBarEl.hidden = false;
    this.followupBarEl.replaceChildren();
    this.followupBarEl.append(el("span", "compare-followup-label", "追问目标："));
    for (const member of members) {
      const thread = this.getThread(member.threadId) || this.compareColumns.get(member.threadId)?.summary;
      const label = el("label", "compare-target-check");
      const input = document.createElement("input");
      input.type = "checkbox";
      input.checked = this.compareFollowupTargets.has(member.threadId);
      input.addEventListener("change", () => {
        if (input.checked) this.compareFollowupTargets.add(member.threadId);
        else this.compareFollowupTargets.delete(member.threadId);
        this.onMultiModeChange?.(false);
      });
      const text = el("span", "", `${engineLabel(member.engine)}${thread?.model ? ` · ${thread.model}` : ""}`);
      label.append(input, text);
      this.followupBarEl.append(label);
    }
  }

  async refreshCompare({ force = false, epoch = this.compareEpoch } = {}) {
    if (!this.comparing || !this.compareBatchId || epoch !== this.compareEpoch) return;
    const members = this.membersOfBatch(this.compareBatchId);
    for (const m of members) {
      if (!this.compareColumns.has(m.threadId)) {
        this.compareColumns.set(m.threadId, this.#createColumnState(m));
      }
    }

    await Promise.allSettled(members.map(m => this.#refreshColumn(m, force, epoch)));
    if (!this.comparing || epoch !== this.compareEpoch) return;

    this.renderBatchBar();
    this.renderFollowupBar();
    this.renderComparePane();
    this.onRenderThreads?.();

    const anyActive = members.some(m => {
      const st = this.threadActivityState?.(m.threadId)?.state;
      return st === "running" || st === "unknown" || Boolean(this.compareColumns.get(m.threadId)?.session?.activeTurn);
    });
    clearTimeout(this.comparePollTimer);
    this.comparePollTimer = setTimeout(() => {
      if (!document.hidden) void this.refreshCompare({ epoch });
    }, anyActive ? 2000 : 6000);
  }

  async #refreshCodexColumn(member, col, summary, force, epoch) {
    if (col.generation !== null && summary.generation != null && col.generation !== summary.generation) {
      col.items = [];
      col.outline = false;
      col.loadedAllPages = false;
      col.itemCount = null;
    }
    const changed = force || col.loading || !col.loadedAllPages
      || col.generation !== summary.generation || col.itemCount !== summary.itemCount;
    if (!changed) return;

    let transcript = null;
    const outlineQuery = new URLSearchParams({ storeId: "personal", outline: "1" });
    if (col.outline && col.loadedAllPages && Number.isSafeInteger(col.itemCount) && Number.isSafeInteger(col.generation)) {
      outlineQuery.set("after", String(col.itemCount));
      outlineQuery.set("generation", String(col.generation));
    }
    try {
      transcript = await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}/transcript?${outlineQuery}`);
    } catch {
      transcript = null;
    }
    if (epoch !== this.compareEpoch) return;

    if (transcript?.outline === true) {
      const incoming = Array.isArray(transcript.trace) ? transcript.trace : [];
      col.items = col.generation === (transcript.generation ?? summary.generation)
        ? mergeCodexTranscriptItems(col.items, incoming)
        : mergeCodexTranscriptItems([], incoming);
      col.generation = transcript.generation ?? summary.generation;
      col.itemCount = transcript.itemCount ?? summary.itemCount;
      col.outline = true;
      col.loadedAllPages = true;
      return;
    }

    // Fallback: paged tail read + walk older pages back to seq 1 so prompts are never cut off.
    if (!transcript) {
      try {
        transcript = await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}/transcript?storeId=personal&tail=1&toolDetails=0&limit=120`);
      } catch (error) {
        if (error.status === 404 && !summary.itemCount && summary.activity?.state === "running") return;
        throw error;
      }
      if (epoch !== this.compareEpoch) return;
    }
    const generation = transcript.generation ?? summary.generation;
    const sameGen = col.generation === generation;
    let items = mergeCodexTranscriptItems(sameGen ? col.items : [], Array.isArray(transcript.trace) ? transcript.trace : []);
    let cursor = transcript.nextCursor ?? null;
    if (!col.loadedAllPages || !sameGen) {
      for (let page = 0; cursor && page < 40 && epoch === this.compareEpoch; page++) {
        const olderQuery = new URLSearchParams({ storeId: "personal", tail: "1", toolDetails: "0", limit: "120", cursor: String(cursor) });
        const older = await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}/transcript?${olderQuery}`);
        if (epoch !== this.compareEpoch) return;
        items = mergeCodexTranscriptItems(Array.isArray(older.trace) ? older.trace : [], items);
        if (!older.nextCursor || older.nextCursor === cursor) {
          cursor = null;
          break;
        }
        cursor = older.nextCursor;
      }
      if (cursor === null) col.loadedAllPages = true;
    }
    col.generation = generation;
    col.itemCount = transcript.itemCount ?? summary.itemCount;
    col.outline = false;
    col.items = items;
  }

  async #refreshColumn(member, force, epoch) {
    const col = this.compareColumns.get(member.threadId);
    if (!col) return;
    try {
      if (isNativeEngine(member.engine)) {
        const summary = await this.api(`${conversationPath(member.engine)}/${encodeURIComponent(member.threadId)}`);
        if (epoch !== this.compareEpoch) return;
        col.summary = summary;
        this.upsertThread(summary);
        const isPoll = col.runtime.cursor > 0;
        let result = await col.runtime.history(summary, { poll: isPoll });
        if (epoch !== this.compareEpoch || !result) return;
        if (isPoll) {
          let hops = 0;
          while (result.more && hops < 20 && epoch === this.compareEpoch) {
            hops++;
            result = await col.runtime.history(summary, { poll: true });
            if (!result) return;
          }
        }
        if (col.runtime.earliest !== null && epoch === this.compareEpoch) {
          await col.runtime.loadAllOlder(summary, { cancelled: () => epoch !== this.compareEpoch });
          if (epoch !== this.compareEpoch) return;
          const activeTurn = col.runtime.session?.activeTurn ?? result.session?.activeTurn ?? null;
          result = { ...col.runtime.trace(summary, activeTurn), session: col.runtime.session ?? result.session };
        }
        col.session = result.session || col.session;
        col.items = result.trace || [];
        col.questions = result.questions || new Map();
        col.steps = result.steps ?? null;
        col.loading = false;
        col.error = "";
        this.onMarkRead?.(member.threadId);
      } else {
        const summary = await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}?storeId=personal&includeCost=1`);
        if (epoch !== this.compareEpoch) return;
        col.summary = summary;
        this.upsertThread(summary);
        await this.#refreshCodexColumn(member, col, summary, force, epoch);
        if (epoch !== this.compareEpoch) return;
        col.loading = false;
        col.error = "";
        this.onMarkRead?.(member.threadId);
      }
    } catch (error) {
      if (epoch !== this.compareEpoch) return;
      col.loading = false;
      col.error = error.message || "读取对话失败";
    }
  }

  renderComparePane() {
    if (!this.comparePaneEl || !this.comparing || !this.compareBatchId) return;

    // Preserve scroll positions and expanded tool/detail/step states per column
    const scrollInfo = new Map();
    for (const colEl of this.comparePaneEl.querySelectorAll(".compare-column[data-thread-id]")) {
      const tid = colEl.dataset.threadId;
      const scroller = colEl.querySelector(".compare-column-scroll");
      if (scroller) {
        const nearBottom = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 48;
        scrollInfo.set(tid, { top: scroller.scrollTop, nearBottom });
      }
      const colState = this.compareColumns.get(tid);
      if (colState) {
        colState.openTools.clear();
        for (const group of colEl.querySelectorAll(".tool-group[data-group-key]")) {
          if (group.open) colState.openTools.add(group.dataset.groupKey);
        }
        colState.openToolDetails.clear();
        for (const detail of colEl.querySelectorAll(".trace-detail[data-item-key]")) {
          if (detail.open) colState.openToolDetails.add(detail.dataset.itemKey);
        }
      }
    }

    const members = this.membersOfBatch(this.compareBatchId);
    const boundSlots = new Set(members.map(m => m.slotIndex));
    const failedMap = this.failedSlots.get(this.compareBatchId) || new Map();
    const combined = [
      ...members.map(m => ({ kind: "member", slotIndex: m.slotIndex, member: m })),
      ...[...failedMap.entries()]
        .filter(([slotIndex]) => !boundSlots.has(slotIndex))
        .map(([slotIndex, entry]) => ({ kind: "failed", slotIndex, entry })),
    ].sort((a, b) => a.slotIndex - b.slotIndex);

    const grid = el("div", "compare-columns");
    for (const slot of combined) {
      if (slot.kind === "failed") {
        grid.append(this.#renderFailedSlotColumn(this.compareBatchId, slot.slotIndex, slot.entry));
      } else {
        grid.append(this.#renderMemberColumn(slot.member));
      }
    }
    this.comparePaneEl.replaceChildren(grid);

    // Restore scroll positions (auto-follow bottom if previously near bottom or first render)
    for (const colEl of this.comparePaneEl.querySelectorAll(".compare-column[data-thread-id]")) {
      const tid = colEl.dataset.threadId;
      const scroller = colEl.querySelector(".compare-column-scroll");
      if (!scroller) continue;
      const prev = scrollInfo.get(tid);
      if (!prev || prev.nearBottom) scroller.scrollTop = scroller.scrollHeight;
      else scroller.scrollTop = prev.top;
    }
  }

  #renderFailedSlotColumn(batchId, slotIndex, entry) {
    const col = el("section", "compare-column compare-column-failed");
    const target = entry.spec.target;
    const head = el("header", "compare-column-head");
    const top = el("div", "compare-column-head-top");
    const identity = el("div", "compare-column-identity");
    const dot = el("span", "batch-status-dot");
    dot.dataset.status = entry.retrying ? "running" : "failed";
    const badge = el("span", "compare-engine-badge", engineLabel(target.engine));
    badge.dataset.engine = target.engine;
    const model = el("strong", "compare-column-model", target.model || "默认模型");
    identity.append(dot, badge, model);
    top.append(identity);
    head.append(top);

    const scroll = el("div", "compare-column-scroll");
    const errCard = el("article", "trace-card error");
    errCard.append(
      el("div", "trace-kind", entry.retrying ? "正在重试启动…" : "启动失败"),
      el("p", "trace-body", entry.error),
    );
    const retryBtn = el("button", "secondary", entry.retrying ? "正在重试…" : "↻ 重试此 Agent");
    retryBtn.type = "button";
    retryBtn.disabled = entry.retrying;
    retryBtn.addEventListener("click", () => { void this.retryFailedSlot(batchId, slotIndex); });
    errCard.append(retryBtn);
    scroll.append(errCard);

    col.append(head, scroll);
    return col;
  }

  #renderColumnSteps(member, colState) {
    const steps = colState?.steps;
    if (!steps?.items?.length) return null;
    const activeTurn = colState?.session?.activeTurn ?? null;
    const active = Boolean(activeTurn && steps.turnId === activeTurn);
    const summary = summarizeSteps(steps.items);
    const toggleKey = `${member.threadId}:${steps.turnId || ""}:${active ? "running" : "settled"}`;

    const panel = el("details", "conversation-steps compare-column-steps");
    panel.dataset.stepsKey = toggleKey;
    panel.dataset.active = String(active);
    panel.dataset.complete = String(summary.complete);
    panel.dataset.failed = String(summary.failed > 0);
    panel.style.setProperty("--steps-progress", `${Math.round(((summary.done + summary.skipped) / summary.total) * 100)}%`);

    const head = el("summary", "conversation-steps-head");
    const current = el("span", "conversation-steps-current", summary.current);
    current.title = summary.current;
    head.append(
      el("span", "conversation-steps-label", "步骤"),
      current,
      el("span", "conversation-steps-summary", summary.count),
    );

    const iconText = { done: "✓", in_progress: active ? "" : "◦", pending: "○", skipped: "−", failed: "×" };
    const stateLabel = { in_progress: active ? "进行中" : "未完成", skipped: "已跳过", failed: "失败" };
    const list = el("ol", "conversation-steps-list");
    for (const step of steps.items) {
      const row = el("li", "conversation-step");
      row.dataset.status = step.status;
      const icon = el("span", "conversation-step-icon", iconText[step.status] ?? "○");
      icon.setAttribute("aria-hidden", "true");
      row.append(icon, el("span", "conversation-step-title", step.title));
      if (stateLabel[step.status]) row.append(el("span", "conversation-step-state", stateLabel[step.status]));
      list.append(row);
    }

    const remembered = colState.stepsOpen.get(toggleKey);
    const wantOpen = remembered !== undefined ? remembered : (active || !summary.complete);
    panel.open = wantOpen;
    panel.addEventListener("toggle", () => {
      colState.stepsOpen.set(toggleKey, panel.open);
    });
    panel.append(head, list);
    return panel;
  }

  #renderMemberColumn(member) {
    const col = el("section", "compare-column");
    col.dataset.threadId = member.threadId;
    const state = this.compareColumns.get(member.threadId);
    const thread = state?.summary || this.getThread(member.threadId);
    const activity = this.threadActivityState?.(member.threadId) || { state: "idle" };
    const isRunning = activity.state === "running" || Boolean(state?.session?.activeTurn);

    const head = el("header", "compare-column-head");
    const top = el("div", "compare-column-head-top");
    const identity = el("div", "compare-column-identity");
    const dot = el("span", "batch-status-dot");
    dot.dataset.status = isRunning ? "running" : activity.state === "failed" ? "failed" : activity.state === "unknown" ? "waiting" : "idle";
    const badge = el("span", "compare-engine-badge", engineLabel(member.engine));
    badge.dataset.engine = member.engine;
    const model = el("strong", "compare-column-model", thread?.model || "默认模型");
    model.title = thread?.model || "";
    identity.append(dot, badge, model);
    if (thread?.reasoningEffort) {
      identity.append(el("span", "compare-column-effort", `(${effortDisplay(thread.reasoningEffort)})`));
    }

    const actions = el("div", "compare-column-actions");
    if (isRunning) {
      const stopBtn = el("button", "compare-col-btn stop", "■ 停止");
      stopBtn.type = "button";
      stopBtn.addEventListener("click", async () => {
        try {
          await this.#stopOneMember(member);
          this.toast(`已请求停止 ${engineLabel(member.engine)}`);
          void this.refreshCompare({ force: true });
        } catch (error) {
          this.toast(error.message);
        }
      });
      actions.append(stopBtn);
    }

    const copyBtn = el("button", "compare-col-btn", "复制");
    copyBtn.type = "button";
    copyBtn.title = "复制此对话最新回复";
    copyBtn.addEventListener("click", () => {
      const last = [...(state?.items || [])].reverse().find(i => i.kind === "assistant" && i.body?.trim());
      if (!last) { this.toast("暂无可复制的回复"); return; }
      navigator.clipboard?.writeText(last.body).catch(() => {});
      this.toast(`已复制 ${engineLabel(member.engine)} 最新回复`);
    });

    const openBtn = el("button", "compare-col-btn primary-link", "单独打开 →");
    openBtn.type = "button";
    openBtn.title = "退出并排，进入此普通对话单独继续聊";
    openBtn.addEventListener("click", () => {
      this.exitCompare({ updateRoute: false });
      void this.onOpenThread?.(member.threadId);
    });

    actions.append(copyBtn, openBtn);
    top.append(identity, actions);

    const sub = el("div", "compare-column-sub");
    const statusText = el("span", "compare-column-status",
      state?.loading ? "正在加载…"
        : state?.error ? `加载出错：${state.error}`
          : isRunning ? "运行中…"
            : activity.state === "failed" ? "失败"
              : activity.state === "unknown" ? "状态待确认" : "已完成");
    statusText.dataset.status = isRunning ? "running" : activity.state;
    const metrics = el("span", "compare-column-metrics");
    const usageObj = thread?.tokenUsageSummary?.total || thread?.tokenUsageSummary || thread?.tokenUsage;
    const usageText = usageObj ? compactTokenUsage(usageObj) : "";
    const costText = thread?.costEstimate?.amount != null ? compactCost(thread.costEstimate) : "";
    metrics.textContent = [usageText, costText].filter(Boolean).join(" · ");
    sub.append(statusText, metrics);

    head.append(top, sub);

    const scroller = el("div", "compare-column-scroll");
    const body = el("div", "compare-column-trace");
    if (state?.loading && !state.items.length) {
      body.append(el("div", "conversation-empty", "正在读取对话记录…"));
    } else if (state?.error && !state.items.length) {
      const errCard = el("article", "trace-card error");
      errCard.append(el("div", "trace-kind", "读取失败"), el("p", "trace-body", state.error));
      body.append(errCard);
    } else if (!state?.items?.length) {
      body.append(el("div", "conversation-empty", isRunning ? "已发送，等待首条输出…" : "暂无可显示的消息。"));
    } else {
      body.append(this.#renderColumnItems(member, state));
    }
    scroller.append(body);

    const stepsPanel = this.#renderColumnSteps(member, state);
    if (stepsPanel) col.append(head, scroller, stepsPanel);
    else col.append(head, scroller);
    return col;
  }

  async #loadCompareToolDetails(member, colState, entry, detailEl, bodyEl) {
    const pages = (entry?.toolDetail?.pages ?? []).filter(page => !page.loaded);
    if (!pages.length || detailEl._miraDetailLoading) return;
    detailEl._miraDetailLoading = true;
    const epoch = this.compareEpoch;
    const generation = colState.generation;
    let status = detailEl.querySelector(".trace-detail-status");
    if (!status) {
      status = el("div", "trace-detail-status trace-image-status", "正在加载工具详情…");
      status.setAttribute("role", "status");
      detailEl.append(status);
    }
    const reqKey = JSON.stringify([member.threadId, generation, pages.map(p => `${p.cursor}:${p.from ?? ""}`)]);
    let job = colState.toolDetailRequests.get(reqKey);
    if (!job) {
      job = Promise.all(pages.map(page => {
        const query = new URLSearchParams({
          storeId: "personal",
          tail: "1",
          toolDetails: "1",
          limit: String(page.limit ?? 60),
          cursor: page.cursor,
        });
        if (Number.isSafeInteger(page.from)) query.set("from", String(page.from));
        return this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}/transcript?${query}`);
      }));
      colState.toolDetailRequests.set(reqKey, job);
      void job.finally(() => colState.toolDetailRequests.delete(reqKey)).catch(() => {});
    }
    try {
      const results = await job;
      if (epoch !== this.compareEpoch || colState.generation !== generation) return;
      const updates = results.flatMap(r => r?.trace ?? []);
      colState.items = mergeCodexTranscriptItems(colState.items, updates);
      const updated = colState.items.find(item => item.key === entry.key);
      if (updated) {
        entry.body = updated.body;
        entry.toolDetail = updated.toolDetail;
        if (detailEl.isConnected) bodyEl.textContent = updated.body || "";
      }
      status.remove();
    } catch (error) {
      if (status.isConnected) status.textContent = `加载工具详情失败：${error.message}`;
    } finally {
      detailEl._miraDetailLoading = false;
    }
  }

  #renderCompareImageCard(item) {
    const card = el("article", "trace-card image");
    const body = el("div", "trace-body");
    card.append(body);
    if (item.image && this.compareImages) {
      this.compareImages.mount(body, item.image);
    } else if (item.image?.url) {
      const img = document.createElement("img");
      img.src = item.image.url;
      img.alt = item.title || "图片";
      body.append(img);
    }
    return card;
  }

  #renderColumnItems(member, colState) {
    const frag = document.createDocumentFragment();
    const items = colState.items || [];
    const turnsWithFinalAnswer = new Set();
    for (const item of items) {
      if (item.kind === "assistant" && item.phase === "final_answer" && item.body?.trim()) {
        turnsWithFinalAnswer.add(item.turnId ?? "");
      }
    }

    let toolBatch = null;
    let toolBatchIdx = 0;

    const toolActivityOf = item => item.activity ?? {
      status: activityStatus(item.status),
      actions: [{ kind: "tool", label: item.title || "工具" }],
    };

    const mountToolBatchItems = (list, batch) => {
      const itemsFrag = document.createDocumentFragment();
      for (const entry of batch) {
        if (entry.kind === "image") {
          itemsFrag.append(this.#renderCompareImageCard(entry));
          continue;
        }
        const card = el("article", `trace-card ${entry.kind}`);
        const detail = el("details", "trace-detail");
        if (entry.key) {
          detail.dataset.itemKey = entry.key;
          if (colState.openToolDetails.has(entry.key)) detail.open = true;
        }
        const dHead = el("summary", "trace-head");
        const act = entry.kind === "tool" ? toolActivityOf(entry) : null;
        const kindText = entry.kind === "tool"
          ? activitySummary(act) || entry.title || "工具"
          : reasoningHeading(entry.body) || entry.title || "思考";
        const dur = Number.isFinite(act?.durationMs) ? formatActivityDuration(act.durationMs) : "";
        if (act && ["failed", "declined", "interrupted"].includes(act.status)) card.classList.add("activity-failed");
        dHead.append(el("span", "trace-kind", kindText));
        if (dur) dHead.append(el("span", "trace-status", dur));
        let dBody;
        if (entry.kind === "reasoning") {
          dBody = el("div", "trace-body markdown-body");
          dBody.innerHTML = this.renderMarkdown(entry.body || "");
        } else {
          dBody = el("div", "trace-body", entry.body || "");
        }
        detail.append(dHead, dBody);
        const maybeLoad = () => {
          if (detail.open && !isNativeEngine(member.engine) && entry.toolDetail?.pages?.some(p => !p.loaded)) {
            void this.#loadCompareToolDetails(member, colState, entry, detail, dBody);
          }
        };
        detail.addEventListener("toggle", () => {
          if (entry.key) {
            if (detail.open) colState.openToolDetails.add(entry.key);
            else colState.openToolDetails.delete(entry.key);
          }
          maybeLoad();
        });
        if (detail.open) maybeLoad();
        card.append(detail);
        itemsFrag.append(card);
      }
      list.replaceChildren(itemsFrag);
    };

    const flushTools = () => {
      if (!toolBatch) return;
      const batch = toolBatch;
      toolBatch = null;
      if (this.filterMode === "final") return;

      const groupKey = `tg:${batch[0]?.key || toolBatchIdx++}`;
      const details = el("details", "tool-group");
      details.dataset.groupKey = groupKey;
      if (colState.openTools.has(groupKey)) details.open = true;

      const tools = batch.filter(i => i.kind === "tool");
      const thoughts = batch.filter(i => i.kind === "reasoning");
      const images = batch.filter(i => i.kind === "image");
      const summary = el("summary", "tool-group-summary");

      if (tools.length) {
        const activities = tools.map(toolActivityOf);
        const running = activities.filter(a => a.status === "running").length;
        if (running > 0) details.classList.add("has-running-tool");
        const labelText = `工具调用 · ${tools.length} 次${images.length ? ` · ${images.length} 图` : ""}${running ? ` · ${running} 运行中` : ""}`;
        const latest = activities.findLast(a => a.status === "running") ?? activities.at(-1);
        const dur = formatActivityDuration(latest?.durationMs);
        const latestText = `${activitySummary(latest)}${dur ? ` · ${dur}` : ""}`;
        const countsText = summarizeActivities(activities);
        summary.append(
          el("span", "tool-group-total", labelText),
          el("span", "tool-group-latest", latestText),
          ...(countsText ? [el("span", "tool-group-counts", countsText)] : []),
        );
      } else {
        const labelText = thoughts.length > 1 ? `思考 · ${thoughts.length} 段` : "思考";
        const latestText = reasoningHeading(thoughts.at(-1)?.body) || thoughts.at(-1)?.title || "思考";
        summary.append(
          el("span", "tool-group-total", labelText),
          el("span", "tool-group-latest", latestText),
        );
      }

      const list = el("div", "tool-group-items");
      if (details.open) mountToolBatchItems(list, batch);
      details.addEventListener("toggle", () => {
        if (details.open) {
          colState.openTools.add(groupKey);
          mountToolBatchItems(list, batch);
        } else {
          colState.openTools.delete(groupKey);
          list.replaceChildren();
        }
      });
      details.append(summary, list);
      frag.append(details);
    };

    for (const item of items) {
      if (item.kind === "reasoning" && !item.body?.trim()) continue;
      if (item.kind === "assistant" && !item.body?.trim()) continue;

      if (item.kind === "tool" || (item.kind === "reasoning" && item.title !== "计划")) {
        toolBatch ??= [];
        toolBatch.push(item);
        continue;
      }
      // Keep tool-output screenshots inside the active tool group so consecutive
      // Codex browser/image tool calls stay collapsed together instead of splitting.
      if (item.kind === "image" && toolBatch) {
        toolBatch.push(item);
        continue;
      }

      if (item.kind === "assistant" && this.filterMode === "final"
        && item.phase === "commentary" && turnsWithFinalAnswer.has(item.turnId ?? "")) {
        continue;
      }

      flushTools();

      if (item.kind === "user") {
        const card = el("article", "trace-card user");
        card.append(el("div", "trace-body", item.body || ""));
        frag.append(card);
      } else if (item.kind === "image") {
        if (this.filterMode !== "final") frag.append(this.#renderCompareImageCard(item));
      } else if (item.kind === "reasoning" && item.title === "计划") {
        if (this.filterMode !== "final") {
          const card = el("article", "trace-card reasoning");
          const body = el("div", "trace-body markdown-body");
          body.innerHTML = this.renderMarkdown(item.body);
          card.append(el("div", "trace-kind", "计划"), body);
          frag.append(card);
        }
      } else if (item.kind === "assistant") {
        const card = el("article", "trace-card assistant");
        const body = el("div", "trace-body markdown-body");
        body.innerHTML = this.renderMarkdown(item.body);
        card.append(body);
        const footerParts = [];
        if (Number.isFinite(item.turnElapsedMs)) footerParts.push(formatActivityDuration(item.turnElapsedMs));
        const rate = item.turnOutputRate ? formatOutputRate(item.turnOutputRate) : "";
        if (rate) footerParts.push(rate);
        if (item.turnCostEstimate?.amount != null) footerParts.push(compactCost(item.turnCostEstimate));
        if (footerParts.length) {
          const footer = el("div", "trace-footer");
          for (const part of footerParts) footer.append(el("span", "", part));
          card.append(footer);
        }
        frag.append(card);
      } else if (item.kind === "question") {
        const card = el("article", "trace-card question");
        const pending = item.questionState === "pending" && colState.questions?.get(item.questionId);
        if (pending && isNativeEngine(member.engine)) {
          card.append(this.#renderInlineQuestion(member, pending));
        } else {
          card.append(el("div", "trace-kind", item.title || "问题"), el("div", "trace-body", item.body || ""));
        }
        frag.append(card);
      } else if (item.kind === "error") {
        const card = el("article", "trace-card error");
        card.append(el("div", "trace-kind", item.title || "错误"), el("div", "trace-body", item.body || ""));
        frag.append(card);
      } else if (item.kind === "compaction") {
        const card = el("article", "trace-card compaction");
        card.append(el("span", "compaction-notice", item.body || item.title || "上下文已压缩"));
        frag.append(card);
      }
    }
    flushTools();
    return frag;
  }

  #renderInlineQuestion(member, question) {
    const form = el("form", "claude-question-form");
    const fields = [];
    for (const [index, q] of (question.questions || []).entries()) {
      const field = el("fieldset", "claude-question-field");
      field.append(el("legend", "", q.header || `问题 ${index + 1}`), el("p", "claude-question-text", q.question));
      const choices = [];
      for (const opt of q.options || []) {
        const label = el("label", "claude-question-option");
        const input = document.createElement("input");
        input.type = q.multiSelect ? "checkbox" : "radio";
        input.name = `cmp-q-${member.threadId}-${question.questionId}-${index}`;
        input.value = opt.value ?? opt.label;
        const copy = el("span");
        copy.append(el("strong", "", opt.label));
        if (opt.description) copy.append(el("span", "claude-question-description", opt.description));
        label.append(input, copy);
        field.append(label);
        choices.push(input);
      }
      const custom = el("label", "claude-question-custom", "补充说明 / 其他答案");
      const textarea = document.createElement("textarea");
      textarea.rows = 2;
      custom.append(textarea);
      field.append(custom);
      form.append(field);
      fields.push({ question: q.key ?? q.question, valueType: q.valueType, optional: q.optional, choices, input: textarea });
    }
    const actions = el("div", "claude-question-actions");
    const submit = el("button", "primary", "提交回答");
    submit.type = "submit";
    const feedback = el("span", "claude-question-feedback");
    actions.append(submit, feedback);
    form.append(actions);

    form.addEventListener("submit", async event => {
      event.preventDefault();
      const answers = [];
      for (const f of fields) {
        const selected = f.choices.filter(c => c.checked).map(c => c.value).join(", ");
        const answer = [selected, f.input.value.trim()].filter(Boolean).join("\n");
        if (!answer && f.optional) continue;
        if (!answer) { feedback.textContent = "请选择选项或填写答案"; feedback.classList.add("error"); return; }
        answers.push([f.question, f.valueType === "boolean" ? answer === "true" : ["integer", "number"].includes(f.valueType) ? Number(answer) : answer]);
      }
      submit.disabled = true;
      feedback.textContent = "正在提交…";
      feedback.classList.remove("error");
      try {
        await this.api(`/v1/${member.engine}/sessions/${encodeURIComponent(member.threadId)}/answer`, {
          method: "POST",
          body: JSON.stringify({
            expectedTurnId: question.turnId,
            questionId: question.questionId,
            answers: Object.fromEntries(answers),
          }),
        });
        feedback.textContent = "回答已发送，等待继续…";
        void this.refreshCompare({ force: true });
      } catch (error) {
        submit.disabled = false;
        feedback.textContent = `提交失败：${error.message}`;
        feedback.classList.add("error");
      }
    });
    return form;
  }
}
