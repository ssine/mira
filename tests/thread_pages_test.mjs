import test from 'node:test';
import assert from 'node:assert/strict';
import { ThreadPager, mergeThreadPages } from '../server/public/thread-pages.js';
import { conversationPageReader, withCollaborationDirectory } from '../server/public/conversation-pages.js';
import { buildThreadTree } from '../server/public/thread-list.js';

const page = (ids, nextCursor = null) => ({ paged: true, data: ids.map(threadId => ({ threadId, generation: 1, itemCount: 1 })), nextCursor, total: 120 });
test('pages merge; head discovery preserves cursor and existing pages', async () => {
  let rows = [], calls = [];
  const pager = new ThreadPager(async query => { calls.push(Object.fromEntries(query)); return query.has('head') ? page(['new']) : query.has('cursor') ? page(['old']) : page(['first'], 'cursor'); }, result => rows = mergeThreadPages(rows, result.data));
  await pager.load('roots', 'project');
  await pager.load('roots', 'project', true);
  assert.equal(pager.state('roots', 'project').cursor, 'cursor');
  await pager.load('roots', 'project');
  assert.deepEqual(rows.map(row => row.threadId), ['first', 'new', 'old']);
  assert.equal(calls[2].cursor, 'cursor');
});
test('expired cursors restart without discarding already loaded rows', async () => {
  let rows = [], count = 0;
  const pager = new ThreadPager(async query => {
    if (query.has('cursor')) throw Object.assign(new Error('expired'), { code: 'thread_cursor_expired' });
    return ++count === 1 ? page(['first'], 'expired') : page(['new', 'first'], 'fresh');
  }, result => rows = mergeThreadPages(rows, result.data));
  await pager.load('children', 'parent');
  await pager.load('children', 'parent');
  assert.deepEqual(rows.map(row => row.threadId), ['first', 'new']);
  assert.equal(pager.state('children', 'parent').cursor, 'fresh');
});
test('duplicate loads coalesce and old-filter responses are ignored', async () => {
  let resolve, accepted = 0;
  const pager = new ThreadPager(() => new Promise(done => resolve = done), () => accepted++);
  const first = pager.load('roots');
  assert.equal(pager.load('roots'), first);
  pager.reset(true);
  resolve(page(['old-filter']));
  assert.equal(await first, undefined);
  assert.equal(accepted, 0);
  assert.equal(pager.state('roots').started, false);
});
test('failed loads retain cursor and can be retried', async () => {
  let fail = false;
  const pager = new ThreadPager(async () => { if (fail) throw new Error('offline'); return page(['row'], 'next'); }, () => {});
  await pager.load('children', 'parent');
  fail = true;
  await assert.rejects(pager.load('children', 'parent'), /offline/);
  assert.equal(pager.state('children', 'parent').cursor, 'next');
  assert.equal(pager.state('children', 'parent').loading, false);
  fail = false;
  await pager.load('children', 'parent');
  assert.equal(pager.state('children', 'parent').error, null);
});
test('expanding drains every page and renders once', async () => {
  const calls = [];
  let changed = 0, rows = [];
  const pager = new ThreadPager(async query => {
    calls.push(query.get('cursor'));
    const offset = Number(query.get('cursor') ?? 0);
    return page([`row-${offset}`, `row-${offset + 1}`], offset + 2 < 6 ? String(offset + 2) : null);
  }, result => rows = mergeThreadPages(rows, result.data), () => changed++);
  await pager.loadAll('children', 'parent');
  assert.deepEqual(rows.map(row => row.threadId), ['row-0', 'row-1', 'row-2', 'row-3', 'row-4', 'row-5']);
  assert.equal(calls.length, 3, 'one request per page; the final page reports no cursor');
  assert.equal(pager.state('children', 'parent').done, true);
  assert.equal(pager.state('children', 'parent').loading, false);
  assert.equal(pager.state('children', 'parent').quiet, false);
  assert.equal(changed, 2, 'a start paint for feedback and one completion paint, never one per page');
  await pager.loadAll('children', 'parent');
  assert.equal(calls.length, 3, 'a finished list is not read again');
});

