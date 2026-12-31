import assert from "node:assert/strict";
import test from "node:test";
import { withCollaborationDirectory } from "../server/public/conversation-pages.js";
import { Collaboration, collaborationTree, sidebarTree } from "../server/public/collaboration.js";
import { buildThreadTree } from "../server/public/thread-list.js";

test("cross-engine creation is a sidebar projection and preserves native ownership", () => {
  const threads = [
    { threadId: "host", engine: "codex", subagentCount: 1 },
    { threadId: "native", parentThreadId: "host", engine: "codex" },
    { threadId: "a", engine: "claude", listRoot: true },
    { threadId: "b", engine: "antigravity", listRoot: true },
  ];
  const snapshot = structuredClone(threads);
  const parents = new Map([["a", "host"], ["b", "a"], ["native", "a"]]);
  const { roots, parentById } = buildThreadTree(collaborationTree(threads, parents));
  assert.equal(roots.length, 1);
  assert.equal(roots[0].descendantCount, 3);
  assert.equal(parentById.get("native"), "host");
  assert.equal(parentById.get("b"), "a");
  assert.equal(parentById.get("a"), "host");
  assert.deepEqual(threads, snapshot);
  const filtered = buildThreadTree(collaborationTree(threads.slice(2), parents));
  assert.equal(filtered.roots[0].threadId, "a");
});

const project = ({ runtimeNodeId = "local", cwd }) => ({ key: runtimeNodeId + cwd, nodeId: runtimeNodeId, cwd });
const catalog = (...rows) => rows.map(([cwd, count, runtimeNodeId]) => ({ ...project({ cwd, runtimeNodeId }), count }));

test("only independent roots contribute workspaces and hidden counts across engines and nodes", () => {
  const threads = [
    { threadId: "host", cwd: "/work", engine: "antigravity" },
    { threadId: "a1", cwd: "/work/a1", engine: "codex", listRoot: true },
    { threadId: "a2", cwd: "/work/a2", engine: "antigravity", runtimeNodeId: "remote" },
    { threadId: "shared", cwd: "/work", engine: "claude" },
    { threadId: "native", cwd: "/work", parentThreadId: "host", listRoot: false },
    { threadId: "ordinary", cwd: "/work/a1" },
    { threadId: "orphan", cwd: "/unpaired" },
  ];
  const projects = catalog(["/work", 2], ["/work/a1", 3], ["/work/a2", 1, "remote"], ["/work/a2", 1], ["/old", 6], ["/unpaired", 1]);
  const snapshot = structuredClone({ threads, projects });
  const parents = new Map([["a1", "host"], ["a2", "host"], ["shared", "a1"], ["native", "host"], ["orphan", "filtered"]]);
  const edges = threads.slice(1, 4).map(t => ({ ...t, parentId: parents.get(t.threadId) }));
  for (const directory of [edges, null]) {
    const { groups, parentById } = sidebarTree(threads, parents, projects, directory, project);
    assert.deepEqual([...groups.values()].map(p => [p.key, p.count, p.threads.map(t => t.threadId)]), [
      ["local/work", 1, ["host"]], ["local/work/a1", 2, ["ordinary"]],
      ["local/work/a2", 1, []], ["local/old", 6, []], ["local/unpaired", 1, ["orphan"]],
    ]);
    assert.equal(parentById.get("shared"), "a1");
    assert.equal(parentById.get("native"), "host");
  }
  assert.deepEqual({ threads, projects }, snapshot);
});

test("off-page participants do not produce empty projects and load on disclosure", async () => {
  const host = { threadId: "host", cwd: "/work", childCount: 0, subagentCount: 0 };
  const child = { threadId: "child", cwd: "/work/a1", engine: "claude" };
  const edge = { ...child, parentId: "host", parentEngine: "codex" };
  const projects = catalog(["/work", 1], ["/work/a1", 1]);
  const state = { threads: [], edges: null };
  const calls = [];
  const read = withCollaborationDirectory(async q => ({ paged: true, data: q.has("parentThreadId") ? [] : [host] }), async url => {
    calls.push(url);
    if (url.endsWith("archived=0")) return { data: [], nextCursor: "next" };
    if (url.endsWith("cursor=next")) return { data: [edge] };
    assert.equal(url, "/v1/claude/conversations/child");
    return child;
  }, () => state);
  const page = await read(new URLSearchParams({ view: "roots", head: "1" }));
  state.threads = page.data;
  state.edges = page.collaborationEdges;
  assert.equal(calls.length, 2);
  for (const rows of [[], state.threads]) {
    const { groups } = sidebarTree(rows, new Map(), projects, state.edges, project);
    assert.deepEqual([...groups.keys()], ["local/work"]);
    if (rows.length) {
      const root = groups.get("local/work").threads[0];
      assert.equal(root.thread.childCount, 1);
      assert.equal(root.descendantCount, 1);
      assert.equal(root.children.length, 0);
    }
  }
  const children = new URLSearchParams({ view: "children", parentThreadId: "host" });
  state.threads.push(...(await read(children)).data);
  await read(children);
  assert.equal(calls.length, 3);
  const { groups } = sidebarTree(state.threads, new Map(), projects, state.edges, project);
  assert.deepEqual([...groups.keys()], ["local/work"]);
  assert.equal(groups.get("local/work").threads[0].children[0].threadId, "child");
});

