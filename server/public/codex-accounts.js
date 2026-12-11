import { AccountConnections } from "./account-connections.js";
import { engineLabel, isNativeEngine } from "./engines.js";
import { weeklyQuota } from "./account-quota.js";
import { compareThreadsByRecency } from "./thread-list.js";

export function accountNode(node, bindingId = "") {
  if (!node) return null;
  if (bindingId === "claude-default") return { ...node, engine: "claude", nodeAccountId: "", accountName: "Node 默认配置", reportedAppServer: { status: "ready" } };
  const claude = [...(node.claudeAccounts || []), ...(node.antigravityAccounts || [])].find(a => a.nodeAccountId === bindingId);
  if (claude?.deletedAt) return null;
  if (claude) return { ...node, engine: claude.engine || "claude", nodeAccountId: claude.nodeAccountId, accountName: claude.name, accountRevision: claude.loginGeneration ?? claude.credentialRevision, authType: claude.authType,
    reportedAppServer: claude.reportedAppServer, accountSnapshot: null };
  const account = (node.codexAccounts ?? []).find(value => bindingId ? value.nodeAccountId === bindingId : value.isDefault);
  if (account?.deletedAt) return null;
  if (!account) return bindingId ? null : node;
  return { ...node, nodeAccountId: account.nodeAccountId, accountName: account.name, accountRevision: account.credentialRevision ?? account.revision,
    accountObservedAt: Date.parse(account.observedAt) || 0,
    desiredAppServer: account.desiredAppServer, reportedAppServer: account.reportedAppServer, accountSnapshot: account.snapshot };
}

// Names are the user's grouping key. A balance is an observation, never a sum
// of percentages from copies of an account on different Nodes.
export function accountGroups(nodes) {
  const groups = new Map();
  for (const node of nodes) {
    if (node.approvalStatus && node.approvalStatus !== "approved") continue;
    for (const account of [...(node.codexAccounts ?? []), ...(node.claudeAccounts ?? []), ...(node.antigravityAccounts ?? [])]) {
      if (account.deletedAt) continue;
      const name = account.name?.trim();
      if (!name) continue;
      const provider = account.reportedAppServer?.provider;
      const configured = account.snapshot?.account || weeklyQuota(account.snapshot?.limits).remaining !== null ||
        Number(account.credentialRevision ?? 1) > 1 || account.authType && account.authType !== "chatgpt" ||
        account.provider && account.provider !== "openai" || provider?.credentialSource && provider.credentialSource !== "chatgpt";
      if (account.isDefault && name === "默认账号" && !configured) continue;
      const engine = account.engine || "codex", key = JSON.stringify([engine, name]);
      if (!groups.has(key)) groups.set(key, { name, engine, key, members: [] });
      groups.get(key).members.push({ node, account });
    }
  }
  for (const group of groups.values()) {
    group.members.sort((a, b) => {
      const known = value => Number(weeklyQuota(value.account.snapshot?.limits).remaining !== null);
      return known(b) - known(a) || (Date.parse(b.account.observedAt) || 0) - (Date.parse(a.account.observedAt) || 0) ||
        Number(b.node.status === "online" && b.account.reportedAppServer?.status === "running") - Number(a.node.status === "online" && a.account.reportedAppServer?.status === "running") ||
        a.account.nodeAccountId.localeCompare(b.account.nodeAccountId);
    });
  }
  return [...groups.values()].sort((a, b) => a.name.localeCompare(b.name, "zh-CN"));
}

// Keys of the distinct account groups behind the most recently active top-level conversations.
export function recentAccountKeys(groups, threads, limit = 2) {
  const keys = [];
  for (const thread of [...threads].sort(compareThreadsByRecency)) {
    if (keys.length >= limit) break;
    if (!thread.nodeAccountId || thread.parentThreadId || thread.subpath || thread.archived) continue;
    const engine = thread.engine || "codex";
    const group = groups.find(value => value.engine === engine && value.members.some(member => member.account.nodeAccountId === thread.nodeAccountId));
    if (group && !keys.includes(group.key)) keys.push(group.key);
  }
  return keys;
}

export function accountQuery(bindingId) { return bindingId ? `&nodeAccountId=${encodeURIComponent(bindingId)}` : ""; }

function el(tag, text, className) { const node = document.createElement(tag); if (text) node.textContent = text; if (className) node.className = className; return node; }
function lines(value) { return value.split(/[\n,]/u).map(item => item.trim()).filter(Boolean); }
const stateLabel = { running: "已启动", starting: "启动中", stopped: "已停止", unsupported: "不支持", ready: "可使用", unconfigured: "待配置密钥" };

