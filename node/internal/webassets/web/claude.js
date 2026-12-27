import { antigravityTrace, normalizeSteps } from "./antigravity.js";
import { engineLabel } from "./engines.js";
// Native Claude events -> shared, ephemeral transcript items. No Codex rollouts.
const compact = (value, limit = 160) => {
  const line = String(value ?? "").replace(/\s+/g, " ").trim();
  return line.length > limit ? `${line.slice(0, limit)}…` : line;
};
function nativeImage(b) {
  if (b?.type !== "image") return null;
  const source = b.source;
  if (source?.type === "mira_image" && /^\/v1\/claude\/sessions\/[0-9a-f-]{36}\/image\?/.test(source.href)) return { href: source.href };
  if (source?.type === "base64" && source.data && /^image\/(png|jpeg|gif|webp)$/.test(source.media_type)) {
    return { url: `data:${source.media_type};base64,${source.data}` };
  }
  return null;
}

// Recorded blocks never change, while a live repaint projects them again.
const inputTexts = new WeakMap();
function inputText(block) {
  if (!inputTexts.has(block)) inputTexts.set(block, JSON.stringify(block.input, null, 2));
  return inputTexts.get(block);
}

// Claude Code's built-in tools, summarized like Codex's parsed shell actions.
// Paths inside the session directory are shown relative to it.
function toolActions(name, input = {}, cwd = "") {
  const path = value => {
    const text = String(value || "");
    return compact(cwd && text.startsWith(`${cwd}/`) ? text.slice(cwd.length + 1) : text) || "文件";
  };
  const mcp = /^mcp__(.+?)__(.+)$/.exec(name);
  switch (name) {
    // Claude Code's terminal shows a command's own description as its line.
    case "Bash": return [{ kind: "run", label: compact(input.command) || "命令", ...(input.description?.trim() ? { title: compact(input.description) } : {}) }];
    case "Read": return [{ kind: "read", label: path(input.file_path) }];
    case "Edit": case "MultiEdit": return [{ kind: "edit", label: path(input.file_path) }];
    case "NotebookEdit": return [{ kind: "edit", label: path(input.notebook_path) }];
    case "Write": return [{ kind: "create", label: path(input.file_path) }];
    case "Grep": return [{ kind: "search", label: `“${compact(input.pattern)}”${input.path ? `（${path(input.path)}）` : ""}` }];
    case "Glob": return [{ kind: "search", label: `“${compact(input.pattern)}”${input.path ? `（${path(input.path)}）` : ""}` }];
    case "LS": return [{ kind: "list", label: path(input.path) }];
    case "WebFetch": return [{ kind: "read", label: compact(input.url) || "网页" }];
    case "WebSearch": return [{ kind: "search", label: `“${compact(input.query)}”` }];
    case "Agent": case "Task": return [{ kind: "agent", label: compact(input.description || input.subagent_type) || "子 Agent" }];
    case "TodoWrite": return [{ kind: "tool", label: "待办列表" }];
    default: return [{ kind: "tool", label: mcp ? `${mcp[1]} · ${mcp[2]}` : name || "工具" }];
  }
}

function patchStats(result) {
  if (result?.type === "create" && typeof result.content === "string") {
    return { added: result.content ? result.content.split("\n").length - (result.content.endsWith("\n") ? 1 : 0) : 0, removed: 0 };
  }
  const patch = result?.structuredPatch;
  if (!Array.isArray(patch)) return null;
  const lines = patch.flatMap(hunk => hunk?.lines || []);
  return { added: lines.filter(line => line.startsWith("+")).length, removed: lines.filter(line => line.startsWith("-")).length };
}

const streamScope = row => JSON.stringify([row.turnId ?? null, row.payload.parent_tool_use_id ?? null]);

// Live rows sit after the durable event they followed (seq = afterSeq) and keep
// their arrival order there; durable rows have no live ID and sort first.
const rowOrder = (a, b) => a.seq - b.seq || (a.live || 0) - (b.live || 0);
const rowKey = row => row.live ? `L${row.live}` : row.seq;

