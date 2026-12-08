# Web console design

The administrator console shares one shell for device operations, Agent chat and
long-form output. Edit the framework-independent HTML, CSS and JavaScript in
`server/public/` and keep the embedded copy in `node/internal/webassets/web/`
in sync. Preserve control IDs, API behavior, CSP compatibility and the real-browser
shell and activity regressions.

## Layout and interaction

- Use semantic CSS tokens for canvas, surfaces, text, state and accent colors.
  Light is the default theme and dark is a persisted choice. Keep the shell
  compact, with small control radii and thin borders. Reserve translucent
  surfaces for narrow navigation or temporary floating feedback.
- Use continuous, dense lists for devices, audit events and debugging. Reserve
  cards for objects such as a Node. Use list/detail or list/Inspector layouts
  for files and tools. Keep selection, hover, status and focus meanings consistent.
- Give conversation prose an approximately 808 px reading measure, comfortable
  line height, restrained user bubbles and collapsible tool details. Anchor the
  composer to the workspace. Its top-edge highlight and input placeholder show
  routine activity, including thinking. The edge opens the details. Reserve
  visible notices for conditions needing attention, such as uncertain activity
  or a pending question.
- Keep primary navigation, logout, progress, cancellation and destructive actions
  reachable on narrow screens. Respect reduced motion, reduced transparency and
  forced-color preferences.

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
