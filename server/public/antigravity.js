const stepIcons = {
  done: "✓",
  in_progress: "▶",
  pending: "○",
  skipped: "−",
  failed: "×",
};

export function normalizeSteps(raw) {
  if (!Array.isArray(raw)) return null;
  const items = [];
  for (const entry of raw) {
    if (!entry || typeof entry !== "object") continue;
    const title = String(entry.title ?? entry.content ?? entry.step ?? "")
      .replace(/\s+/g, " ")
      .trim();
    if (!title) continue;
    const value = String(entry.status ?? "")
      .trim()
      .toLowerCase()
      .replaceAll("-", "_");
    const status =
      value === "done" || value === "completed"
        ? "done"
        : value === "in_progress" || value === "running"
          ? "in_progress"
          : value === "skipped" || value === "cancelled" || value === "canceled"
            ? "skipped"
            : value === "failed" || value === "error"
              ? "failed"
              : "pending";
    items.push({ title, status });
  }
  return items.length ? items : null;
}

export function summarizeSteps(items) {
  const total = items.length;
  let done = 0,
    skipped = 0,
    failed = 0;
  const inProgress = [];
  let firstFailed = "",
    firstPending = "";
  for (const step of items) {
    if (step.status === "done") done++;
    else if (step.status === "skipped") skipped++;
    else if (step.status === "failed") {
      failed++;
      firstFailed ||= step.title;
    } else if (step.status === "in_progress") inProgress.push(step.title);
    else firstPending ||= step.title;
  }
  const complete = failed === 0 && done + skipped === total;
  const current = inProgress.length
    ? inProgress.join(" / ")
    : firstFailed || (complete ? "全部完成" : firstPending);
  const count = [
    `${done}/${total}`,
    skipped ? `${skipped} 跳过` : "",
    failed ? `${failed} 失败` : "",
  ]
    .filter(Boolean)
    .join(" · ");
  return { total, done, skipped, failed, inProgress, complete, current, count };
}

function parseStepTool(tool) {
  if (!/^(run\s+)?update_steps$/i.test(String(tool.title || "").trim()))
    return null;
  let input = tool.rawInput;
  if (typeof input === "string") {
    try {
      input = JSON.parse(input);
    } catch {
      return null;
    }
  }
  return normalizeSteps(input?.steps);
}

function parseInvokeSubagentTool(tool) {
  if (!/^(run\s+)?invoke_subagent$/i.test(String(tool.title || "").trim()))
    return null;
  let input = tool.rawInput;
  if (typeof input === "string") {
    try {
      input = JSON.parse(input);
    } catch {
      input = null;
    }
  }
  const role = String(tool.subagentRole || input?.Role || input?.role || "").trim();
  const typeName = String(tool.subagentTypeName || input?.TypeName || input?.typeName || "").trim();
  const prompt = String(input?.Prompt || input?.prompt || "").trim();
  const threadId = typeof tool.subagentThreadId === "string" ? tool.subagentThreadId : "";
  const nativeId = typeof tool.subagentNativeId === "string" ? tool.subagentNativeId : "";
  return { role, typeName, prompt, threadId, nativeId };
}

function unwrapSubagentMessage(content) {
  const text = String(content || "").trim();
  const marker = /content=([\s\S]*)$/.exec(text);
  if (marker && text.includes("<SYSTEM_MESSAGE>")) {
    return marker[1].replace(/\s*<\/SYSTEM_MESSAGE>\s*$/, "").trim();
  }
  return text;
}

function subagentToolAction(name, args) {
  const n = String(name || "").trim();
  let parsed = args;
  if (typeof parsed === "string") {
    try { parsed = JSON.parse(parsed); } catch { parsed = null; }
  }
  const pick = (k) => {
    const v = parsed?.[k];
    if (typeof v !== "string") return "";
    return v.replace(/^"|"$/g, "").replace(/\s+/g, " ").trim();
  };
  if (n === "run_command") {
    const summary = pick("toolSummary") || pick("CommandLine");
    return { kind: "tool", label: summary ? `执行 · ${summary.slice(0, 80)}` : "执行命令" };
  }
  if (n === "read_file") {
    const p = pick("Path");
    return { kind: "read", label: p ? `读取 ${p}` : "读取文件" };
  }
  if (n === "write_file" || n === "edit_file") {
    const p = pick("Path");
    return { kind: "edit", label: p ? `编辑 ${p}` : n };
  }
  if (n === "invoke_subagent") {
    const role = pick("Role") || pick("TypeName");
    return { kind: "agent", label: role ? `子 Agent · ${role}` : "子 Agent" };
  }
  if (n === "send_message") {
    return { kind: "agent", label: "发送消息给父/同伴 Agent" };
  }
  return { kind: "tool", label: n || "工具调用" };
}

