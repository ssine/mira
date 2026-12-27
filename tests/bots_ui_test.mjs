import assert from "node:assert/strict";
import test from "node:test";
import { decisionStatus, inboxPager } from "../server/public/bot-inbox.js";
import { filePath, writer } from "../server/public/bot-ui.js";

test("active and waiting keep independent cursors, merge by update and deduplicate", async () => {
  const calls = [];
  const load = inboxPager(async path => {
    const { searchParams: q } = new URL(path, "https://example.test");
    calls.push([q.get("bucket"), q.get("cursor")]);
    assert.equal(q.get("bot"), "unbound");
    if (q.has("cursor")) return { data: [{ id: "1", updatedAt: "2026-01-01" }, { id: "3", updatedAt: "2025-12-20" }] };
    if (q.get("bucket") === "waiting") return { data: [{ id: "2", updatedAt: "2026-02-01" }] };
    return { data: [{ id: "1", updatedAt: "2026-01-01" }], nextCursor: "a/b+" };
  }, "unbound", "active");
  const a = await load(), b = await load();
  assert.equal(a.more, true);
  assert.deepEqual(a.items.map(i => i.id), ["2", "1"]);
  assert.deepEqual(b.items.map(i => i.id), ["2", "1", "3"]);
  assert.equal(b.more, false);
  assert.deepEqual(calls, [["active", null], ["waiting", null], ["active", "a/b+"]]);
});

test("decision display distinguishes delivery, terminal and uncertain outcomes", () => {
  assert.equal(decisionStatus({ deliveryUnavailable: true }), "原会话不可用");
  assert.equal(decisionStatus({ deliveryStatus: "failed" }), "执行失败");
  assert.match(decisionStatus({ deliveryStatus: "unknown" }), /未知/);
  assert.match(decisionStatus({ deliveryStatus: "queued" }), /等待执行/);
  assert.equal(decisionStatus({ deliveryStatus: "completed" }), "已完成");
  assert.equal(decisionStatus({ resolveMode: "record", answer: { closeItem: "done" } }), "已记录 · 已结案");
});

test("memory file paths use the Bot's working directory on Unix and Windows", () => {
  assert.equal(filePath("/work/", "MEMORY.md"), "/work/MEMORY.md");
  assert.equal(filePath("/work", "/dao/SOUL.md"), "/dao/SOUL.md");
  assert.equal(filePath("D:\\work", "notes/MEMORY.md"), "D:\\work\\notes\\MEMORY.md");
  assert.equal(filePath("/work", "C:\\dao\\SOUL.md"), "C:\\dao\\SOUL.md");
});

test("retry only reuses the receipt for the exact pending mutation", async () => {
  const ids = [];
  const write = writer(async (_, { body }) => {
    ids.push(JSON.parse(body).requestId);
    if (ids.length === 1 || ids.length === 3) throw Error("connection lost");
  });
  await assert.rejects(write("/answer", { draft: "A" }));
  await write("/answer", { draft: "A" });
  await assert.rejects(write("/answer", { draft: "A" }));
  await write("/answer", { draft: "B" });
  assert.equal(ids[0], ids[1]);
  assert.notEqual(ids[1], ids[2]);
  assert.notEqual(ids[2], ids[3]);
});

import { scheduleLabel, runLabel, precheckArgs } from "../server/public/bot-automations.js";

test("rule and run summaries distinguish skipped, quiet and uncertain outcomes", () => {
  assert.equal(scheduleLabel({ triggerKind: "cron", cronExpr: "0 9 * * *", timezone: "Asia/Shanghai" }), "0 9 * * * · Asia/Shanghai");
  assert.equal(scheduleLabel({ triggerKind: "interval", periodSeconds: 90 }), "每 90 秒");
  assert.equal(runLabel({ status: "skipped_precheck" }), "预检跳过");
  assert.equal(runLabel({ status: "quiet" }), "静默");
  assert.equal(runLabel({ status: "unknown" }), "结果未知");
  assert.equal(runLabel({ status: "cancelled", detail: "daily_limit" }), "达到每日上限");
});

test("precheck accepts literal argv including spaces and empty arguments", () => {
  assert.deepEqual(precheckArgs('["","--test","a b",";"]'), ["", "--test", "a b", ";"]);
  for (const value of ["a b", "{}", "[1]", "[null]"]) assert.throws(() => precheckArgs(value));
});
