import { randomUUID } from "node:crypto";
import { query } from "@anthropic-ai/claude-agent-sdk";
import { createInterface } from "node:readline";
import { serverClient } from "./store.mjs";
import { TurnLifecycle } from "./turn-lifecycle.mjs";
import { mirrorResumeCredentials } from "./credential-mirror.mjs";
import { answerContinuation, questionCredentials } from "./question-credentials.mjs";

const nodeStore = process.argv[2] === "--node-store" ? (await import("./node-store.mjs")).openNodeStore() : null;
const lines = createInterface({ input: nodeStore?.control ?? process.stdin });
const privacyInstructions = `Privacy defaults:
- Do not put the signed-in account email address in a User-Agent, request header, URL, or request body unless the user asks for it or the remote service requires it.
- Use a generic client name for shell HTTP requests. Prefer not to reveal the local username, hostname, or home-directory path in outbound requests.
- New Git commits use the generic Claude author identity supplied by Mira. Keep secrets in environment variables and do not print them.`;
let run,
  started = false,
  stopping = false,
  wake;
const input = [];
const questions = new Map();
let client,
  lifecycle,
  interruptRecord,
  interruptRecordFailed = false,
  interrupted = false,
  interruptAcknowledged = false,
  nativeIdle = false,
  // The answer to a question that waited past its credentials; the next
  // process of this turn receives it as its first message.
  continuation = null;
// Retried steer commands share one outcome; Mira stores the request by its ID.
const steers = new Map();
let markReady;
const ready = new Promise((resolve) => {
  markReady = resolve;
});
async function* prompts() {
  while (!stopping) {
    if (!input.length)
      await new Promise((resolve) => {
        wake = resolve;
      });
    if (input.length) yield input.shift();
  }
}
// Attachments stay files on this execution Node: the message lists their paths
// and the agent opens them with its own tools, images included. The Web renders
// exactly this message, so users see what the model received.
function attachmentText(attachments) {
  if (!attachments?.length) return "";
  const quote = (value) => String(value ?? "").replaceAll("`", "'");
  return [
    "已附加文件（暂存在当前运行节点）：",
    ...attachments.map((file) => `- \`${quote(file.name || file.path)}\`：\`${quote(file.path)}\``),
  ].join("\n");
}
async function message(spec, text, attachments = []) {
  const body = [text, attachmentText(attachments)].filter(Boolean).join("\n\n");
  return {
    type: "user",
    session_id: spec.sessionId,
    parent_tool_use_id: null,
    message: { role: "user", content: [{ type: "text", text: body }] },
  };
}
// Mira names a bounded local CLI debug log for turns and plan-usage reads
// (authentication decisions are recorded only there).
const debugFile = () =>
  process.env.MIRA_NODE_CLAUDE_DEBUG_FILE ? { extraArgs: { "debug-file": process.env.MIRA_NODE_CLAUDE_DEBUG_FILE } } : {};