export class CodexAccounts {
  constructor(root, { api, refreshNodes, notice }) {
    this.root = root; this.api = api; this.refreshNodes = refreshNodes; this.notice = notice; this.nodes = [];
    this.dialog = document.querySelector("#codexAccountDialog");
    this.form = document.querySelector("#codexAccountForm");
    this.connections = new AccountConnections(this.dialog.querySelector("[data-account-connections]"), api);
    this.filter = root.querySelector("[data-accounts-node]");
    root.querySelector("[data-accounts-refresh]").addEventListener("click", () => this.refresh().catch(error => notice(error.message)));
    root.querySelector("[data-accounts-new]").addEventListener("click", () => this.edit());
    this.filter.addEventListener("change", () => this.render());
    this.form.addEventListener("submit", event => { event.preventDefault(); void this.run(() => this.save()); });
    this.form.elements.mode.addEventListener("change", () => this.modeChanged());
    this.form.elements.engine.addEventListener("change", () => this.engineChanged());
    this.form.elements.node.addEventListener("change", () => this.egressChanged());
    this.form.elements.egressEnabled.addEventListener("change", () => this.egressChanged());
    this.dialog.querySelector("[data-account-close]").addEventListener("click", () => this.dialog.close());
    this.dialog.addEventListener("close", () => { this.clearSecrets(); void this.cancelLogin(); });
    for (const action of ["start", "stop", "login", "logout", "cancel-login", "delete"]) {
      this.dialog.querySelector(`[data-account-${action}]`).addEventListener("click", () => void this.run(() => this.action(action)));
    }
  }

  setNodes(nodes) {
    this.nodes = nodes.filter(node => node.capabilities?.appServer || node.capabilities?.claudeAccountsV1 || node.capabilities?.antigravityRuntimeV1);
    const previous = this.filter.value;
    this.filter.replaceChildren(new Option("全部节点", ""), ...this.nodes.map(node => new Option(node.displayName || node.hostname, node.nodeId)));
    this.filter.value = this.nodes.some(node => node.nodeId === previous) ? previous : "";
    this.render();
  }

  async refresh() { this.setNodes(this.refreshNodes ? await this.refreshNodes() : (await this.api("/v1/nodes")).data ?? []); }

  focusNode(nodeId) { this.filter.value = nodeId; this.render(); this.root.scrollIntoView({ block: "start" }); }

  render() {
    const list = this.root.querySelector("[data-accounts-list]"); list.replaceChildren();
    for (const node of this.nodes) {
      if (this.filter.value && this.filter.value !== node.nodeId) continue;
      for (const account of [...(node.codexAccounts ?? []), ...(node.claudeAccounts ?? []), ...(node.antigravityAccounts ?? [])]) {
        if (account.deletedAt) continue;
        const row = el("button", "", "codex-account-row"); row.type = "button";
        const identity = el("span"); identity.append(el("strong", account.name), el("small", `${node.displayName || node.hostname} · ${engineLabel(account.engine) + " · "}${account.reportedAppServer?.provider?.name || account.reportedAppServer?.provider?.id || account.provider || "待配置"}`));
        const snapshot = account.snapshot, quota = weeklyQuota(snapshot?.limits);
        const custom = account.reportedAppServer?.provider?.id && account.reportedAppServer.provider.id !== "openai";
        const usage = account.engine === "antigravity" ? account.authType === "google" ? "Google 登录" : "Gemini API key" : account.engine === "claude" ? account.authType === "subscription" ? "Claude.ai 订阅" : account.reportedAppServer?.provider?.model || "Claude API 账号" : custom ? "服务商未提供额度接口" : quota.remaining === null ? "尚无额度数据" : `周额度剩余 ${Number(quota.remaining.toFixed(1))}%`;
        const state = node.status !== "online" ? "节点离线" : stateLabel[account.reportedAppServer?.status] || "等待节点确认";
        const status = el("span"); status.append(el("span", usage), el("small", snapshot?.account?.email || state));
        row.append(identity, status, el("span", state, "muted")); row.addEventListener("click", () => this.edit(node, account)); list.append(row);
      }
    }
    if (!list.childElementCount) list.append(el("p", "此节点还没有可管理的账号。", "muted"));
  }

  effectivePlaintextContext(account) {
    if (typeof account?.desiredAppServer?.plaintextContext === "boolean") return account.desiredAppServer.plaintextContext;
    if (typeof account?.reportedAppServer?.plaintextContext === "boolean") return account.reportedAppServer.plaintextContext;
    const providerId = account?.reportedAppServer?.provider?.id || account?.provider || "openai";
    return providerId !== "openai";
  }

