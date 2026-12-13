import assert from "node:assert/strict";
import test from "node:test";
import {
  defaultAgentTargets,
  listNodeAccountChoices,
  mergeCodexTranscriptItems,
} from "../server/public/conversation-batches.js";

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

test("listNodeAccountChoices & defaultAgentTargets pick distinct configured engines first", () => {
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

  const defaults = defaultAgentTargets(choices);
  assert.deepEqual(defaults.map(t => [t.engine, t.nodeAccountId]), [
    ["codex", "a-codex"],
    ["claude", "a-claude"],
    ["antigravity", "a-agy"],
  ]);
});
