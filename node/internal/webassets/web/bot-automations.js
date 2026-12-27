import { button, dialog, el, field, group, input, select, writer } from "./bot-ui.js";

const base = "/v1/bots/";
const rulePath = id => base + "automations/" + encodeURIComponent(id);
const localTime = value => new Date(value).toLocaleString("zh-CN", { hour12: false });
const active = ["prechecking", "queued", "running"];
const reasons = { manual: "手动暂停", conversation_unavailable: "原会话已归档或删除", once_finished: "单次计划已结束",
  missed: "已错过计划时间", consecutive_failures: "连续失败，已自动暂停", uncertain_run: "结果未知，已自动暂停" };
const states = { prechecking: "预检中", skipped_precheck: "预检跳过", precheck_failed: "预检失败", skipped_offline: "节点离线",
  skipped_overlap: "重叠跳过", queued: "等待执行", running: "运行中", completed: "完成", quiet: "静默",
  failed: "失败", cancelled: "已取消", unknown: "结果未知" };

export function runLabel(run) {
  return run.status === "cancelled" && run.detail === "daily_limit" ? "达到每日上限" : states[run.status] || run.status;
}

export function scheduleLabel(rule) {
  if (rule.triggerKind === "cron") return rule.cronExpr + " · " + rule.timezone;
  if (rule.triggerKind === "once") return "单次 · " + localTime(rule.runAt);
  if (rule.triggerKind === "interval") {
    const s = rule.periodSeconds;
    return "每 " + (s % 3600 === 0 ? s / 3600 + " 小时" : s % 60 === 0 ? s / 60 + " 分钟" : s + " 秒");
  }
  return "仅手动";
}

export function precheckArgs(text) {
  if (!text.trim()) return [];
  let args;
  try { args = JSON.parse(text); } catch { /* Report the expected form below. */ }
  if (!Array.isArray(args) || args.some(arg => typeof arg !== "string")) {
    throw new Error('请将参数写成 JSON 字符串数组，例如 ["--since", "1 day"]');
  }
  return args;
}

function numeric(name, value, min, max = 2147483647) {
  const control = input(name, value, "number", true);
  control.min = min;
  control.max = max;
  return control;
}

