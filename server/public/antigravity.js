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
  let segment;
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
    if (payload.type === "user") {
      segment = null;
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
      Object.assign(tool, update);
      tools.set(id, tool);
      tool.item.title = tool.title || tool.kind || "工具调用";
      tool.item.body = [
        printable(tool.rawInput),
        toolContent(tool.content),
        printable(tool.rawOutput),
      ]
        .filter(Boolean)
        .join("\n");
      const status = ["completed", "failed"].includes(tool.status)
        ? tool.status
        : activeTurn === turnId
          ? "running"
          : "interrupted";
      tool.item.status = status;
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
  return { trace, questions };
}
