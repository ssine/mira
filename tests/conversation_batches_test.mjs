import assert from "node:assert/strict";
import test from "node:test";
import {
  ConversationBatches,
  commonQuestion,
  lastExchange,
  parseSelection,
  defaultMultiTargets,
  groupAdjacentBatchEntries,
  indexBatches,
  listNodeAccountChoices,
} from "../server/public/conversation-batches.js";
import { activityGroup } from "../server/public/conversation-activity.js";

test("activity distinguishes a confirmed question, failure, unread completion and stale activity", () => {
  assert.equal(activityGroup("running", false, "Choose"), "waiting");
  assert.equal(activityGroup("unknown", true, "Choose"), "unknown");
  assert.equal(activityGroup("running", true), "running");
  assert.equal(activityGroup("failed", true), "failed");
  assert.equal(activityGroup("idle", true), "unread");
});

test("a comparison route preserves order, accepts only unique valid peers and starts on its first thread", () => {
  const a = "20000000-0000-4000-8000-000000000001", b = "20000000-0000-4000-8000-000000000002";
  const route = `claude.${a},codex.${b}`;
  assert.deepEqual(parseSelection(a, route).map(m => [m.engine, m.threadId, m.slotIndex]), [["claude", a, 0], ["codex", b, 1]]);
  for (const invalid of [`codex.${a}`, route + `,antigravity.${a}`, route.replace("claude", "other"), route + ",codex.bad",
    Array.from({ length: 7 }, (_, i) => `codex.${a.slice(0,-1)}${i+1}`).join(",")]) {
    assert.deepEqual(parseSelection(a, invalid), []);
  }
  assert.deepEqual(parseSelection(b, route), []);
});

test("the latest question owns its answer, even when earlier turns have conclusions", () => {
  const question = { kind: "user", body: "check" }, reply = { kind: "assistant", body: "reply" };
  const items = [question, reply, { kind: "user", body: "next" }, { kind: "tool" }];
  assert.equal(lastExchange(items).answer, undefined);
  assert.equal(lastExchange([...items, reply]).answer, reply);
  assert.equal(commonQuestion([{ items }, { items }]), "next");
  assert.equal(commonQuestion([{ items }, { items: [question] }]), null);
  assert.equal(commonQuestion([{ items }, { items: [{ ...items[2], images: [{}] }] }]), null);
});

test("comparison timeline merges each cursor independently and reports a stale lane on partial failure", async () => {
  const source = {
    membersOfBatch: () => ["a", "b"].map(threadId => ({ threadId, engine: "codex" })),
    getThread: () => null,
    threadActivityState: id => ({ state: id === "b" ? "running" : "idle" }),
  };
  const read = ConversationBatches.prototype.loadTimeline.bind(source);
  const first = await read(null, async ({ threadId }) => ({ cursor: threadId + "1",
    lanes: [{ threadId, turns: [], tools: [], messages: [] }, { threadId: "child" }] }));
  const second = await read(first.cursor, async ({ threadId }, cursor) => {
    assert.equal(cursor, threadId + "1");
    if (threadId === "a") throw new Error("offline");
    return { cursor: "b2", delta: true, lanes: [{ threadId, unchanged: true }] };
  });
  assert.equal(first.partial, false);
  assert.equal(second.partial, true);
  assert.deepEqual(second.lanes.map(lane => [lane.threadId, lane.running]), [["a", false], ["b", true]]);
  assert.deepEqual([...second.cursor.values()].map(data => data.cursor), ["a1", "b2"]);
});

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
