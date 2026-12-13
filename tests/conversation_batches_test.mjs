import assert from "node:assert/strict";
import test from "node:test";
import {
  clusterProjectBatchEntries,
  defaultMultiTargets,
  groupAdjacentBatchEntries,
  indexBatches,
  listNodeAccountChoices,
  mergeCodexTranscriptItems,
} from "../server/public/conversation-batches.js";

test("indexBatches orders members by slotIndex and maps both ways", () => {
  const b1 = "10000000-0000-4000-8000-000000000001";
  const t0 = "20000000-0000-4000-8000-000000000001";
  const t1 = "20000000-0000-4000-8000-000000000002";
  const t2 = "20000000-0000-4000-8000-000000000003";
  const { byThread, byBatch } = indexBatches([{
    batchId: b1,
    createdAt: "2026-12-12T00:00:00Z",
    members: [
      { engine: "antigravity", threadId: t2, slotIndex: 2 },
      { engine: "codex", threadId: t0, slotIndex: 0 },
      { engine: "claude", threadId: t1, slotIndex: 1 },
    ],
  }]);
  assert.equal(byThread.get(t0), b1);
  assert.equal(byThread.get(t1), b1);
  assert.equal(byThread.get(t2), b1);
  assert.deepEqual(byBatch.get(b1).map(m => [m.engine, m.threadId, m.slotIndex]), [
    ["codex", t0, 0],
    ["claude", t1, 1],
    ["antigravity", t2, 2],
  ]);
});

test("groupAdjacentBatchEntries wraps adjacent 2+ same-batch entries without reordering", () => {
  const batchMap = new Map([
    ["a1", "b1"],
    ["a2", "b1"],
    ["a3", "b1"],
    ["c1", "b2"],
    ["c2", "b2"],
  ]);
  const entries = ["a1", "a2", "a3", "solo", "c1", "other", "c2"].map(threadId => ({ threadId }));
  const grouped = groupAdjacentBatchEntries(entries, id => batchMap.get(id) || null);
  assert.equal(grouped.length, 5);
  assert.equal(grouped[0].type, "cluster");
  assert.equal(grouped[0].batchId, "b1");
  assert.deepEqual(grouped[0].entries.map(e => e.threadId), ["a1", "a2", "a3"]);
  assert.deepEqual(grouped.slice(1).map(item => [item.type, item.entry.threadId]), [
    ["single", "solo"],
    ["single", "c1"],
    ["single", "other"],
    ["single", "c2"],
  ]);
});

test("clusterProjectBatchEntries strongly binds same-batch threads despite interleaved updates and visible limits", () => {
  const now = Date.parse("2026-12-13T11:00:00Z");
  const cutoff = now - 7 * 24 * 60 * 60 * 1000;
  const batchMap = new Map([["codex-0", "b1"], ["claude-1", "b1"], ["agy-2", "b1"]]);
  const slotMap = new Map([["codex-0", 0], ["claude-1", 1], ["agy-2", 2]]);
  const entries = [
    { threadId: "solo-newest", updatedAt: "2026-12-13T10:59:00Z" },
    { threadId: "codex-0", updatedAt: "2026-12-13T10:58:00Z" },
    { threadId: "agy-2", updatedAt: "2026-12-13T10:57:00Z" },
    { threadId: "solo-between-1", updatedAt: "2026-12-13T10:55:00Z" },
    { threadId: "solo-between-2", updatedAt: "2026-12-13T10:54:00Z" },
    { threadId: "solo-between-3", updatedAt: "2026-12-13T10:53:00Z" },
    // Claude finished much earlier; would be separated & hidden under naive flat splitting!
    { threadId: "claude-1", updatedAt: "2026-12-13T10:47:00Z" },
    { threadId: "solo-old", updatedAt: "2026-12-01T00:00:00Z" },
  ];

  const { visible, hidden } = clusterProjectBatchEntries(
    entries,
    id => batchMap.get(id) || null,
    id => slotMap.get(id) ?? 0,
    { visibleLimit: 4, cutoff },
  );

  // Batch counts as 1 visible slot positioned by its newest member (10:58),
  // with all 3 members kept together in slotIndex order [0, 1, 2].
  assert.equal(visible.length, 4);
  assert.equal(visible[0].type, "single");
  assert.equal(visible[0].entry.threadId, "solo-newest");
  assert.equal(visible[1].type, "cluster");
  assert.equal(visible[1].batchId, "b1");
  assert.deepEqual(visible[1].entries.map(e => e.threadId), ["codex-0", "claude-1", "agy-2"]);
  assert.deepEqual(visible.slice(2).map(u => u.entry.threadId), ["solo-between-1", "solo-between-2"]);
  assert.deepEqual(hidden.map(u => u.entry.threadId), ["solo-between-3", "solo-old"]);
});

