import assert from "node:assert/strict";
import test from "node:test";
import {
  defaultMultiTargets,
  groupAdjacentBatchEntries,
  indexBatches,
  listNodeAccountChoices,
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
