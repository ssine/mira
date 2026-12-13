import { accountNode, accountQuery } from "./codex-accounts.js";
import { mergeTimeline } from "./conversation-timeline.js";
import { ClaudeRuntime } from "./claude.js";
import { conversationPath, engineLabel, isNativeEngine } from "./engines.js";
import { MiraSocket } from "./mira-socket.js";
import { readModelCatalog } from "./thread-model.js";
import { compactCost, compactTokenUsage } from "./thread-usage.js";
import { activitySummary, formatActivityDuration, formatOutputRate, summarizeActivities } from "./trace-activity.js";

const LAST_TARGETS_STORAGE_KEY = "mira.multiSend.lastTargets.v1";
const PRESETS_STORAGE_KEY = "mira.multiSend.presets.v1";
const FILTER_MODE_STORAGE_KEY = "mira.batchCompare.filterMode";
const MAX_MULTI_TARGETS = 6;
const MIN_MULTI_TARGETS = 2;

// A temporary comparison is navigation state only. Persisted batch membership,
// execution routes and conversation histories remain independent.
export function parseSelection(first, encoded) {
  const parts = encoded?.split(",") ?? [];
  if (parts.length < 2 || parts.length > MAX_MULTI_TARGETS) return [];
  const members = [];
  for (const part of parts) {
    const match = /^(codex|claude|antigravity)\.([a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12})$/i.exec(part);
    if (!match || members.some(m => m.threadId === match[2].toLowerCase())) return [];
    members.push({ engine: match[1].toLowerCase(), threadId: match[2].toLowerCase(), slotIndex: members.length });
  }
  return members[0].threadId === first?.toLowerCase() ? members : [];
}

// Never attribute a preceding turn's answer to a new, unanswered question.
export function lastExchange(items = []) {
  const index = items.findLastIndex(item => item.kind === "user");
  const question = items[index];
  const answer = items.findLast((item, position) => position > index && item.kind === "assistant" && item.body?.trim());
  return { question, answer, index };
}