test('expansion is coalesced and bounded', async () => {
  let requests = 0, resolveFirst;
  const pager = new ThreadPager(query => {
    requests++;
    if (requests === 1) return new Promise(done => resolveFirst = done);
    return Promise.resolve(page(['row'], 'next'));
  }, () => false, () => {});
  const first = pager.loadAll('roots', 'project');
  assert.equal(pager.loadAll('roots', 'project'), first, 'concurrent expansions share one drain');
  await null;
  await null;
  resolveFirst(page(['row'], 'next'));
  await first;
  assert.equal(pager.state('roots', 'project').expanded, true);
  const bounded = new ThreadPager(async () => page(['row'], 'always'), () => false, () => {});
  await bounded.loadAll('roots', 'project', 3);
  assert.equal(bounded.state('roots', 'project').done, false, 'the cap leaves the cursor resumable');
  assert.equal(bounded.state('roots', 'project').cursor, 'always');
});

test('a failed drain keeps the cursor and can be retried', async () => {
  let fail = false;
  const pager = new ThreadPager(async query => {
    if (fail) throw new Error('offline');
    return page(['first'], query.has('cursor') ? null : 'cursor');
  }, () => true, () => {});
  fail = true;
  await assert.rejects(pager.loadAll('roots', 'project'), /offline/);
  assert.equal(pager.state('roots', 'project').quiet, false, 'a failure always releases the paint gate');
  assert.equal(pager.state('roots', 'project').allPromise, null);
  assert.equal(pager.state('roots', 'project').error, 'offline');
  fail = false;
  await pager.loadAll('roots', 'project');
  assert.equal(pager.state('roots', 'project').error, null, 'a retry clears the previous failure');
  assert.equal(pager.state('roots', 'project').done, true);
});

test('refresh removes explicit rows and refuses older history generations', () => {
  const before = [{ threadId: 'parent', generation: 2, itemCount: 1, childCount: 100 }, {threadId:'removed'}];
  const after = mergeThreadPages(before, [{threadId:'parent',generation:1,itemCount:100}], ['removed']);
  assert.deepEqual(after, [before[0]]);
  const partial = mergeThreadPages(after, [{threadId:'parent',generation:2,itemCount:2}]);
  assert.equal(partial[0].childCount, 100);
});
test('unloaded descendants retain server counts and canonical cycle roots', () => {
  const { roots } = buildThreadTree([
    {threadId:'root', parentThreadId:'child', listRoot:true, subagentCount:100},
    {threadId:'child', parentThreadId:'root', subagentCount:50},
  ]);
  assert.equal(roots.length, 1);
  assert.equal(roots[0].threadId, 'root');
  assert.equal(roots[0].descendantCount, 100);
  assert.equal(roots[0].children[0].descendantCount, 50);
});
test('a background head read neither consumes nor blocks a user page request', async () => {
  let resolveHead, changed = 0;
  const pager = new ThreadPager(query => query.has('head') ? new Promise(done => resolveHead = done) : Promise.resolve(page(['row'], 'next')), () => false, () => changed++);
  await pager.load('roots', 'project');
  const background = pager.load('roots', 'project', true);
  assert.equal(pager.state('roots', 'project').loading, false);
  await pager.load('roots', 'project');
  assert.equal(pager.state('roots', 'project').cursor, 'next');
  const renders = changed;
  resolveHead(page(['row']));
  await background;
  assert.equal(pager.state('roots', 'project').cursor, 'next');
  assert.equal(changed, renders, 'unchanged head reads preserve DOM and focused controls');
});