  edit(node = null, account = null) {
    this.current = account ? { node, account } : null; this.form.reset(); this.clearSecrets();
    this.dialog.querySelector("[data-account-error]").textContent = "";
    this.dialog.querySelector("[data-account-login-info]").replaceChildren();
    this.form.elements.engine.value = account?.engine || "codex";
    this.form.elements.engine.disabled = Boolean(account);
    this.engineChanged();
    this.form.elements.node.value = node?.nodeId || this.filter.value || this.form.elements.node.value;
    this.form.elements.node.disabled = Boolean(account);
    this.form.elements.name.value = account?.name || "";
    this.form.elements.mode.value = account?.isDefault || account?.desiredAppServer?.codexHome ? "adopt" : account?.authType === "providerConfig" ? "custom" : "chatgpt";
    if (account?.engine === "antigravity") this.form.elements.mode.value = account.authType;
    if (account?.engine === "claude") this.form.elements.mode.value = account.authType === "subscription" ? "subscription" : account.provider || "anthropic";
    this.form.elements.mode.disabled = Boolean(account);
    this.form.elements.home.value = account?.desiredAppServer?.codexHome || account?.reportedAppServer?.codexHome || "";
    this.form.elements.home.disabled = Boolean(account);
    this.form.elements.environmentFiles.value = (account?.desiredAppServer?.environmentFiles ?? []).join("\n");
    this.form.elements.inheritEnv.value = (account?.desiredAppServer?.inheritEnv ?? []).join(", ");
    this.form.elements.plaintextContext.checked = account ? this.effectivePlaintextContext(account) : this.form.elements.mode.value === "custom";
    this.form.elements.baseUrl.value = account?.reportedAppServer?.provider?.baseUrl || "";
    this.form.elements.loginEmail.value = account?.email || "";
    this.form.elements.planPeriodEndsOn.value = account?.planPeriodEndsOn || "";
    this.form.elements.claudeModel.value = account?.reportedAppServer?.provider?.model || "";
    this.form.elements.claudeFastMode.checked = account?.reportedAppServer?.provider?.fastMode === true;
    this.form.elements.claudeEffort.value = account?.reportedAppServer?.provider?.effort || "";
    this.form.elements.region.value = account?.reportedAppServer?.provider?.region || "us-east-1";
    const egress = account?.egress || {};
    this.form.elements.egressEnabled.checked = Boolean(account?.egressConfigured || egress.server);
    this.form.elements.egressEnforcement.value = egress.enforcement || "auto";
    this.form.elements.egressEnforcement.disabled = !node?.capabilities?.accountEgressGuardV1;
    this.form.elements.egressType.value = egress.type || "socks5";
    this.form.elements.egressServer.value = egress.server || "";
    this.form.elements.egressPort.value = egress.port || "";
    this.form.elements.egressUsername.value = egress.username || "";
    this.form.elements.egressProfile.value = egress.profile || (account?.engine === "antigravity" ? "google" : account?.engine === "claude" ? "claude" : account?.authType === "providerConfig" ? "mafia" : "openai");
    this.dialog.querySelector("[data-account-egress-status]").textContent = account?.egressConfigured ? "节点已配置托管出口；密码留空会保留。" : "尚未配置托管出口。";
    if (account?.egressConfigured && node?.capabilities?.accountEgressGuardV1) {
      const viewed = this.current;
      this.api(`/v1/accounts/${account.engine || "codex"}/${account.nodeAccountId}/egress`).then(status => {
        if (viewed !== this.current) return;
        const launch = status.reported?.lastLaunch;
        if (launch) this.dialog.querySelector("[data-account-egress-status]").textContent =
          `最近启动 · ${new Date(launch.start).toLocaleString()} · ${({ enforced: "系统拦截已启用", proxy_only: "仅代理配置，直连可能绕过记录", blocked: "已阻止启动" })[launch.mode] || "状态未知"}`;
      }).catch(() => {});
    }
    this.connections.bind(account, this.nodes);
    this.dialog.querySelector("[data-account-egress]").hidden = !node?.capabilities?.accountEgressV1;
    this.egressChanged();
    this.dialog.querySelector("[data-account-actions]").hidden = !account;
    this.dialog.querySelector("[data-account-title]").textContent = `${account ? "管理" : "添加"} ${engineLabel(account?.engine)} 账号`;
    const provider = account?.reportedAppServer?.provider;
    this.dialog.querySelector("[data-account-profile]").textContent = account ? [stateLabel[account.reportedAppServer?.status] || "等待节点确认", provider?.id, provider?.credentialSource && `凭据来源：${provider.credentialSource}`, provider?.missingEnvironment?.length ? `缺少变量：${provider.missingEnvironment.join(", ")}` : "", account.reportedAppServer?.lastError].filter(Boolean).join(" · ") : "";
    this.modeChanged(); this.dialog.showModal();
  }