export function commonQuestion(columns) {
  if (columns.length < 2) return null;
  const questions = columns.map(column => lastExchange(column?.items).question);
  const text = questions[0]?.body;
  return text?.trim() && questions.every(item => item?.body === text && !item.images?.length && !item.attachments?.length) ? text : null;
}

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
    this.onOpenThread = deps.onOpenThread;
    this.onQuote = deps.onQuote;
    this.onTimelineChange = deps.onTimelineChange;
    this.selectionRoute = "";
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

    this.#bindStaticEvents();
  }

  #bindStaticEvents() {
    this.comparePaneEl?.addEventListener("scroll", () => this.#scheduleRead(), true);
    window.addEventListener("focus", () => this.#scheduleRead());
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
    if (threads.length !== targetIds.length || threads.some(thread => thread.subpath)) {
      throw new Error("部分所选对话无法追问，请核对发送对象");
    }
    if (this.selectionRoute && threads.some(thread => !thread.runtimeNodeId && !thread.sourceNodeId)) {
      throw new Error("对话的执行设备尚未确定，请单独打开确认设备");
    }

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
      const cwd = thread.cwd || (this.selectionRoute ? "" : this.getCurrentCwd());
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

    const previousPills = this.batchBarEl.querySelector(".batch-bar-pills");
    const scrollLeft = previousPills?.scrollLeft ?? 0;
    const selected = previousPills?.querySelector('[aria-current="true"]')?.dataset.batchSibling;
    this.batchBarEl.hidden = false;
    this.batchBarEl.replaceChildren();

    const pills = el("div", "batch-bar-pills");
    pills.append(el("span", "batch-bar-label", this.selectionRoute ? `自由对比 · ${members.length}` : `同批 (${members.length + failedCount})`));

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
      if (costText && document.documentElement.dataset.usage === "show") metaParts.push(costText);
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

    if (runningCount > 0 && !this.selectionRoute) {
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
    pills.scrollLeft = scrollLeft;
    if (!this.comparing && selected !== currentId) {
      pills.querySelector('[aria-current="true"]')?.scrollIntoView({ inline: "nearest", block: "nearest" });
    }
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

  async restoreSelection(first, encoded) {
    const members = parseSelection(first, encoded);
    if (!members.length) { this.toast("对比链接无效"); return; }
    await this.enterSelection(members, false);
  }

  async enterSelection(rows, updateRoute = true) {
    if (this.comparing) this.exitCompare();
    const members = rows.map(({ engine, threadId }, slotIndex) => ({ engine, threadId, slotIndex }));
    this.selectionRoute = members.map(m => `${m.engine}.${m.threadId}`).join(",");
    this.byBatch.set("selection", members);
    await this.enterCompare("selection", { focusThreadId: members[0].threadId, updateRoute });
  }

  anyRunning() {
    return this.membersOfBatch(this.compareBatchId).some(m => this.threadActivityState?.(m.threadId)?.state === "running");
  }

  // Each server projection has its own generation and cursor. Merge deltas
  // separately, then put only the selected roots on one absolute time axis.
  async loadTimeline(cursor, load) {
    const members = this.membersOfBatch(this.compareBatchId);
    const reads = await Promise.allSettled(members.map(async member => {
      const before = cursor?.get?.(member.threadId);
      const update = await load(member, before?.cursor);
      return mergeTimeline(before, update);
    }));
    const parts = new Map(), lanes = [];
    let partial = false;
    members.forEach((member, index) => {
      const result = reads[index];
      const data = result.value ?? cursor?.get?.(member.threadId);
      const lane = data?.lanes?.find(l => l.threadId === member.threadId);
      if (!lane || data.partial || data.truncated || result.status === "rejected") partial = true;
      if (data) parts.set(member.threadId, data);
      if (!lane) return;
      const summary = this.getThread(member.threadId);
      lanes.push({ ...lane, depth: 0, parentThreadId: null,
        running: this.threadActivityState?.(member.threadId)?.state === "running",
        title: `${index + 1} · ${summary?.model || engineLabel(member.engine)}` });
    });
    if (!lanes.length) throw new Error("所选对话暂时没有可用的时间线");
    return { lanes, partial, engine: "compare", delta: false, cursor: parts };
  }

  async enterCompare(batchId, { focusThreadId = null, updateRoute = true } = {}) {
    if (!batchId) return;
    const opening = ++this.compareEpoch;
    if (batchId !== "selection") await this.#hydrateBatchSummaries(batchId);
    if (opening !== this.compareEpoch) return;
    const members = this.membersOfBatch(batchId);
    const failedCount = this.failedSlots.get(batchId)?.size || 0;
    if (members.length + failedCount < 2) return;

    if (batchId !== "selection") this.selectionRoute = "";
    const sameBatch = this.comparing && this.compareBatchId === batchId;
    this.comparing = true;
    this.compareBatchId = batchId;
    const epoch = ++this.compareEpoch;
    clearTimeout(this.comparePollTimer);

    if (!sameBatch) {
      this.compareColumns.clear();
      this.compareFollowupTargets = new Set((this.selectionRoute ? members.slice(0, 1) : members).map(m => m.threadId));
      this.timelineVersion = "";
      this.renderedVersion = "";
      this.previousMode = null;
      for (const m of members) {
        this.compareColumns.set(m.threadId, {
          member: m,
          summary: this.getThread(m.threadId) || null,
          runtime: isNativeEngine(m.engine) ? new ClaudeRuntime(this.api, m.engine) : null,
          session: null,
          items: [],
          questions: new Map(),
          generation: null,
          itemCount: null,
          loading: true,
          error: "",
          openTools: new Set(),
        });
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
    clearTimeout(this.readTimer);
    this.byBatch.delete("selection");
    this.selectionRoute = "";
    this.compareBatchId = null;
    this.compareColumns.clear();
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

  restoreRecipients(ids) {
    const members = this.membersOfBatch(this.compareBatchId);
    this.compareFollowupTargets = new Set(members.filter(m => ids.includes(m.threadId)).map(m => m.threadId));
    this.renderFollowupBar();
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
    this.followupBarEl.append(el("span", "compare-followup-label", "发送给"));
    for (const member of members) {
      const thread = this.getThread(member.threadId) || this.compareColumns.get(member.threadId)?.summary;
      const label = el("label", "compare-target-check");
      const input = document.createElement("input");
      input.type = "checkbox";
      input.checked = this.compareFollowupTargets.has(member.threadId);
      input.disabled = !!thread?.subpath;
      if (input.disabled) { input.checked = false; this.compareFollowupTargets.delete(member.threadId); }
      input.addEventListener("change", () => {
        if (input.checked) this.compareFollowupTargets.add(member.threadId);
        else this.compareFollowupTargets.delete(member.threadId);
        this.onMultiModeChange?.(false);
      });
      const text = el("span", "", `${member.slotIndex + 1} · ${thread?.model || engineLabel(member.engine)}`);
      label.title = thread?.title || engineLabel(member.engine);
      label.append(input, text);
      this.followupBarEl.append(label);
    }
  }

  async refreshCompare({ force = false, epoch = this.compareEpoch } = {}) {
    if (!this.comparing || !this.compareBatchId || epoch !== this.compareEpoch) return;
    const members = this.membersOfBatch(this.compareBatchId);
    for (const m of members) {
      if (!this.compareColumns.has(m.threadId)) {
        this.compareColumns.set(m.threadId, {
          member: m,
          summary: this.getThread(m.threadId) || null,
          runtime: isNativeEngine(m.engine) ? new ClaudeRuntime(this.api, m.engine) : null,
          session: null,
          items: [],
          questions: new Map(),
          generation: null,
          itemCount: null,
          loading: true,
          error: "",
          openTools: new Set(),
        });
      }
    }

    await Promise.allSettled(members.map(m => this.#refreshColumn(m, force, epoch)));
    if (!this.comparing || epoch !== this.compareEpoch) return;

    // Do not tear down text selections, focused buttons and question forms
    // every few seconds while the server has no new content.
    const view = JSON.stringify(members.map(m => {
      const state = this.compareColumns.get(m.threadId);
      const summary = state.summary;
      return [m.threadId, summary?.generation, summary?.itemCount, summary?.updatedAt, summary?.title,
        summary?.model, summary?.reasoningEffort, state.runtime?.cursor, state.session?.activeTurn,
        state.items.length, state.error, this.threadActivityState?.(m.threadId)];
    }));
    if (force || view !== this.renderedVersion) {
      this.renderedVersion = view;
      this.renderBatchBar();
      this.renderFollowupBar();
      this.renderComparePane();
      this.onRenderThreads?.();
    }
    this.#scheduleRead();
    const version = JSON.stringify(members.map(m => {
      const state = this.compareColumns.get(m.threadId);
      return [m.threadId, state?.summary?.generation, state?.summary?.itemCount, this.threadActivityState?.(m.threadId)?.state];
    }));
    if (version !== this.timelineVersion) {
      this.timelineVersion = version;
      this.onTimelineChange?.();
    }

    const anyActive = members.some(m => {
      const st = this.threadActivityState?.(m.threadId)?.state;
      return st === "running" || st === "unknown" || Boolean(this.compareColumns.get(m.threadId)?.session?.activeTurn);
    });
    clearTimeout(this.comparePollTimer);
    this.comparePollTimer = setTimeout(() => {
      if (!document.hidden) void this.refreshCompare({ epoch });
    }, anyActive ? 2000 : 6000);
  }

  #scheduleRead() {
    if (!this.comparing) return;
    clearTimeout(this.readTimer);
    this.readTimer = setTimeout(() => {
      if (!this.comparing || document.hidden || !document.hasFocus() || document.querySelector("dialog[open]")) return;
      const grid = this.comparePaneEl?.querySelector(".compare-columns");
      if (!grid?.clientWidth) return;
      const bounds = grid.getBoundingClientRect();
      for (const column of grid.querySelectorAll("[data-thread-id]")) {
        const id = column.dataset.threadId;
        const state = this.compareColumns.get(id);
        const view = column.querySelector(".compare-column-scroll");
        if (!view?.clientHeight || !state || state.error || state.loading || !state.items.length) continue;
        const rect = view.getBoundingClientRect();
        if (Math.min(rect.right, bounds.right) - Math.max(rect.left, bounds.left) < rect.width * .8) continue;
        if (view.scrollHeight - view.scrollTop - view.clientHeight > 24) continue;
        this.onMarkRead?.(id, state.generation ?? state.summary?.generation ?? 1, state.itemCount ?? state.summary?.itemCount);
      }
    }, 800);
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
        const result = await col.runtime.history(summary, { poll: col.runtime.cursor > 0 && !force });
        if (epoch !== this.compareEpoch || !result) return;
        col.session = result.session || col.session;
        col.items = result.trace || [];
        col.questions = result.questions || new Map();
        col.loading = false;
        col.error = "";
      } else {
        const summary = await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}?storeId=personal&includeCost=1`);
        if (epoch !== this.compareEpoch) return;
        col.summary = summary;
        this.upsertThread(summary);
        const changed = force || col.loading || col.error || col.generation !== summary.generation || col.itemCount !== summary.itemCount;
        if (changed) {
          const transcript = await this.api(`/v1/codex/threads/${encodeURIComponent(member.threadId)}/transcript?storeId=personal&tail=1&toolDetails=1&limit=120`);
          if (epoch !== this.compareEpoch) return;
          col.generation = transcript.generation ?? summary.generation;
          col.itemCount = transcript.itemCount ?? summary.itemCount;
          col.items = transcript.trace || [];
        }
        col.loading = false;
        col.error = "";
      }
    } catch (error) {
      if (epoch !== this.compareEpoch) return;
      col.loading = false;
      col.error = error.message || "读取对话失败";
    }
  }

  renderComparePane() {
    if (!this.comparePaneEl || !this.comparing || !this.compareBatchId) return;

    // Preserve scroll positions and expanded tool groups per column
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
    const shared = commonQuestion(members.map(member => this.compareColumns.get(member.threadId)));
    this.sharedQuestion = shared;
    const previous = this.comparePaneEl.querySelector(".compare-question");
    const question = shared ? el("details", "compare-question") : null;
    if (question) {
      question.open = previous?.open || false;
      question.append(el("summary", "", `共同提问　${shared}`), el("p", "", shared));
    }
    const modeChanged = this.previousMode !== this.filterMode;
    this.previousMode = this.filterMode;
    for (const slot of combined) {
      if (slot.kind === "failed") {
        grid.append(this.#renderFailedSlotColumn(this.compareBatchId, slot.slotIndex, slot.entry));
      } else {
        grid.append(this.#renderMemberColumn(slot.member));
      }
    }
    const left = this.comparePaneEl.querySelector(".compare-columns")?.scrollLeft ?? 0;
    this.comparePaneEl.replaceChildren(...(question ? [question, grid] : [grid]));
    grid.scrollLeft = left;

    // Restore scroll positions (auto-follow bottom if previously near bottom or first render)
    for (const colEl of this.comparePaneEl.querySelectorAll(".compare-column[data-thread-id]")) {
      const tid = colEl.dataset.threadId;
      const scroller = colEl.querySelector(".compare-column-scroll");
      if (!scroller) continue;
      const prev = scrollInfo.get(tid);
      if (this.filterMode === "final") scroller.scrollTop = modeChanged ? 0 : prev?.top ?? 0;
      else if (!prev || prev.nearBottom || modeChanged) scroller.scrollTop = scroller.scrollHeight;
      else scroller.scrollTop = prev.top;
    }
    this.#scheduleRead();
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

  #renderMemberColumn(member) {
    const col = el("section", "compare-column");
    col.dataset.threadId = member.threadId;
    const state = this.compareColumns.get(member.threadId);
    const thread = state?.summary || this.getThread(member.threadId);
    const activity = this.threadActivityState?.(member.threadId) || { state: "idle" };
    const isRunning = activity.state === "running" || (activity.state === "idle" && Boolean(state?.session?.activeTurn));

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

    const { answer } = lastExchange(state?.items);
    const target = el("button", "compare-col-btn", "只问它");
    target.type = "button";
    target.disabled = Boolean(thread?.subpath);
    target.addEventListener("click", () => this.#selectTarget(member));
    const quote = el("button", "compare-col-btn", "引用其他回答");
    quote.type = "button";
    quote.disabled = Boolean(thread?.subpath);
    quote.title = "仅选中此对话，将其他栏的最新回复写入草稿，确认后再发送";
    quote.addEventListener("click", () => {
      const quotes = [];
      for (const other of this.membersOfBatch(this.compareBatchId)) {
        if (other.threadId === member.threadId) continue;
        const source = this.compareColumns.get(other.threadId);
        const reply = lastExchange(source?.items).answer;
        if (!reply || source.error || source.loading) continue;
        const name = [engineLabel(other.engine), source.summary?.model].filter(Boolean).join(" · ");
        quotes.push(`[${other.slotIndex + 1} · ${name}]\n${reply.body.split("\n").map(line => "> " + line).join("\n")}`);
      }
      if (!quotes.length) { this.toast("其他栏还没有可引用的回复"); return; }
      if (this.onQuote?.(quotes.join("\n\n"))) {
        this.#selectTarget(member);
        this.toast(`已将 ${quotes.length} 段回复放入草稿，仅选中第 ${member.slotIndex + 1} 栏`);
      }
    });

    const copyBtn = el("button", "compare-col-btn", "复制");
    copyBtn.type = "button";
    copyBtn.title = "复制此对话最新回复";
    copyBtn.addEventListener("click", () => {
      if (!answer) { this.toast("暂无可复制的回复"); return; }
      if (!navigator.clipboard?.writeText) { this.toast("剪贴板不可用"); return; }
      void navigator.clipboard.writeText(answer.body).then(() => this.toast(`已复制 ${engineLabel(member.engine)} 最新回复`),
        () => this.toast("复制失败，请手动选择文字"));
    });

    const openBtn = el("button", "compare-col-btn primary-link", "单独打开 →");
    openBtn.type = "button";
    openBtn.title = "退出并排，进入此普通对话单独继续聊";
    openBtn.addEventListener("click", () => {
      this.exitCompare({ updateRoute: false });
      void this.onOpenThread?.(member.threadId);
    });

    identity.prepend(el("span", "compare-ordinal", String(member.slotIndex + 1).padStart(2, "0")));
    actions.append(target, quote, copyBtn, openBtn);
    top.append(identity);

    const sub = el("div", "compare-column-sub");
    const statusText = el("span", "compare-column-status",
      state?.loading ? "正在加载…"
        : state?.error ? `加载出错：${state.error}`
          : isRunning ? "运行中…"
            : activity.state === "failed" ? "失败"
              : activity.state === "unknown" ? "状态待确认"
                : activity.state === "interrupted" ? "已中断" : "已完成");
    statusText.dataset.status = isRunning ? "running" : activity.state;
    const metrics = el("span", "compare-column-metrics");
    const usageObj = thread?.tokenUsageSummary?.total || thread?.tokenUsageSummary || thread?.tokenUsage;
    const usageText = usageObj ? compactTokenUsage(usageObj) : "";
    const costText = thread?.costEstimate?.amount != null ? compactCost(thread.costEstimate) : "";
    metrics.textContent = [usageText, costText].filter(Boolean).join(" · ");
    sub.append(statusText, metrics);

    head.append(top, sub);
    if (this.selectionRoute && thread?.title) {
      const title = el("div", "compare-subject", thread.title);
      title.title = thread.title;
      head.append(title);
    }
    head.append(actions);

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

    col.append(head, scroller);
    return col;
  }

  #selectTarget(member) {
    this.compareFollowupTargets = new Set([member.threadId]);
    this.renderFollowupBar();
    this.onMultiModeChange?.(false);
    this.cardEl?.querySelector("#conversationInput")?.focus();
  }

  #renderColumnItems(member, colState) {
    const frag = document.createDocumentFragment();
    const { answer, question, index } = lastExchange(colState.items);
    let items = colState.items || [];
    if (this.filterMode === "final") {
      items = items.filter((item, i) => item === answer || item === question || item.questionState === "pending" ||
        (i > index && item.kind === "error"));
    }
    if (this.sharedQuestion) items = items.filter(item => item !== question);
    if (this.filterMode === "final" && !answer && !items.some(item => item.kind === "error" || item.questionState === "pending")) {
      items = [...items, { kind: "status" }];
    }
    let toolBatch = null;
    let toolBatchIdx = 0;

    const flushTools = () => {
      if (!toolBatch) return;
      if (this.filterMode !== "final") {
        const groupKey = `tg-${toolBatchIdx++}`;
        const details = el("details", "tool-group");
        details.dataset.groupKey = groupKey;
        if (colState.openTools.has(groupKey)) details.open = true;
        const activities = toolBatch.filter(i => i.kind === "tool");
        const hasRunning = activities.some(i => i.activity?.status === "running");
        if (hasRunning) details.classList.add("has-running-tool");
        const summary = el("summary", "tool-group-summary");
        const labelText = activities.length
          ? `${activities.length} 项工具${toolBatch.length > activities.length ? "与思考" : ""}`
          : "思考";
        const latestItem = toolBatch[toolBatch.length - 1];
        const latestText = latestItem.kind === "tool" && latestItem.activity
          ? activitySummary(latestItem.activity) || latestItem.title
          : latestItem.title || "思考";
        const countsText = activities.length ? summarizeActivities(activities.map(i => i.activity)) : "";
        summary.append(
          el("span", "tool-group-total", labelText),
          ...(countsText ? [el("span", "tool-group-counts", countsText)] : []),
          el("span", "tool-group-latest", latestText),
        );
        const list = el("div", "tool-group-items");
        for (const entry of toolBatch) {
          const card = el("article", `trace-card ${entry.kind}`);
          const detail = el("details", "trace-detail");
          const dHead = el("summary", "trace-head");
          const kindText = entry.kind === "tool" && entry.activity
            ? activitySummary(entry.activity) || entry.title
            : entry.title || (entry.kind === "reasoning" ? "思考" : "工具");
          const dur = Number.isFinite(entry.activity?.durationMs) ? formatActivityDuration(entry.activity.durationMs) : "";
          dHead.append(el("span", "trace-kind", kindText));
          if (dur) dHead.append(el("span", "trace-status", dur));
          const dBody = el("pre", "trace-body", entry.body || "");
          detail.append(dHead, dBody);
          card.append(detail);
          list.append(card);
        }
        details.append(summary, list);
        frag.append(details);
      }
      toolBatch = null;
    };

    for (const item of items) {
      if (item.kind === "tool" || item.kind === "reasoning") {
        toolBatch ??= [];
        toolBatch.push(item);
        continue;
      }
      flushTools();

      if (item.kind === "status") {
        frag.append(el("p", "muted", "本轮还没有回复"));
      } else if (item.kind === "user") {
        const card = el("article", "trace-card user");
        card.append(el("div", "trace-body", item.body || ""));
        frag.append(card);
      } else if (item.kind === "assistant") {
        if (!item.body?.trim()) continue;
        const card = el("article", "trace-card assistant");
        const body = el("div", "trace-body markdown-body");
        body.innerHTML = this.renderMarkdown(item.body);
        card.append(body);
        const footerParts = [];
        if (Number.isFinite(item.turnElapsedMs)) footerParts.push(formatActivityDuration(item.turnElapsedMs));
        const rate = item.turnOutputRate ? formatOutputRate(item.turnOutputRate) : "";
        if (rate && document.documentElement.dataset.usage === "show") footerParts.push(rate);
        if (document.documentElement.dataset.usage === "show" && item.turnCostEstimate?.amount != null) footerParts.push(compactCost(item.turnCostEstimate));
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