test('multi-engine project expansion keeps pagination enabled and collaboration ancestors after Codex finishes', async () => {
  const daoKey = JSON.stringify(['node-1', '/work/dao']);
  const otherKey = JSON.stringify(['node-1', '/work/other']);
  const make = (threadId, engine, cwd = '/work/dao', updatedAt = '2026-12-20T00:00:00Z') =>
    ({ threadId, engine, runtimeNodeId: 'node-1', cwd, updatedAt, generation: 1, itemCount: 1, archived: false });
  const other = make('other-1', 'codex', '/work/other', '2026-12-25T00:00:00Z');
  const host = make('host-older', 'antigravity', '/work/host', '2026-12-01T00:00:00Z');
  const codexDao = [make('codex-1', 'codex'), make('codex-2', 'codex')];
  const claudePages = [
    [make('claude-1', 'claude'), make('claude-2', 'claude')],
    [make('claude-3', 'claude'), make('claude-4', 'claude')],
    [make('claude-5', 'claude'), make('claude-child', 'claude')],
  ];
  const agyDao = [make('agy-1', 'antigravity')];
  const edges = [{ threadId: 'claude-child', parentId: 'host-older', engine: 'claude', parentEngine: 'antigravity', runtimeNodeId: 'node-1', cwd: '/work/dao' }];
  const api = async url => {
    const parsed = new URL(url, 'https://example.test');
    const q = parsed.searchParams;
    if (parsed.pathname === '/v1/collaboration/parents') return { data: edges };
    if (parsed.pathname === '/v1/antigravity/conversations/host-older') return host;
    const isDao = q.get('projectKey') === daoKey;
    if (parsed.pathname === '/v1/codex/threads') {
      const projects = [{ key: daoKey, nodeId: 'node-1', cwd: '/work/dao', count: 2, updatedAt: '2026-12-20T00:00:00Z' },
        { key: otherKey, nodeId: 'node-1', cwd: '/work/other', count: 1, updatedAt: '2026-12-25T00:00:00Z' }];
      return { paged: true, projects, data: isDao ? codexDao : [other, ...codexDao], nextCursor: null };
    }
    if (parsed.pathname === '/v1/claude/conversations') {
      const index = Number(q.get('cursor') ?? 0);
      const projects = [{ key: daoKey, nodeId: 'node-1', cwd: '/work/dao', count: 6, updatedAt: '2026-12-20T00:00:00Z' }];
      return { paged: true, projects, data: claudePages[index], nextCursor: index + 1 < claudePages.length ? String(index + 1) : null };
    }
    if (parsed.pathname === '/v1/antigravity/conversations') {
      const projects = [{ key: daoKey, nodeId: 'node-1', cwd: '/work/dao', count: 1, updatedAt: '2026-12-20T00:00:00Z' }];
      return { paged: true, projects, data: isDao ? agyDao : agyDao, nextCursor: null };
    }
    throw new Error(`unexpected request: ${url}`);
  };
  let rows = [];
  const pager = new ThreadPager(
    withCollaborationDirectory(conversationPageReader(api, id => rows.find(r => r.threadId === id)?.engine || 'codex'), api, () => ({
      edges: pager.collaborationEdges,
      threads: rows,
      cached: null,
    })),
    incoming => {
      rows = pager.enabled ? mergeThreadPages(rows, incoming.data ?? [], incoming.removed) : [...(incoming.data ?? [])];
      return true;
    },
  );
  await pager.load('roots', '', true);
  assert.equal(pager.enabled, true);
  await pager.loadAll('roots', daoKey);
  assert.equal(pager.enabled, true, 'exhausting Codex before Claude must never disable pagination');
  assert.deepEqual(rows.map(r => r.threadId).sort(), [
    'agy-1', 'claude-1', 'claude-2', 'claude-3', 'claude-4', 'claude-5', 'claude-child',
    'codex-1', 'codex-2', 'host-older', 'other-1',
  ]);
  assert.deepEqual(pager.projects.map(p => p.key).sort(), [daoKey, otherKey].sort());
});

test('scoped or cursor pages never disable pagination, while an unpaged global roots read enables legacy fallback', async () => {
  const pager = new ThreadPager(async query => {
    if (query.get('view') === 'roots' && !query.has('projectKey') && !query.has('cursor')) {
      return query.has('head') && pager.enabled ? { data: [{ threadId: 'legacy' }] } : page(['head'], 'next');
    }
    return { data: [{ threadId: 'partial' }], nextCursor: null };
  }, () => true);
  await pager.load('roots', '');
  assert.equal(pager.enabled, true);
  await pager.load('roots', '');
  assert.equal(pager.enabled, true, 'cursor continuation cannot disable pagination');
  await pager.load('roots', 'project');
  assert.equal(pager.enabled, true, 'project page cannot disable pagination');
  await pager.load('children', 'parent');
  assert.equal(pager.enabled, true, 'child page cannot disable pagination');
  await pager.load('roots', '', true);
  assert.equal(pager.enabled, false, 'unpaged global roots response still falls back to legacy mode');
});