function antigravitySubagentTrace(rows, { source } = {}) {
  const trace = [];
  const pendingTools = [];
  const add = (seq, suffix, kind, title, body, createdAt) => {
    const item = {
      key: `agy-sub:${seq}${suffix ? ":" + suffix : ""}`,
      kind,
      title,
      body,
      rowSeq: seq,
      sourceContext: source,
      completedAt: createdAt,
    };
    trace.push(item);
    return item;
  };
  for (const { seq, payload, createdAt } of rows) {
    if (!payload || typeof payload !== "object") continue;
    const at = payload.created_at || createdAt;
    const type = String(payload.type || "");
    const stepStatus = String(payload.status || "").toUpperCase();
    if (type === "SYSTEM_MESSAGE" || type === "USER_INPUT") {
      const body = unwrapSubagentMessage(payload.content);
      if (body) {
        add(seq, "msg", "user", payload.step_index === 0 ? "父 Agent 派发" : "收到消息", body, at);
      }
      continue;
    }
    if (type === "PLANNER_RESPONSE") {
      if (typeof payload.thinking === "string" && payload.thinking.trim()) {
        add(seq, "think", "reasoning", "思考", payload.thinking, at);
      }
      if (typeof payload.content === "string" && payload.content.trim()) {
        add(seq, "reply", "assistant", "子 Agent", payload.content, at);
      }
      if (Array.isArray(payload.tool_calls)) {
        payload.tool_calls.forEach((tc, idx) => {
          const action = subagentToolAction(tc?.name, tc?.args);
          const inputText = printable(tc?.args);
          const item = add(seq, `tc${idx}`, "tool", action.label, inputText, at);
          item.status = "completed";
          item.activity = { status: "completed", actions: [action] };
          pendingTools.push(item);
        });
      }
      continue;
    }
    const content = String(payload.content || "").trim();
    const failed = stepStatus === "ERROR";
    if (pendingTools.length > 0) {
      const target = pendingTools.shift();
      target.status = failed ? "failed" : "completed";
      if (target.activity) target.activity.status = target.status;
      if (content) {
        target.body = target.body ? `${target.body}\n${content}` : content;
      }
      target.completedAt = at;
    } else if (content) {
      const item = add(seq, "res", failed ? "error" : "tool", failed ? "步骤出错" : type || "工具输出", content, at);
      if (!failed) {
        item.status = "completed";
        item.activity = { status: "completed", actions: [{ kind: "tool", label: type || "工具输出" }] };
      }
    }
  }
  return { trace, questions: new Map(), steps: null };
}

function formatStepsBody(items) {
  return items
    .map((step) => `${stepIcons[step.status] || "○"} ${step.title}`)
    .join("\n");
}

function printable(value) {
  return typeof value === "string"
    ? value
    : value == null
      ? ""
      : JSON.stringify(value, null, 2);
}

function imageSource(block) {
  if (!block || block.type !== "image") return null;
  if (typeof block.href === "string" && block.href.startsWith("/")) {
    return { href: block.href };
  }
  const mime = String(block.mimeType || "")
    .trim()
    .toLowerCase()
    .replace(/^image\/jpg$/, "image/jpeg");
  if (
    typeof block.data === "string" &&
    block.data &&
    /^image\/(png|jpeg|webp|gif|bmp|avif)$/.test(mime)
  ) {
    return { url: `data:${mime};base64,${block.data}` };
  }
  return null;
}

function activeMillis(start, end, spans) {
  if (!(end > start)) return 0;
  const intervals = [];
  for (const span of spans) {
    if (Number.isFinite(span.start) && Number.isFinite(span.end) && span.end > span.start) {
      intervals.push([span.start, span.end]);
    }
  }
  intervals.sort((a, b) => a[0] - b[0]);
  let covered = 0,
    cursor = start;
  for (const [s, e] of intervals) {
    const from = Math.max(s, cursor);
    const to = Math.min(e, end);
    if (to > from) {
      covered += to - from;
      cursor = to;
    }
  }
  return end - start - covered;
}

function toolContent(parts) {
  return (parts || [])
    .map((part) => {
      if (!part) return "";
      if (part.type === "diff")
        return [part.path, "---", part.oldText, "+++", part.newText].join("\n");
      if (part.type === "image" || part.content?.type === "image") return "";
      return part.content?.text || printable(part);
    })
    .filter(Boolean)
    .join("\n");
}

