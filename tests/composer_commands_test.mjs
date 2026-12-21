import assert from "node:assert/strict";
import test from "node:test";
import { ClaudeRuntime } from "../server/public/claude.js";
import { commandList, commandMatches, codexAction, nativeCommands, parseCommand, skillCommands } from "../server/public/composer-commands.js";

const codex = commandList({ engine: "codex", thread: true, model: true });

test("only exact first tokens dispatch commands, paths and prose survive", () => {
  for (const text of ["/home/user/file", "/plan/a", " /review", "//share/file", "/usr", "/unknown", "Use /plan", "/plan-more", "/"]) {
    assert.equal(parseCommand(text, codex), null);
  }
  assert.equal(parseCommand("/plan  do this\nthen that", codex).args, "do this\nthen that");
  assert.deepEqual(codexAction(parseCommand("/review", codex)), { method: "review/start", params: { target: { type: "uncommittedChanges" } } });
  assert.deepEqual(codexAction(parseCommand("/review check ui", codex)).params.target, { type: "custom", instructions: "check ui" });
  assert.deepEqual(codexAction(parseCommand("/compact", codex)), { method: "thread/compact/start", params: {} });
  assert.equal(commandMatches(codex, "rvw")[0].name, "review");
  assert.equal(commandMatches(codex, "规划")[0].name, "plan");
});

test("busy commands remain recognizable and cannot fall through to a turn", () => {
  const busy = commandList({ engine: "codex", thread: true, running: true, model: true, fast: true, effort: true });
  for (const name of ["compact", "plan", "review", "skills", "model", "fast", "effort", "fork"]) {
    assert.ok(parseCommand("/" + name, busy).disabled);
  }
  assert.ok(!parseCommand("/status", busy).disabled);
  assert.ok(parseCommand("/compact", commandList({ engine: "codex" })).disabled);
});

test("only enabled named skills with a path can be picked", () => {
  const items = skillCommands({ data: [{ skills: [
    { name: "hello", path: "/one", enabled: true, description: "one" },
    { name: "hello", path: "/two", enabled: true },
    { name: "hidden", path: "/hidden", enabled: false },
    { name: "broken", enabled: true },
  ] }] });
  assert.deepEqual(items, [{ name: "hello", path: "/one", description: "one" }]);
});

test("native discovery preserves custom commands and protects local actions", () => {
  const native = nativeCommands(["model", "plugin:fix", "plugin:fix", "../file", null, { name: "custom", description: "工具" }]);
  for (const engine of ["claude", "antigravity"]) {
    const commands = commandList({ engine, model: true, native });
    assert.equal(commands.filter(c => c.name === "plugin:fix").length, 1);
    assert.equal(parseCommand("/plugin:fix xyz", commands).native, true);
    assert.equal(parseCommand("/model", commands).native, undefined);
    assert.equal(parseCommand("/plan", commands), null);
    assert.equal(parseCommand("/custom", commands).description, "工具");
    assert.ok(!commands.some(c => c.name === "../file"));
  }
});

test("the latest root command catalog wins over older pages, subagents and cached sessions", () => {
  const runtime = new ClaudeRuntime(() => {});
  const row = (seq, name) => ({ seq, payload: { type: "system", subtype: "init", slash_commands: [name] } });
  runtime.restore("one", { rows: [row(20, "current"), row(1, "old")], cursor: 20 });
  runtime.rememberRow({ seq: 22, payload: { ...row(22, "child").payload, parent_tool_use_id: "tool" } });
  assert.deepEqual(runtime.commandUpdate.commands, ["current"]);
  runtime.reset("two");
  assert.equal(runtime.commandUpdate, null);
  const acp = new ClaudeRuntime(() => {}, "antigravity");
  acp.rememberRow({ seq: 5, payload: { update: { sessionUpdate: "available_commands_update", availableCommands: [{ name: "acp" }] } } });
  assert.equal(acp.commandUpdate.commands[0].name, "acp");
});