  engineChanged() {
    if (!this.current) { this.form.elements.claudeModel.value = ""; this.form.elements.baseUrl.value = ""; this.clearSecrets(); }
    const agy = this.form.elements.engine.value === "antigravity";
    const claude = this.form.elements.engine.value === "claude", selected = this.form.elements.node.value;
    this.form.elements.node.replaceChildren(...this.nodes.filter(node => node.capabilities?.[agy ? "antigravityRuntimeV1" : claude ? "claudeAccountsV1" : "codexAccountsV1"]).map(node => new Option(node.displayName || node.hostname, node.nodeId)));
    if ([...this.form.elements.node.options].some(option => option.value === selected)) this.form.elements.node.value = selected;
    this.form.elements.mode.replaceChildren(...(agy ? [["api_key","Gemini API key"],["google","Google 账号登录"]] : claude ? [["subscription", "Claude.ai 订阅（官方 OAuth）"], ["anthropic", "Anthropic / Messages API"], ["bedrock", "Amazon Bedrock / AWS 透传"]] : [["chatgpt", "ChatGPT / OpenAI API Key"], ["custom", "自定义 Responses 服务商"], ["adopt", "接管已有 Codex 配置"]]).map(([value, label]) => new Option(label, value)));
    this.form.elements.egressProfile.value = agy ? "google" : claude ? "claude" : "openai";
    this.dialog.querySelector("[data-account-title]").textContent = `添加 ${engineLabel(this.form.elements.engine.value)} 账号`;
    this.modeChanged();
  }

  modeChanged() {
    const mode = this.form.elements.mode.value;
    const claude = this.form.elements.engine.value === "claude";
    const agy = this.form.elements.engine.value === "antigravity";
    const google = agy && mode === "google";
    const subscription = claude && mode === "subscription";
    if (!this.current) {
      this.form.elements.egressProfile.value = agy ? "google" : claude ? "claude" : mode === "chatgpt" ? "openai" : "mafia";
      this.form.elements.plaintextContext.checked = !claude && !agy && mode === "custom";
    }
    this.dialog.querySelector("[data-account-home]").hidden = mode !== "adopt";
    this.dialog.querySelector("[data-account-plaintext-context]").hidden = claude || agy;
    this.dialog.querySelector("[data-account-plaintext-hint]").hidden = claude || agy;
    this.dialog.querySelector("[data-account-provider]").hidden = subscription || google || !agy && !claude && mode !== "custom";
    this.dialog.querySelector("[data-account-login-email]").hidden = !subscription;
    this.dialog.querySelector("[data-account-period-end]").hidden = !subscription;
    this.dialog.querySelector("[data-account-api-key]").hidden = subscription || google;
    this.form.elements.home.required = mode === "adopt";
    this.form.elements.baseUrl.required = claude && !subscription || mode === "custom";
    this.form.elements.loginEmail.required = subscription;
    this.form.elements.claudeModel.required = claude;
    if (subscription && !this.form.elements.claudeModel.value) this.form.elements.claudeModel.value = "opus";
    this.form.elements.region.required = claude && mode === "bedrock";
    this.dialog.querySelector("[data-account-claude-model]").hidden = !claude && !agy;
    this.form.elements.claudeModel.placeholder = agy ? "使用账号默认模型" : "claude-opus-5-5";
    this.dialog.querySelector("[data-account-claude-fast]").hidden = !claude || mode === "bedrock";
    this.dialog.querySelector("[data-account-claude-effort]").hidden = !claude;
    this.dialog.querySelector("[data-account-region]").hidden = !claude || mode !== "bedrock";
    this.dialog.querySelector("[data-account-environment]").hidden = claude || agy;
    this.dialog.querySelector("[data-account-start]").textContent = claude || agy ? "启用" : "启动";
    this.dialog.querySelector("[data-account-delete]").hidden = false;
    this.dialog.querySelector("[data-account-stop]").textContent = claude || agy ? "停用" : "停止";
    this.dialog.querySelector("[data-account-login]").textContent = google ? "登录 Google" : subscription ? "登录 Claude.ai" : "登录";
    const provider = this.current?.account.reportedAppServer?.provider?.id;
    const custom = subscription || google ? false : agy || claude || mode === "custom" || (provider && provider !== "openai");
    for (const action of ["login", "logout", "cancel-login"]) this.dialog.querySelector(`[data-account-${action}]`).hidden = custom;
    this.dialog.querySelector("[data-account-clear-key]").hidden = subscription || google || !agy && !claude && mode !== "custom";
    this.dialog.querySelector("[data-account-key-hint]").textContent = agy ? google ? "浏览器完成 Google 授权后，将回调地址或授权码粘贴到此处。" : "密钥只写入所选节点。留空保留已有密钥。" : subscription ? "使用 Claude 官方 OAuth 登录；凭据只写入所选节点。" : claude || mode === "custom" ? "密钥只写入所选节点。留空保留已有密钥。" : mode === "adopt" ? "现有 config.toml 与凭据继续由原文件管理；环境设置可在下方补充。" : "使用 ChatGPT 登录，或填写 OpenAI API Key 后点击「登录」。";
  }

