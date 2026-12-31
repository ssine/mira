# Web client cache

The Web console renders the last known state immediately and revalidates it in the
background. PostgreSQL remains the only source of truth: every browser copy is
disposable, may be stale, and is replaced by the next successful Server read.

## Storage

`client-cache.js` stores copies in the IndexedDB database `mira-client-cache`:

- `snapshots` hold small whole-view values: the root conversation list (at most 400
  non-archived rows with pager projects and collaboration directory links), the Node list, model catalogs per Node and
  account (at most 24), cost estimates (at most 300) and residency observations.
- `entries` hold per-conversation transcripts, with `meta` recording each entry's
  size and last use. Entries are evicted least recently used first once the total
  exceeds 256 MB or 400 entries; a single entry larger than 64 MB is not stored.
  Outside the Android app, opened Codex conversations store their whole outline (every message and tool
  skeleton, see `conversation-index.md`); conversations never opened are not
  prefetched.

Every record in `mira-client-cache` carries the Server version reported by `/healthz`. A different version
never reads it, so projection changes between releases cannot surface old shapes.
Writes are coalesced per key and flushed after one second (at most every 30
seconds for a copy above 1 MiB), when switching
conversations, and when the page is hidden. A write may be a function evaluated at
flush time; it returns `undefined` to keep the previous copy when the current state
is inconsistent. Signing out clears the whole database. Storage failures (quota,
private browsing) only lose copies.

## History images

The main transcript and comparison view share a cache of compressed image
Blobs. Each page retains up to 32 MiB in memory. A separate IndexedDB database,
`mira-history-images`, retains up to 256 MiB per origin. Both tiers are LRU
with a 2,048-entry limit each. The disk index and blobs change in one transaction.
Quota or storage failures leave the network reader usable.

Keys are the Server's relative image references, including the store, thread,
generation, item sequence and content index for Codex, or the session and
record coordinates for Claude and Antigravity. Switching routes within the same
page keeps the key. Live files, grants and inline images are excluded.
Identical reads in one page share an in-flight download until the last reader
leaves. Only a successfully decoded image is admitted. Each card still releases
its own object URL on removal. Android background release drops the memory tier.

A verified login or session enables reuse. The database stores a one-way,
domain-separated fingerprint of the stable session proof, never the proof
itself. Changing sessions discards the old disk contents. Logout or an explicit
authentication failure cancels pending jobs, clears the cache and tells other
tabs on the origin. Removing a conversation or observing a newer Codex generation
evicts obsolete images. API responses remain `no-store` and outside the Service
Worker cache. No image is prefetched.

## Android app

The native Android bridge selects the paged reader even on an unfolded phone.
Its separate `tail:` keys avoid deserializing old `transcript:` entries. The
Codex copy is the latest Server page (target 60 items, preserving record
boundaries) and its own older cursor. Expanded tool bodies are local to each
card. Claude and Antigravity copies keep up to 200 durable events ordered by
sequence, with an exclusive cursor for earlier events. Drafts and attachments
have separate storage. Older pages remain available from the Server.

After a minute hidden, or on a browser freeze, the app releases rendered bodies
and image blobs. When safely following the latest reply it can also discard
older loaded pages. Reading back keeps the rows and their heights for return.
The delay is best effort because WebView can suspend timers. A destroyed WebView
reopens at the latest reply. This does not change Android service lifetimes.

`tests/android_reader_browser.py` uses Camoufox with a simulated native bridge
to exercise the paged reader, draft and attachment recovery, history jumps,
background release, missed pages, tool details and live output.

## What is shown from cache

- **Sidebar and Nodes.** After login the cached list, Node selectors, residency and
  costs render before the first request completes. Cached rows that the first roots
  read does not confirm are dropped. Cached rows never restore running state: the
  activity indicator waits for the Server. Opening a conversation whose row is
  still an unconfirmed copy reads its metadata (account, Node, title) first and
  falls back to the copy only when that read fails.
- **Transcripts.** A Codex transcript is saved only when it has no history gap and a
  known tail version; on reopen it is synchronized incrementally from the cached
  cursor. A complete outline (`outline: true`) is synchronized with one
  `?outline=1&after=` read however far behind it is, and never pages older
  history; paged copies keep the rules below. Prose contents render within the reading viewport plus half a screen
  on either side; offscreen bodies retain source data and measured height without
  Markdown DOM. Folded tool/thinking groups retain complete summaries and no child
  DOM. Expanded groups use height placeholders and create only nearby tool cards;
  individual folded details do not parse or mount their bodies. This follows
  viewport size and actual content heights, rather than a fixed message count.
  A generation change or an item gap larger than 600
  discards the copy. A Claude transcript is saved as recorded history changes,
  including while a turn is running, and before switching conversations. On reopen
  the cached rows are shown at the latest reply, and the first latest-page read
  keeps the older cached rows only when the new page overlaps them. Execution state
  still comes from the Server, independently of the cached transcript.
- **Models.** A cached catalog is used immediately and refreshed in the background
  after five minutes; explicit refresh always reads the Node.
- **Residency.** The cache circle keeps its last observation. After three minutes or
  a failed check it is dimmed (`data-stale`) with an explanatory tooltip instead of
  disappearing. Visible rows are rechecked every 60 seconds, the open conversation
  every 15 seconds.

## Request reduction

- Node reads are shared by concurrent callers and reused for 15 seconds during
  navigation and 5 seconds in dialogs and the account sidebar.
- Sidebar cost estimates for an unchanged usage snapshot are reused for five
  minutes; rows with the same generation but new usage wait at least 30 seconds.
  The open details panel still rechecks every 10 seconds because descendants can
  keep running under an unchanged parent.
- Push subscriptions are re-registered only when the endpoint changes or the last
  registration is older than 12 hours.
- Startup requests the administrator session and `/healthz` in parallel, and starts
  the thread list and Node reads without waiting for each other.

`tests/client_cache_browser.mjs` checks version isolation, lazy writes, oversized
entries, LRU eviction, removal and clearing against Chromium's IndexedDB.
`tests/transcript_cache_browser.py` checks viewport rendering of a large
Codex cache, lazy grouped tools, viewport retention, tail synchronization and
generation replacement through Camoufox.
`tests/claude_cache_browser.mjs` checks active-turn snapshots in a portrait viewport,
reopening at the latest reply before the history request returns, and updating the
copy after revalidation.
