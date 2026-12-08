import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import {
  mkdir,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { createInterface } from "node:readline";
import { createCompactionReader } from "./compaction.mjs";
import { googleLogin } from "./google-login.mjs";
import { createMediaReader, hasImageContent } from "./media.mjs";
import { readPlanUsage } from "./usage.mjs";
import {
  restoreCheckpoint,
  saveCheckpoint,
  storage,
  writeCacheMeta,
} from "./storage.mjs";

const controls = createInterface({ input: process.stdin, crlfDelay: Infinity })[
  Symbol.asyncIterator
]();
const emit = (v) => process.stdout.write(JSON.stringify(v) + "\n");
const first = await controls.next();
if (first.done) process.exit(1);
const spec = JSON.parse(first.value);
const store = spec.action === "start" ? storage(spec) : null;
const home = path.join(spec.dir, "home");
const google = spec.config.authType === "google";
let login;
const native = path.join(home, ".gemini", "antigravity-cli");
const cwd =
  spec.action === "title" ? path.join(spec.dir, "empty") : spec.cwd || spec.dir;
const titleMode = spec.action === "title";
const answers = new Map(),
  steers = new Map(),
  extraPrompts = new Set();
let child,
  childExit,
  outputDone,
  sessionId,
  activeModel = "",
  mediaReader,
  compactionReader,
  lastUsedTokens = 0,
  manualCompactPending = 0,
  titleText = "",
  recording = false,
  finished = false,
  stopping = false;
let eventQueue = Promise.resolve(),
  queuedBytes = 0,
  failed,
  primaryPrompt;
const pending = new Map();
let nextId = 0;
const reply = (id, result) => send({ id, result });
function send(v) {
  if (!child?.stdin.writable) throw new Error("Antigravity ACP closed");
  child.stdin.write(JSON.stringify({ jsonrpc: "2.0", ...v }) + "\n");
}
function rpc(method, params, timeout = 30_000) {
  return new Promise((resolve, reject) => {
    const id = ++nextId;
    let timer;
    const done = (fn, value) => {
      clearTimeout(timer);
      pending.delete(id);
      fn(value);
    };
    pending.set(id, {
      yes: (v) => done(resolve, v),
      no: (e) => done(reject, e),
    });
    if (timeout)
      timer = setTimeout(
        () => done(reject, new Error("ACP timed out: " + method)),
        timeout,
      );
    try {
      send({ id, method, params });
    } catch (e) {
      done(reject, e);
    }
  });
}
function abort(e) {
  failed ??= e;
  for (const call of pending.values()) call.no(failed);
  child?.kill();
}
function event(v, id) {
  const bytes = Buffer.byteLength(JSON.stringify(v));
  queuedBytes += bytes;
  if (queuedBytes > 72 * 1024 * 1024) {
    abort(new Error("Antigravity event queue exceeded its limit"));
    return Promise.reject(failed);
  }
  eventQueue = eventQueue
    .then(() => store.event(v, id))
    .finally(() => {
      queuedBytes -= bytes;
    });
  eventQueue.catch(abort);
  return eventQueue;
}
function emitCompactions(preTokensFallback) {
  if (!compactionReader || !recording) return;
  for (const c of compactionReader.poll()) {
    const preTokens = preTokensFallback > 0 ? preTokensFallback : c.inputTokens;
    const trigger = manualCompactPending > 0 ? (manualCompactPending--, "manual") : "auto";
    void event({
      type: "compaction",
      stepIdx: c.stepIdx,
      trigger,
      ...(preTokens > 0 ? { preTokens } : {}),
      ...(c.summary ? { summary: c.summary } : {}),
    }).catch(abort);
  }
}
function receive(m) {
  if (!m.method) {
    const p = pending.get(m.id);
    if (p)
      m.error
        ? p.no(new Error("ACP: " + String(m.error.message).slice(0, 450)))
        : p.yes(m.result);
    return;
  }
  if (m.method === "session/update") {
    const update = m.params?.update;
    if (titleMode) {
      if (recording && m.params?.sessionId === sessionId) {
        if (
          update?.sessionUpdate === "agent_message_chunk" &&
          update.content?.type === "text"
        ) {
          titleText += update.content.text;
          if (titleText.length > 8192) {
            if (sessionId) send({ method: "session/cancel", params: { sessionId } });
            abort(new Error("Generated title is too long"));
          }
        } else if (update?.sessionUpdate === "tool_call") {
          if (sessionId) send({ method: "session/cancel", params: { sessionId } });
          abort(new Error("Title generation does not allow tool or approval requests"));
        }
      }
      return;
    }
    if (
      !recording &&
      m.params?.sessionId === sessionId &&
      update?.sessionUpdate === "usage_update" &&
      Number.isSafeInteger(update.used) &&
      update.used > 0
    ) {
      lastUsedTokens = update.used;
      return;
    }
    if (recording && m.params?.sessionId === sessionId) {
      let params = m.params;
      if (update?.sessionUpdate === "usage_update") {
        const priorUsed = lastUsedTokens;
        void event({ type: "acp", ...params }).catch(abort);
        emitCompactions(priorUsed);
        if (Number.isSafeInteger(update.used) && update.used > 0)
          lastUsedTokens = update.used;
        return;
      }
      if (
        update?.sessionUpdate === "agent_message_chunk" ||
        update?.sessionUpdate === "agent_thought_chunk" ||
        update?.sessionUpdate === "tool_call" ||
        update?.sessionUpdate === "tool_call_update"
      ) {
        emitCompactions(lastUsedTokens);
      }
      if (update?.sessionUpdate === "config_option_update") {
        const opts = update.configOptions || [];
        const modelOpt = opts.find(
          (o) => o?.category === "model" || o?.id === "model",
        );
        if (modelOpt?.currentValue) activeModel = modelOpt.currentValue;
      } else if (
        update?.sessionUpdate === "tool_call_update" &&
        (update.status === "completed" || update.status === "failed") &&
        update.toolCallId &&
        !hasImageContent(update.content) &&
        mediaReader
      ) {
        const media = mediaReader.forToolCall(update.toolCallId);
        if (media.length) {
          params = {
            ...params,
            update: {
              ...update,
              content: [...(update.content || []), ...media],
            },
          };
        }
      }
      void event({ type: "acp", ...params }).catch(abort);
    }
    return;
  }
  if (m.id == null) return;
  if (titleMode && (m.method === "session/request_permission" || m.method === "elicitation/create")) {
    reply(
      m.id,
      m.method === "session/request_permission"
        ? { outcome: { outcome: "cancelled" } }
        : { action: "cancel" },
    );
    if (sessionId) send({ method: "session/cancel", params: { sessionId } });
    abort(new Error("Title generation does not allow tool or approval requests"));
    return;
  }
  if (recording && m.method === "session/request_permission") {
    const options = m.params?.options || [];
    const option = options.find((o) => o.kind === "allow_once") ||
      options.find((o) => o.kind === "allow_always");
    if (!option) {
      reply(m.id, { outcome: { outcome: "cancelled" } });
      abort(new Error("Antigravity permission request has no allow option"));
      return;
    }
    const result = { outcome: { outcome: "selected", optionId: option.optionId } };
    // Tool execution is authorized by the managed runtime. Keep the raw
    // request and decision durable before letting the native tool proceed.
    void event({ type: "permission", method: m.method, params: m.params, result })
      .then(() => reply(m.id, stopping ? { outcome: { outcome: "cancelled" } } : result))
      .catch(abort);
    return;
  }
  if (recording && m.method === "elicitation/create") {
    const key = randomUUID();
    answers.set(key, { id: m.id, method: m.method, params: m.params });
    void event({
      type: "question",
      questionId: key,
      method: m.method,
      params: m.params,
    });
    return;
  }
  send({
    id: m.id,
    error: { code: -32601, message: "Unsupported client operation" },
  });
}
async function consume() {
  let chunks = [],
    size = 0;
  for await (const data of child.stdout) {
    let at = 0;
    while (at < data.length) {
      const end = data.indexOf(10, at),
        piece = data.subarray(at, end < 0 ? data.length : end);
      chunks.push(piece);
      size += piece.length;
      if (size > 64 * 1024 * 1024) throw new Error("Oversized ACP message");
      if (end < 0) break;
      if (size)
        receive(JSON.parse(Buffer.concat(chunks, size).toString("utf8")));
      chunks = [];
      size = 0;
      at = end + 1;
    }
    if (queuedBytes > 6 * 1024 * 1024) await eventQueue;
  }
}
function attachmentText(b) {
  const paths = (b.attachments || [])
    .map((a) => a.path || a.absolutePath)
    .filter((v) => typeof v === "string");
  return [b.text, ...paths].filter(Boolean).join("\n");
}
function prompt(b) {
  const text = attachmentText(b);
  if (/^\/compact(?:\s|$)/i.test(text.trim())) manualCompactPending++;
  return rpc(
    "session/prompt",
    { sessionId, prompt: [{ type: "text", text }] },
    0,
  );
}
async function control(v) {
  if (v.control === "interrupt") {
    stopping = true;
    if (sessionId && !finished)
      send({ method: "session/cancel", params: { sessionId } });
    for (const [key, request] of answers) {
      reply(
        request.id,
        request.method === "session/request_permission"
          ? { outcome: { outcome: "cancelled" } }
          : { action: "cancel" },
      );
      answers.delete(key);
    }
    if (child && !finished) {
      const timer = setTimeout(() => {
        if (!finished)
          abort(new Error("Antigravity did not acknowledge cancellation"));
      }, 8000);
      timer.unref();
    }
    return { accepted: true };
  }
  if (!recording || finished || stopping)
    throw new Error("Antigravity turn is not accepting input");
  if (v.control === "answer") {
    const q = answers.get(v.questionId);
    if (!q) throw new Error("Question is no longer pending");
    const data = v.answers || {};
    let result;
    if (q.method === "session/request_permission") {
      const value = Object.values(data)[0],
        chosen = Array.isArray(value) ? value[0] : value;
      const option = q.params.options.find(
        (o) => o.optionId === chosen || o.name === chosen,
      );
      if (!option) throw new Error("Choose one of the permission options");
      result = { outcome: { outcome: "selected", optionId: option.optionId } };
    } else {
      result = { action: "accept", content: data };
    }
    answers.delete(v.questionId);
    await event(
      { type: "answer", questionId: v.questionId, answers: data },
      v.questionId,
    );
    reply(q.id, result);
    return { accepted: true };
  }
  if (v.control === "steer") {
    if (!v.requestId || !v.text) throw new Error("Invalid additional input");
    const signature = JSON.stringify([v.text, v.attachments || []]);
    const prior = steers.get(v.requestId);
    if (prior) {
      if (prior.signature !== signature)
        throw new Error("Additional input ID conflict");
      return prior.acceptance;
    }
    // Register this operation before the first await. A finishing primary
    // prompt must drain it before freezing the native session.
    let acknowledge, reject;
    const acceptance = new Promise((yes, no) => {
      acknowledge = yes;
      reject = no;
    });
    steers.set(v.requestId, { signature, acceptance });
    const delivery = (async () => {
      await event(
        { type: "user", text: v.text, attachments: v.attachments, steer: true },
        v.requestId,
      );
      const response = prompt(v);
      response.catch(abort);
      await event({ type: "steer_ack", requestId: v.requestId });
      acknowledge({ accepted: true, turnId: spec.turn });
      const steerResult = await response;
      if (steerResult) {
        await event({
          type: "result",
          steer: true,
          requestId: v.requestId,
          result: steerResult,
          ...(activeModel ? { model: activeModel } : {}),
        });
      }
    })();
    extraPrompts.add(delivery);
    delivery
      .catch((e) => {
        reject(e);
        abort(e);
      })
      .finally(() => extraPrompts.delete(delivery));
    return acceptance;
  }
  throw new Error("Unknown Antigravity control");
}
async function watchControls() {
  for await (const line of controls) {
    const b = JSON.parse(line);
    void control(b).then(
      (v) => {
        if (b.id) emit({ id: b.id, ...v });
      },
      (e) => {
        if (b.id) emit({ id: b.id, error: e.message });
      },
    );
  }
  if (!finished) abort(new Error("Mira worker control disconnected"));
}
async function stopChild() {
  if (!child || child.exitCode !== null) return;
  child.stdin.end();
  let timer = setTimeout(() => child.kill(), 4500);
  timer.unref();
  let force = setTimeout(() => child.kill("SIGKILL"), 7000);
  force.unref();
  try {
    await childExit;
  } finally {
    clearTimeout(timer);
    clearTimeout(force);
  }
}
const scalars = (opt) => (opt?.options || []).flatMap((o) => o.options || [o]);
function pickTitleModel(session, modelOpt, requested) {
  const values = (
    modelOpt ? scalars(modelOpt).map((o) => o.value) : (session.models?.availableModels || []).map((m) => m.modelId)
  ).filter((v) => typeof v === "string" && v);
  if (requested) {
    if (!values.length || values.includes(requested)) return requested;
    const stripped = requested.replace(/-(low|medium|high|xhigh|max)$/i, "");
    if (values.includes(stripped)) return stripped;
    return requested;
  }
  const preferred = [
    (v) => /flash-lite/i.test(v),
    (v) => /^gemini-2\.5-flash$/i.test(v),
    (v) => /^gemini-3\.6-flash/i.test(v),
    (v) => /^gemini-3\.7-flash/i.test(v),
    (v) => /^gemini-3\.8-flash/i.test(v),
    (v) => /flash/i.test(v),
  ];
  for (const match of preferred) {
    const found = values.find(match);
    if (found) return found;
  }
  return "";
}
async function run() {
  await mkdir(native, { recursive: true, mode: 0o700 });
  if (titleMode) await mkdir(cwd, { recursive: true, mode: 0o700 });
  if (google) login = googleLogin(spec.profile, native);
  else await rm(path.join(native, "antigravity-oauth-token"), { force: true }).catch(() => {});
  const settings = { trustedWorkspaces: [cwd] };
  if (spec.config.authType === "api_key") settings.modelProvider = "gemini";
  if (titleMode) {
    settings.permissions = {
      deny: [
        "command(*)",
        "read_file(*)",
        "write_file(*)",
        "read_url(*)",
        "execute_url(*)",
        "download_url(*)",
        "mcp(*)",
      ],
    };
  }
  await writeFile(
    path.join(native, "settings.json"),
    JSON.stringify(settings),
    { mode: 0o600 },
  );
  await writeFile(
    path.join(home, ".gemini", "GEMINI.md"),
    titleMode
      ? "You write short conversation titles. Reply with ONLY the requested JSON object and nothing else. Do not call any tools or read any files.\n"
      : spec.instructions || "",
    { mode: 0o600 },
  );
  const env = { ...process.env };
  for (const k of Object.keys(env))
    if (
      /^(MIRA_|GOOGLE_|GEMINI_|CLOUDSDK_|ANTIGRAVITY_|AGY_|OPENAI_API_KEY$|ANTHROPIC_API_KEY$)/i.test(
        k,
      )
    )
      delete env[k];
  Object.assign(env, {
    // `agy usage` can update the shared binary. AGY requires the literal "true".
    AGY_CLI_DISABLE_AUTO_UPDATE: "true",
    AGY_CLI_FORCE_FILE_TOKEN_STORAGE: "1",
    HOME: home,
    USERPROFILE: home,
    APPDATA: path.join(home, "config"),
    LOCALAPPDATA: path.join(home, "local"),
    XDG_CONFIG_HOME: path.join(home, "config"),
    XDG_DATA_HOME: path.join(home, "data"),
    XDG_CACHE_HOME: path.join(home, "cache"),
  });
  if (spec.config.authType === "api_key") {
    env.GEMINI_API_KEY = spec.config.apiKey;
    if (spec.config.baseUrl) env.GOOGLE_GEMINI_BASE_URL = spec.config.baseUrl;
  }
  const readUsage = () => readPlanUsage(spec.binary, env, cwd);
  // A temporary quota endpoint failure must not prevent ACP from using
  // its native authentication flow when starting a conversation.
  const refreshed = await login?.refreshExpired(spec.action === "usage" ? readUsage : () => readUsage().catch(() => undefined));
  if (spec.action === "usage") {
    const usage = refreshed ?? await readUsage();
    login.sync();
    emit({ kind: "usage", ...usage });
    return;
  }
  if (stopping) throw new Error("Turn cancelled before sampling");
  const version = "1.5.25",
    base = store
      ? await restoreCheckpoint(store, native, version, {
          cacheDir: spec.dir,
          cacheEnabled: Boolean(spec.cacheEnabled),
        })
      : null;
  child = spawn(spec.binary, ["acp", "--disable-telemetry"], {
    cwd,
    env,
    windowsHide: true,
    stdio: ["pipe", "pipe", "ignore"],
  });
  childExit = new Promise((resolve) => {
    child.once("error", (e) => {
      abort(e);
      resolve();
    });
    child.once("close", () => {
      for (const p of pending.values())
        p.no(new Error("Antigravity ACP exited"));
      resolve();
    });
  });
  child.stdin.on("error", () => {});
  outputDone = consume().catch(abort);
  const handshake = await rpc("initialize", {
    protocolVersion: 1,
    clientCapabilities: { elicitation: { form: {} } },
    clientInfo: { name: "Mira", version: "1" },
  });
  if (
    handshake.protocolVersion !== 1 ||
    handshake.agentInfo?.version !== version
  )
    throw new Error("Incompatible Antigravity ACP runtime");
  if (spec.config.authType === "api_key")
    await rpc("authenticate", { methodId: "gemini-api-key" });
  const params = { cwd, mcpServers: [] };
  const session = base
    ? await rpc(base.fork ? "session/fork" : "session/load", {
        ...params,
        sessionId: base.nativeId,
      })
    : await rpc("session/new", params);
  sessionId = session.sessionId || (base?.fork ? "" : base?.nativeId);
  if (!sessionId || (base && !base.fork && sessionId !== base.nativeId))
    throw new Error("Unexpected native Antigravity session ID");
  const opts = session.configOptions || [];
  const modelOpt = opts.find((o) => o.category === "model" || o.id === "model");
  const effortOpt = opts.find(
    (o) =>
      o.category === "thought_level" || /effort|thinking|thought/i.test(o.id),
  );
  if (titleMode) {
    const chosen = pickTitleModel(session, modelOpt, spec.model || "");
    const current = session.models?.currentModelId || modelOpt?.currentValue || "";
    if (chosen && chosen !== current) {
      const setModel = modelOpt
        ? rpc("session/set_config_option", { sessionId, configId: modelOpt.id, value: chosen })
        : rpc("session/set_model", { sessionId, modelId: chosen });
      if (spec.model) await setModel;
      else await setModel.catch(() => {});
    }
    if (effortOpt && scalars(effortOpt).some((x) => x.value === "low")) {
      await rpc("session/set_config_option", {
        sessionId,
        configId: effortOpt.id,
        value: "low",
      }).catch(() => {});
    }
    recording = true;
    await rpc(
      "session/prompt",
      { sessionId, prompt: [{ type: "text", text: spec.prompt }] },
      0,
    );
    finished = true;
    await stopChild();
    await outputDone;
    if (failed) throw failed;
    login?.sync();
    emit({ kind: "title", text: titleText.slice(0, 8192) });
    return;
  }
  if (!store) {
    const models = (session.models?.availableModels || scalars(modelOpt)).map(
      (m) => ({
        id: m.modelId || m.value,
        displayName: m.name || m.modelId,
        supportedEffortLevels: scalars(effortOpt).map((x) => x.value),
      }),
    );
    emit({
      kind: "description",
      models,
      defaultModel: session.models?.currentModelId || modelOpt?.currentValue,
    });
    return;
  }
  const model = spec.model || spec.config.model;
  activeModel = session.models?.currentModelId || modelOpt?.currentValue || "";
  if (
    model &&
    model !== (session.models?.currentModelId || modelOpt?.currentValue)
  ) {
    if (modelOpt)
      await rpc("session/set_config_option", {
        sessionId,
        configId: modelOpt.id,
        value: model,
      });
    else await rpc("session/set_model", { sessionId, modelId: model });
    activeModel = model;
  }
  if (!activeModel && model) activeModel = model;
  if (spec.effort && effortOpt)
    await rpc("session/set_config_option", {
      sessionId,
      configId: effortOpt.id,
      value: spec.effort,
    });
  mediaReader = createMediaReader(native, sessionId);
  compactionReader = createCompactionReader(native, sessionId);
  const primed = compactionReader.prime();
  if (primed.lastTokens > 0 && !lastUsedTokens) lastUsedTokens = primed.lastTokens;
  recording = true;
  if (stopping) throw new Error("Turn cancelled before sampling");
  primaryPrompt = await prompt(spec);
  while (extraPrompts.size) await Promise.all([...extraPrompts]);
  emitCompactions(lastUsedTokens);
  finished = true;
  await eventQueue;
  if (failed) throw failed;
  await event({
    type: "result",
    result: primaryPrompt,
    ...(activeModel ? { model: activeModel } : {}),
  });
  await stopChild();
  await outputDone;
  await eventQueue;
  if (failed) throw failed;
  login?.sync();
  if (base?.fork && base.nativeId && base.nativeId !== sessionId) {
    for (const rel of [
      `conversations/${base.nativeId}.db`,
      `conversations/${base.nativeId}.db-wal`,
      `conversations/${base.nativeId}.db-shm`,
      `annotations/${base.nativeId}.pbtxt`,
      `brain/${base.nativeId}`,
    ]) {
      await rm(path.join(native, ...rel.split("/")), {
        recursive: true,
        force: true,
      });
    }
  }
  const checkpoint = await saveCheckpoint(
    store,
    native,
    spec.dir,
    sessionId,
    version,
    stopping || primaryPrompt.stopReason === "cancelled",
    base,
  );
  await store.finish(checkpoint);
  if (spec.cacheEnabled && spec.dir && spec.turn) {
    await writeCacheMeta(spec.dir, {
      version: 1,
      sessionId: spec.session || "",
      turnId: spec.turn,
      nativeId: sessionId,
      runtimeVersion: version,
      format: checkpoint.format,
      manifestHash: checkpoint.hash,
      contentSha256: checkpoint.contentSha256,
      updatedAt: new Date().toISOString(),
    }).catch(() => {});
  }
}
watchControls().catch(abort);
try {
  await run();
} catch (e) {
  finished = true;
  let detail = String(e.message || "Antigravity turn failed");
  for (const secret of [spec.credential, spec.config.apiKey])
    if (secret) detail = detail.replaceAll(secret, "[redacted]");
  const msg = detail
    .replace(/(Bearer\s+|AIza)[^\s"]+/gi, "[redacted]")
    .slice(0, 600);
  if (store) await store.finish({ error: msg }).catch(() => {});
  else if (titleMode) emit({ kind: "title", error: msg });
  else emit({ kind: "description", error: msg });
} finally {
  finished = true;
  await stopChild().catch(() => {});
  login?.close();
  await rm(path.join(native, "antigravity-oauth-token"), { force: true }).catch(() => {});
  process.stdin.destroy();
}