let spec;
lines.on("line", async (line) => {
  try {
    const command = JSON.parse(line);
    if (command.action === "describe") {
      const q = query({
        prompt: prompts(),
        options: {
          settingSources: ["user", "project", "local"],
          ...(process.env.MIRA_NODE_CLAUDE_CONFIG_DIR
            ? {
                env: {
                  ...process.env,
                  CLAUDE_CONFIG_DIR: process.env.MIRA_NODE_CLAUDE_CONFIG_DIR,
                },
              }
            : {}),
          ...(process.env.MIRA_NODE_CLAUDE_BINARY
            ? {
                pathToClaudeCodeExecutable: process.env.MIRA_NODE_CLAUDE_BINARY,
              }
            : {}),
        },
      });
      try {
        process.stdout.write(
          JSON.stringify({
            models: await q.supportedModels(),
            account: await q.accountInfo(),
          }),
        );
      } finally {
        stopping = true;
        wake?.();
        q.close();
        lines.close();
        process.stdin.destroy();
      }
    } else if (command.action === "usage") {
      // Plan rate-limit windows only. No prompt is sent and local transcripts
      // are not scanned; the native CLI owns OAuth refresh for this read.
      const q = query({
        prompt: prompts(),
        options: {
          settingSources: [],
          strictMcpConfig: true,
          mcpServers: {},
          ...debugFile(),
          ...(process.env.MIRA_NODE_CLAUDE_BINARY
            ? {
                pathToClaudeCodeExecutable: process.env.MIRA_NODE_CLAUDE_BINARY,
              }
            : {}),
        },
      });
      try {
        const usage =
          await q.usage_EXPERIMENTAL_MAY_CHANGE_DO_NOT_RELY_ON_THIS_API_YET({
            skipBehaviors: true,
          });
        process.stdout.write(
          JSON.stringify({
            subscription_type: usage?.subscription_type ?? null,
            rate_limits_available: usage?.rate_limits_available === true,
            rate_limits: usage?.rate_limits ?? null,
          }),
        );
      } finally {
        stopping = true;
        wake?.();
        q.close();
        lines.close();
        process.stdin.destroy();
      }
    } else if (command.action === "title") {
      try {
        await title(command);
      } finally {
        stopping = true;
        wake?.();
        lines.close();
        process.stdin.destroy();
      }
    } else if (command.action === "answer") {
      const resolve = questions.get(command.questionId);
      if (resolve) {
        questions.delete(command.questionId);
        resolve(command.answers ?? {});
      }
    } else if (command.action === "steer") {
      // A failed steer never stops the running turn; Mira times out its request.
      await steer(command).catch(() => {});
    } else if (command.action === "start" && !started) {
      started = true;
      spec = command;
      await main(command);
    } else if (command.action === "interrupt") {
      interrupted = true;
      stopping = true;
      wake?.();
      // Stop model/tool work immediately, even while Server writes are retrying.
      // Still drain the event before recording completion; never abort a write.
      interruptRecord ??= client?.event({ type: "mira_interrupt_requested" })
        .catch(() => { interruptRecordFailed = true; });
      await run?.interrupt({ cancelQueued: true });
      interruptAcknowledged = true;
      if (nativeIdle) run?.close();
    }
  } catch {
    process.exitCode = 1;
    stopping = true;
    wake?.();
    run?.close();
    lines.close();
  }
});
lines.on("close", () => {
  if (!stopping) {
    stopping = true;
    wake?.();
    run?.close();
  }
});
// A steer joins the running turn at the SDK's next safe point. Mira records it
// before queueing; a turn that finished meanwhile rejects it so the Web can
// start the next turn with the same message instead.
async function steer({ steerId, text, attachments }) {
  let outcome = steers.get(steerId);
  if (!outcome) {
    outcome = (async () => {
      // Queue behind the first prompt, which the SDK receives once the query exists.
      if (started) await ready;
      if (!run || stopping || interrupted || lifecycle.finished)
        return { accepted: false, reason: "turn_finishing" };
      let next;
      try {
        next = await message(spec, text, attachments);
      } catch (error) {
        return { accepted: false, reason: "invalid_input", message: String(error?.message || "").slice(0, 500) };
      }
      next.uuid = steerId;
      await client.event(
        { type: "mira_steer", steerId, message: next.message, text, attachments: attachments ?? [] },
        steerId,
      );
      if (stopping || interrupted || !lifecycle.steer(steerId)) {
        await client.event({ type: "mira_steer_rejected", steerId }).catch(() => {});
        return { accepted: false, reason: "turn_finishing" };
      }
      input.push(next);
      wake?.();
      return { accepted: true };
    })().catch(async () => {
      // The request may have been stored before the failure; never leave it looking queued.
      await client?.event({ type: "mira_steer_rejected", steerId }).catch(() => {});
      return { accepted: false, reason: "unavailable" };
    });
    steers.set(steerId, outcome);
  }
  (nodeStore?.control ?? process.stdout).write(JSON.stringify({ steerId, ...(await outcome) }) + "\n");
}
async function main(spec) {
  client = serverClient(spec, nodeStore?.request);
  // A resumed CLI reads a private copy of the login; keep it current.
  const stopMirror = mirrorResumeCredentials(process.env.MIRA_NODE_CLAUDE_CONFIG_DIR);
  let degraded = false,
    failed = false;
  lifecycle = new TurnLifecycle();
  try {
    const first = await message(spec, spec.text, spec.attachments);
    input.push(first);
    await client.event({
      type: "mira_user",
      message: first.message,
      text: spec.text,
      attachments: spec.attachments ?? [],
    });
    if (interrupted) return;
    const options = (resume) => ({
      cwd: spec.cwd,
      model: spec.model || undefined,
      effort: spec.effort || undefined,
      // The account allows Fast Mode; each conversation turns it on or off.
      // Servers that predate the per-conversation choice send no value.
      ...(process.env.MIRA_NODE_CLAUDE_FAST_MODE === "1"
        ? { settings: { fastMode: spec.fastMode !== false } }
        : {}),
      // Without an explicit display the API omits thinking text and returns
      // only signatures, which would render as empty reasoning cards.
      thinking: { type: "adaptive", display: "summarized" },
      ...(resume
        ? { resume: spec.sessionId }
        : { sessionId: spec.sessionId }),
      sessionStore: client.store,
      sessionStoreFlush: "eager",
      includePartialMessages: true,
      permissionMode: "bypassPermissions",
      allowDangerouslySkipPermissions: true,
      settingSources: ["user", "project", "local"],
      canUseTool: async (name, input, { signal }) => {
        if (name !== "AskUserQuestion")
          return { behavior: "allow", updatedInput: input };
        const questionId = randomUUID();
        const credentials = questionCredentials();
        const answers = await new Promise((resolve, reject) => {
          questions.set(questionId, resolve);
          signal.addEventListener(
            "abort",
            () => {
              questions.delete(questionId);
              reject(new Error("Question cancelled"));
            },
            { once: true },
          );
          client
            .event({
              type: "mira_question",
              questionId,
              questions: input.questions,
            })
            .catch(reject);
        });
        await client.event({ type: "mira_answer", questionId, answers });
        if (credentials.stale()) {
          // This process may hold rotated OAuth tokens. Stop its response
          // without another model request and continue in a fresh process.
          continuation = answerContinuation(input.questions, answers);
          await client.event({ type: "mira_question_resume", questionId }).catch(() => {});
          return {
            behavior: "deny",
            message: "The answer arrived after a long wait; the session continues in a fresh process with the answer as the next message.",
            interrupt: true,
          };
        }
        return { behavior: "allow", updatedInput: { ...input, answers } };
      },
      systemPrompt: {
        type: "preset",
        preset: "claude_code",
        append: [privacyInstructions, spec.instructions || ""].filter(Boolean).join("\n\n"),
      },
      env: {
        ...process.env,
        // A result may precede an already queued background notification. Wait
        // for the native idle signal before closing streaming input.
        CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS: "1",
        ...(process.env.MIRA_NODE_CLAUDE_CONFIG_DIR
          ? { CLAUDE_CONFIG_DIR: process.env.MIRA_NODE_CLAUDE_CONFIG_DIR }
          : {}),
      },
      ...(process.env.MIRA_NODE_CLAUDE_BINARY
        ? { pathToClaudeCodeExecutable: process.env.MIRA_NODE_CLAUDE_BINARY }
        : {}),
      ...debugFile(),
      stderr: () => {},
    });
    for (let resume = spec.resume; ; resume = true) {
      run = query({ prompt: prompts(), options: options(resume) });
      markReady();
      for await (const event of run) {
        if (event.type === "system" && event.subtype === "mirror_error")
          degraded = true;
        // Batched workers keep consuming the SDK while earlier events are in
        // flight; ordering is preserved by the queue. A large backlog applies
        // backpressure, and a failed batch stops the turn like a failed write.
        const write = client.emit(event);
        if (!spec.eventBatchV1 || client.backlog() > 8 * 1024 * 1024) await write;
        if (client.failure()) throw client.failure();
        if (event.type === "system" && event.subtype === "session_state_changed") {
          nativeIdle = event.state === "idle";
          // Cancelling the initial input during resume can produce idle without
          // any result. The SDK's bidirectional input writer waits for its first
          // result before closing stdin, so ending prompts alone would deadlock.
          // Only close after both native idle and the interrupt acknowledgement;
          // SDK cleanup drains pending transcript mirrors before ending iteration.
          if (nativeIdle && interruptAcknowledged) run.close();
        }
        if (event.type === "result" && !event.parent_tool_use_id) {
          // A background notification can recover from an earlier API error in
          // this same worker. Completion reflects the latest native response.
          failed = event.is_error === true && !interrupted;
        }
        if (lifecycle.observe(event)) {
          stopping = true;
          wake?.();
        }
      }
      if (!continuation || interrupted || !lifecycle.finished) break;
      // The stale process has ended its response; resume in a new one.
      await run[Symbol.asyncDispose]?.();
      input.length = 0;
      input.push(await message(spec, continuation));
      continuation = null;
      lifecycle = new TurnLifecycle();
      failed = false;
      nativeIdle = false;
      stopping = false;
    }
    if (!lifecycle.finished && !interrupted)
      throw new Error("Claude exited before its background work and final response completed");
  } catch (error) {
    failed = !interrupted;
    // SDK errors may contain provider output, but never include the Mira credential.
    const message = String(error?.message || "Claude runtime failed");
    const text = spec.credential ? message.replaceAll(spec.credential, "[redacted]") : message;
    try {
      if (!interrupted)
        await client.event({
          type: "mira_error",
          message: text.slice(0, 4000),
        });
    } catch {
      degraded = true;
    }
  } finally {
    stopMirror();
    stopping = true;
    markReady();
    wake?.();
    run?.close();
    await run?.[Symbol.asyncDispose]();
    await interruptRecord;
    try {
      await client.event({
        type: "mira_completed",
        failed,
        degraded: degraded || interruptRecordFailed,
        interrupted,
      });
    } catch {
      process.exitCode = 1;
    }
    client?.close();
    lines.close();
    if (nodeStore) nodeStore.close();
    else process.stdin.destroy();
  }
}
// A one-shot, tool-free request for a conversation title. It never resumes or
// persists a session; the prompt treats conversation excerpts as data.
async function title(command) {
  const q = query({
    prompt: command.prompt,
    options: {
      model: command.model || undefined,
      maxTurns: 1,
      tools: [],
      mcpServers: {},
      settingSources: [],
      persistSession: false,
      thinking: { type: "disabled" },
      systemPrompt: "You write short conversation titles. Reply with exactly the JSON object requested and nothing else.",
      env: {
        ...process.env,
        ...(process.env.MIRA_NODE_CLAUDE_CONFIG_DIR
          ? { CLAUDE_CONFIG_DIR: process.env.MIRA_NODE_CLAUDE_CONFIG_DIR }
          : {}),
      },
      ...(process.env.MIRA_NODE_CLAUDE_BINARY
        ? { pathToClaudeCodeExecutable: process.env.MIRA_NODE_CLAUDE_BINARY }
        : {}),
      stderr: () => {},
    },
  });
  let text = "", error = "";
  try {
    for await (const event of q) {
      if (event.type === "result") {
        if (event.is_error) error = String(event.errors?.join("\n") || event.result || event.subtype || "failed");
        else text = String(event.result ?? "");
      }
    }
  } finally {
    q.close();
  }
  process.stdout.write(JSON.stringify(error ? { error: error.slice(0, 1000) } : { text: text.slice(0, 8192) }));
}