test("a participant with its own off-page child keeps a disclosure under the original host", () => {
  const threads = [{ threadId: "host", cwd: "/work" }, { threadId: "child", cwd: "/a" }];
  const edges = [
    { threadId: "child", parentId: "host", cwd: "/a" },
    { threadId: "grandchild", parentId: "child", cwd: "/b" },
  ];
  const projects = catalog(["/work", 1], ["/a", 1], ["/b", 1]);
  const { groups } = sidebarTree(threads, new Map(), projects, edges, project);
  assert.deepEqual([...groups.keys()], ["local/work"]);
  const [root] = groups.get("local/work").threads;
  assert.equal(root.descendantCount, 2);
  assert.equal(root.children[0].thread.childCount, 1);
});

test("a recent child brings its older host into the page, with a reachable fallback if the host disappears", async () => {
  const child = { threadId: "child", cwd: "/work/a1", engine: "codex" };
  const host = { threadId: "host", cwd: "/work", engine: "antigravity" };
  const edges = [{ ...child, parentId: "host", parentEngine: "antigravity" }];
  let unavailable = false;
  const read = withCollaborationDirectory(async () => ({ paged: true, data: [child] }), async url => {
    if (url.includes("collaboration/parents")) return { data: edges };
    assert.equal(url, "/v1/antigravity/conversations/host");
    if (unavailable) throw new Error("deleted");
    return host;
  }, () => ({ threads: [host], cached: new Set(["host"]) }));
  const query = new URLSearchParams({ view: "roots" });
  assert.deepEqual((await read(query)).data, [child, host]);
  unavailable = true;
  const page = await read(query);
  const { groups } = sidebarTree(page.data, new Map(), catalog(["/work/a1", 1]), page.collaborationEdges, project);
  assert.equal(groups.get("local/work/a1").threads[0].threadId, "child");
});

test("parent lookup is paged and only fetches newly visible IDs", async () => {
  const threads = Array.from({length: 125}, (_, i) => ({ threadId: "00000000-0000-4000-8000-" + String(i).padStart(12, "0") }));
  const sizes = [];
  const view = Object.assign(Object.create(Collaboration.prototype), {
    lookedUp: new Set(), parents: new Map(), rerender() {},
    async post(path, { threadIds }) {
      assert.equal(path, "parents");
      sizes.push(threadIds.length);
      return { parents: { [threadIds[0]]: "host" } };
    },
  });
  await view.loadParents(threads);
  await view.loadParents(threads);
  assert.deepEqual(sizes, [100, 25]);
  assert.equal(view.parents.get(threads[100].threadId), "host");
});

test("sidebar activity is shared across selections and expires on a prolonged outage", async () => {
  let calls = 0, changes = 0;
  const view = Object.assign(Object.create(Collaboration.prototype), {
    waiting: new Set(),
    async api(path) {
      calls++;
      assert.equal(path, "/v1/collaboration/activity");
      return { waiting: calls === 1 ? ["host", "inner"] : ["inner", "host"] };
    },
    activityChanged() { changes++; },
  });
  await Promise.all([view.refreshActivity(), view.refreshActivity()]);
  assert.equal(calls, 1);
  assert.deepEqual(view.waiting, new Set(["host", "inner"]));
  view.threadId = "unrelated";
  await view.refreshActivity();
  assert.equal(changes, 1);
  view.api = async () => { throw new Error("offline"); };
  await view.refreshActivity();
  assert.equal(view.waiting.size, 2);
  view.activityChecked -= 21_000;
  await view.refreshActivity();
  assert.equal(view.waiting.size, 0);
  assert.equal(changes, 2);
});

test("steering an existing turn does not change who initiated it", async () => {
  const view = Object.assign(Object.create(Collaboration.prototype), {
    threadId: "target", getThreadId: () => "target", sources: new Map(), parents: new Map(),
    async api() {
      return { data: [
        { kind: "send", targetId: "target", turnId: "delegated", sourceId: "host" },
        { kind: "steer", targetId: "target", turnId: "delegated", sourceId: "editor" },
        { kind: "steer", targetId: "target", turnId: "manual", sourceId: "editor" },
      ] };
    },
    paint() {}, rerender() {}, markSources() {},
  });
  await view.refresh(true);
  assert.equal(view.sources.get("delegated").sourceId, "host");
  assert.equal(view.sources.has("manual"), false);
});

