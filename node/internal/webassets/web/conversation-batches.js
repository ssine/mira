import { summarizeSteps } from "./antigravity.js";
import { accountNode } from "./codex-accounts.js";
import { ClaudeRuntime } from "./claude.js";
import { conversationPath, engineLabel, isNativeEngine } from "./engines.js";
import { readModelCatalog } from "./thread-model.js";
import { compactCost, compactTokenUsage } from "./thread-usage.js";
import { activityStatus, activitySummary, formatActivityDuration, formatOutputRate, reasoningHeading, summarizeActivities } from "./trace-activity.js";
import { TraceImages } from "./trace-images.js";

const LAST_TARGETS_STORAGE_KEY = "mira.multiSend.lastTargets.v1";
const PRESETS_STORAGE_KEY = "mira.multiSend.presets.v1";
const FILTER_MODE_STORAGE_KEY = "mira.batchCompare.filterMode";
const MAX_TARGETS = 8;
const MIN_TARGETS = 2;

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

// Pure helper: chooses sensible default targets (distinct engines first) for the collaboration picker.
export function defaultAgentTargets(choices = []) {
  const usable = choices.filter(c => c.enabled && c.configured);
  if (!usable.length) return [];
  const picked = [];
  for (const engine of ["codex", "claude", "antigravity"]) {
    const match = usable.find(c => c.engine === engine && c.isDefault) || usable.find(c => c.engine === engine);
    if (match) picked.push(match);
  }
  if (picked.length < MIN_TARGETS) {
    for (const choice of usable) {
      if (picked.length >= MIN_TARGETS) break;
      if (!picked.some(p => p.engine === choice.engine && p.nodeAccountId === choice.nodeAccountId)) picked.push(choice);
    }
  }
  while (picked.length < MIN_TARGETS) picked.push(usable[0]);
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

export class AgentTargets {
  constructor(deps) {
    Object.assign(this, deps);
    this.targets = [];
    this.presets = readLocalJSON(PRESETS_STORAGE_KEY, []);
    this.catalogs = new Map();
    this.catalogLoading = new Set();
    this.catalogErrors = new Map();
    this.presetDialog?.querySelector("[data-preset-cancel]")?.addEventListener("click", () => {
      this.presetDialog.close();
    });
    this.presetForm?.addEventListener("submit", event => {
      event.preventDefault();
      void this.#submitPresetDialog();
    });
  }

  async loadPresets() {
    if (this.presetsUnsupported) return this.presets;
    try {
      const response = await this.api("/v1/agent-presets");
      this.presets = Array.isArray(response?.data) ? response.data : [];
      writeLocalJSON(PRESETS_STORAGE_KEY, this.presets);
    } catch (error) {
      if (error?.status === 404) this.presetsUnsupported = true;
    }
    this.renderTargets();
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
    this.renderTargets();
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
    this.renderTargets();
  }

  open(selected) {
    const node = this.getNode(this.getCurrentNodeId());
    this.selectedPresetId = null;
    if (selected?.length) this.targets = selected.map(t => ({ ...t }));
    else this.#initTargetsForNode(node);
    this.renderTargets();
    void this.loadPresets();
    for (const target of this.targets) void this.#ensureCatalog(target);
  }

  selection() {
    const node = this.getNode(this.getCurrentNodeId());
    const choices = listNodeAccountChoices(node).filter(a => a.enabled && a.configured);
    if (this.targets.length < MIN_TARGETS || this.targets.some(t => t.nodeId !== node?.nodeId ||
        !choices.some(c => c.engine === t.engine && c.nodeAccountId === t.nodeAccountId))) {
      throw new Error("请确认列表中每一行都选择了当前节点上可用的 Agent");
    }
    return this.targets.map(t => ({ ...t }));
  }

  #initTargetsForNode(node) {
    if (!node) { this.targets = []; return; }
    const choices = listNodeAccountChoices(node).filter(c => c.enabled && c.configured);
    const savedByNode = readLocalJSON(LAST_TARGETS_STORAGE_KEY, {});
    const remembered = savedByNode[node.nodeId];
    if (Array.isArray(remembered) && remembered.length >= MIN_TARGETS) {
      const mapped = remembered
        .map(t => this.#matchTargetToChoices(t, choices, node.nodeId))
        .filter(Boolean)
        .slice(0, MAX_TARGETS);
      if (mapped.length >= MIN_TARGETS) {
        this.targets = mapped;
        return;
      }
    }
    this.targets = defaultAgentTargets(choices);
  }

  #matchTargetToChoices(target, choices, nodeId) {
    const engine = normalizedEngine(target.engine);
    const exact = choices.find(c => c.engine === engine && c.nodeAccountId === (target.nodeAccountId || ""));

    if (!exact) return null;
    return {
      engine: exact.engine,
      nodeId,
      nodeAccountId: exact.nodeAccountId,
      model: target.model || "",
      effort: target.effort || "",
      fast: Boolean(exact.supportsFast && target.fast),
    };
  }

  #rememberTargets() {
    const nodeId = this.getCurrentNodeId();
    if (!nodeId || this.targets.length < MIN_TARGETS) return;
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
    this.renderTargets();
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
      this.renderTargets();
    }
  }

  #openPresetDialog() {
    if (!this.presetDialog || this.targets.length < MIN_TARGETS) return;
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
      await this.savePreset(name, this.selection());
      this.presetDialog.close();
      this.toast(`已保存常用组合「${name}」`);
    } catch (error) {
      this.toast(`保存组合失败：${error.message}`);
    }
  }

  renderTargets() {
    this.container.replaceChildren();

    const node = this.getNode(this.getCurrentNodeId());
    const choices = listNodeAccountChoices(node);
    const usable = choices.filter(c => c.enabled && c.configured);

    const head = el("div", "multi-tray-head");
    const title = el("strong", "multi-tray-title", `参与者 · ${this.targets.length}`);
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
          .slice(0, MAX_TARGETS);
        if (mapped.length !== preset.targets.length) { this.toast("该组合含不可用账号，请切换到对应节点"); return; }
        if (mapped.length >= MIN_TARGETS) {
          this.targets = mapped;
          this.selectedPresetId = preset.presetId;
          this.#rememberTargets();
          for (const target of this.targets) void this.#ensureCatalog(target);
          this.renderTargets();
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

    presetStrip.append(saveBtn);
    head.append(title, presetStrip);
    this.container.append(head);

    if (!usable.length) {
      this.container.append(el("p", "muted", "当前节点没有已就绪的可用账号。"));
      return;
    }

    const rows = el("div", "multi-target-rows");
    this.targets.forEach((target, index) => {
      const row = el("div", "multi-target-row");
      const num = el("span", "multi-slot-num", String(index + 1));

      const acctSelect = document.createElement("select");
      acctSelect.className = "multi-target-account";
      acctSelect.setAttribute("aria-label", `第 ${index + 1} 个 Agent 账号`);
      if (!choices.some(c => c.engine === target.engine && c.nodeAccountId === target.nodeAccountId)) {
        acctSelect.append(new Option("账号不可用，请重新选择", "", false, true));
      }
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
        this.renderTargets();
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
        this.renderTargets();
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
        this.renderTargets();
      });

      const removeBtn = el("button", "chat-icon-button multi-remove-btn", "×");
      removeBtn.type = "button";
      removeBtn.title = "移除此目标";
      removeBtn.disabled = this.targets.length <= MIN_TARGETS;
      removeBtn.addEventListener("click", () => {
        this.targets.splice(index, 1);
        this.selectedPresetId = null;
        this.#rememberTargets();
        this.renderTargets();
      });

      row.append(num, acctSelect, modelSelect, effortSelect, fastBtn, removeBtn);
      rows.append(row);
    });
    this.container.append(rows);

    const foot = el("div", "multi-tray-foot");
    const addBtn = el("button", "secondary multi-add-btn", "＋ 添加 Agent");
    addBtn.type = "button";
    addBtn.disabled = this.targets.length >= MAX_TARGETS;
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
      this.renderTargets();
    });
    const note = el("span", "multi-tray-note", "每行独立完成一次原始课题，主持人负责协调和整合。");
    foot.append(addBtn, note);
    this.container.append(foot);
  }

}