test("mergeCodexTranscriptItems preserves prompts, deduplicates paired narratives, and keeps loaded tool details", () => {
  const initial = [
    { key: "history-13-user", kind: "user", body: "原始 prompt", turnId: "t1", sourceItemSeq: 13 },
    { key: "history-14-user", kind: "user", body: "原始 prompt", turnId: "t1", sourceItemSeq: 14 },
    {
      key: "history-tool-t1-c1",
      kind: "tool",
      title: "functions.exec",
      body: "输出\n详细内容",
      turnId: "t1",
      sourceItemSeq: 17,
      toolFragment: { materialized: false, hasInput: true, hasOutput: true, output: "详细内容" },
      toolDetail: { pages: [{ cursor: "t2:1:20:600", from: 17, limit: 200, loaded: true }] },
    },
  ];
  const incremental = [
    // Outline incremental refresh re-sends skeleton without body for the same tool, plus duplicate final answer.
    {
      key: "history-tool-t1-c1",
      kind: "tool",
      title: "functions.exec",
      body: "",
      turnId: "t1",
      sourceItemSeq: 17,
      toolFragment: { materialized: false, hasInput: true, hasOutput: true },
      toolDetail: { pages: [{ cursor: "t2:1:20:624", from: 17, limit: 200, loaded: false }] },
    },
    { key: "history-620-agent", kind: "assistant", phase: "final_answer", body: "最终结论", turnId: "t1", sourceItemSeq: 620 },
    { key: "history-621-msg", kind: "assistant", phase: "final_answer", body: "最终结论", turnId: "t1", sourceItemSeq: 621 },
  ];

  const merged = mergeCodexTranscriptItems(initial, incremental);
  assert.equal(merged.filter(i => i.kind === "user").length, 1, "deduplicates paired user_message + message");
  assert.equal(merged[0].body, "原始 prompt", "preserves earlier user prompt across incremental updates");
  assert.equal(merged.filter(i => i.kind === "assistant").length, 1, "deduplicates paired agent_message + message");
  const tool = merged.find(i => i.kind === "tool");
  assert.match(tool.body, /详细内容/, "retains already-loaded tool body when skeleton refreshes");
  assert.equal(tool.toolDetail.pages[0].loaded, true);
});

test("listNodeAccountChoices & defaultMultiTargets pick distinct configured engines first", () => {
  const node = {
    nodeId: "00000000-0000-4000-8000-000000000001",
    capabilities: { appServer: true, codexAccountsV1: true, claudeRuntimeV1: true, claudeFastModeV1: true, antigravityRuntimeV1: true },
    codexAccounts: [
      { nodeAccountId: "a-codex", name: "Pro", enabled: true, isDefault: true },
      { nodeAccountId: "a-codex-del", name: "Deleted", enabled: true, deletedAt: "2026-12-01T00:00:00Z" },
    ],
    claudeAccounts: [
      { nodeAccountId: "a-claude", name: "Max", enabled: true, configured: true, reportedAppServer: { provider: { fastMode: true } } },
      { nodeAccountId: "a-claude-unconf", name: "Unconfigured", enabled: true, configured: false },
    ],
    antigravityAccounts: [
      { nodeAccountId: "a-agy", name: "Ultra", enabled: true, configured: true },
    ],
  };
  const choices = listNodeAccountChoices(node);
  assert.equal(choices.length, 4);
  assert.equal(choices.find(c => c.nodeAccountId === "a-claude").supportsFast, true);
  assert.equal(choices.find(c => c.nodeAccountId === "a-agy").supportsFast, false);

  const defaults = defaultMultiTargets(choices);
  assert.deepEqual(defaults.map(t => [t.engine, t.nodeAccountId]), [
    ["codex", "a-codex"],
    ["claude", "a-claude"],
    ["antigravity", "a-agy"],
  ]);
});