test("a human follow-up in an Agent turn keeps its ordinary user label", async () => {
  const cards = ["first", "steer", "other"].map((key, i) => ({
    key, dataset: { turnId: i < 2 ? "delegated" : "manual" },
    querySelector: () => null, classList: { remove() {} },
  }));
  const labeled = [];
  const view = Object.assign(Object.create(Collaboration.prototype), {
    sources: new Map([["delegated", { kind: "create" }]]),
    markSource: card => labeled.push(card.key),
  });
  const original = globalThis.document;
  try {
    globalThis.document = { querySelectorAll: () => cards };
    view.markSources();
    view.markSources();
    await Promise.resolve();
    assert.deepEqual(labeled, ["first"]);
  } finally {
    if (original) globalThis.document = original;
    else delete globalThis.document;
  }
});

test("one topic ID links host startup and activation across retries, then rotates on a new submission", async () => {
  const document = globalThis.document;
  const calls = [];
  const targets = [{ nodeId: "node" }, { nodeId: "node" }];
  const view = Object.assign(Object.create(Collaboration.prototype), {
    pending: { targets, prompt: "host" },
    getNode: () => ({ nodeId: "node" }), getThreadId: () => "",
    post: async (path, body) => {
      calls.push({ path, body });
      return { instructions: "create --original " + body.topicId };
    },
    select() {},
  });
  try {
    globalThis.document = { querySelector: () => ({ value: "/work" }) };
    const start = await view.prepare();
    const retry = await view.prepare();
    assert.match(start.config.topicId, /^[0-9a-f-]{36}$/);
    assert.equal(start.instructions, "create --original " + retry.config.topicId);
    await view.bind(retry, "host", "  task  ");
    assert.deepEqual(calls.map(c => c.path), ["render", "render", "configure"]);
    assert.ok(calls.every(c => c.body.topicId === start.config.topicId));
    assert.equal(calls[0].body.topic, undefined);
    assert.equal(calls[2].body.topic.text, "  task  ");
    assert.equal(await view.prepare(), null);
    view.pending = { targets, prompt: "host" };
    assert.notEqual((await view.prepare()).config.topicId, start.config.topicId);
    view.pending = { targets: [], prompt: "solo" };
    assert.equal((await view.prepare()).config.topicId, undefined);
  } finally {
    if (document) globalThis.document = document;
    else delete globalThis.document;
  }
});

test("lost activation replies reuse uploaded references only for the same pending files and Node", async () => {
  const view = Object.assign(Object.create(Collaboration.prototype), {
    pending: { topicId: "first" }, isImage: () => false, select() {},
    post: async () => { throw new Error("lost reply"); },
  });
  const file = { name: "original.txt" };
  let uploads = 0;
  const stage = (node, input = file) => view.stageInput(node, "task", [input], async () => ({
    nativeAttachments: [{ path: "/upload/" + ++uploads, name: input.name }],
  }));
  const initial = await stage("one");
  await assert.rejects(view.bind({ config: { targets: [{}] } }, "host", "task", initial.nativeAttachments), /lost reply/);
  assert.equal(await stage("one"), initial);
  assert.equal(uploads, 1);
  await stage("two");
  await stage("two", { ...file });
  view.pending = { topicId: "next" };
  await stage("two");
  assert.equal(uploads, 4);
});

test("only configuration carries the exact original prompt and uploaded references", async () => {
  let saved, selected;
  const view = {
    post: async (path, body) => { assert.equal(path, "configure"); saved = body; },
    select: id => { selected = id; },
    isImage: file => file.mime === "image/png",
  };
  const text = "  空白\n\n保留引号 ‘{{selected_agents}}’\t ";
  const files = [{ name: "ref.png", path: "/shared/ref.png", mime: "image/png" }];
  const config = { prompt: "instructions", targets: [{ engine: "claude" }, { engine: "codex" }] };
  await Collaboration.prototype.bind.call(view, { config }, "host", text, files);
  assert.equal(selected, "host");
  assert.equal(saved.topic.text, text);
  assert.deepEqual(saved.topic.attachments, [{ ...files[0], image: true }]);
  assert.equal(config.topic, undefined);
  await Collaboration.prototype.bind.call(view, { config: { ...config, targets: [] } }, "solo", text, files);
  assert.equal(saved.topic, undefined);
});

test("comparison reads only the created conversations, excluding sends and notifications", async () => {
  const overview = { rootId: "host", data: [
    { kind: "completion", targetId: "host" },
    { kind: "send", targetId: "other" },
    { kind: "create", targetId: "b", engine: "codex" },
    { kind: "create", targetId: "a", engine: "claude" },
  ] };
  let compared;
  await Collaboration.prototype.compare.call({
    overview, threadId: "host", dialog: { close() {} },
    batches: { enterCompare: async (_, members) => { compared = members; } },
  });
  assert.deepEqual(compared.map(m => m.threadId), ["a", "b"]);
});