export class ConversationComparison {
  constructor(deps) {
    Object.assign(this, deps);
    this.byBatch = new Map();
    // Compare mode state
    this.comparing = false;
    this.compareBatchId = null;
    this.compareEpoch = 0;
    this.comparePollTimer = null;
    this.compareColumns = new Map(); // threadId -> column state
    this.filterMode = readLocalJSON(FILTER_MODE_STORAGE_KEY, "full") === "final" ? "final" : "full";
    this.compareImages = (this.comparePaneEl && typeof IntersectionObserver === "function")
      ? new TraceImages(this.comparePaneEl, (href, signal) => this.api(href, { signal }), () => {}, (blob, path) => this.previewImage?.(blob, path))
      : null;

    document.addEventListener("visibilitychange", () => {
      if (!document.hidden && this.comparing && this.compareBatchId) {
        void this.refreshCompare({ force: true });
      }
    });
  }

  membersOfBatch(id) {
    return this.byBatch.get(id) || [];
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

  pickSiblingIndex(index) {
    const batchId = this.comparing && this.compareBatchId;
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
    const batchId = this.comparing && this.compareBatchId;
    const members = batchId ? this.membersOfBatch(batchId) : [];

    if (!batchId || members.length < 2) {
      this.batchBarEl.hidden = true;
      this.batchBarEl.replaceChildren();
      return;
    }

    this.batchBarEl.hidden = false;
    this.batchBarEl.replaceChildren();

    const pills = el("div", "batch-bar-pills");
    pills.append(el("span", "batch-bar-label", `协作对话 (${members.length})`));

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

    const compareBtn = el("button", "batch-compare-toggle", "退出并排");
    compareBtn.type = "button";
    compareBtn.setAttribute("aria-pressed", String(this.comparing));
    compareBtn.addEventListener("click", () => {
      this.exitCompare({ updateRoute: true });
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

  async enterCompare(batchId, selectedMembers, { focusThreadId = null, updateRoute = true } = {}) {
    if (!batchId || selectedMembers.length < 2) return;
    this.byBatch.clear();
    this.byBatch.set(batchId, selectedMembers);
    await this.#hydrateBatchSummaries(batchId);
    const members = this.membersOfBatch(batchId);
    if (members.length < 2) return;

    this.comparing = true;
    this.compareBatchId = batchId;
    const epoch = ++this.compareEpoch;
    clearTimeout(this.comparePollTimer);

    this.compareColumns.clear();
    for (const m of members) this.compareColumns.set(m.threadId, this.#createColumnState(m));

    this.cardEl?.classList.add("comparing");
    if (this.comparePaneEl) this.comparePaneEl.hidden = false;
    this.renderBatchBar();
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
    this.renderBatchBar();
    this.onCompareChange?.(false, this.getCurrentThreadId(), { updateRoute });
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
    const grid = el("div", "compare-columns");
    for (const member of members) grid.append(this.#renderMemberColumn(member));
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
