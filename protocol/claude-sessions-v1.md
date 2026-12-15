# Claude sessions v1

The `/v1/claude/` API controls the Node-local native Claude worker. It is independent
of Codex App Server and ThreadStore. Native session IDs, transcript lines and SDK
events are retained; shared UI objects are projections only.

## Administrator operations

Use Mira's existing administrator session; mutations require `X-Mira-CSRF`.

- `POST runtimes/{nodeId}/prepare`: asynchronously prepare the pinned native CLI.
- `POST runtimes/{nodeId}/status`: bounded preparation/status observation.
- `POST runtimes/{nodeId}/describe`: read native models and local account metadata.
- `GET sessions?archived=0&offset=0`: paged conversation list (`data`, `nextOffset`).
- `POST sessions`: `{requestId,nodeId,cwd,title?,model?}`. UUID request IDs replay
  the same creation; changed creation bodies conflict.
- `GET sessions/{id}`: metadata, active turn, revision, and mirror state.
- `PATCH sessions/{id}`: `{title?,archived?}`.
- `POST sessions/{id}/turns`: `{requestId,text,nodeId?,cwd?,model?,effort?,fastMode?,attachments?,
  continueAcknowledgedHistory?}`. Attachment entries have native `path`, `name`,
  and `mime`. The worker appends their names and paths to the user text; it does
  not inline file contents, so the agent reads attachments with its own tools. Request ID is the durable turn ID. Exact replay returns that ID,
  including after worker exit; it never dispatches again. Active turns conflict.
- `POST sessions/{id}/fork`: `{requestId,lastTurnId?}` creates an independent
  session truncated at the end of `lastTurnId` (or the latest completed/interrupted
  turn when omitted). Rejects `incomplete` sessions, active turns, and failed turns
  (409); replays idempotently by `requestId` and conflicts on parameter mismatch.
  Native root transcript entries (`subpath = ''`) are hydrated if frozen, truncated
  at the target turn's boundary, rewritten to the new `sessionId`, and stripped of
  `cost-state` records; cloned turns are marked `inherited = true` and excluded from
  `mira_claude_usage_deltas` so post-fork session totals and account spend start
  fresh (`scope: "fork"`). Ordinary forks stay independent roots without cloning
  subagent transcripts.