  egressChanged() {
    const node = this.nodes.find(n => n.nodeId === this.form.elements.node.value);
    this.form.elements.egressEnforcement.disabled = !node?.capabilities?.accountEgressGuardV1;
    this.dialog.querySelector("[data-account-egress]").hidden = !node?.capabilities?.accountEgressV1;
    const enabled = this.form.elements.egressEnabled.checked;
    for (const name of ["egressServer", "egressPort", "egressProfile"]) this.form.elements[name].required = enabled;
  }

  clearSecrets() { this.form.elements.apiKey.value = ""; this.form.elements.environment.value = ""; this.form.elements.egressPassword.value = ""; }

  async run(operation) {
    if (this.busy) return; this.busy = true;
    const buttons = [...this.dialog.querySelectorAll("button")]; for (const button of buttons) button.disabled = true;
    this.dialog.querySelector("[data-account-error]").textContent = "";
    try { await operation(); } catch (error) { this.clearSecrets(); this.dialog.querySelector("[data-account-error]").textContent = error.message; }
    finally { this.busy = false; for (const button of buttons) button.disabled = false; }
  }

  endpoint(action) { return `/v1/nodes/${this.current.node.nodeId}/codex-accounts/${this.current.account.nodeAccountId}${action ? `/${action}` : ""}`; }

  async waitForAccount(status) {
    const deadline = Date.now() + 40_000;
    while (Date.now() < deadline) {
      const node = await this.api(`/v1/nodes/${this.current.node.nodeId}`);
      const account = node.codexAccounts?.find(value => value.nodeAccountId === this.current.account.nodeAccountId);
      if (account) { this.current = { node, account }; if (account.reportedAppServer?.status === status) return; }
      await new Promise(resolve => setTimeout(resolve, 750));
    }
    throw new Error("节点尚未确认操作；稍后刷新账号状态再继续。");
  }

  async save() {
    if (this.form.elements.engine.value === "antigravity") return this.saveAntigravity();
    if (this.form.elements.engine.value === "claude") return this.saveClaude();
    const fields = this.form.elements, mode = fields.mode.value;
    const body = { environmentFiles: lines(fields.environmentFiles.value), inheritEnv: lines(fields.inheritEnv.value) };
    if (fields.environment.value.trim()) {
      try { body.environment = JSON.parse(fields.environment.value); } catch { throw new Error("环境变量请填写 JSON 对象，例如 {\"PROVIDER_KEY\":\"...\"}。"); }
    } else if (fields.clearEnvironment.checked) body.environment = {};
    if (mode === "custom") {
      const currentProvider = this.current?.account.reportedAppServer?.provider;
      if (!currentProvider?.baseUrl || currentProvider.baseUrl !== fields.baseUrl.value.trim()) body.provider = { id: currentProvider?.id || "custom", name: currentProvider?.name || fields.name.value.trim(), baseUrl: fields.baseUrl.value.trim() };
      if (fields.apiKey.value) body.apiKey = fields.apiKey.value;
      else if (fields.clearKey.checked) body.apiKey = "";
    }
    if (this.current) {
      for (const key of ["environmentFiles", "inheritEnv"]) {
        if (JSON.stringify(body[key]) === JSON.stringify(this.current.account.desiredAppServer?.[key] ?? [])) delete body[key];
      }
      if (fields.plaintextContext.checked !== this.effectivePlaintextContext(this.current.account)) {
        body.plaintextContext = fields.plaintextContext.checked;
      }
    }
    if (!this.current) {
      const nodeId = fields.node.value;
      const created = await this.api(`/v1/nodes/${nodeId}/codex-accounts`, { method: "POST", body: JSON.stringify({ name: fields.name.value.trim(), provider: mode === "chatgpt" ? "openai" : "custom", authType: mode === "chatgpt" ? "chatgpt" : "providerConfig", plaintextContext: fields.plaintextContext.checked, ...(mode === "adopt" ? { codexHome: fields.home.value.trim() } : {}) }) });
      this.current = { node: { nodeId }, account: created };
      fields.node.disabled = fields.mode.disabled = fields.home.disabled = true;
      this.dialog.querySelector("[data-account-actions]").hidden = false;
      await this.waitForAccount("stopped");
    } else {
      await this.api(this.endpoint(""), { method: "PATCH", body: JSON.stringify({ name: fields.name.value.trim() }) });
    }
    try {
      if (Object.keys(body).length) await this.api(this.endpoint("configure"), { method: "POST", body: JSON.stringify(body) });
      await this.saveEgress(fields.node.value, this.current.account.nodeAccountId);
    } finally { this.clearSecrets(); }
    await this.refresh();
    this.dialog.querySelector("[data-account-actions]").hidden = false;
    this.dialog.querySelector("[data-account-profile]").textContent = "配置已保存。启动账号后可查看额度或登录。";
    this.form.elements.node.disabled = this.form.elements.mode.disabled = this.form.elements.home.disabled = true;
  }

