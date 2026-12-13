import { MiraSocket } from "./mira-socket.js";
import { accountQuery } from "./codex-accounts.js";

const TITLE_MAX_CHARS = 36;
const TITLE_PROMPT_MAX_BYTES = 960;
const TITLE_RESPONSE_MAX_BYTES = 8 * 1024;
const encoder = new TextEncoder();
const byteLength = text => encoder.encode(text).length;

const titleInstructions = "Generate a concise, single-line task title of at most 36 characters and under five words where possible. Start with an imperative verb. Capitalize only the first word unless the user's language, proper nouns, acronyms, or code terms require otherwise. Preserve ticket references exactly. Write in the user's language. Do not use quotes, markdown, or trailing punctuation in the title itself. Do not answer the request.";

function truncateToBytes(text, maxBytes) {
  if (maxBytes <= 0) return "";
  if (byteLength(text) <= maxBytes) return text;
  let used = 0, result = "";
  for (const character of text) {
    const size = byteLength(character);
    if (used + size > maxBytes) break;
    used += size;
    result += character;
  }
  return result;
}

function escapeXml(text) {
  return text.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
}

function conversationPrompt(messages, maxBytes) {
  const items = messages.slice(-8).map(item => ({ role: item.kind, text: escapeXml(item.body.trim()) }));
  const open = "<conversation>\n", close = "\n</conversation>";
  const markup = byteLength(open + close) + items.length - 1 +
    items.reduce((sum, item) => sum + byteLength(`<message role="${item.role}"></message>`), 0);
  const content = items.reduce((sum, item) => sum + byteLength(item.text), 0);
  const shouldTruncate = content > maxBytes - markup;
  const messageBytes = Math.max(0, Math.floor((maxBytes - markup) / items.length));
  const rendered = items.map(item => {
    let text = item.text;
    if (shouldTruncate && byteLength(text) > messageBytes) {
      text = truncateToBytes(text, messageBytes);
      const entityStart = text.lastIndexOf("&");
      if (entityStart >= 0 && !text.slice(entityStart).includes(";")) text = text.slice(0, entityStart);
    }
    return `<message role="${item.role}">${text}</message>`;
  });
  return open + rendered.join("\n") + close;
}

export function titleMessages(trace) {
  return trace.filter(item => ["user", "assistant"].includes(item.kind) &&
    item.phase !== "commentary" && typeof item.body === "string" && item.body.trim()).slice(-8);
}

export function titlePrompt(trace, { automatic = false } = {}) {
  const messages = titleMessages(trace);
  if (!messages.length) throw new Error("此对话还没有可用于生成标题的消息。");
  if (automatic) {
    const prefix = `${titleInstructions}\n\nUser prompt:\n`;
    return prefix + truncateToBytes(messages[0].body.trim(), TITLE_PROMPT_MAX_BYTES - byteLength(prefix));
  }
  const prefix = `${titleInstructions}\nPrioritize the current task and latest substantive user request.\n\nRecent conversation messages:\n`;
  return prefix + conversationPrompt(messages, TITLE_PROMPT_MAX_BYTES - byteLength(prefix));
}

export function titleConfig(effective) {
  const config = {};
  // Keep the same isolation as the interactive CLI's temporary structured requests.
  for (const feature of ["apps", "code_mode", "code_mode_only", "context_management", "current_time_reminder",
    "deferred_executor", "enable_fanout", "goals", "hooks", "image_generation", "memories", "multi_agent",
    "multi_agent_v2", "plugins", "request_permissions_tool", "shell_snapshot", "shell_tool",
    "standalone_web_search", "token_budget", "tool_suggest", "unified_exec", "view_image"]) config[`features.${feature}`] = false;
  Object.assign(config, {
    "cloud.skills.enabled": false, "skills.include_instructions": false,
    "token_budget.use_history_notes_extension": false, "tools.experimental_request_user_input.enabled": false,
    "tools.update_plan.enabled": false, web_search: "disabled",
    mcp_servers: Object.fromEntries(Object.keys(effective.mcp_servers ?? {}).map(name => [name, { enabled: false }])),
  });
  return config;
}

