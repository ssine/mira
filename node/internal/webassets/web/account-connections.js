const scopes = { "dns-query":"系统 DNS 查询", "account-gateway": "经过网关", "guard-denied": "系统拒绝", "launch": "启动", "coverage-gap": "观测缺口" };
const modes = { enforced: "系统拦截已启用", proxy_only: "仅代理配置", blocked: "未启动" };
const reasons = { dns_unavailable:"DNS 观测缺失", collector_overflow:"采集队列已满", gateway_unavailable: "网关不可用", connection_closed: "连接异常关闭", upstream_failed: "上游失败", guard_unavailable: "系统不具备拦截能力", guard_denied: "违反出站规则", permission_denied: "启动身份权限不足", guard_setup_failed: "规则绑定失败", journal_rotated: "未同步的本地记录已轮转", journal_invalid: "本地记录不完整", collector_unavailable: "采集不可用" };

export class AccountConnections {
  constructor(root, api) {
    this.root = root;
    this.api = api;
    this.status = root.querySelector("[data-flow-status]");
    this.rows = root.querySelector("tbody");
    this.more = root.querySelector("[data-flow-more]");
    root.addEventListener("toggle", () => { if (root.open) this.load(); });
    root.querySelector("[data-flow-refresh]").addEventListener("click", () => this.load());
    this.more.addEventListener("click", () => this.load(true));
    for (const field of root.querySelectorAll("select,input")) field.addEventListener("change", () => this.load());
    this.request = 0;
  }
  bind(account, nodes) {
    this.request++;
    this.root.open = false;
    this.root.hidden = !account;
    this.account = account;
    this.nodes = nodes;
    this.rows.replaceChildren();
    this.status.textContent = "";
    this.more.hidden = true;
    this.cursor = "";
    const node = this.root.querySelector("[data-flow-node]");
    node.replaceChildren(new Option("全部节点", ""), ...nodes.map(n => new Option(n.displayName || n.hostname, n.nodeId)));
    this.root.querySelector("[data-flow-target]").value = "";
    this.root.querySelector("[data-flow-result]").value = "";
  }
  async load(append = false) {
    if (!this.account || !this.root.open) return;
    const request = ++this.request, account = this.account, root = this.root;
    if (!append) {
      this.groups = new Map();
      this.rows.replaceChildren();
      this.cursor = "";
      const hours = Number(root.querySelector("[data-flow-hours]").value);
      this.after = hours ? new Date(Date.now() - hours * 3600000).toISOString() : "";
    }
    const query = new URLSearchParams({
      node: root.querySelector("[data-flow-node]").value, target: root.querySelector("[data-flow-target]").value.trim(),
      scope: root.querySelector("[data-flow-result]").value, after: this.after,
    });
    if (append && this.cursor) { query.set("cursor", this.cursor); query.set("before", this.before); }
    this.more.hidden = true;
    this.status.textContent = "正在读取连接记录…";
    try {
      const page = await this.api(`/v1/accounts/${account.engine || "codex"}/${account.nodeAccountId}/connections?${query}`);
      if (request !== this.request) return;
      for (const record of page.records) this.add(record);
      this.cursor = page.records.at(-1)?.id || "";
      this.before = page.before;
      this.more.hidden = !page.hasMore;
      this.status.textContent = this.rows.children.length ? `已显示 ${this.rows.children.length} 条记录` : "此范围内没有已同步的记录。";
    } catch (error) {
      if (request !== this.request) return;
      this.status.textContent = error.message;
      this.more.hidden = !append;
    }
  }
  add(r) {
    const node = this.nodes.find(n => n.nodeId === r.nodeId);
    const host = r.host || r.address || "目标未知";
    const target = r.port ? `${host}:${r.port}` : host;
    const source = r.hostSource === "dns-client" ? [r.address, "系统解析"].filter(Boolean).join(" · ") : r.hostSource === "dns" ? (r.candidates || []).join(" / ") + "（DNS 候选）" :
      r.host && ["http-connect","http-proxy"].includes(r.hostSource) ? "代理握手" : "";
    const result = [scopes[r.scope], modes[r.mode], reasons[r.error]].filter(Boolean).join(" · ");
    const group = r.scope === "guard-denied" && this.root.querySelector("[data-flow-group]").checked;
    const key = JSON.stringify([r.nodeId, r.instance, r.role, r.transport, r.address, r.port, r.candidates]);
    const counted = group && this.groups.get(key);
    if (counted) {
      counted.count++;
      counted.row.cells[4].textContent = `${result} · ${counted.count} 次`;
      counted.row.title = `首次 ${r.start} · 末次 ${counted.last}`;
      return;
    }
    const role = ({engine:"引擎",tool:"工具",renewal:"续期","guard-check":"系统自检"})[r.role] || "未知";
    const row = this.rows.insertRow();
    if (group) this.groups.set(key, { row, count: 1, last: r.end });
    const stamp = new Date(r.start);
    for (const value of [stamp.toLocaleString(), node?.displayName || node?.hostname || r.nodeId, role, [target, source].filter(Boolean).join(" · "), result,
      r.scope === "account-gateway" ? `↑ ${r.txBytes} B / ↓ ${r.rxBytes} B` : "—"]) {
      row.insertCell().textContent = value;
    }
    row.title = `起止 ${r.start} — ${r.end} · 同步 ${r.syncedAt}`;
  }
}