async function editRule(ctx, selectors, rule = {}) {
  const [nodes, templates, presets] = await Promise.all([ctx.nodes(), ctx.read("/v1/collaboration/templates"), ctx.read("/v1/agent-presets")]);
  if (ctx.signal.aborted) return;
  const trigger = select("triggerKind", [["manual", "仅手动"], ["interval", "固定间隔"], ["cron", "Cron"], ["once", "仅一次"]], rule.triggerKind);
  const cron = input("cronExpr", rule.cronExpr || "0 9 * * *");
  const interval = numeric("periodSeconds", rule.periodSeconds || 3600, 60, 9223372036);
  const at = input("runAt", rule.runAt);
  at.placeholder = "2027-01-01T09:00:00+08:00";
  const zone = input("timezone", rule.timezone || (rule.id ? "" : Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"));
  const timed = [["cron", "Cron · 分 时 日 月 周", cron], ["interval", "间隔秒数 · 至少 60", interval], ["once", "执行时间 · RFC3339 含时区", at]]
    .map(([kind, label, node]) => ({ kind, node, wrap: field(label, node) }));
  trigger.onchange = () => {
    for (const { kind, node, wrap } of timed) {
      node.required = kind === trigger.value;
      wrap.hidden = node.disabled = !node.required;
    }
    zone.required = trigger.value === "cron";
    if (zone.required && !zone.value) zone.value = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  };
  trigger.onchange();

  const pc = rule.precheck;
  const useCheck = input("useCheck", !!pc, "checkbox");
  const command = input("command", pc?.command, "text", true);
  command.placeholder = "/absolute/path/to/check";
  const check = el("fieldset", "bot-auto-fields span-all");
  check.append(field("预检程序 · 绝对路径", command, true),
    field("参数 · JSON 字符串数组", input("args", JSON.stringify(pc?.args || [])), true),
    field("工作目录 · 留空沿用 Bot", input("cwd", pc?.cwd)),
    field("超时秒数", numeric("timeoutSeconds", pc?.timeoutSeconds || 60, 1, 3600)),
    field("将标准输出填入 {{precheck_output}}", input("passStdout", pc?.passStdout, "checkbox"), true),
    el("small", "muted span-all", "直接执行程序。退出码 0 进入模型，1 跳过，其余计为失败。"));
  useCheck.onchange = () => { check.hidden = check.disabled = !useCheck.checked; };
  useCheck.onchange();

  const agent = rule.agentOverride;
  const agents = nodes.flatMap(n => selectors.agentChoices(n).map(a => ({ ...a, nodeId: n.nodeId, title: selectors.nodeName(n) + " · " + a.label })));
  const selected = agents.findIndex(a => a.nodeId === agent?.nodeId && a.engine === agent.engine && (a.nodeAccountId || "") === (agent.nodeAccountId || ""));
  const target = select("agent", [["", "沿用 Bot"], ...agents.map((a, i) => [i, a.title])], agent ? selected : "");
  if (agent && selected < 0) target.add(new Option("原账号不可用，请重新选择", "-1", true, true));
  const model = input("model", agent?.model), effort = input("effort", agent?.effort), fast = input("fast", agent?.fast, "checkbox");
  const override = el("fieldset", "bot-auto-fields span-all");
  override.append(field("模型", model), field("推理强度", effort), field("快速模式", fast));
  override.disabled = override.hidden = !agent;
  target.onchange = () => {
    model.value = effort.value = "";
    fast.checked = false;
    override.disabled = override.hidden = !target.value;
  };
  const inherit = (key, entries) => {
    const node = select(key, [["", "沿用 Bot"], ...entries], rule[key]);
    if (rule[key] && node.selectedIndex < 0) node.add(new Option("已不可用 · " + rule[key], rule[key], true, true));
    return node;
  };
  const write = writer(ctx.api);
  dialog(rule.id ? "编辑规则" : "新建规则", [
    field("名称", input("name", rule.name, "text", true)), field("启用规则", input("enabled", rule.enabled, "checkbox")),
    field("触发方式", trigger), ...timed.map(t => t.wrap), field("时区 · Cron 必填，也用于每日上限", zone),
    field("会话", select("mode", [["fresh", "每次新建"], ["reuse", "复用专属会话"]], rule.mode)),
    field("错过计划时", select("missedPolicy", [["coalesce_one", "最多补跑一次"], ["skip", "跳过"]], rule.missedPolicy)),
    field("连续失败暂停阈值", numeric("maxConsecutiveFailures", rule.maxConsecutiveFailures ?? 3, 1)),
    field("每日上限 · 0 不限", numeric("maxRunsPerDay", rule.maxRunsPerDay ?? 0, 0)),
    field("任务提示词", input("prompt", rule.prompt, "textarea", true), true),
    field("运行前预检", useCheck, true), check,
    field("节点与 Agent", target, true), override,
    field("模板", inherit("templateId", templates.data.map(t => [t.id, t.name]))),
    field("团队预设", inherit("presetId", presets.data.map(p => [p.presetId, p.name]))),
    ...(rule.stickyConversationId ? [el("small", "muted span-all", "复用中。已有会话保留原执行配置，新配置在新建会话时生效。")] : []),
  ], rule.id ? "保存规则" : "创建规则", async data => {
    const body = { name: data.get("name").trim(), enabled: data.has("enabled"), triggerKind: trigger.value, timezone: zone.value.trim(),
      mode: data.get("mode"), missedPolicy: data.get("missedPolicy"), prompt: data.get("prompt"),
      maxConsecutiveFailures: Number(data.get("maxConsecutiveFailures")), maxRunsPerDay: Number(data.get("maxRunsPerDay")),
      templateId: data.get("templateId"), presetId: data.get("presetId"), agentOverride: null, precheck: null };
    if (!cron.disabled) body.cronExpr = cron.value.trim();
    if (!interval.disabled) body.periodSeconds = Number(interval.value);
    if (!at.disabled) body.runAt = at.value.trim();
    if (useCheck.checked) body.precheck = { command: command.value, args: precheckArgs(data.get("args")), cwd: data.get("cwd"),
      timeoutSeconds: Number(data.get("timeoutSeconds")), passStdout: data.has("passStdout") };
    if (target.value) {
      const a = agents[Number(target.value)];
      if (!a) throw new Error("请选择可用的 Agent");
      body.agentOverride = { engine: a.engine, nodeId: a.nodeId, nodeAccountId: a.nodeAccountId || "", model: model.value, effort: effort.value, fast: fast.checked };
    }
    if (rule.id) body.expectedRevision = rule.revision;
    await write(rule.id ? rulePath(rule.id) : base + ctx.bot.id + "/automations", body, rule.id ? "PATCH" : "POST");
    ctx.reload();
  });
}

function summary(stats) {
  const { cost } = stats;
  const box = group("bot-auto-stats");
  const money = cost.covered ? "$" + cost.usd.toLocaleString("en-US", { maximumFractionDigits: 5 }) : "—";
  for (const [label, value] of [["触发", stats.triggers], ["跳过", stats.skipped], ["模型运行", stats.modelRuns], ["静默", stats.quiet],
    ["新增事项", stats.newItems], ["发起拍板", stats.decisions], ["失败", stats.failures], ["可归属费用", money]]) {
    box.append(group("", el("small", "muted", label), el("strong", value && label === "失败" ? "error" : "", value)));
  }
  const note = el("small", "muted", "费用覆盖 " + cost.covered + "/" + cost.sessions + " 个会话" + (cost.partial ? "（部分数据）" : "") + " · " + cost.coverage);
  return group("bot-auto-summary", box, note);
}

function actions(ctx, rule, path, run) {
  const write = writer(ctx.api);
  const send = async skip => {
    const saved = await write(path, { expectedRevision: rule.revision, skipPrecheck: skip });
    ctx.toast(runLabel(saved));
    ctx.reload();
  };
  const label = run ? "重跑" : "立即运行";
  const bar = group("bot-actions", button(label, () => send(false), "secondary"));
  if (rule.precheck) bar.append(button("跳过预检" + label, () => send(true)));
  return bar;
}

function ruleRow(ctx, selectors, rule, filter) {
  const path = rulePath(rule.id), write = writer(ctx.api);
  const toggle = button(rule.enabled ? "暂停规则" : "启用", async () => {
    await write(path, { expectedRevision: rule.revision, enabled: !rule.enabled }, "PATCH");
    ctx.reload();
  });
  const remove = button("删除", () => dialog("删除规则", [
    el("p", "span-all", "删除“" + rule.name + "”并停止后续触发？已产生的会话和运行记录会保留。"),
  ], "确认删除", async () => {
    await write(path, { expectedRevision: rule.revision }, "DELETE");
    ctx.reload();
  }));
  const state = rule.enabled ? "已启用" : reasons[rule.pausedReason] || "已暂停";
  const next = rule.nextRunAt ? "下次 " + localTime(rule.nextRunAt) : "";
  const meta = [scheduleLabel(rule), rule.mode === "reuse" ? "复用会话" : "新建会话", rule.precheck ? "预检 " + rule.precheck.command : "无预检",
    rule.maxRunsPerDay ? "每日上限 " + rule.maxRunsPerDay : "", next].filter(Boolean);
  const bar = actions(ctx, rule, path + "/run");
  bar.append(toggle, button("编辑", () => editRule(ctx, selectors, rule)), button("查看记录", filter), remove);
  return group("bot-auto-row", group("bot-chips", el("strong", "", rule.name), el("span", "bot-tag", state),
    el("small", rule.consecutiveFailures ? "error" : "muted", "连续失败 " + rule.consecutiveFailures + "/" + rule.maxConsecutiveFailures)),
    el("small", "muted", meta.join(" · ")), bar);
}

function runRow(ctx, run, rule) {
  const row = el("details", "bot-auto-run");
  row.dataset.id = run.id;
  if (active.includes(run.status)) row.dataset.active = "";
  const head = el("summary");
  const state = ["unknown", "failed", "precheck_failed"].includes(run.status) ? "error" : "bot-tag";
  head.append(el("span", state, runLabel(run)), el("strong", "", run.name), el("time", "muted", localTime(run.createdAt)));
  const details = group("bot-auto-row", el("small", "muted", "计划时间 " + localTime(run.scheduledFor) + " · " +
    ({ scheduled: "定时", manual: "手动", rerun: "重跑" }[run.triggerKind]) + (run.engine ? " · " + run.engine : "")));
  if (run.detail) details.append(el("p", "bot-prose", run.detail));
  if (run.status === "unknown") details.append(el("p", "error", "请先核实原会话和节点的执行结果，重跑可能重复执行。"));
  if (run.precheckExitCode != null) details.append(el("small", "muted", "预检退出码 " + run.precheckExitCode));
  if (run.precheckOutput) details.append(el("pre", "bot-prose", run.precheckOutput));
  const bar = rule && !active.includes(run.status) ? actions(ctx, rule, base + "runs/" + encodeURIComponent(run.id) + "/rerun", run) : group("bot-actions");
  if (run.conversationId) bar.append(button("进入对话", () => ctx.thread(run.conversationId)));
  details.append(bar);
  row.append(head, details);
  return row;
}

export async function mountAutomations(ctx, area, selectors) {
  const path = base + ctx.bot.id;
  const section = group("bot-section bot-auto");
  area.append(section);
  const readOverview = () => Promise.all([ctx.read(path + "/stats?days=7"), ctx.read(path + "/automations")]);
  const [stats, list] = await readOverview();
  if (ctx.signal.aborted) return;
  const rules = new Map();
  const overview = group("bot-auto-overview");
  const filter = select("ruleFilter", []);
  filter.setAttribute("aria-label", "按规则筛选运行记录");
  const history = group("bot-auto-history");
  let version = 0, cursor, previous, paged;
  const interacting = () => paged || history.querySelector("details[open]") || document.querySelector("dialog[open]");
  async function load(more = false, background = false) {
    const v = ++version;
    const q = new URLSearchParams({ limit: 15 });
    if (more) q.set("cursor", cursor);
    const page = await ctx.read((filter.value ? rulePath(filter.value) : path) + "/runs?" + q);
    if (ctx.signal.aborted || version !== v) return;
    if (background && interacting()) return;
    const key = page.data.map(run => [run.id, run.status, run.conversationId].join("/")).join("|");
    if (background) {
      if (key === previous) return;
      const result = await readOverview();
      if (ctx.signal.aborted || version !== v || interacting()) return;
      drawOverview(...result);
    }
    previous = key;
    paged = more;
    if (!more) history.replaceChildren();
    history.querySelector(".bot-more")?.remove();
    for (const run of page.data) history.append(runRow(ctx, run, rules.get(run.automationId)));
    if (!history.childElementCount) history.append(el("p", "bot-empty", "暂无运行记录"));
    cursor = page.nextCursor;
    if (cursor) history.append(button("加载更多", () => load(true), "ghost bot-more"));
  }
  function drawOverview(stats, list) {
    const selected = filter.value;
    rules.clear();
    for (const rule of list.data) rules.set(rule.id, rule);
    filter.replaceChildren(new Option("全部规则", ""), ...list.data.map(rule => new Option(rule.name, rule.id)));
    if (rules.has(selected)) filter.value = selected;
    overview.replaceChildren(summary(stats), group("bot-between", el("h3", "", "自动化规则 · " + rules.size),
      ctx.bot.status !== "active" && el("small", "muted", "Bot 未运行，定时触发已暂停")));
    if (!rules.size) overview.append(el("p", "muted", "新建规则后默认暂停。可以先手动运行，再启用定时触发。"));
    for (const rule of rules.values()) overview.append(ruleRow(ctx, selectors, rule, async () => {
      filter.value = rule.id;
      await load();
      history.scrollIntoView({ block: "nearest" });
    }));
  }
  filter.onchange = () => load().catch(ctx.error);
  drawOverview(stats, list);
  section.append(group("bot-between", el("h3", "", "最近 7 天"), button("新建规则", () => editRule(ctx, selectors), "primary")),
    overview, group("bot-between bot-toolbar", el("h3", "", "运行记录"), filter), history);
  await load();
  ctx.tick = () => {
    if (!interacting() && (history.querySelector("[data-active]") ||
        [...rules.values()].some(rule => rule.enabled && rule.nextRunAt && Date.parse(rule.nextRunAt) <= Date.now()))) {
      return load(false, true);
    }
  };
}