export function parseGeneratedTitle(text) {
  if (typeof text !== "string" || byteLength(text) > TITLE_RESPONSE_MAX_BYTES) throw new Error("生成的标题格式无效，请重试。");
  if (!text.trimStart().startsWith("{")) throw new Error("生成的标题格式无效，请重试。");
  let result;
  try { result = JSON.parse(text); } catch { throw new Error("生成的标题格式无效，请重试。"); }
  if (!result || typeof result.title !== "string" || Object.keys(result).length !== 1) throw new Error("生成的标题格式无效，请重试。");
  const title = result.title.trim()
    .replace(/^["'`“”‘’]+|["'`“”‘’]+$/gu, "")
    .split(/\s+/u).join(" ")
    .replace(/[.?!]+$/u, "")
    .trim();
  if (!title || /[\u0000-\u001f\u007f]/u.test(title)) throw new Error("生成的标题为空或包含无效字符，请重试。");
  return [...title].slice(0, TITLE_MAX_CHARS).join("");
}

export async function generateThreadTitle({ node, cwd, prompt, signal, timeoutMs = 30_000 }) {
  if (node.status !== "online" || node.reportedAppServer?.status !== "running") {
    throw new Error("请先连接并启动此对话的运行节点，再重新生成标题。");
  }
  const scheme = location.protocol === "https:" ? "wss:" : "ws:";
  const socket = new MiraSocket(`${scheme}//${location.host}/v1/nodes/${node.nodeId}/app-server?storeId=personal${accountQuery(node.nodeAccountId)}`, ["mira-client-v1"]);
  const pending = new Map();
  let nextId = 0, threadId, turnId, responseText, finished = false, failure, cleaningUp = false;
  let rejectTurn, resolveTurn, rejectOpen;
  const turn = new Promise((resolve, reject) => { resolveTurn = resolve; rejectTurn = reject; });
  // Notifications can finish before turn/start's response, and connection failures can precede a turn.
  void turn.catch(() => {});
  const fail = error => {
    failure ??= error;
    rejectOpen?.(failure);
    for (const request of pending.values()) request.reject(failure);
    rejectTurn(failure);
  };
  const call = (method, params, timeout = 30_000) => new Promise((resolve, reject) => {
    if (failure && !cleaningUp) { reject(failure); return; }
    if (socket.readyState !== WebSocket.OPEN) { reject(failure ?? new Error("标题生成连接已断开，请重试。")); return; }
    const id = ++nextId;
    const settle = (callback, value) => { clearTimeout(timer); pending.delete(id); callback(value); };
    const timer = setTimeout(() => settle(reject, new Error("标题生成请求超时，请重试。")), timeout);
    pending.set(id, { resolve: value => settle(resolve, value), reject: error => settle(reject, error) });
    socket.send(JSON.stringify({ id, method, params }));
  });
  const abort = () => fail(signal.reason ?? new DOMException("已取消生成标题", "AbortError"));
  const deadline = setTimeout(() => fail(new Error("生成标题超时，原标题已保留，请重试。")), timeoutMs);
  socket.addEventListener("message", event => {
    let message;
    try { message = JSON.parse(event.data); } catch { return; }
    if (message.id !== undefined && (Object.hasOwn(message, "result") || Object.hasOwn(message, "error"))) {
      const request = pending.get(message.id);
      if (request) message.error ? request.reject(new Error(message.error.message || "生成标题失败")) : request.resolve(message.result);
      return;
    }
    if (message.id !== undefined) {
      socket.send(JSON.stringify({ id: message.id, error: { code: -32601, message: "Title generation does not allow tool or approval requests" } }));
      fail(new Error("标题生成请求了额外操作，已停止并保留原标题。"));
      return;
    }
    const params = message.params ?? {};
    if (!threadId || params.threadId !== threadId) return;
    if (message.method === "turn/started") turnId ??= params.turn?.id;
    if (message.method === "item/completed" && params.item?.type === "agentMessage") {
      if (typeof params.item.text !== "string" || byteLength(params.item.text) > TITLE_RESPONSE_MAX_BYTES) { fail(new Error("生成的标题过长，请重试。")); return; }
      responseText = params.item.text;
    }
    if (message.method === "turn/completed") {
      turnId ??= params.turn?.id;
      finished = true;
      if (params.turn?.status !== "completed") fail(new Error(params.turn?.error?.message || "生成标题失败，原标题已保留。"));
      else resolveTurn(responseText);
    }
    if (message.method === "error" && params.willRetry !== true) fail(new Error(params.error?.message || "生成标题失败，原标题已保留。"));
  });
  socket.addEventListener("close", () => fail(new Error("标题生成连接已断开，请重试。")));
  socket.addEventListener("error", () => fail(new Error("无法连接标题生成服务，请重试。")));
  signal?.addEventListener("abort", abort, { once: true });
  try {
    await new Promise((resolve, reject) => {
      rejectOpen = reject;
      socket.addEventListener("open", resolve, { once: true });
      if (signal?.aborted) abort();
    });
    await call("initialize", { clientInfo: { name: "mira_web_title", version: "1" }, capabilities: { experimentalApi: true, requiredHumanApproval: true } });
    socket.send(JSON.stringify({ method: "initialized" }));
    const { config } = await call("config/read", { includeLayers: false, ...(cwd ? { cwd } : {}) });
    if (!config || typeof config !== "object") throw new Error("无法读取运行节点配置，原标题已保留。");
    const account = await call("account/read", { refreshToken: false });
    const catalog = await call("model/list", { includeHidden: true });
    const smallModel = (config.model_provider ?? "openai") === "openai" && account.account?.type === "chatgpt" &&
      catalog.data?.find(model => model.model === "gpt-5.6-luna");
    const model = smallModel?.model || config.model || catalog.data?.find(model => model.isDefault)?.model;
    const started = await call("thread/start", {
      ephemeral: true, dynamicTools: [], approvalPolicy: "never", permissions: ":read-only",
      threadSource: "thread_title",
      ...(cwd ? { cwd } : {}), ...(model ? { model } : {}),
      ...(config.model_provider ? { modelProvider: config.model_provider } : {}),
      config: titleConfig(config), runtimeWorkspaceRoots: [], selectedCapabilityRoots: [], environments: [],
    });
    threadId = started.thread?.id;
    if (!threadId || started.thread.ephemeral !== true || started.sandbox?.type !== "readOnly") {
      throw new Error("运行节点未提供隔离的临时会话，请更新 Codex 后重试。");
    }
    if (failure) throw failure;
    const result = await call("turn/start", {
      threadId, input: [{ type: "text", text: prompt }], permissions: ":read-only", runtimeWorkspaceRoots: [],
      ...(smallModel ? { effort: "low" } : {}),
      outputSchema: { type: "object", properties: { title: { type: "string", minLength: 1, maxLength: TITLE_MAX_CHARS } }, required: ["title"], additionalProperties: false },
    });
    turnId ??= result.turn?.id;
    return parseGeneratedTitle(await turn);
  } finally {
    cleaningUp = true;
    clearTimeout(deadline);
    signal?.removeEventListener("abort", abort);
    if (threadId && socket.readyState === WebSocket.OPEN) {
      if (turnId && !finished) await call("turn/interrupt", { threadId, turnId }, 2000).catch(() => {});
      await call("thread/unsubscribe", { threadId }, 2000).catch(() => {});
    }
    socket.close();
  }
}