- `POST sessions/{id}/steer`: `{requestId,expectedTurnId,text,attachments?}` adds
  input to the running turn (see [Adding input to a running turn](#adding-input-to-a-running-turn)).
- `POST sessions/{id}/read`: `{generation,itemCount}` advances the shared Web read
  position (generation 1, event sequence). Conversation summaries include
  `readState`; see `docs/web-read-state.md`.
- `POST sessions/{id}/interrupt`: request native interruption and allow mirror flush.
  Added input the model has not read yet is discarded.
- `POST sessions/{id}/answer`: `{questionId,answers}` for a question emitted by
  the currently active turn. The Node forwards it to the waiting native tool.
- `POST sessions/{id}/reconcile`: inspect the owning Node. An absent worker closes
  an otherwise active turn as failed with incomplete persistence only with the
  execution evidence described below. An unconfirmed observation returns 409.
  This is also performed automatically without an open browser.
- `GET sessions/{id}/events?after=N`: up to 200 raw event envelopes and a cursor.
- `GET sessions/{id}/events?view=transcript&before=N`: latest/older events without
  stream deltas, returned chronologically with `cursor` and `earliest`. `before=0`
  starts at the newest page. Pages stop near 4 MiB, allowing one larger native
  record to remain atomic. There is no whole-history count limit.
- `GET sessions/{id}/history?subpath=...`: equivalent paging for raw transcript
  entries (also accepts `view=transcript&before=N`).
- Event pages also return `more` (schema 45 Servers): `true` only when rows remain
  beyond this page, in either direction. Clients poll again immediately instead
  of waiting a fixed interval, so a fast stream cannot outpace one page per tick.
- `scope=root` on `events` (both directions) omits rows the root view never
  renders: subagent `assistant`/`user`/`stream_event` rows (non-null
  `parent_tool_use_id`, read through the subagent's own `history`) and
  `system/thinking_tokens`. One page examines at most 2000 raw rows; `cursor` and
  `earliest` advance past omitted rows, so a page may be empty while `more` is
  true. Unscoped reads are unchanged and remain the raw event stream.
- `GET sessions/{id}/children`: independent transcript IDs/subpaths, source kind,
  root ID and nullable known parent ID. No guessed nested ancestry.

New ownership is reserved under a session row lock, with an increasing revision,
only when no active turn exists. The worker's native session ID remains unchanged.
An accepted command whose reply is lost stays reserved until a completion or an
explicit negative observation from its owning Node. History status `incomplete`
remains historical evidence. Session and conversation reads additionally expose
`historyAcknowledgementRequired`: accepted `continueAcknowledgedHistory:true` turn
requests cover earlier gaps, but a mirror failure or reconciled unacknowledged exit
at or after that turn's revision requires a new acknowledgement. Turn acceptance
checks this projection under the session lock. No acknowledgement marks missing
history as repaired; older clients may still conservatively ask on every turn.

### Execution reconciliation

Server polls active reservations in pages of 64 with eight bounded probes, on a
five-second timer. New `starting` reservations get 35 seconds to dispatch before
automatic absence checks. Recent observations are a disposable bounded cache,
valid for 20 seconds; missing, expired or offline observations show `unknown`.
`activeTurn` remains the concurrency reservation, not proof of current execution.

Nodes advertising `claudeExecutionStatusV1` support the private `claude/reconcile`
action with `{runtimeId,turnId}`. Replies include `expectedRuntimeId`, current
`runtimeId`, `turnId`, and `state` (`running`, `stopped`, `unknown`). In the same
runtime, absent turns are fenced under the start lock before returning `stopped`
with `proof:turn_fenced`. Delayed starts are rejected. At the 4096-fence bound,
new negative observations remain unknown rather than evicting a live fence.

A different runtime may return `stopped` with `proof:runtime_closed` only when
the previous manager left a closed-runtime receipt after rejecting new starts,
stopping its workers, cleaning up their process trees and receiving all process
Wait acknowledgements. Shutdown allows five seconds to drain, then three seconds
to reap. Receipts under `runtimes/claude/closed-runtimes` retain 128 runtime IDs;
they contain no conversation data and are never a history store. Missing receipts
(hard crashes, older Nodes, or retention) mean unknown. Detached external work is
outside this worker-liveness contract. Legacy Nodes can confirm a live turn but
their empty process map is insufficient to release a reservation.

Finalization rechecks session, turn, Node, revision and runtime under the session
lock, marks the turn failed and persistence incomplete, releases the reservation,
and appends `mira_execution_stopped` with the observed proof. Repeated probes are
idempotent. Late native events remain raw history but cannot replace a terminal
status. Reconciliation never resubmits prompts, repeats tools, recovers missing
history, or treats elapsed time alone as proof of termination.

## Node storage operations

These require the existing approved Node Bearer credential. Every request carries
`X-Mira-Claude-Turn` and `X-Mira-Claude-Revision`. Server verifies the session's
current Node/revision and that turn's immutable ownership. No database credential
or additional security identity is introduced.

- `POST sessions/{id}/entries?subpath=&operationId=UUID`: native JSONL, one object
  per line, transactionally streamed into PostgreSQL. Each record is bounded to
  64 MiB; total stream length is not capped. Retain all fields and escaped NUL.
- `GET sessions/{id}/entries?subpath=`: ordered native JSONL stream.
- `GET sessions/{id}/subkeys`: `{subkeys:[...]}` for native child transcripts.
- `POST sessions/{id}/events`: `{eventId:UUID,payload:object}`. SDK messages are
  unchanged. Adapter lifecycle records use `mira_user`, `mira_steer`,
  `mira_steer_rejected`, `mira_question`, `mira_answer`, `mira_interrupt_requested`,
  `mira_error`, and `mira_completed`. Server reconciliation may additionally append
  `mira_execution_stopped` with `degraded:true`. Question event IDs equal question IDs and
  `mira_steer` event IDs equal steer request IDs. Other IDs are independent UUIDs.

Root transcript subpath is empty. Child paths are opaque relative paths up to
1024 characters; absolute, backslash, traversal and NUL paths are rejected.
Native CLI project keys may change with the chosen workspace; lookup is by the
managed session UUID and subpath. The adapter rejects unexpected native session IDs.

An append receipt hashes the exact body and subpath. Replaying an operation with
another body/key/session conflicts. Entries carrying `uuid` deduplicate within
one transcript; UUID-less metadata is retained on distinct operations. Event
receipts likewise reject reuse with changed payload, session or turn. Commit
receipt lookup and inserts share a transaction and session serialization lock.

`mira_completed` acknowledges that native execution and its pending mirror writes ended; it carries failure,
interruption and mirror degradation separately. `system/mirror_error` marks the
session incomplete, even if a later result reports successful model execution.
Neither a failed batch nor a missing display event authorizes replaying tool effects.

### Event batches and live relay (schema 45 Servers)

The Node forwards managed worker reads and writes through the same authenticated
HTTP API. The worker's private transport accepts only events, transcript entries
and subkey reads for its bound session. It preserves cache headers, operation IDs
and streaming bodies. Server credentials stay with the Node.

Turn `start` parameters carry `eventBatchV1:true` when the Server accepts batches.
Such workers post `POST sessions/{id}/events` as `{items:[...]}`, in native event order:

- Durable items `{eventId:UUID,payload}` are appended in one transaction under
  one session lock, with the same idempotency and conflict rules as single events.
- Ephemeral items `{ephemeral:true,payload}` (`stream_event` and
  `system/thinking_tokens`) are **not stored**. Server relays them to live
  subscribers positioned after the session's latest durable seq (`afterSeq`).
- The reply is `{ok:true,seq}`, the latest durable seq. A lost reply is retried
  with the identical body. An empty `items` array is a heartbeat.
- Every accepted write from the owning turn (batch, heartbeat or transcript
  append) records a positive `running` execution observation. Writes never
  provide stopped evidence; reconciliation rules below are unchanged.

Workers keep consuming CLI events while batches are in flight (bounded at 4 MiB of
queued events) instead of awaiting one round trip per event. Older Servers omit
the flag and receive single durable events, including stream deltas.

Administrator `GET sessions/{id}/live?scope=root&after=N` is a Server-Sent Events
stream: `live` `{items:[{id,turnId,afterSeq,payload}]}`, `durable` `{seq}` (read
events after your cursor) and `reset` (ephemeral items were missed; drop partial
text). The SSE id is the live cursor; `Last-Event-ID` resumes. Rings hold at most
4096 items or 4 MiB per session and reset on a new turn; 64 subscribers total; a
stream closes after 10 minutes and reconnects. The relay is memory only: a Server
restart loses partial text, never history.

### Titles

Nodes advertising `claudeTitleV1` accept administrator
`POST runtimes/{nodeId}/title` `{nodeAccountId?,prompt,model?}` (prompt at most
64 KiB). The Node runs one native request with no tools, MCP servers, setting
sources or persisted session and returns `{text}`. `PATCH sessions/{id}` accepts
`expectedTitle`; a different current title returns 409 so a rename made while a
title was generated is kept.

### Subagent summaries

Transcripts project `started_at`/`updated_at` from native record `timestamp`
fields (schema 45, backfilled from the first/last 32 records). Child summaries use
them as `createdAt`/`updatedAt`; root summaries expose `subagentCount`.

Transport is the existing outbound Node channel for control and HTTPS to Mira
Server for storage. The private `claude` control capability is not advertised as
an Agent device tool and is not accepted through the generic invoke API.

## Managed accounts

The existing administrator account UI includes Claude bindings, exposed as
`claudeAccounts` on Node views. `POST /v1/claude/accounts` creates a Node binding
from `nodeId`, `name`, optional `authType` (`api_key` default or `subscription`)
and optional `loginEmail`; `PATCH /v1/claude/accounts/:id` changes `name` or
`enabled`. `POST /v1/claude/accounts/:id/configure` sends a typed `provider`
(`id`: `anthropic` or `bedrock`, `baseUrl`, `model`, Bedrock `region`, optional
default `effort`: `low`, `medium`, `high`, `xhigh` or `max`, and optional `fastMode`,
which allows Fast Mode on an Anthropic provider), optional `authType`
and optional `apiKey` through the private Node channel. Omit `apiKey` to retain
it; an empty key clears it. Keys never enter PostgreSQL, account responses,
desired state, or audit metadata.

Subscription accounts use the official OAuth flow:

- `POST /v1/claude/accounts/:id/login` starts or reuses one pending login and
  returns `{sessionId,status,verificationUrl}`.
- `GET /v1/claude/accounts/:id/login?sessionId=` returns
  `starting|pending|completed|failed|cancelled`, an optional URL and bounded error.
- `POST /v1/claude/accounts/:id/login/complete` takes `{sessionId,code}` and
  writes the callback code to the waiting CLI.
- `POST /v1/claude/accounts/:id/login/cancel` stops the pending process.
- `POST /v1/claude/accounts/:id/logout` revokes the local login through the CLI.

The Node runs the pinned CLI with the account's isolated `CLAUDE_CONFIG_DIR` and
managed egress. Successful credentials are private local `claudeAiOauth`
access/refresh tokens; Server stores only configured state, login email,
authentication type and revision. Login and logout reject active turns. Account
starts for subscriptions omit `ANTHROPIC_API_KEY` and `ANTHROPIC_BASE_URL`.

Session creation and turn submission accept `nodeAccountId`. Turns inherit the
session's binding when omitted; an explicit empty string selects native Node
configuration. The Node/account pair is checked before turn reservation. Unknown,
disabled, unconfigured and foreign-Node bindings fail without falling back to
ambient credentials. Account row locks serialize reservation with credential
changes; the Node also refuses changes while one of that account's workers runs.
The account binding is durable metadata, independent of native transcript entries.
Runtime `describe` accepts the same binding for native model/account discovery.
When a turn resolves to the account's `model` and neither the request nor the session
supplies an effort, the account's default `effort` is used; otherwise the CLI default
applies. The account `model` is usually a full model ID while the native catalog lists
aliases, so clients match it to catalog entries through `resolvedModel`.

Fast Mode is allowed per account and chosen per conversation. The account's
`provider.fastMode` lets its workers run the native eligibility check and is the
default for conversations that have not chosen. A turn's boolean `fastMode` records
the conversation's choice (schema 59, `mira_claude_sessions.fast_mode`; rebuildable
from the latest accepted turn request); later turns and forks keep it when the field
is omitted. A turn runs fast only when the account allows it and the choice is not
`false`, and the worker passes that value as the CLI `fastMode` setting for the turn.
Conversation summaries report the choice as `serviceTier`: `"fast"`, `"default"`, or
`null` while the conversation follows the account. Nodes advertising
`claudeFastModeV1` apply the per-turn value; older Nodes apply the account setting to
every turn, so a turn that sends `fastMode` to one returns 409.

Each turn appends the Node's `desiredAppServer.developerInstructionsFile`, shared with
Codex, to the Claude Code system prompt. It uses the same bounded file-capability
reader (UTF-8, at most 256 KiB), is read on every turn, and blocks the turn when it
cannot be read or validated.

Subscription plan usage (Nodes advertising `claudeUsageV1`):

- `GET /v1/claude/accounts/:id/usage[?refresh=1]` returns
  `{nodeAccountId,usage,observedAt,stale,message?}`. `usage` holds
  `subscriptionType`, `available`, optional `fiveHour`, `sevenDay`, `sevenDayOpus`
  and `sevenDaySonnet` windows (`{utilization,resetsAt}`, used percentage and Unix
  milliseconds), `models[]` (`{name,utilization,resetsAt}`) and `extra`. Results
  are shared for five minutes; `refresh=1` accepts a result up to 30 seconds old.
  A failed read falls back to the latest stored sample with `stale: true`. API-key
  accounts return 409.
- `GET /v1/claude/accounts/:id/usage-history?range=24h|7d|30d` returns
  `{nodeAccountId,range,from,to,intervalMs,points}`; each point has `at`, `status`,
  weekly `remaining`, five-hour `session` and weekly `resetsAt`. Failed samples
  have null values.

Both routes require administrator authentication. The Node action is
`{"action":"account/usage","nodeAccountId":...}` on the private `claude`
capability and is not an Agent tool.

## Shared conversation read projections (Mira 1.0.59)

`GET /v1/claude/conversations` exposes bounded keyset pages (`view=roots|children`,
`archived`, `projectKey`, `parentThreadId`, `cursor`) and the complete root project
directory. Cursors are scoped to filters. `GET /v1/claude/conversations/:id` resolves
root and native child identities to shared Web summaries. These are read projections,
not Codex ThreadStore records. Native child collection membership does not assert
unknown direct parentage.

`GET /v1/claude/sessions/:id/costs?turnId=...` returns per-turn estimates.
`GET /v1/claude/accounts/cost-history?name=...&range=24h|7d|30d&timezone=...`
returns daily/per-turn SDK estimates (at most 128 adjacent turn groups per day) for a Claude account name. These routes require
administrator authentication. Engine namespaces keep same-name Codex/Claude totals
separate. See `docs/claude-code-integration.md` for cumulative-result and rebuild rules.

## Disposable transcript cache (Mira 1.0.61)

Desktop Nodes advertise `claudeSessionCacheV1` alongside `claudeRuntimeV1`.
Administrator+CSRF `POST runtimes/{nodeId}/cache-status` returns
`{maxBytes,usedBytes,entries,cleanupPending}`. `cache-configure` accepts only
`{maxBytes}` (a nonnegative safe integer; 0 disables). Both are private Claude
runtime controls, not dynamic tools. Settings are Node-local; Server never supplies
a filesystem path. Older Nodes reject these actions explicitly. No database
migration or change to Codex storage is involved.

An optional `GET sessions/{id}/entries?subpath=&cache=1&after=N&prefix=SHA256`
validates the cached final raw payload against the immutable sequence in PostgreSQL
under the existing ownership/session lock. A stale cursor or mismatched prefix resets
to a full read. Responses carry `X-Mira-Claude-Cache-Version: 1`,
`X-Mira-Claude-Cache-Start` (exclusive), `X-Mira-Claude-Cache-End` (inclusive), and
`X-Mira-Claude-Cache-Prefix` (SHA-256 of the last raw JSON payload, excluding the
NDJSON newline; empty for no entries). An unchanged prefix returns an empty body
with equal Start/End. Clients verify the received record count. Absent cache headers
mean a complete legacy stream and must never be appended to a cached prefix.
Ordinary GET is unchanged. Authentication/revision/ownership checks always apply,
including cache hits, and storage failure never authorizes an offline resume.

### Per-conversation cache state (Mira 1.0.67)

Nodes that advertise `claudeSessionCacheStatusV1` answer the private `cache-session`
action with `{state:"cached"|"absent"|"disabled",maxBytes,cursor?,prefix?,bytes?}`
for `{sessionId,subpath}` under the Node's current Server endpoint origin. It reads only
cache metadata and file sizes; it takes neither the manager lock nor the writer lock.

Administrator `GET sessions/{id}/cache?subpath=` returns `{state,nodeId,checkedAt,message}`
for the Web sidebar indicator. `loaded` means the cached prefix still matches the
immutable PostgreSQL sequence, so the next turn would download only the missing suffix;
`unloaded` covers no cache, a disabled cache and a stale prefix. `offline` and `unknown`
(including Nodes without the capability) make no claim. This is an observation only:
the worker still validates the full digest and Server prefix on every load.

## Adding input to a running turn

Desktop Nodes that can add input to a running turn advertise `claudeSteerV1`.
`POST sessions/{id}/steer` takes `{requestId,expectedTurnId,text,attachments?}`;
the request ID is a UUID naming this input, and attachments use the turn format.
The Server forwards it to the worker that owns `expectedTurnId` and returns
`{accepted:true,turnId}` only after the worker has recorded and queued it:

- The worker records `mira_steer` `{steerId,message,text,attachments}` under the
  request ID before queueing the native user message with the same UUID. If the
  turn finishes in between, it records `mira_steer_rejected` `{steerId}` instead.
- The CLI reports the queued message with `command_lifecycle`
  `{command_uuid,state}` events: `queued`, then `started` when the model reads it
  (at the next tool boundary, or as another response when it arrives during the
  final answer), then `completed`. A stop reports `cancelled`. Results list read
  messages in `user_message_uuids`. A successful result ends the turn only once
  no accepted message is outstanding.
- `409 turn_not_steerable`: the turn is no longer `expectedTurnId`, or is
  confirmed alive but finishing. Nothing was queued; send the input as a new
  turn only after its reservation is released. While waiting, reconcile again
  so a lost runtime does not leave the client blindly polling for completion.
- `409 execution_unknown`: rejected input was not queued, but the owning runtime
  could not confirm running or stopped. Preserve the reservation and the user's
  draft; do not automatically start another turn. Rejected request replays use
  the same current-state check. The reconcile endpoint also returns this code
  when it lacks evidence; upgrading cannot recreate an older runtime's receipt.
- `409 steer_unsupported`: the owning Node lacks `claudeSteerV1`.
- `400`: invalid request, or input the worker could not prepare.
- `503`: the worker could not record the input, so it will not join this turn.
  The worker keeps this verdict for the request ID; after the turn ends, a retry
  returns `turn_not_steerable`.
- A retried request ID replays its verdict. After the turn ends, a recorded
  `mira_steer` without a later rejection returns `{accepted:true,turnId,replayed:true}`;
  while the turn runs, the worker answers again from its own record. A worker that
  does not answer in time returns an error without a verdict: the input may still
  join the turn, and only a retry with the same request ID is safe.

Transcript projections place an added message at its `started` event. Until
then it is shown as waiting; one the turn never read is shown as not added.
