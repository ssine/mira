// Frontend projection tests for Antigravity quota and compaction rendering.
// Native Antigravity worker tests now run in pure Go (node/internal/antigravity/worker_test.go).
import assert from "node:assert/strict";
import test from "node:test";

test("Google quota projection preserves zero, unknowns and distinct model groups", async () => {
  const { googlePlanQuota } = await import("../server/public/account-quota.js");
  const usage = {
    available: true,
    windows: [
      { id: "gemini-weekly", group: "Gemini Models", window: "weekly", name: "Weekly", remaining: 0, resetsAt: Date.parse("2026-12-13T12:00:00Z") },
      { id: "3p-weekly", group: "Claude and GPT models", window: "weekly", name: "Weekly", remaining: 100, resetsAt: null },
      { id: "new", group: "Claude and GPT models", window: "weekly", name: "Weekly", remaining: null, resetsAt: null },
    ],
  };
  const quota = googlePlanQuota(usage);
  assert.deepEqual(quota.windows.map(w => w.remaining), [0, 100, null]);
  assert.deepEqual(quota.windows.map(w => w.resetsAt), [Date.parse("2026-12-13T12:00:00Z"), null, null]);
  assert.equal(quota.remaining, 0);
});

test("Antigravity trace projection renders compaction token reduction and summary", async () => {
  const { antigravityTrace } = await import("../server/public/antigravity.js");
  const rows = [
    { seq: 1, turnId: "t1", payload: { type: "user", text: "Continue work" }, createdAt: "2026-12-08T16:00:00Z" },
    { seq: 2, turnId: "t1", payload: { type: "update", update: { sessionUpdate: "usage_update", used: 201300, size: 1048576 } }, createdAt: "2026-12-08T16:00:02Z" },
    { seq: 3, turnId: "t1", payload: { type: "compaction", stepIdx: 3, trigger: "auto", preTokens: 200400, summary: "Summary: kept OAuth findings." }, createdAt: "2026-12-08T16:00:03Z" },
    { seq: 4, turnId: "t1", payload: { type: "update", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Continuing after compaction." } } }, createdAt: "2026-12-08T16:00:04Z" },
    { seq: 5, turnId: "t1", payload: { type: "update", update: { sessionUpdate: "usage_update", used: 14200, size: 1048576 } }, createdAt: "2026-12-08T16:00:05Z" },
    { seq: 6, turnId: "t1", payload: { type: "result", result: { stopReason: "end_turn", usage: { inputTokens: 14000, outputTokens: 200, totalTokens: 14200 } } }, createdAt: "2026-12-08T16:00:06Z" },
  ];
  const { trace } = antigravityTrace(rows);
  assert.deepEqual(trace.map(item => item.kind), ["user", "compaction", "assistant"]);
  assert.equal(trace[1].title, "上下文自动压缩");
  assert.equal(trace[1].body, "较早的上下文已自动压缩（200,400 → 14,200 tokens）。");
  assert.equal(trace[1].compactionSummary, "Summary: kept OAuth findings.");
});

test("Antigravity trace projects subagent transcript lines and root invoke_subagent cards", async () => {
  const { antigravityTrace } = await import("../server/public/antigravity.js");
  const rootRows = [
    { seq: 1, turnId: "t1", payload: { type: "user", text: "Run parallel audits" }, createdAt: "2026-12-08T18:50:00Z" },
    {
      seq: 2,
      turnId: "t1",
      payload: {
        type: "acp",
        update: {
          sessionUpdate: "tool_call",
          toolCallId: "call_inv",
          title: "Run invoke_subagent",
          status: "in_progress",
          rawInput: JSON.stringify({ Role: "Batch 1 Auditor", TypeName: "perf_auditor", Prompt: "Audit batch 1" }),
        },
      },
      createdAt: "2026-12-08T18:50:01Z",
    },
    {
      seq: 3,
      turnId: "t1",
      payload: {
        type: "acp",
        update: {
          sessionUpdate: "tool_call_update",
          toolCallId: "call_inv",
          status: "completed",
          subagentNativeId: "3ac66349-b188-47bb-bbce-caa62fbab5fa",
          subagentThreadId: "99999999-1111-5111-8111-111111111111",
          subagentRole: "Batch 1 Auditor",
          subagentTypeName: "perf_auditor",
        },
      },
      createdAt: "2026-12-08T18:50:02Z",
    },
  ];
  const root = antigravityTrace(rootRows);
  const inv = root.trace.find(i => i.kind === "tool");
  assert.equal(inv?.title, "子 Agent · Batch 1 Auditor");
  assert.equal(inv?.subagentThreadId, "99999999-1111-5111-8111-111111111111");
  assert.equal(inv?.activity?.actions?.[0]?.kind, "agent");

  const subRows = [
    {
      seq: 1,
      payload: {
        step_index: 0,
        source: "SYSTEM",
        type: "SYSTEM_MESSAGE",
        status: "DONE",
        created_at: "2026-12-08T18:50:00Z",
        content: "The following is a <SYSTEM_MESSAGE>\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-08T18:50:00Z sender=parent content=Audit batch 1\n</SYSTEM_MESSAGE>",
      },
    },
    {
      seq: 2,
      payload: {
        step_index: 1,
        source: "MODEL",
        type: "PLANNER_RESPONSE",
        status: "DONE",
        created_at: "2026-12-08T18:50:01Z",
        model: "gemini-4-neon-xhigh",
        thinking: "Checking records",
        content: "Running check",
        tool_calls: [{ name: "run_command", args: { CommandLine: "echo ok", toolSummary: "Check batch" } }],
      },
    },
    {
      seq: 3,
      payload: {
        step_index: 2,
        source: "MODEL",
        type: "GENERIC",
        status: "ERROR",
        created_at: "2026-12-08T18:50:02Z",
        content: "Command exited with code 1.",
      },
    },
  ];
  const sub = antigravityTrace(subRows, { child: true });
  assert.deepEqual(sub.trace.map(i => i.kind), ["user", "reasoning", "assistant", "tool"]);
  assert.equal(sub.trace[0].title, "父 Agent 派发");
  assert.equal(sub.trace[0].body, "Audit batch 1");
  assert.equal(sub.trace[3].title, "执行 · Check batch");
  assert.equal(sub.trace[3].status, "failed");
  assert.ok(sub.trace[3].body.includes("Command exited with code 1."));
});