  async saveAntigravity() {
    const fields = this.form.elements;
    const nodeId = fields.node.value, name = fields.name.value.trim();
    const accounts = "/v1/antigravity/accounts";
    if (!this.current) {
      const account = await this.api(accounts, { method: "POST", body: JSON.stringify({ nodeId, name, authType: fields.mode.value }) });
      this.current = { node: { nodeId }, account };
      fields.node.disabled = fields.mode.disabled = fields.engine.disabled = true;
    }
    const id = this.current.account.nodeAccountId;
    if (this.current.account.name !== name) await this.api(`${accounts}/${id}`, { method: "PATCH", body: JSON.stringify({ name }) });
    const config = { model: fields.claudeModel.value.trim(), baseUrl: fields.baseUrl.value.trim() };
    if (fields.apiKey.value || fields.clearKey.checked) config.apiKey = fields.apiKey.value;
    try {
      await this.api(`${accounts}/${id}/configure`, { method: "POST", body: JSON.stringify(config) });
      if (this.nodes.find(n => n.nodeId === nodeId)?.capabilities?.accountEgressV1) await this.saveEgress(nodeId, id);
    } finally { this.clearSecrets(); }
    await this.refresh();
    const node = this.nodes.find(n => n.nodeId === nodeId);
    const account = node?.antigravityAccounts?.find(a => a.nodeAccountId === id);
    if (account) this.current = { node, account };
    this.dialog.querySelector("[data-account-actions]").hidden = false;
    this.dialog.querySelector("[data-account-profile]").textContent = fields.mode.value === "google" ? "账号已保存，可开始 Google 登录。" : "Gemini 账号已保存。";
  }

  async saveClaude() {
    const fields = this.form.elements;
    const subscription = fields.mode.value === "subscription";
    const provider = { id: subscription ? "anthropic" : fields.mode.value, baseUrl: subscription ? "https://api.anthropic.com" : fields.baseUrl.value.trim(), model: fields.claudeModel.value.trim(), ...(fields.mode.value !== "bedrock" && fields.claudeFastMode.checked ? { fastMode: true } : {}), ...(fields.claudeEffort.value ? { effort: fields.claudeEffort.value } : {}), ...(fields.mode.value === "bedrock" ? { region: fields.region.value.trim() } : {}) };
    const authType = subscription ? "subscription" : "api_key";
    const loginEmail = fields.loginEmail.value.trim();
    const existing = Boolean(this.current);
    if (!existing) {
      const created = await this.api("/v1/claude/accounts", { method: "POST", body: JSON.stringify({ nodeId: fields.node.value, name: fields.name.value.trim(), authType, loginEmail }) });
      this.current = { node: { nodeId: fields.node.value }, account: created };
      fields.node.disabled = fields.engine.disabled = true;
    }
    const update = existing ? { name: fields.name.value.trim() } : {};
    if (subscription && fields.planPeriodEndsOn.value !== (this.current.account.planPeriodEndsOn || "")) update.planPeriodEndsOn = fields.planPeriodEndsOn.value;
    if (Object.keys(update).length) await this.api(`/v1/claude/accounts/${this.current.account.nodeAccountId}`, { method: "PATCH", body: JSON.stringify(update) });
    const body = { provider, authType, loginEmail };
    if (!subscription && fields.apiKey.value) body.apiKey = fields.apiKey.value;
    else if (!subscription && fields.clearKey.checked) body.apiKey = "";
    const previous = this.current.account.reportedAppServer?.provider || {};
    const changed = authType !== (this.current.account.authType || "api_key") || loginEmail !== (this.current.account.email || "") || "apiKey" in body || ["id", "baseUrl", "model", "effort", "region"].some(key => (provider[key] || "") !== (previous[key] || ""));
    try {
      if (changed) await this.api(`/v1/claude/accounts/${this.current.account.nodeAccountId}/configure`, { method: "POST", body: JSON.stringify(body) });
      await this.saveEgress(fields.node.value, this.current.account.nodeAccountId);
      if (subscription) await this.api(`/v1/claude/runtimes/${fields.node.value}/prepare`, { method: "POST", body: "{}" });
    } finally { this.clearSecrets(); }
    await this.refresh();
    const node = this.nodes.find(value => value.nodeId === this.current.node.nodeId);
    const account = node?.claudeAccounts?.find(value => value.nodeAccountId === this.current.account.nodeAccountId);
    if (account) this.current = { node, account };
    this.dialog.querySelector("[data-account-actions]").hidden = false;
    this.dialog.querySelector("[data-account-profile]").textContent = subscription ? "账号配置已保存。点击「登录 Claude.ai」完成官方 OAuth 登录。" : "Claude 账号已保存，可在对话的账号列表中选择使用。";
  }