function pruneCompletedStreams(rows) {
  const active = new Map(), messages = new Map();
  for (const row of [...rows.values()].sort(rowOrder)) {
    const e = row.payload, scope = streamScope(row);
    const id = e.type === "assistant" ? e.message?.id : e.type === "stream_event" && e.event?.type === "message_start" ? e.event.message?.id : null;
    if (id) {
      const key = JSON.stringify([scope, id]);
      if (!messages.has(key)) messages.set(key, { rows: [], saved: false, stopped: false });
      active.set(scope, messages.get(key));
    }
    const message = active.get(scope);
    if (!message) continue;
    if (e.type === "assistant" && id) message.saved = true;
    if (e.type !== "stream_event") continue;
    message.rows.push(rowKey(row));
    if (e.event?.type === "message_stop") { message.stopped = true; active.delete(scope); }
  }
  // SDK assistant events complete individual blocks (thinking, text, tools).
  // Keep message identity and deltas until the entire message has stopped.
  for (const message of messages.values()) {
    if (message.saved && message.stopped) for (const seq of message.rows) rows.delete(seq);
  }
}

const plainText = content => typeof content === "string" ? content
  : (content || []).filter(b => b?.type === "text").map(b => b.text).join("\n\n");

// A compact boundary, like Codex's contextCompaction, with token counts when recorded.
function compaction(e) {
  const meta = e.compact_metadata || e.compactMetadata || {};
  const manual = meta.trigger === "manual", count = n => Number.isFinite(n) ? n.toLocaleString("en-US") : null;
  const before = count(meta.pre_tokens ?? meta.preTokens), after = count(meta.post_tokens ?? meta.postTokens);
  const tokens = before && after ? `（${before} → ${after} tokens）` : before ? `（压缩前 ${before} tokens）` : "";
  return { title: manual ? "上下文压缩" : "上下文自动压缩", body: `${manual ? "较早的上下文已压缩" : "较早的上下文已自动压缩"}${tokens}。`,
    anchor: meta.preserved_messages?.anchor_uuid ?? meta.preserved_segment?.anchor_uuid ?? null };
}

// `source` is where the session runs ({ nodeId, cwd }). Each item then records
// the Node and the working directory in effect when it was written, so file
// references in it resolve where the Agent wrote them.
// The SDK result reports the main loop's output tokens and the turn's duration;
// time spent executing tools (subagents included) is not model output time.
function turnOutputRate(result, spans) {
  const tokens = result.usage?.output_tokens, duration = result.duration_ms;
  if (!spans || !(tokens > 0) || !(duration > 0)) return null;
  let covered = 0, cursor = -Infinity;
  for (const [start, end] of [...spans].sort((left, right) => left[0] - right[0])) {
    if (end > cursor) { covered += end - Math.max(start, cursor); cursor = end; }
  }
  return duration > covered ? { outputTokens: tokens, activeMs: duration - covered } : null;
}