function formatCompaction({ trigger, preTokens, postTokens }) {
  const manual = trigger === "manual";
  const fmt = (n) => (Number.isSafeInteger(n) && n > 0 ? n.toLocaleString("en-US") : null);
  const before = fmt(preTokens);
  const after = fmt(postTokens);
  const tokens =
    before && after
      ? `（${before} → ${after} tokens）`
      : before
        ? `（压缩前 ${before} tokens）`
        : "";
  return {
    title: manual ? "上下文压缩" : "上下文自动压缩",
    body: `${manual ? "较早的上下文已压缩" : "较早的上下文已自动压缩"}${tokens}。`,
  };
}

export function antigravityTrace(rows, { child = false, activeTurn, source } = {}) {
  if (child) return antigravitySubagentTrace(rows, { source });
  const trace = [],
    questions = new Map(),
    tools = new Map(),
    forms = new Map(),
    turns = new Map();
  let segment,
    steps = null,
    pendingCompaction = null;
  const turnState = (turnId) => {
    if (!turnId) return null;
    let state = turns.get(turnId);
    if (!state) {
      state = {
        hasUser: false,
        startMs: NaN,
        toolSpans: new Map(),
        questionSpans: new Map(),
        hasResult: false,
        resultAt: null,
        resultMs: NaN,
        finishedAt: null,
        finishedMs: NaN,
        steerUsers: 0,
        steerAcks: 0,
        resultCount: 0,
        outputTokens: 0,
        usageIncomplete: false,
      };
      turns.set(turnId, state);
    }
    return state;
  };
  const recordSpan = (map, key, at) => {
    if (!key || !Number.isFinite(at)) return;
    const prev = map.get(key);
    if (!prev) map.set(key, { start: at, end: at });
    else {
      if (at < prev.start) prev.start = at;
      if (at > prev.end) prev.end = at;
    }
  };
  for (const { seq, turnId, payload, createdAt } of rows) {
    if (!payload || typeof payload !== "object") continue;
    const update = payload.update || {};
    const at = Date.parse(createdAt);
    const turn = turnState(turnId);
    const add = (kind, title, body) => {
      const item = {
        key: `agy:${seq}`,
        kind,
        title,
        body,
        rowSeq: seq,
        turnId,
        sourceContext: source,
        completedAt: createdAt,
      };
      trace.push(item);
      return item;
    };
    if (
      ["agent_message_chunk", "agent_thought_chunk"].includes(
        update.sessionUpdate,
      )
    ) {
      const content = update.content || {};
      const kind =
        update.sessionUpdate === "agent_message_chunk"
          ? "assistant"
          : "reasoning";
      const img = imageSource(content);
      if (content.type === "text") {
        if (segment?.turnId !== turnId || segment.kind !== kind)
          segment = add(
            kind,
            kind === "assistant" ? "Antigravity" : "思考",
            "",
          );
        segment.body += content.text;
        segment.completedAt = createdAt;
      } else if (img) {
        segment = null;
        add("image", "图片", "").image = img;
      }
      continue;
    }
    if (update.sessionUpdate === "plan") {
      const parsed = normalizeSteps(update.entries);
      if (parsed) steps = { turnId, seq, items: parsed };
      continue;
    }
    if (update.sessionUpdate === "usage_update") {
      if (
        pendingCompaction &&
        Number.isSafeInteger(update.used) &&
        update.used > 0
      ) {
        const formatted = formatCompaction({
          trigger: pendingCompaction.trigger,
          preTokens: pendingCompaction.preTokens,
          postTokens: update.used,
        });
        pendingCompaction.item.title = formatted.title;
        pendingCompaction.item.body = formatted.body;
        pendingCompaction = null;
      }
      continue;
    }
    if (payload.type === "compaction") {
      segment = null;
      const trigger = payload.trigger === "manual" ? "manual" : "auto";
      const preTokens = Number.isSafeInteger(payload.preTokens) ? payload.preTokens : 0;
      const postTokens = Number.isSafeInteger(payload.postTokens) ? payload.postTokens : 0;
      const { title, body } = formatCompaction({ trigger, preTokens, postTokens });
      const item = add("compaction", title, body);
      item.compactionSummary = typeof payload.summary === "string" ? payload.summary : "";
      item.timingScope = "recorded";
      pendingCompaction = postTokens > 0 ? null : { item, trigger, preTokens };
      continue;
    }
    if (update.sessionUpdate === "compaction_update") {
      segment = null;
      const trigger = update.trigger === "manual" ? "manual" : "auto";
      const preTokens = Number.isSafeInteger(update.preTokens) ? update.preTokens : 0;
      const postTokens = Number.isSafeInteger(update.postTokens) ? update.postTokens : 0;
      const { title, body } = formatCompaction({ trigger, preTokens, postTokens });
      if (update.status === "started" || update.status === "in_progress") {
        const item = add("compaction", title, "正在压缩较早的上下文…");
        item.compactionSummary = "";
        pendingCompaction = { item, trigger, preTokens, inProgress: true };
      } else if (pendingCompaction?.inProgress) {
        pendingCompaction.item.title = title;
        pendingCompaction.item.body = body;
        if (typeof update.summary === "string" && update.summary) {
          pendingCompaction.item.compactionSummary = update.summary;
        }
        pendingCompaction.inProgress = false;
        pendingCompaction = postTokens > 0 ? null : { ...pendingCompaction, trigger, preTokens };
      } else {
        const item = add("compaction", title, body);
        item.compactionSummary = typeof update.summary === "string" ? update.summary : "";
        item.timingScope = "recorded";
        pendingCompaction = postTokens > 0 ? null : { item, trigger, preTokens };
      }
      continue;
    }
    if (update.sessionUpdate === "compaction_summary_chunk" && pendingCompaction) {
      const chunk = update.content?.type === "text" ? update.content.text : update.text;
      if (typeof chunk === "string" && chunk) {
        pendingCompaction.item.compactionSummary =
          (pendingCompaction.item.compactionSummary || "") + chunk;
      }
      continue;
    }
    if (payload.type === "user") {
      segment = null;
      if (!payload.steer) steps = null;
      if (turn) {
        if (payload.steer) {
          turn.steerUsers++;
        } else {
          turn.hasUser = true;
          if (Number.isFinite(at) && (!Number.isFinite(turn.startMs) || at < turn.startMs)) {
            turn.startMs = at;
          }
        }
      }
      add(
        "user",
        "你",
        [
          payload.text,
          ...(payload.attachments || []).map((a) => a.path || a.name),
        ]
          .filter(Boolean)
          .join("\n"),
      );
    } else if (
      ["tool_call", "tool_call_update"].includes(update.sessionUpdate)
    ) {
      segment = null;
      if (turn) recordSpan(turn.toolSpans, update.toolCallId, at);
      const id = turnId + "/" + update.toolCallId;
      const tool = tools.get(id) || {
        item: add("tool", "工具调用", ""),
        seenImages: new Set(),
      };
      for (const [key, value] of Object.entries(update)) {
        if (value != null || !(key in tool)) tool[key] = value;
      }
      tools.set(id, tool);
      const parsedSteps = parseStepTool(tool);
      const parsedSubagent = parsedSteps ? null : parseInvokeSubagentTool(tool);
      const status = ["completed", "failed"].includes(tool.status)
        ? tool.status
        : activeTurn === turnId
          ? "running"
          : "interrupted";
      tool.item.status = status;
      if (parsedSteps) {
        steps = { turnId, seq, items: parsedSteps };
        const summary = summarizeSteps(parsedSteps);
        tool.item.title = `更新步骤（${summary.count}）`;
        tool.item.body = formatStepsBody(parsedSteps);
        tool.item.activity = {
          status,
          actions: [
            {
              kind: "tool",
              label: [`更新步骤 · ${summary.count}`, summary.current]
                .filter(Boolean)
                .join(" · "),
            },
          ],
        };
      } else if (parsedSubagent) {
        const label = parsedSubagent.role || parsedSubagent.typeName || "子 Agent";
        tool.item.title = `子 Agent · ${label}`;
        tool.item.body = [
          parsedSubagent.typeName ? `类型：${parsedSubagent.typeName}` : "",
          parsedSubagent.prompt || printable(tool.rawInput),
          toolContent(tool.content),
          printable(tool.rawOutput),
        ]
          .filter(Boolean)
          .join("\n");
        if (parsedSubagent.threadId) {
          tool.item.subagentThreadId = parsedSubagent.threadId;
        }
        tool.item.activity = {
          status,
          actions: [{ kind: "agent", label: `子 Agent · ${label}` }],
        };
      } else {
        tool.item.title = tool.title || tool.kind || "工具调用";
        tool.item.body = [
          printable(tool.rawInput),
          toolContent(tool.content),
          printable(tool.rawOutput),
        ]
          .filter(Boolean)
          .join("\n");
        tool.item.activity = {
          status,
          actions: [
            {
              kind: ["read", "edit", "search"].includes(tool.kind)
                ? tool.kind
                : "tool",
              label: tool.item.title,
            },
          ],
        };
      }
      let imgIdx = 0;
      for (const part of update.content || []) {
        const block = part?.type === "image" ? part : part?.content;
        const img = imageSource(block);
        if (!img) continue;
        const dedup = img.href || img.url;
        if (tool.seenImages.has(dedup)) continue;
        tool.seenImages.add(dedup);
        const item = add("image", "工具图片", "");
        item.key = `agy:${seq}:img:${imgIdx++}`;
        item.image = img;
      }
    } else if (payload.type === "question") {
      segment = null;
      if (turn) recordSpan(turn.questionSpans, payload.questionId, at);
      const { params, questionId, method } = payload;
      const permission = method === "session/request_permission";
      const fields = permission
        ? [
            {
              question: params.toolCall?.title || "允许执行此操作？",
              options: (params.options || []).map((o) => ({
                label: o.name,
                value: o.optionId,
              })),
            },
          ]
        : Object.entries(params.requestedSchema?.properties || {}).map(
            ([key, s]) => ({
              key,
              question: s.description || s.title || key,
              valueType: s.type,
              optional: !params.requestedSchema.required?.includes(key),
              options: (
                s.enum || (s.type === "boolean" ? [true, false] : [])
              ).map((v) => ({ label: String(v) })),
            }),
          );
      const item = add(
        "question",
        permission ? "权限请求" : "等待回答",
        params.message || fields.map((q) => q.question).join("\n"),
      );
      item.questionId = questionId;
      item.questionState = activeTurn === turnId ? "pending" : "cancelled";
      forms.set(questionId, item);
      if (activeTurn === turnId)
        questions.set(questionId, { questionId, turnId, questions: fields });
    } else if (payload.type === "answer") {
      if (turn) recordSpan(turn.questionSpans, payload.questionId, at);
      questions.delete(payload.questionId);
      const form = forms.get(payload.questionId);
      if (form)
        Object.assign(form, {
          title: "已回答",
          questionState: "answered",
          body: printable(payload.answers),
        });
    } else if (payload.type === "steer_ack") {
      if (turn) turn.steerAcks++;
    } else if (payload.type === "result") {
      if (turn) {
        turn.hasResult = true;
        turn.resultCount++;
        if (Number.isFinite(at) && (!Number.isFinite(turn.resultMs) || at >= turn.resultMs)) {
          turn.resultMs = at;
          turn.resultAt = createdAt;
        }
        const usage = payload.result?.usage;
        if (!usage || typeof usage !== "object") {
          turn.usageIncomplete = true;
        } else {
          const out = usage.outputTokens ?? 0;
          if (Number.isSafeInteger(out) && out >= 0) turn.outputTokens += out;
          else turn.usageIncomplete = true;
        }
      }
    } else if (payload.type === "finished") {
      if (turn) {
        turn.status = payload.status || (payload.error ? "failed" : "completed");
        if (Number.isFinite(at) && (!Number.isFinite(turn.finishedMs) || at >= turn.finishedMs)) {
          turn.finishedMs = at;
          turn.finishedAt = createdAt;
        }
      }
      if (payload.error || payload.status === "interrupted") {
        segment = null;
        add(
          payload.error ? "error" : "status",
          payload.error ? "本轮保存失败" : "已中断",
          payload.error || "本轮已中断。",
        );
      }
    }
  }
  for (const [turnId, turn] of turns) {
    if (turnId === activeTurn) continue;
    const endAt = turn.hasResult ? turn.resultAt : turn.finishedAt;
    const endMs = turn.hasResult ? turn.resultMs : turn.finishedMs;
    if (!endAt) continue;
    const last = trace.findLast(
      (item) => item.turnId === turnId && item.kind === "assistant" && item.body,
    );
    if (!last) continue;
    last.turnCompletedAt = endAt;
    last.turnForkable = turn.status !== "failed";
    if (turn.hasUser && Number.isFinite(turn.startMs) && Number.isFinite(endMs) && endMs >= turn.startMs) {
      last.turnElapsedMs = endMs - turn.startMs;
      const expectedResults = 1 + Math.max(turn.steerUsers, turn.steerAcks);
      const complete = turn.hasResult && !turn.usageIncomplete && turn.resultCount >= expectedResults;
      if (complete && turn.outputTokens > 0 && endMs > turn.startMs) {
        const active = activeMillis(turn.startMs, endMs, [
          ...turn.toolSpans.values(),
          ...turn.questionSpans.values(),
        ]);
        if (active > 0) {
          last.turnOutputRate = { outputTokens: turn.outputTokens, activeMs: active };
        }
      }
    }
  }
  return { trace, questions, steps };
}
