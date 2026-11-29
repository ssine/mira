import assert from "node:assert/strict";
import test from "node:test";
import { directoryName, rankDirectories } from "../server/public/new-conversation.js";

const project = cwd => ({ key: JSON.stringify(["node", cwd]), nodeId: "node", cwd });
const work = project("/work"), alpha = project("/repo/alpha"), beta = project("/repo/beta"), gamma = project("/repo/gamma"), offline = project("/offline");
const hit = (target, score, title = "旧对话") => ({ threadId: `${target.cwd}-${score}`, title, score, project: target });
const names = result => result.candidates.map(candidate => directoryName(candidate.project.cwd));

test("an empty draft offers the origin, the default directory and recent ones", () => {
  const result = rankDirectories({ origin: alpha, fallback: work, projects: [beta, alpha, gamma, work] });
  assert.deepEqual(names(result), ["alpha", "work", "beta"]);
  assert.deepEqual(result.candidates.map(candidate => candidate.reasons), [["刚才所在的目录"], ["默认目录"], ["最近用过"]]);
  assert.equal(result.auto, null);
});

test("concentrated similar conversations lead and may move the selection", () => {
  const hits = [hit(alpha, 5, "投影仪排查，一个相当长的标题需要被截断才放得下"), hit(alpha, 4), hit(alpha, 3), hit(work, 1)];
  const result = rankDirectories({ hits, origin: work, fallback: work, projects: [beta, alpha, work] });
  assert.deepEqual(names(result), ["alpha", "work", "beta"]);
  assert.equal(result.auto, alpha);
  assert.deepEqual(result.candidates[0].reasons, ["和《投影仪排查，一个相当长的标题需要被截断才…》等 3 个对话相似"]);
  assert.deepEqual(result.candidates[1].reasons, ["和《旧对话》相似", "刚才所在的目录", "默认目录"]);
});

test("weak or scattered evidence only reorders candidates behind the origin", () => {
  // Two hits are too few, however concentrated.
  let result = rankDirectories({ hits: [hit(alpha, 5), hit(alpha, 4)], origin: work, projects: [alpha, work, beta] });
  assert.equal(result.auto, null);
  assert.deepEqual(names(result), ["work", "alpha", "beta"]);
  // Below 70% of the weight in one directory.
  result = rankDirectories({ hits: [hit(alpha, 3), hit(beta, 2), hit(work, 2)], origin: gamma, fallback: work, projects: [] });
  assert.equal(result.auto, null);
  assert.deepEqual(names(result), ["gamma", "alpha", "beta"], "the origin, then directories by similarity; at most three");
});

test("directories whose machine cannot run a conversation are never offered", () => {
  const usable = candidate => candidate !== offline;
  const result = rankDirectories({ hits: [hit(offline, 9), hit(offline, 8), hit(offline, 7), hit(alpha, 1)], origin: offline, fallback: work, projects: [offline, beta], usable });
  assert.deepEqual(names(result), ["alpha", "work", "beta"]);
  assert.equal(result.auto, alpha, "unusable hits carry no weight");
});

test("a directory the user picked is explained as such", () => {
  const result = rankDirectories({ origin: alpha, originReason: "你选的目录", projects: [alpha] });
  assert.deepEqual(result.candidates[0].reasons, ["你选的目录"]);
});

test("directory names come from the last path segment", () => {
  assert.equal(directoryName("/home/u/mira/"), "mira");
  assert.equal(directoryName("C:\\Users\\Sine"), "Sine");
  assert.equal(directoryName("/"), "/");
  assert.equal(directoryName(""), "");
});