  async saveEgress(nodeId, accountId) {
    const fields = this.form.elements;
    const endpoint = `/v1/accounts/${fields.engine.value}/${accountId}/egress`;
    if (!fields.egressEnabled.checked) {
      await this.api(endpoint, { method: "DELETE" });
      return;
    }
    if (!fields.egressServer.value.trim() || !fields.egressPort.value) throw new Error("请填写托管出口的服务器和端口。");
    const port = Number(fields.egressPort.value);
    const body = {
      type: fields.egressType.value,
      server: fields.egressServer.value.trim(),
      port,
      username: fields.egressUsername.value.trim(),
      password: fields.egressPassword.value,
      profile: fields.egressProfile.value,
      ...(fields.egressEnforcement.disabled ? {} : { enforcement: fields.egressEnforcement.value }),
    };
    await this.api(endpoint, { method: "POST", body: JSON.stringify(body) });
  }

  async action(action) {
    if (action === "cancel-login") { await this.cancelLogin(); return; }
    if (!this.current) return;
    if (action === "delete") {
      const native = isNativeEngine(this.current.account.engine);
      if (!confirm(`删除账号「${this.current.account.name}」？历史会话与节点上的原始凭据会保留。请先${native ? "停用" : "停止"}账号。`)) return;
      await this.api(native ? `/v1/${this.current.account.engine}/accounts/${this.current.account.nodeAccountId}` : this.endpoint(""), { method: "DELETE" });
      this.dialog.close(); this.current = null; await this.refresh(); this.notice("账号已删除，历史会话保留"); return;
    }
    if (isNativeEngine(this.current.account.engine)) {
      if (["google","subscription"].includes(this.current.account.authType) && action === "login") {
        await this.startClaudeLogin(); return;
      }
      if (["google","subscription"].includes(this.current.account.authType) && action === "logout") {
        if (!confirm("退出此账号？对话历史会保留。")) return;
        await this.api(`/v1/${this.current.account.engine}/accounts/${this.current.account.nodeAccountId}/logout`, { method: "POST", body: "{}" });
        await this.refresh(); this.notice("账号已退出"); return;
      }
      if (action !== "start" && action !== "stop") return;
      await this.api(`/v1/${this.current.account.engine}/accounts/${this.current.account.nodeAccountId}`, { method: "PATCH", body: JSON.stringify({ enabled: action === "start" }) });
      if (action === "start") await this.api(`/v1/${this.current.account.engine}/runtimes/${this.current.node.nodeId}/prepare`, { method: "POST", body: "{}" });
      await this.refresh();
      this.dialog.querySelector("[data-account-profile]").textContent = action === "start" ? "账号已启用" : "账号已停用，历史会话保留";
      return;
    }
    if (action === "start" || action === "stop") {
      await this.api(`/v1/codex/runtimes/${this.current.node.nodeId}/${action}`, { method: "POST", body: JSON.stringify({ storeId: "personal", nodeAccountId: this.current.account.nodeAccountId }) });
      this.dialog.querySelector("[data-account-profile]").textContent = action === "start" ? "已请求启动；首次下载运行包可能需要几分钟。" : "已请求停止，执行中的任务结束后生效。";
      await this.refresh(); return;
    }
    if (action === "login") {
      const body = this.form.elements.apiKey.value ? { apiKey: this.form.elements.apiKey.value } : {};
      let result; try { result = await this.api(this.endpoint("login"), { method: "POST", body: JSON.stringify(body) }); } finally { this.clearSecrets(); }
      if (result.status === "completed") { this.notice("API Key 已保存到节点"); await this.refresh(); return; }
      this.login = { endpoint: this.endpoint("login-status"), cancel: this.endpoint("login-cancel"), id: result.loginSessionId };
      const info = this.dialog.querySelector("[data-account-login-info]"); info.replaceChildren(el("p", `在浏览器完成登录，验证码：${result.userCode || ""}`));
      try { const url = new URL(result.verificationUrl); if (url.protocol === "https:") { const link = el("a", "打开登录页面 ↗"); link.href = url.href; link.target = "_blank"; link.rel = "noopener noreferrer"; info.append(link); } } catch { /* Keep the code visible. */ }
      this.pollLogin(); return;
    }
    if (action === "logout") {
      if (!confirm("退出此 Codex 账号？对话历史会保留。")) return;
      await this.api(this.endpoint("logout"), { method: "POST", body: "{}" }); await this.refresh(); this.notice("账号已退出");
    }
  }

