# Web conversation pagination

The Web sidebar loads root conversations separately from Codex subagents. A root
is a thread with no parent in the current archive filter; missing parents and
cycles cannot hide a conversation. Ordinary forks remain roots. A complete,
lightweight project directory keeps old projects reachable even when their
conversations are not in the first page.

The engine catalogs count a main session created by another Agent as a root
in its execution directory. The sidebar reads `GET /v1/collaboration/parents?archived=0`
alongside the global roots page to reconcile those counts across engines.
This administrator read scans at most 500 creation links per page. Continue with
`cursor=nextCursor` until the cursor is empty, even after an empty page. Only
links with both endpoints in the current archive filter are returned. Each link
supplies the two IDs, engines and the child's Node and cwd. The sidebar subtracts
each nested session once from its original project, including off-page sessions.
It fetches missing ancestor summaries for recent children and reads older
participants on expansion. If a parent cannot be read, a loaded child remains
accessible at its own cwd. Native ownership and execution directories never change.

`GET /v1/codex/threads?storeId=personal&view=roots&limit=50&archived=0`
returns `{paged, data, projects, total, nextCursor}`. Limits are 1–100 (default 50).
The legacy endpoint without `view` retains its existing contract.

- `view=roots`: optionally filter by the opaque `projectKey` from `projects`.
  Each project has `key`, `nodeId`, `cwd`, and a root conversation `count`.
- `view=children&parentThreadId=…`: paginate direct children only. Grandchildren
  are requested on their own expansion. Returned summaries include `childCount`,
  `subagentCount`, and `listRoot`; counts follow the current archive filter.
- `view=path&threadId=…`: return the selected thread and ancestors, at most
  `limit` rows. Continue from `nextParentId` for deeper trees.
- `view=refresh&id=…&id=…`: refresh at most 100 known IDs. `removed` identifies
  rows that were deleted or left the archive filter.
- `head=1` on roots/children reads the current first page without allocating or
  advancing a cursor. It discovers newly created conversations during polling.

Cursors retain ordered IDs, so concurrent recency changes do not skip older
conversations. They are scoped to store, view, project/parent and archive filter.
The process-local LRU has a 32 MiB budget, 128 entries and a 15-minute idle TTL.
Expiry/eviction returns HTTP 410 `thread_cursor_expired`; the Web restarts that
page stream while retaining and deduplicating already loaded rows. A single
snapshot exceeding the budget returns HTTP 503 `thread_page_busy`. Server
restarts may expire cursors; history remains in PostgreSQL.

Navigation reads IDs and project/parent/recency metadata across the selected
store, with a short (3-second), bounded directory cache. It does not enrich every
thread from history. Only the requested page receives lifecycle, read state and
usage summaries. Archive/delete operations invalidate the directory immediately.
Descendant activity advances root recency even when descendants are not loaded.
This is still a linear directory scan when its cache misses; it is not a constant
cost query for arbitrarily large stores.

The Web initially loads 50 recent roots and merges later project/child pages.
Opening a project history or a subagent disclosure is a single action: the client
drains every remaining page for that view and key, then paints once, so the user
never steps through a per-page control and already-visible rows never reorder
between intermediate renders. Expansion stops at a bounded page cap and on
failure; only then does a manual retry control appear. Filter epochs discard old
responses. Collapsed children have no descendant DOM. An open subagent disclosure lists
the 5 most recently active children (plus the selected conversation and its
ancestry); a "显示全部 N 个子 Agent" button reveals the rest, remembered for that
parent until the page reloads.
Polling refreshes the current conversation and visible sidebar rows, with root
head discovery every 10 seconds and at most two expanded child-head checks per
poll. It does not repeatedly reload all previously visited pages. Structural
renders retain disclosure state, focus and sidebar scroll position.

The sidebar polls the administrator-only `GET /v1/collaboration/activity` once
per activity refresh. Its `waiting` array lists the IDs of delegating conversations,
their creation ancestors in the same run and the host. The server derives this
set from pending requests and completion notifications, including those outside
the loaded pages. Only idle rows use the lighter blue background. The snapshot
does not change turn state, read positions or composer controls.

Opening a conversation reads its transcript independently of root and ancestor
lists. A failed or unfinished first page retries the paged endpoint; only a
successful non-paged response enables the legacy list fallback. Late ancestor
responses cannot change the selected conversation.

Cold history summaries are enriched in batches of 10 and cached after each
completed batch. Cancellation preserves completed work, so retries can progress.
The visible-assistant lookup uses the existing partial index plus a narrower
candidate predicate and reads one candidate per thread at a time. It retains only
scalar scan positions, avoiding accumulation of tool-output bodies. Canonical JSON,
including escaped NUL, stays unchanged. These are process-local derived caches;
a restart still requires cold reads.

Token and cost statistics are independent of pagination: a parent's totals include
all descendant threads, including archived children, and exclude copied pre-fork
usage. They are fetched for visible rows on demand with bounded concurrency. The
child disclosure's activity text explicitly describes expanded rows; it does not
present a partially loaded status count as a whole-tree total. See
[Token accounting](thread-token-usage.md).

Regression coverage: `thread_pages_test.mjs`, `thread_pages_browser.mjs`, and
`views/thread_pages_test.go` (PostgreSQL tests use
`MIRA_VIEWS_TEST_DATABASE_URL`).