export function claudeTrace(rows, { child = false, activeTurn = null, source = null } = {}) {
  const items = new Map(), questions = new Map(), streams = new Map(), steers = new Map(), endedTurns = new Set(),
    failedTurns = new Set(), resumedTurns = new Set();
  // Compaction is reported as status -> boundary -> a synthetic user message holding the summary.
  const compacting = new Map(), summaries = new Map();
  // Items made of partial output, and each turn's replies: scanning every item
  // per event made a long session's projection quadratic.
  const streamKeys = new Set(), replies = new Map();
  let interrupted = false, cwd = "", steps = null;
  // rowSeq: the durable event that first produced an item, for search and
  // timeline jumps. Live rows have none until their durable event arrives.
  let rowSeq = null;
  const origin = () => source ? { sourceContext: { ...source, cwd: cwd || source.cwd || "" } } : {};
  const put = (key, kind, title, body, turnId, extra = {}) => {
    if (kind === "assistant" && !items.has(key)) {
      if (!replies.has(turnId)) replies.set(turnId, []);
      replies.get(turnId).push(key);
    }
    return items.set(key, { key, kind, title, body, turnId, rowSeq: items.get(key)?.rowSeq ?? rowSeq, ...origin(), ...extra });
  };
  const image = (key, source, turnId, timing) => put(key, "image", "图片", "", turnId, { ...timing, image: source });
  // Tool execution intervals of turns whose first event is loaded, since the
  // turn's previous result: a steered turn has one result per SDK turn, each
  // with its own duration and usage. The output rate divides a result's output
  // tokens by its time outside these intervals.
  const toolSpans = new Map();
  function blocks(message, key, role, turnId, timestamp, toolResult) {
    const seen = toolSpans.get(turnId), at = Date.parse(timestamp);
    if (seen && at > seen.latest) seen.latest = at;
    const timing = timestamp ? { completedAt: timestamp, timingScope: "recorded" } : {};
    const content = typeof message?.content === "string" ? [{ type: "text", text: message.content }] : message?.content || [];
    for (const [index, b] of content.entries()) {
      const k = `${key}:${index}`;
      if (b.type === "text") put(k, role, role === "user" ? "你" : "Claude", b.text, turnId, timing);
      else if (b.type === "thinking") { if (b.thinking?.trim()) put(k, "reasoning", "思考", b.thinking, turnId, timing); }
      else if (b.type === "tool_use") {
        if (b.name === "TodoWrite") {
          const parsed = normalizeSteps(b.input?.todos);
          if (parsed) steps = { turnId, seq: rowSeq, items: parsed };
        }
        const activity = { status: "running", durationMs: null, actions: toolActions(b.name, b.input, cwd) };
        put(`tool:${b.id}`, "tool", b.name, inputText(b), turnId, { ...timing, activity, startedAt: timestamp });
      } else if (b.type === "tool_result") {
        const prior = items.get(`tool:${b.tool_use_id}`);
        const text = typeof b.content === "string" ? b.content : JSON.stringify((b.content || []).filter(v => v.type !== "image"), null, 2);
        const images = Array.isArray(b.content) ? b.content.map(nativeImage).filter(Boolean) : [];
        const actions = (prior?.activity?.actions || [{ kind: "tool", label: "工具结果" }]).map(action => ({ ...action }));
        const stats = patchStats(toolResult);
        if (stats && actions.length === 1 && ["edit", "create"].includes(actions[0].kind)) {
          Object.assign(actions[0], stats, toolResult.type === "update" ? { kind: "edit" } : {});
        }
        const started = Date.parse(prior?.startedAt), finished = Date.parse(timestamp);
        const segment = toolSpans.get(turnId);
        if (segment && finished > Math.max(started, segment.from)) segment.spans.push([Math.max(started, segment.from), finished]);
        const activity = { status: b.is_error ? "failed" : "completed", durationMs: finished >= started ? finished - started : null, actions };
        put(`tool:${b.tool_use_id}`, "tool", prior?.title || "工具结果", [prior?.body, text].filter(Boolean).join("\n\n"), turnId,
          { ...timing, status: activity.status, activity, startedAt: prior?.startedAt });
        // Like Codex, screenshots and other output images follow their tool as image cards.
        images.forEach((url, i) => image(`${k}:image:${i}`, url, turnId, timing));
      } else if (nativeImage(b)) image(k, nativeImage(b), turnId, timing);
    }
  }
  // Show the recorded model-facing message itself, not a summary rebuilt from
  // request fields. Older records without one fall back to those fields.
  function userInput(key, e, turnId, extra = {}) {
    const content = typeof e.message?.content === "string" ? [{ type: "text", text: e.message.content }] : e.message?.content;
    const text = Array.isArray(content) ? plainText(content)
      : [e.text, ...(e.attachments || []).map(f => `附件：${f.name || f.path}`)].filter(Boolean).join("\n");
    put(key, "user", "你", text, turnId, extra);
    blocks({ content: (content || []).filter(b => b.type === "image") }, `${key}:image`, "user", turnId, e.timestamp);
  }
  // A message added while Claude runs appears where the model read it. Until
  // then it waits below the running turn; a stop or a failed turn drops it unread.
  function placeSteer(id, steerState) {
    const steer = steers.get(id);
    if (!steer || steer.steerState) return;
    steer.steerState = steerState;
    userInput(`steer:${id}`, steer, steer.turnId, { steerState });
  }
  for (const row of rows) {
    rowSeq = row.live ? null : row.seq;
    const e = row.payload, turnId = row.turnId, key = `claude:${e.uuid || row.seq}`, scope = streamScope(row);
    if (!child && e.parent_tool_use_id && ["assistant", "user", "stream_event"].includes(e.type)) continue;
    if (e.type === "mira_user") {
      interrupted = false;
      steps = null;
      if (!child) toolSpans.set(turnId, { spans: [], from: -Infinity, latest: -Infinity });
      userInput(key, e, turnId);
    } else if (e.type === "mira_steer") steers.set(e.steerId, { ...e, turnId });
    // Mira sends a rejected steer again as the next turn.
    else if (e.type === "mira_steer_rejected") steers.delete(e.steerId);
    else if (e.type === "command_lifecycle" && e.state !== "queued") placeSteer(e.command_uuid, e.state === "cancelled" ? "cancelled" : "inserted");
    else if (e.type === "assistant") {
      // A transcript reload omits stream events. A saved block still identifies
      // the message for later deltas from that message's remaining blocks.
      if (e.message?.id) streams.set(scope, e.message.id);
      const prefix = `stream:${scope}:${e.message?.id}:`;
      for (const k of streamKeys) if (k.startsWith(prefix)) { items.delete(k); streamKeys.delete(k); }
      blocks(e.message, key, "assistant", turnId, e.timestamp);
    } else if (e.type === "user" && summaries.has(scope) && (e.isCompactSummary || e.uuid === summaries.get(scope).anchor ||
      !summaries.get(scope).anchor && e.isSynthetic)) {
      const item = items.get(summaries.get(scope).key);
      summaries.delete(scope);
      if (item) item.compactionSummary = plainText(e.message?.content);
    } else if (e.type === "user" && (child || e.message?.content?.some?.(b => b.type === "tool_result"))) blocks(e.message, key, "user", turnId, e.timestamp, e.tool_use_result ?? e.toolUseResult);
    else if (e.type === "stream_event") {
      const raw = e.event;
      if (raw?.type === "message_start") streams.set(scope, raw.message.id);
      const stream = streams.get(scope);
      if (stream && raw?.type === "content_block_delta" && raw.delta?.type === "text_delta") {
        const k = `stream:${scope}:${stream}:${raw.index}`;
        streamKeys.add(k);
        put(k, "assistant", "Claude", (items.get(k)?.body || "") + raw.delta.text, turnId);
      }
      if (raw?.type === "message_stop") streams.delete(scope);
    } else if (e.type === "mira_question") {
      questions.set(e.questionId, { ...e, turnId });
      put(`question:${e.questionId}`, "question", "等待你的回答", (e.questions || []).map(q => q.question).join("\n\n"), turnId,
        { questionId: e.questionId, questionState: "pending" });
    } else if (e.type === "mira_answer") {
      questions.delete(e.questionId);
      put(`question:${e.questionId}`, "question", "已回答", Object.entries(e.answers || {}).map(([question, answer]) => `${question}\n${answer}`).join("\n\n"), turnId,
        { questionId: e.questionId, questionState: "answered" });
    } else if (e.type === "mira_question_resume") resumedTurns.add(turnId);
    // A late answer continues in a fresh Claude process; the stale process'
    // stopped response is not an error.
    else if (e.type === "mira_interrupt_requested") { interrupted = true; endedTurns.add(turnId); }
    else if (e.type === "mira_completed") { endedTurns.add(turnId); if (e.failed) failedTurns.add(turnId); }
    else if (e.type === "mira_execution_stopped") {
      endedTurns.add(turnId);
      failedTurns.add(turnId);
      put(key, "error", "执行已停止", e.message, turnId);
    }
    else if (e.type === "mira_error") put(key, "error", "运行错误", e.message, turnId);
    else if (e.type === "system" && e.subtype === "mirror_error") put(key, "error", "历史未完整保存", "部分原生记录未能保存到 Mira。", turnId);
    else if (e.type === "result") {
      for (const id of e.parent_tool_use_id ? [] : e.user_message_uuids || []) placeSteer(id, "inserted");
      if (e.is_error && !interrupted && !(!e.parent_tool_use_id && resumedTurns.delete(turnId))) put(key, "error", "Claude 返回错误", (e.errors?.length ? e.errors : [e.result || e.subtype]).join("\n"), turnId);
      const last = (replies.get(turnId) ?? []).map(key => items.get(key)).findLast(item => item?.turnId === turnId && item.kind === "assistant" && item.body);
      if (last) Object.assign(last, { turnElapsedMs: e.duration_ms, turnCostEstimate: row.costEstimate, turnCompletedAt: row.completedAt ?? e.timestamp });
      const segment = toolSpans.get(turnId);
      if (!e.parent_tool_use_id && segment) {
        // The footer shows the latest result's duration; its rate must match.
        for (const key of replies.get(turnId) ?? []) delete items.get(key)?.turnOutputRate;
        const rate = turnOutputRate(e, segment.spans);
        if (last && rate) last.turnOutputRate = rate;
        Object.assign(segment, { spans: [], from: segment.latest });
      }
    } else if (e.type === "system" && e.subtype === "init" && e.cwd) cwd = e.cwd.replace(/\/+$/, "");
    else if (e.type === "system" && e.subtype === "status") {
      // The status repeats while one compaction runs.
      if (e.status === "compacting") {
        if (!compacting.has(scope)) compacting.set(scope, `compacting:${key}`);
        put(compacting.get(scope), "compaction", "上下文自动压缩", "正在压缩较早的上下文…", turnId);
      } else if (compacting.has(scope)) {
        const pending = compacting.get(scope);
        compacting.delete(scope);
        if (e.compact_result && e.compact_result !== "success") put(pending, "compaction", "上下文压缩", "上下文压缩未完成。", turnId);
        else items.delete(pending);
      }
    } else if (e.type === "system" && e.subtype === "compact_boundary") {
      if (compacting.has(scope)) items.delete(compacting.get(scope));
      compacting.delete(scope);
      const { title, body, anchor } = compaction(e);
      put(key, "compaction", title, body, turnId, { compactionSummary: "", ...(e.timestamp ? { completedAt: e.timestamp, timingScope: "recorded" } : {}) });
      summaries.set(scope, { key, anchor });
    }
    // Sub-agent task events are not listed here: the Agent tool call shows its
    // result, and the sidebar opens the sub-agent's own conversation.
  }
  // A tool without a result is still running, or was cut off when its turn ended.
  for (const item of items.values()) {
    if (item.activity?.status === "running" && item.turnId !== activeTurn) item.activity = { ...item.activity, status: "interrupted" };
  }
  // A compaction that never reported its end was cut off with its turn.
  for (const pending of compacting.values()) if (items.get(pending)?.turnId !== activeTurn) items.delete(pending);
  for (const [id, steer] of steers) placeSteer(id, steer.turnId === activeTurn ? "queued" : "cancelled");
  for (const [id, question] of questions) {
    if (question.turnId === activeTurn && !endedTurns.has(question.turnId)) continue;
    questions.delete(id);
    const item = items.get(`question:${id}`);
    Object.assign(item, { title: "问题已结束", questionState: "cancelled", body: `${item.body}\n\n本轮已结束，此问题不再等待回答。` });
  }
  for (const turnId of endedTurns) {
    if (turnId === activeTurn) continue;
    const last = (replies.get(turnId) ?? []).map(k => items.get(k)).findLast(item => item?.turnId === turnId && item.kind === "assistant" && item.body);
    if (last) last.turnForkable = !failedTurns.has(turnId);
  }
  return { trace: [...items.values()], questions, steps };
}

