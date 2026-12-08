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
