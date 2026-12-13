# Web console design

The administrator console shares one shell for device operations, Agent chat and
long-form output. Edit the framework-independent HTML, CSS and JavaScript in
`server/public/` and keep the embedded copy in `node/internal/webassets/web/`
in sync. Preserve control IDs, API behavior, CSP compatibility and the real-browser
shell and activity regressions.

## Optional dual HTTPS ingress

The default console uses one origin and caches only the offline page and its
dependencies. For two routes to the **same** Mira Server, set the following
Server environment variable. Keep the ordinary origin first.

```sh
MIRA_NODE_WEB_ROUTING='{"cookieDomain":"beta.example.test","origins":["https://beta.example.test","https://direct.beta.example.test:24443"]}'
```

Both HTTPS reverse proxies must preserve the external Host including the
nonstandard port, support WSS and streaming, and forward the original scheme.
Use `MIRA_SECURE_COOKIES=true` and enable `MIRA_TRUST_PROXY_HEADERS=true` only
behind those proxies with the backend unreachable directly. Configure
`MIRA_NODE_PREVIEW_INGRESSES` for both origins when using separate preview
ingresses. Keep each public hostname under the shared suffix trusted. See the
[authentication rules](../protocol/auth-v1.md#administrator). Changing between
host-only and shared mode requires signing in again. There is no database
migration or second login service.

Install and keep using one URL. The page, manifest, local history, drafts,
attachments and notification targets stay on that origin. The Server embeds
the two exact destinations in both public HTML pages and their CSP. Only those
two origins serve authenticated console traffic. A Node's [discovery document](../protocol/endpoint-discovery-v1.md)
does not grant browser access. Local storage retains only a route index and
the user's preference. The login page, device dashboard and conversation
menu expose **网络线路** with automatic selection, either preferred route,
round-trip times and a manual check.

- `endpoint-router.js` races unauthenticated `/healthz` checks at startup.
  The first success unblocks session reads. Two warm comparisons must both
  favor the other route by at least 30% and 20 ms to displace a healthy
  baseline. An unavailable preferred route falls back. A visible page checks
  every 60 seconds and on foreground, network changes or recovery.
- Network errors and HTTP 502/503/504 allow at most one alternate GET or
  HEAD attempt. Cancellation and authentication failures propagate. Writes
  are never automatically replayed by the router. The existing HTTPS frame
  transport owns retries of identical frames and receive cursors.
- Established WebSockets and SSE streams stay open across a latency change.
  A failed WebSocket handshake can try the other ingress before any RPC.
  Reconnecting Claude streams reuse the live cursor and durable polling.
  A lost response to a mutation can still require checking server state.
- The Service Worker preloads only the public asset list with SHA-256 integrity,
  without cookies. Installation is atomic. The shell version includes the
  routing metadata, CSP and asset hashes. A waiting release takes over after
  the old windows close. The worker ignores query strings when matching these
  public paths. It never stores API responses, preview data or private URLs.
  Keep a retired hostname trusted until clients have switched versions.
- After a complete install, reopening the original URL can work while its
  ingress is down. First use or loss of the browser cache still needs that
  URL to load the shell. Opening the other URL directly starts a separate
  origin with its own browser storage. Neither route covers a shared Server
  or database outage.

For acceptance, sign in, save an unsent draft and attachment, and wait for
Service Worker control. Stop the ingress serving the page and reopen the
original launch URL. Verify session continuity, draft contents, file access,
WSS and the HTTPS fallback. Reverse the outage and verify logout on both
origins. Test the installed mobile PWA on each target network before rollout.

## Layout and interaction

- Use semantic CSS tokens for canvas, surfaces, text, state and accent colors.
  Paper uses cool white, dark ink, a pale blue-gray sidebar and teal highlights. Twilight uses plum surfaces and lavender highlights throughout.
  Preserve existing `mira.theme` values (`light` and `dark`).
  Use square controls, thin lines and a distinct leading rule for selection.
  Animate view changes and panel entry once. Polling and streaming must leave
  stable containers in place. Both system reduced motion and `mira.motion` set
  to `reduced` disable decorative motion.
- The device view groups account bindings by approved Node. Each binding opens
  its existing account editor. Keep the all-account view for quotas and bulk
  navigation. Both views use the same account IDs and engine boundaries.
- Use continuous, dense lists for devices, audit events and debugging. Reserve
  cards for objects such as a Node. Use list/detail or list/Inspector layouts
  for files and tools. Keep selection, hover, status and focus meanings consistent.
- Give conversation prose a responsive 808–960 px maximum measure, comfortable
  line height, restrained user bubbles and collapsible tool details. Anchor the
  composer to the workspace. Start with a single row and grow with the draft.
  Narrow panes and touch devices reveal options on demand. The transcript
  scrolls behind floating navigation buttons to the top of the screen. Keep the
  Android status bar inset translucent and the title in the tab and details.
  The composer's top-edge highlight and input placeholder show
  routine activity, including thinking. The edge opens the details. Reserve
  visible notices for conditions needing attention, such as uncertain activity
  or a pending question.
- Keep primary navigation, logout, progress, cancellation and destructive actions
  reachable on narrow screens. Respect reduced motion, reduced transparency and
  forced-color preferences.

A pinned timeline floats over the reading surface without changing scroll
position. In comparison mode it occupies space above the columns so that column
controls remain visible. Preserve horizontal position on batch and column updates.
Compare each selected root on a common time axis. Keep independent projection
cursors and label partial results when one read fails. A running lane must
never extend another conversation's inactive events.

A comparison can be a persisted batch or an ordered set of two to six existing
conversations selected in Activity. The latter uses the `peers` route parameter
and does not change batch membership. Only the first recipient starts selected
for such comparisons. The latest-answer view keeps unanswered questions and
errors visible. Identical text questions can share a heading. Quoting another
reply appends to an unsent draft and selects the destination column. Browser
drafts, attachments and selected recipients belong to that comparison, separate
from each individual conversation.

## Submission and conversation history

Keep Web submission single-flight from App Server connection through thread
creation and turn start. A Web-created thread carries a UUID `miraRequestId`.
The broker coalesces concurrent duplicates, strips the field before forwarding
to Codex and persists the successful result in PostgreSQL. A retry after a lost
response must resolve to the original thread. Native `turn/start` can steer an
active turn on the same account and runtime. Preserve its running state and turn ID.

Show submission feedback immediately for that thread and turn. Clear it on
first non-empty assistant prose, failure, completion or disconnect. Empty
reasoning and ordinary lifecycle events do not create transcript cards.
Keep expanded tool bodies and the reader's scroll position across updates.
Read the [activity projection](../protocol/codex-transcript.md) and
[transcript rendering rules](transcript-rendering.md) before changing live or stored rendering.

Display inline images only from typed image content in canonical model-facing
items, independently of tool details. Key them by raw record sequence and content
position and lazily read the saved bytes from the active generation. For file
links in prose, the producing Node must first resolve the reference against its
home and the turn's working directory. Apply the same actions on every surface.
See [ThreadStore transcript reads](../protocol/thread-store-v2.md) and
[file references and previews](file-preview-design.md).

## Other console features

- [New conversations](new-conversation.md) covers draft suggestions, directory
  selection and the account of the last message sent on the machine.
- [Sidebar pagination](thread-list-pagination.md) covers root conversations,
  expansion of direct children and merging loaded pages.
- [Conversation indexing](conversation-index.md) covers searchable prose, tool
  skeletons, generation scoping, deletion and rebuilding.
- [Client caching](web-client-cache.md) covers disposable IndexedDB copies,
  revalidation and which state must come from the Server.
- [Token usage](thread-token-usage.md) and [account costs](account-cost-projection.md)
  cover self and descendant totals, archived children, fork accounting and
  partial results independently of sidebar pagination.