export class ClaudeRuntime {
  constructor(api, engine = "claude") { this.engine = engine; this.api = api; this.turnRequests = new Map(); this.steerRequests = new Map(); this.reset(); }
  reset(id = null) { this.epoch = (this.epoch || 0) + 1; this.id = id; this.rows = new Map(); this.commandUpdate = null; this.cursor = 0; this.earliest = null; this.restored = false; this.liveCursor = 0; this.session = null; }
  // A browser-cached copy of the rows read so far. The next latest-page read
  // keeps the cached older rows only when that page overlaps them.
  snapshot(limit = Infinity) {
    const rows = [...this.rows.values()].filter(row => !row.live);
    if (rows.length <= limit) return { rows, cursor: this.cursor, earliest: this.earliest };
    // Older pages were inserted last. The events API takes an exclusive
    // sequence as "before", even when root filtering left holes in the page.
    const recent = rows.sort((a, b) => a.seq - b.seq).slice(-limit);
    return { rows: recent, cursor: this.cursor, earliest: recent[0].seq };
  }
  trimHistory(limit) {
    if (this.restored || !this.session || this.session.activeTurn || this.rows.size <= limit) return false;
    if ([...this.rows.values()].some(row => row.live)) return false;
    const { rows, earliest } = this.snapshot(limit);
    this.rows = new Map(rows.map(row => [row.seq, row]));
    this.earliest = earliest;
    return true;
  }
  // Keep the newest root command list when paging backwards. Do not scan
  // the transcript on each keystroke or carry it into another session.
  rememberRow(row) {
    this.rows.set(row.seq, row);
    if (row.seq <= (this.commandUpdate?.seq ?? -1)) return;
    const event = row.payload;
    if (event?.type === "system" && event.subtype === "init" && !event.parent_tool_use_id && Array.isArray(event.slash_commands))
      this.commandUpdate = { seq: row.seq, commands: event.slash_commands };
    if (event?.update?.sessionUpdate === "available_commands_update" && Array.isArray(event.update.availableCommands))
      this.commandUpdate = { seq: row.seq, commands: event.update.availableCommands };
  }
  restore(id, snapshot) {
    this.reset(id);
    for (const row of snapshot.rows) if (!row.live) this.rememberRow(row);
    this.cursor = snapshot.cursor; this.earliest = snapshot.earliest; this.restored = true;
  }
  trace(thread, activeTurn) {
    // Partial output belongs to the running turn; afterwards durable assistant
    // events hold the complete text.
    for (const [key, row] of this.rows) if (row.live && row.turnId !== activeTurn) this.rows.delete(key);
    const project = this.engine === "antigravity" ? antigravityTrace : claudeTrace;
    return project([...this.rows.values()].sort(rowOrder), { child: !!thread.subpath, activeTurn,
      source: { nodeId: thread.runtimeNodeId ?? thread.sourceNodeId ?? null, cwd: thread.cwd ?? "" } });
  }
  // Ephemeral items pushed by the Server's live stream. Only streaming deltas
  // affect the transcript; other counters are not rendered.
  acceptLive(id, items) {
    if (this.id !== id) return false;
    let changed = false;
    for (const item of items) {
      this.liveCursor = Math.max(this.liveCursor, item.id);
      if (item.payload?.type !== "stream_event") continue;
      this.rows.set(`L${item.id}`, { seq: item.afterSeq, live: item.id, turnId: item.turnId, payload: item.payload });
      changed = true;
    }
    if (changed) pruneCompletedStreams(this.rows);
    return changed;
  }
  resetLive() { for (const [key, row] of this.rows) if (row.live) this.rows.delete(key); }
  // The transcript from rows already read, for live repaints without a request.
  current(thread) {
    return { ...this.trace(thread, this.session?.activeTurn ?? null), session: this.session, nextCursor: this.earliest, changed: true, more: false };
  }
  call(path, body) { return this.api(`/v1/${this.engine}/${path}`, body === undefined ? {} : { method: "POST", body: JSON.stringify(body) }); }
  async prepare(nodeId, progress = () => {}) {
    let state = await this.call(`runtimes/${nodeId}/prepare`, {});
    const deadline = Date.now() + 660_000;
    while (state.status === "preparing") {
      progress(`正在准备 ${engineLabel(this.engine)}…`);
      if (Date.now() > deadline) throw new Error("运行环境准备超时，请稍后重试");
      await new Promise(resolve => setTimeout(resolve, 1000));
      state = await this.call(`runtimes/${nodeId}/status`, {});
    }
    if (state.status !== "ready") throw new Error(state.error || "运行环境未就绪");
  }
  async models(node, progress) {
    await this.prepare(node.nodeId, progress);
    const info = await this.call(`runtimes/${node.nodeId}/describe`, { nodeAccountId: node.nodeAccountId || "" });
    const provider = node.reportedAppServer?.provider || {}, catalog = info.models || [];
    const effortMeta = m => {
      const supportedReasoningEfforts = m?.supportsEffort === false ? [] : (m?.supportedEffortLevels || []).map(reasoningEffort => ({ reasoningEffort }));
      const defaultReasoningEffort = supportedReasoningEfforts.some(item => item.reasoningEffort === m?.defaultEffort) ? m.defaultEffort : null;
      return {
        supportedReasoningEfforts,
        ...(typeof m?.supportsEffort === "boolean" ? { supportsEffort: m.supportsEffort } : {}),
        ...(defaultReasoningEffort ? { defaultReasoningEffort } : {}),
      };
    };
    const fast = m => typeof m?.supportsFastMode === "boolean" ? { supportsFastMode: m.supportsFastMode } : {};
    // [1m] is a catalog capability suffix; the CLI accepts the base alias.
    const models = catalog.map(m => ({ model: String(m.value || m.id || "").replace(/\[1m\]$/i, ""), displayName: m.displayName || m.value || m.id, description: m.description, ...effortMeta(m), ...fast(m) }));
    let accountModel = provider.model || "", accountEffort = provider.effort || null;
    if (accountModel && !models.some(m => m.model === accountModel)) {
      const variant = this.engine === "antigravity" ? /^(.+)-(minimal|low|medium|high|xhigh|max)$/i.exec(accountModel) : null;
      const baseMatch = variant ? models.find(m => m.model === variant[1] && m.supportedReasoningEfforts.some(item => item.reasoningEffort === variant[2].toLowerCase())) : null;
      if (baseMatch) {
        accountModel = baseMatch.model;
        accountEffort ||= variant[2].toLowerCase();
      } else {
        // The SDK lists aliases; an account's full model ID borrows the capabilities of the alias resolving to it.
        const base = id => String(id || "").replace(/\[1m\]$/i, "");
        const match = catalog.find(m => m.resolvedModel === accountModel) || catalog.find(m => base(m.resolvedModel) === base(accountModel));
        models.unshift({ model: accountModel, displayName: match?.displayName || accountModel, description: "账号默认模型", ...(match ? effortMeta(match) : { supportedReasoningEfforts: [] }), ...fast(match) });
      }
    }
    return { defaultModel: accountModel || info.defaultModel || models[0]?.model, configuredReasoningEffort: accountEffort || info.defaultEffort || null, models, commands: info.commands ?? [], catalogFormat: 2 };
  }
  // Reads every older page into rows without building the transcript; the
  // caller paints once. Stops on a selection change (epoch) or `cancelled()`.
  async loadAllOlder(thread, { cancelled = () => false, onPage = () => {} } = {}) {
    const epoch = this.epoch;
    let pages = 0;
    while (this.earliest !== null && this.id === thread.threadId && epoch === this.epoch && !cancelled()) {
      const before = this.earliest;
      const result = await this.history(thread, { older: true, trace: false });
      if (!result || epoch !== this.epoch) return false;
      onPage(++pages);
      if (this.earliest === before) break; // No progress: never spin.
    }
    return epoch === this.epoch && this.earliest === null;
  }
  async history(thread, { older = false, poll = false, trace = true } = {}) {
    if (this.id !== thread.threadId) this.reset(thread.threadId);
    const epoch = this.epoch;
    const query = new URLSearchParams({ subpath: thread.subpath || "", images: "lazy" });
    // The root view skips subagent rows and thinking counters on the Server;
    // subagents are read through their own history. Older Servers ignore it.
    if (!thread.subpath) query.set("scope", "root");
    if (poll) query.set("after", this.cursor); else { query.set("view", "transcript"); query.set("before", older ? this.earliest || 0 : 0); }
    const result = await this.call(`sessions/${thread.sessionId}/${thread.subpath ? "history" : "events"}?${query}`);
    if (epoch !== this.epoch) return null;
    // A scoped page may hold only omitted rows yet still advance "earliest".
    // `more:false` (newer Servers) means the beginning was reached.
    let earliest = result.more === false ? null : result.data.length || result.earliest > 0 ? result.earliest : null;
    if (this.restored && !poll && !older) {
      // Stream events after this page are re-read by the next poll.
      this.restored = false; this.cursor = 0;
      const cachedMax = Math.max(0, ...[...this.rows.values()].filter(row => !row.live && row.payload?.type !== "stream_event").map(row => row.seq));
      if (earliest !== null && earliest <= cachedMax) {
        for (const [key, row] of [...this.rows]) if (!row.live && row.seq >= earliest) this.rows.delete(key);
        earliest = this.earliest;
      } else { this.rows.clear(); this.commandUpdate = null; }
    }
    for (const row of result.data) this.rememberRow(row);
    if (result.session) this.session = result.session;
    if (!older) this.cursor = Math.max(this.cursor, result.cursor || 0);
    if (!poll) this.earliest = earliest;
    pruneCompletedStreams(this.rows);
    if (!trace) return { session: result.session, nextCursor: this.earliest, changed: result.data.length > 0 };
    return { ...this.trace(thread, result.session?.activeTurn), session: result.session,
      nextCursor: this.earliest, changed: result.data.length > 0, more: poll && result.more === true };
  }
  send(thread, body) { return this.#retained(this.turnRequests, "turns", thread, body); }
  steer(thread, body) { return this.#retained(this.steerRequests, "steer", thread, body); }
  // A retry reuses the request ID, so the Server replays its verdict instead of
  // repeating the input. Validation and conflicts may be corrected; network
  // failures retain the exact input.
  async #retained(requests, operation, thread, body) {
    const id = thread.sessionId;
    let request = requests.get(id);
    if (!request) { request = { ...body, requestId: crypto.randomUUID() }; requests.set(id, request); }
    try {
      const result = await this.call(`sessions/${id}/${operation}`, request);
      requests.delete(id);
      return result;
    } catch (error) {
      if ([400, 409].includes(error.status)) requests.delete(id);
      throw error;
    }
  }
}
// Older Servers do not expose the derived acknowledgement boundary.
export function claudeHistoryAcknowledgementRequired(session) {
  return session?.persistence === "incomplete" && session.historyAcknowledgementRequired !== false;
}
