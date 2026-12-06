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

function toolContent(parts) {
  return (parts || [])
    .map((part) => {
      if (part.type === "diff")
        return [part.path, "---", part.oldText, "+++", part.newText].join("\n");
      if (part.content?.type === "image") return "";
      return part.content?.text || printable(part);
    })
    .join("\n");
}

export function antigravityTrace(rows, { activeTurn, source }) {
  const trace = [],
    questions = new Map(),
    tools = new Map(),
    forms = new Map();
  let segment,
    steps = null;
  for (const { seq, turnId, payload, createdAt } of rows) {
    if (!payload || typeof payload !== "object") continue;
    const update = payload.update || {};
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
      if (content.type === "text") {
        if (segment?.turnId !== turnId || segment.kind !== kind)
          segment = add(
            kind,
            kind === "assistant" ? "Antigravity" : "思考",
            "",
          );
        segment.body += content.text;
      } else if (
        content.type === "image" &&
        /^image\/(png|jpeg|webp|gif)$/.test(content.mimeType)
      ) {
        segment = null;
        add("image", "图片", "").image = {
          url: `data:${content.mimeType};base64,${content.data}`,
        };
      }
      continue;
    }
    if (update.sessionUpdate === "plan") {
      const parsed = normalizeSteps(update.entries);
      if (parsed) steps = { turnId, seq, items: parsed };
      continue;
    }
    if (payload.type === "user") {
      segment = null;
      if (!payload.steer) steps = null;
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
      const id = turnId + "/" + update.toolCallId;
      const tool = tools.get(id) || { item: add("tool", "工具调用", "") };
      for (const [key, value] of Object.entries(update)) {
        if (value != null || !(key in tool)) tool[key] = value;
      }
      tools.set(id, tool);
      const parsedSteps = parseStepTool(tool);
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
      for (const part of update.content || []) {
        const block = part.content;
        if (
          block?.type === "image" &&
          /^image\/(png|jpeg|webp|gif)$/.test(block.mimeType)
        ) {
          const item = add("image", "工具图片", "");
          item.key += ":" + trace.length;
          item.image = { url: `data:${block.mimeType};base64,${block.data}` };
        }
      }
    } else if (payload.type === "question") {
      segment = null;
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
      questions.delete(payload.questionId);
      const form = forms.get(payload.questionId);
      if (form)
        Object.assign(form, {
          title: "已回答",
          questionState: "answered",
          body: printable(payload.answers),
        });
    } else if (
      payload.type === "finished" &&
      (payload.error || payload.status === "interrupted")
    ) {
      segment = null;
      add(
        payload.error ? "error" : "status",
        payload.error ? "本轮保存失败" : "已中断",
        payload.error || "本轮已中断。",
      );
    }
  }
  return { trace, questions, steps };
}