  async waitForClaudeRuntime() {
    const endpoint = `/v1/${this.current.account.engine}/runtimes/${this.current.node.nodeId}/status`;
    const deadline = Date.now() + 2 * 60_000;
    while (Date.now() < deadline) {
      const result = await this.api(endpoint, { method: "POST", body: "{}" });
      if (result.status === "ready") return;
      if (result.status === "error") throw new Error(result.error || "运行环境准备失败");
      await new Promise(resolve => setTimeout(resolve, 1000));
    }
    throw new Error("运行环境仍未准备完成，请稍后重试。");
  }

  async startClaudeLogin() {
    const accountId = this.current.account.nodeAccountId;
    await this.api(`/v1/${this.current.account.engine}/runtimes/${this.current.node.nodeId}/prepare`, { method: "POST", body: "{}" });
    await this.waitForClaudeRuntime();
    const result = await this.api(`/v1/${this.current.account.engine}/accounts/${accountId}/login`, { method: "POST", body: JSON.stringify({ email: this.form.elements.loginEmail.value.trim() }) });
    this.login = {
      type: this.current.account.engine,
      endpoint: `/v1/${this.current.account.engine}/accounts/${accountId}/login`,
      cancel: `/v1/${this.current.account.engine}/accounts/${accountId}/login/cancel`,
      complete: `/v1/${this.current.account.engine}/accounts/${accountId}/login/complete`,
      id: result.sessionId,
    };
    this.renderClaudeLogin(result);
    this.pollLogin();
  }

  renderClaudeLogin(result) {
    const info = this.dialog.querySelector("[data-account-login-info]");
    info.replaceChildren(el("p", "在浏览器中登录，然后粘贴回调页显示的授权码或地址。"));
    try {
      const url = new URL(result.verificationUrl);
      if (url.protocol === "https:") {
        const link = el("a", "打开登录页面 ↗");
        link.href = url.href; link.target = "_blank"; link.rel = "noopener noreferrer"; info.append(link);
      }
    } catch { /* Keep the form usable if the URL is temporarily absent. */ }
    const form = el("div", "", "account-login-code");
    const input = el("input"); input.placeholder = "粘贴授权码"; input.autocomplete = "off";
    const submit = el("button", "完成登录", "primary"); submit.type = "button";
    form.append(input, submit);
    const complete = () => {
      const login = this.login; if (!isNativeEngine(login?.type) || !input.value.trim()) return;
      void this.run(async () => {
        const state = await this.api(login.complete, { method: "POST", body: JSON.stringify({ sessionId: login.id, code: input.value.trim() }) });
        if (state.status === "completed") {
          this.login = null; info.textContent = engineLabel(login.type) + " 登录完成"; await this.refresh();
        } else if (state.status === "failed") {
          this.login = null; info.textContent = state.error || "账号登录失败，请重新发起。";
        } else this.pollLogin();
      });
    };
    submit.addEventListener("click", complete);
    input.addEventListener("keydown", event => { if (event.key === "Enter") { event.preventDefault(); complete(); } });
    info.append(form);
    input.focus();
  }

  pollLogin() {
    clearTimeout(this.loginTimer); const login = this.login; if (!login) return;
    this.loginTimer = setTimeout(async () => {
      try {
        const result = await this.api(`${login.endpoint}?sessionId=${encodeURIComponent(login.id)}`); if (this.login !== login) return;
        if (result.status === "pending" || result.status === "starting") { if (isNativeEngine(login.type) && result.verificationUrl && !this.dialog.querySelector("[data-account-login-info] a")) this.renderClaudeLogin(result); this.pollLogin(); return; }
        this.login = null; this.dialog.querySelector("[data-account-login-info]").textContent = result.status === "completed" ? "登录完成" : result.error || "登录未完成，可重新发起。"; await this.refresh();
      } catch { if (this.login === login) this.pollLogin(); }
    }, 2000);
  }

  async cancelLogin() {
    clearTimeout(this.loginTimer); const login = this.login; this.login = null;
    if (login) { try { await this.api(login.cancel, { method: "POST", body: JSON.stringify({ sessionId: login.id }) }); } catch { this.notice("取消登录尚未确认，请刷新账号状态。"); } }
    this.dialog.querySelector("[data-account-login-info]").replaceChildren();
  }
}
