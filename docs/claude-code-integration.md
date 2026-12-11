# Managed Claude Code

Included in Mira 1.0.57. Automated tests use a local model fixture; separate
Linux acceptance also verified real Messages and Bedrock gateway APIs on 2026-09-30.

## User experience

Mira 1.0.59 uses one **Conversations** page for Codex and Claude: the same project
sidebar, transcript renderer, composer, model controls, drafts, attachments and account
popover. New conversations choose their engine through the selected account. Existing
conversations offer accounts from the same engine only; native histories are not converted.
The sidebar distinguishes same-name accounts by engine. Old Claude links resolve into
this shared page. Choose an execution Node and an absolute workspace directory.
The first send prepares the pinned SDK on that Node. Subsequent turns reuse its
installed package and resume the native session from Mira's acknowledged history.

Implemented:

- Conversation creation with replay-safe request IDs, streaming Markdown, native
  reasoning/tool details, interruption, reconnect/readback, rename and archive.
- Node selection, workspace selection, native model discovery, model/effort input,
  browser-local drafts and chunked file uploads with progress and cancellation.
- Every attachment, images included, remains a file on the selected Node. The
  user message lists each name and absolute path and the agent opens the files
  with its own tools. The transcript shows that recorded message verbatim; older
  records with inline images still render them. Uploads use bounded chunks and
  never buffer whole files in the browser.
- Native `AskUserQuestion` prompts appear in the conversation and answers return
  to the waiting SDK invocation. Ordinary tools use the same unrestricted OS-user
  execution policy as Mira's default Codex configuration.
- Mira device tools use the shared MCP adapter. The Node's Developer instructions
  file is shared with Codex: the same bounded reader loads it on every Claude turn and
  appends it to the system prompt together with the absolute Mira SSH/SCP/SFTP
  instructions. Native user/project/local Claude settings and `CLAUDE.md` still apply.
- Claude accounts may set a default reasoning effort for their default model. The
  model picker maps the account's full model ID to the SDK alias that resolves to it,
  so its effort levels remain selectable.
- The transcript follows Codex's rhythm: tool calls and thinking collapse into one
  line per batch, and the text Claude writes between them stays visible as progress.
  Built-in tools are summarized as actions with durations, like Codex shell actions:
  commands, reads, edits with line counts, searches and subagents. Images a tool
  returns stay in its card. Like Claude Code's terminal, a command's own
  `description` is its line in the group header while it runs. The appended prompt
  tells Claude how Mira displays a turn, requires its messages and final answer in
  the language of the user's latest message, and asks for one opening sentence. It
  sets no reporting cadence, so later updates keep the native frequency; the
  Developer instructions file comes later. A 2026-11 A/B run on Chinese read-only
  tasks (10 runs each) gave an opening sentence in 10/10 runs (terminal 0/10),
  0.6 mid-turn updates per run (terminal 0.6) and 1 English update instead of 5
  of 7 without the prompt. An extra "update at findings" rule tripled the rate to
  2.1, so do not add one. While a turn runs, polls
  patch changed or new cards in place.
- The worker requests `thinking: {type:"adaptive", display:"summarized"}`; without
  an explicit display the API returns only signatures. Empty thinking blocks are
  not rendered.
- New assistant replies use Codex's read state: the "有新内容" jump prompt while
  scrolled up, and a green unread row after the turn completes until viewed.
- Native subagent transcripts are mirrored independently and selectable from the
  conversation. The parent timeline shows only the subagent's tool row. Root membership is durable; unknown nested parent relationships
  remain unknown rather than being inferred from a filename. Original native
  metadata is retained in raw records.
- Messages sent while Claude runs join the running turn, as with Codex. Claude reads
  one at the next tool boundary, or answers it after the final answer. The message
  appears where Claude read it; until then it shows as waiting, and one Claude never
  read (a stop, a failed turn) shows as not added. If the turn ends before the
  message is accepted, the composer sends it as the next turn instead. Adding input
  needs a Node advertising `claudeSteerV1`; older Nodes ask the user to wait.
- Completed conversations can resume on another approved Claude-capable Node.
  The user chooses a compatible workspace there. An active turn prevents ownership
  transfer; old Node/revision writers are rejected after a new turn is reserved.

Titles follow Codex: the first message of a new conversation gets a generated
title, and the conversation menu regenerates it. Generation is a one-shot,
tool-free native request on the conversation's Node and account (the small
model alias first, then the conversation model).

The Claude adapter does not yet implement conversation forking,
permanent deletion or a `mira claude` CLI wrapper.
Unsupported actions are omitted from its menu. Native child records are grouped beneath
the owning session for browsing, without asserting unknown nested parentage. Continue
child work through its root session. Workspace files and attachment paths are not
automatically copied between Nodes.

## Usage and cost projection

Schema 36 adds immutable per-turn account attribution and a rebuildable, indexed
usage projection. It leaves Codex tables and migrations 1–35 unchanged. Historical
account attribution uses explicit immutable turn requests only; ambiguous historical
accounts stay unassigned. Account names are captured when a turn starts, so switching
or renaming an account cannot move previously attributed spend.

Each native result replaces that turn's cumulative snapshot. Session totals and per-turn
costs difference consecutive snapshots before filtering by date/account. They never add
assistant block usage or child totals to the already inclusive result. Counter resets,
missing results and unprojectable raw JSON remain partial/unavailable; real reported
zero stays zero. The append transaction updates the projection once, so an acknowledged
retry cannot charge twice. SDK events containing escaped NUL remain valid authoritative
records even if PostgreSQL cannot extract their projection.

The same conversation details, turn footers and account cost charts show Claude's SDK
estimate in USD, including cache usage. This is not a gateway billing API. Whole-session
tokens use `modelUsage`, including subagent requests; native `usage` is main-loop-only.
Message footers retain native record timestamps. Account curves preserve per-turn
timestamps, grouping adjacent turns only on dense days (at most 128 points/day),
without discarding costs or incomplete status.
No unsupported per-child cost split is inferred. See the
[official cost semantics](https://code.claude.com/docs/en/agent-sdk/cost-tracking).

A running turn has no result yet. Until its result lands, conversation summaries price it
from the latest `usage` of each `assistant` response (deduplicated by message ID,
subagents included) with the public Claude list prices in `claude_views.go`. Cache
writes use their 5-minute/1-hour multipliers. The estimate is marked `running`; unknown
models or invalid usage make it partial. The Web shows it beside the running indicator
and in the conversation total, then fetches the turn footer from the SDK result once the
turn settles. Schema 38 only adds the per-turn `assistant` event index for this lookup.

Rebuild the projection by reloading attribution from `mira_claude_turns`, then applying
`mira_claude_project_result(turn_id, seq, payload)` to the latest root `result` event per
turn. Reads scan the small usage projection, never the raw conversation history.

## Installation and authentication

The Go Server and normal Node install remain independent of Node.js and Claude.
An execution Node needs **Node.js 22+ and npm** when Claude is selected. Mira runs
`npm ci --ignore-scripts` against an embedded lockfile only on demand. SDK
**0.3.341**, bundled Claude Code **2.1.341**, and MCP SDK **1.30.0** are pinned.
The account editor can allow Fast Mode for Anthropic accounts. Allowing it lets the
account's processes run the native eligibility check and keeps telemetry and error
reporting disabled. Each managed conversation then turns Fast Mode on or off with the
composer's Fast toggle, as Codex conversations do: the account setting is the default,
a conversation keeps its own choice, and a new conversation starts from the account's
most recent one. The worker passes the turn's choice as the native SDK setting. The
toggle needs a Node advertising `claudeFastModeV1`; older Nodes run every turn of an
allowed account fast. Local launches pass the matching CLI setting unless the caller
supplies `--settings`. Anthropic determines availability and billing.
The cache lives under `<identity-directory>/runtimes/claude/<asset-hash>/`; a
completed installation is reused offline. Partial installs are staged and removed.
A Node runs at most eight active Claude turn processes. Preparation is asynchronous
and does not stop heartbeats. Shutdown interrupts workers, then kills their process
trees after a grace period. Windows child processes do not create console windows.

The existing **Accounts** page manages both Codex and Claude accounts. Select
Claude Code when adding an account, then choose either a Claude.ai subscription
using the official OAuth flow, or a Messages/Bedrock API with an API key.
Credentials are sent over the approved Node channel or written by the official
CLI and saved with private permissions under
`<identity-directory>/accounts/<id>/claude/`. Only the account name, provider
metadata, login email, authentication type, enabled state and revision are stored
on Server. Claude conversations persist their selected Node account and can
switch accounts between turns; active turns prevent configuration and login
changes. Model discovery and native child processes use that account's isolated
environment. The shared page supports renaming, updating credentials,
enabling/disabling and subscription login/logout. Claude API quotas are not
presented as Codex subscription quotas.

### Claude.ai subscription login

The execution Node starts its pinned official `claude auth login --claudeai`
binary with the account's isolated `CLAUDE_CONFIG_DIR` and managed egress. The
Server returns the OAuth URL and keeps one bounded login process per account.
After the user signs in through the isolated browser, the callback authorization
code is returned through the same private Node channel. A successful process
must produce a `.credentials.json` containing refreshable `claudeAiOauth`
credentials with `user:inference`; Mira then marks the account configured.
The access and refresh tokens never enter PostgreSQL.

Subscription account starts omit `ANTHROPIC_API_KEY` and `ANTHROPIC_BASE_URL`,
so Claude Code uses its native refreshable login. The same account-scoped egress
is active for token exchange, refresh and inference, while tools stay direct.
Logout runs `claude auth logout` through the account environment and removes the
local credential file. Login and logout are rejected while the account has an
active turn.

Refresh tokens rotate: the token endpoint invalidates the old refresh token when
it returns a new pair, and the CLI writes that pair while exiting. Every worker
that runs the CLI (turns, titles, plan usage) therefore settles its process
group before Mira kills it and before it releases the account egress: SIGTERM,
up to five seconds for the group to exit, then SIGKILL (Unix; Windows job
objects are unchanged). Killing the CLI, or closing its proxy, between the token
response and that write used to leave a dead refresh token on disk. The account
still looked configured while every later turn failed with "OAuth access token
has expired" until the user logged in again (seen after Node updates).

A turn waiting on `AskUserQuestion` keeps its CLI process, and the tokens it
read at startup, until the answer arrives. If another process on the account
(a turn, title or plan-usage read) refreshes meanwhile, the waiting process
holds a rotated pair that the provider rejects as "OAuth token revoked". The
worker therefore fingerprints the account's stored tokens when a question is
asked. When the answer arrives after they changed, or after an hour without a
comparable store (keychain), it records the answer, denies the pending tool
with `interrupt` so the stale process makes no further request, and resumes the
session in a fresh process of the same turn with the answer, worded like the
native tool result, as its next message. A `mira_question_resume` event marks
this; the Web does not show the stopped response as an error.

#### One renewer per login

OAuth refresh tokens rotate and a renewal revokes the previous tokens. Every
Claude CLI process renews on its own once its access token is within five
minutes of expiry, so whichever processes of the account are alive then (turns,
titles, the five-minute plan-usage read) race for that renewal, and a process
that loses can keep revoked tokens and fail with "OAuth token revoked". The
same race affects several terminal sessions on one login upstream; Mira
starts more short-lived CLI processes per account, so it hit it more often.

The Node is therefore the single renewer of each subscription login. Its login
keeper checks every five minutes and renews a login whose access token expires
within 45 minutes, long before any CLI reaches its own window. It takes the
CLI's two refresh locks (`<config>/.oauth_refresh.lock` and the legacy
`<config realpath>.lock` directories, taken over only when older than the CLI's
60 s stale threshold), re-reads the credentials under the lock, sends the CLI's
refresh request through the account egress, and replaces `.credentials.json`
atomically, preserving every other stored field. Running CLI processes notice
the changed file before their next request and adopt the new tokens without a
401 (validated with the pinned CLI against a rotating fake token service). The
request is never cancelled midway, because an accepted refresh whose response
is dropped spends the refresh token. When the keeper cannot renew (Node down,
network failure, provider refusal), the CLI's own renewal remains the fallback
and the Node log records the failure.

Resumed turns need one more step. When a turn resumes through Mira's
SessionStore, the Agent SDK materializes the transcript in a private
`<tmpdir>/claude-resume-<id>/` directory, points the CLI's `CLAUDE_CONFIG_DIR`
there and copies the account's `.credentials.json` into it once, with the
refresh token removed. That CLI never reads the account directory again: it
cannot see a renewal and cannot renew itself, so after the next renewal its
next request fails with "OAuth token revoked" (production turn
`1eb8e8dd`, 2026-11-16, and earlier incidents; reproduced exactly with the
pinned SDK 0.3.325 against a rotating fake token service). The worker therefore
mirrors every renewal of the account's login into the resume copies that still
hold one of this account's earlier access tokens, still without the refresh
token (`credential-mirror.mjs`). The CLI adopts the changed file before its next
request, or retries with it after a 401 for a request that was in flight.

Turns and plan-usage reads also write a CLI debug log (the only place the CLI
records its OAuth refresh and 401 recovery decisions) under
`<identity>/logs/claude/<account>/{turn,usage}/`. Tokens are redacted by the
CLI and prompts are not logged; files stay local, at most 40 turn and 24
usage logs per account and none older than three days.

The account egress gateway is reference-counted. A caller that arrives while
the last holder's gateway is still exiting waits for that exit and starts a
fresh one; it never joins a listener that is about to disappear or waits on a
startup that will never complete.

### Claude.ai plan usage

Subscription accounts show their claude.ai plan windows in the Web sidebar the
same way Codex shows weekly quota: remaining 5-hour and weekly percentages, any
per-model weekly windows and local reset times. API-key and Bedrock accounts keep
their SDK cost estimate instead.

Nodes advertising `claudeUsageV1` accept the private `account/usage` action. It
starts a short-lived pinned SDK worker with no prompt and calls the official
experimental `get_usage` control request with `skipBehaviors`, so no local
transcripts are scanned. The account environment normally sets
`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, which also disables Claude Code's
usage request; only this read-only worker clears that one variable. Telemetry,
error reporting, feature flags, auto-update and claude.ai MCP connectors stay
disabled, traffic uses the account's managed egress, and the native CLI keeps
ownership of OAuth refresh. The Node returns only window percentages, reset times,
subscription type and extra-usage settings. At most two reads run per Node.

Mira Server shares one in-flight read and a five-minute in-memory result across
browsers and its background sampler. Every five minutes it records one
observation for each enabled, logged-in subscription account on an approved,
connected, capable Node in `mira_claude_account_usage_samples` (schema 47). Read
failures are stored as gaps; offline periods have no rows. When no live read is
available, the usage route returns the latest stored sample as stale. The account
popover draws the weekly remaining percentage with the same step chart as Codex.
This SDK API is marked experimental upstream: re-check it when changing the
pinned SDK version.

### Account-scoped managed egress

Claude and managed Codex accounts can attach one optional egress profile. Mira
starts a loopback-only sing-box gateway before the runtime, checks the upstream
through the gateway, and injects only local proxy variables into the account.
Claude, OpenAI and Mafia profiles route their model/authentication destinations
to the remote proxy and use `direct` for every other destination, so shell tools
keep using normal local, private and home-network routes. The OpenAI profile
covers ChatGPT, API, authentication, static content and their Cloudflare/analytics
dependencies. A failed gateway blocks the account start instead of silently
leaking a direct request. Process references stop the gateway after the account
runtime exits.

Remote proxy credentials stay in
`<identity-directory>/account-egress/<account-id>/config.json` with `0600`
permissions. Server stores only server, port, username, profile and a
password-present flag. The sing-box executable is selected by
`MIRA_NODE_SING_BOX`, then by `sing-box` on `PATH`.

Claude account environments also disable telemetry, error reporting, feedback
surveys, feature flags and official marketplace auto-install. SDK 2.1.317+
enables the built-in `cc-plugin-privacy` mod by default; 0.3.319 and later contain that
fix. Mira adds a second privacy prompt and a generic Git author identity so new
commits do not expose the host user's email.

Without a managed account, the Node's existing native Claude login/configuration
or provider environment remains available as **Node default configuration**. A Windows service does not automatically inherit an interactive user's
Claude login. These optional, local environment settings are supported:

| Variable | Purpose |
| --- | --- |
| `MIRA_NODE_CLAUDE_NODE` | Select an installed Node.js executable. npm must also be available. |
| `MIRA_NODE_CLAUDE_CONFIG_DIR` | Select the local Claude configuration/auth directory. |
| `MIRA_NODE_CLAUDE_BINARY` | Explicit native Claude executable override for the pinned SDK. |
| `MIRA_NODE_SING_BOX` | Explicit sing-box executable used by managed account egress. |

An executable wrapper used with `MIRA_NODE_CLAUDE_BINARY` must preserve any
existing `CLAUDE_CONFIG_DIR`: the SDK sets it to a temporary directory when
restoring a remote session. Overriding that directory breaks native resume.
Provider credentials may be supplied by the Node environment or such a wrapper;
Messages-compatible gateways use native Anthropic settings, while AWS gateways
use native Bedrock settings. No Chat Completions translation is required.
The override is also used for subscription login and logout.

The adapter sends storage and device requests over the Node-owned turn channel.
The Node authenticates those operations to Mira Server;
production workers never receive PostgreSQL credentials. Local Claude transcripts
and settings follow Claude's own lifecycle. Mira does not remove user auth data.

## Persistence and failure behavior

The user explicitly accepted Claude's weaker persistence mechanism on 2026-09-23:
Claude writes local transcripts and then mirrors batches through `SessionStore`.
This **does not provide Codex's pre-sampling durability barrier**. A failed batch
can emit `system/mirror_error` while model/tool execution continues.

Schema 35 adds Node-local Claude account metadata and independent sessions, turns, native transcript collections,
raw entries, operation receipts and SDK events. It does not rewrite Codex tables
or change released migrations. Raw entries/events use PostgreSQL **JSON**, preserving
unknown fields and escaped NUL. The event-type projection is separate: PostgreSQL
JSON field extraction itself can reject escaped NUL anywhere in a raw object.

- Mirror retries reuse an exact operation UUID and body. A receipt digest includes
  the transcript subpath. UUID-bearing entries deduplicate; UUID-less metadata
  remains append-only and is deduplicated only when replaying the same operation.
- Writes check the approved Node identity, session revision and owning turn.
  A storage retry never retries a tool or model request.
- Turn completion and mirror status are independent. Degradation is sticky. The
  UI requires an explicit acknowledged-history choice before resuming a degraded
  conversation; subsequent successful batches do not silently erase missing history.
- A foreground `result`, including an API error, is not the end of a Mira turn
  while a background notification can still wake the parent. The pinned CLI
  enables `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS`; keep streaming input open until
  its `session_state_changed: idle` event follows the last response, non-ambient
  background tasks have ended, and accepted steers have been consumed. Native idle
  can occur while a background Bash command is still running; input remains open
  for added messages and the task's eventual continuation. An empty task snapshot
  and `queued_turn_count: 0` cannot prove completion: the latter excludes
  system-generated notifications.
  Older explicit CLI overrides without state events retain the result/background
  snapshot fallback. Final status reflects the last response, so an API error
  recovered by a later response does not make the whole turn fail.
  Ambient watchers do not keep a turn running. An unexpected SDK exit without
  final completion is reported as a failure, never successful completion.
- Managed resume throws when its main transcript is absent remotely, instead of
  letting the SDK fall back to arbitrary local history. It restores subagent keys
  through `listSubkeys` and keeps the native session ID across compatible Nodes.
- Ambiguous start/control failures keep the turn reserved. **Check runtime status**
  asks the owning Node whether that worker still exists. Only an explicit negative
  observation from the same runtime instance closes an unacknowledged turn as
  failed/incomplete. An offline Node or a restarted manager with an empty process
  map cannot be presumed to have stopped an old turn. Such an unresolved turn
  remains reserved; operator investigation is needed if its worker never reports
  completion. The worker closes its SDK query when the owning Node closes stdin.
- The SDK materializes an entire transcript array on resume. Server reads/writes
  stream native JSONL, but the SDK's resume memory requirement remains. A mirror
  record is bounded to 64 MiB; there is no total transcript size ceiling.
- Streaming deltas (`stream_event`) and thinking-token counters are ephemeral
  since schema 45: workers relay them through the Server's in-memory live stream
  instead of storing them, and the browser receives them over Server-Sent Events.
  Complete assistant blocks remain durable SDK events, so history and resume are
  unaffected. Before this, every delta was a separate HTTPS write awaited by the
  SDK loop; one long turn stored 75k delta rows and the Server fell minutes behind
  the local Claude process.
- UI history pages omit token deltas and are projections of recorded SDK events.
  Live events are cursor-based; older history loads on request. Raw native entries
  remain the resume source, independent of the visible event projection.

Native `AskUserQuestion` requests appear as visible question forms outside folded
tool activity. Single-choice, multiple-choice and free-text answers use the existing
turn-scoped answer endpoint. No option is preselected; submitting requires an answer
to every question. Polls preserve drafts, focus and in-flight submission state;
recorded answers become read-only summaries and ended turns close unanswered forms.
The activity line distinguishes waiting for an answer from model execution.

Schema 45 adds a partial index for exactly the gap records the projection reads:
`system/mirror_error` and degraded `mira_completed`/`mira_execution_stopped`. The
projection uses the same predicate verbatim so reads stay index-backed; an earlier
form regex-scanned every raw event row in the database on each incomplete-session
read (seconds per request, including under the turn-acceptance session lock).
Text that merely quotes `"degraded": true` inside other records no longer opens a gap.

For incomplete history, the composer explains that continuing uses the saved records
and does not recover missing content. An accepted continuation acknowledges the
known gap across reloads and later turns. `historyAcknowledgementRequired` is a read
projection of accepted turn requests and subsequent mirror failures or reconciled
worker exits, ordered by session revision. The Server checks it under the session
lock before accepting a new turn. A new gap requires a new acknowledgement; an
ordinary model error does not. Historical `persistence=incomplete` stays intact and
remains visible in conversation details, while an acknowledged gap stops occupying
the composer. Older Servers without this projection retain the conservative prompt.

For managed turns, the SDK host sends session storage operations over private
standard pipes to the Node. A multiplexed HTTP/2 connection carries control
messages, event batches and streamed transcript reads independently. The Node
pins each request to the current session, turn and revision and supplies its
credential. Both the SDK host and Claude Code keep the account's network guard.

Workers send SDK events through one ordered queue: many events per request, each
batch frozen and retried byte-for-byte, with an empty heartbeat batch every five
seconds while idle. A permanently failed batch stops the turn as a failed write
did before. Writes from the owning turn refresh the execution observation, so an
active, reachable worker no longer shows "状态待确认" between Server probes.

Transient event/transcript write failures retry the identical serialized operation
with capped backoff within one 45-second deadline, below the SDK's 60-second append
timeout. Authentication, ownership and other permanent rejections fail immediately
at the adapter boundary. Interrupts stop native work without waiting for storage.
Once the SDK acknowledges the interrupt and native execution reports idle, the
worker closes the query even if cancellation happened during resume before the
first result. It awaits SDK cleanup, including pending transcript mirrors, and
already-started writes before the completion event, subject to the Node's existing
shutdown deadline. This improves brief Server-restart recovery; it does
not add Codex's pre-sampling durability barrier or recover previously missing data.

Server also reconciles active Claude turns without an open browser. It checks
the owning worker, fences absent turns against delayed starts, and uses bounded
Node-local shutdown receipts to recognize an earlier manager whose workers were
terminated and reaped during an update. Confirmed exits without completion become
failed turns with incomplete history and a visible explanation; saved records are
retained, and the normal acknowledged-history continuation rule applies. Late
completion events cannot overwrite that terminal state.

An active reservation alone no longer displays as running. Offline Nodes, expired
observations and restarted runtimes without shutdown evidence display “状态待确认”.
Hard crashes and old releases without receipts can therefore still require manual
investigation; the system does not infer termination from a timeout or automatically
repeat execution. Both Node and Server must support execution reconciliation for
automatic release after an unacknowledged exit. This does not retroactively produce
shutdown evidence for turns stranded by an older release.

A rejected added message does not establish that a turn has ended. Before the
Web falls back to a new turn, Server checks the current reservation against its
owning runtime. Unknown execution stops submission immediately and preserves the
draft. While waiting for a confirmed live worker to finish, Web reconciles again
and stops waiting if evidence becomes unavailable. A recovered unacknowledged exit
still requires the user to acknowledge the saved history before sending.

Wire endpoints and ownership rules are in
[Claude sessions v1](../protocol/claude-sessions-v1.md).

## Node-local session cache

The device workbench's overview includes **Claude Code / 本地会话缓存** on
capable Nodes. The default budget is 4 GiB; the administrator can choose another
nonnegative size or set 0 to disable it. Settings persist in
`<identity-directory>/claude-cache.json`, independently of SDK versions and
Mira updates. Cache files live under `cache/claude-sessions` in that directory.
Only execution Nodes populate this cache; configuration does not prepare the SDK.

Every resume validates a cached cursor/prefix against Server ownership and its
immutable canonical records, then downloads the missing suffix. Cache keys separate
Server origins, session UUIDs and native child subpaths. Local byte counts and full
SHA-256 digests detect truncated or changed files; corrupt/missing caches are rebuilt
from Server. Legacy Servers still return full history. No offline fallback is used.
This reduces network transfer, not model prompt tokens or the SDK's full-history
memory requirement. Provider prompt caching is independent of this disk budget.

One writer lock bounds total data/metadata across SDK workers. Writes append missing
records, sync data, and replace commit metadata. Reads accept only the committed byte
range. The Node Manager repairs dead-worker locks before new turns or settings reads;
busy cache writers are skipped without delaying native history loading. Least recently
used transcripts are evicted to fit the budget; oversized transcripts remain usable
without caching. Shrinking or disabling prunes immediately when no writer is active;
otherwise the UI reports pending cleanup, retried on the next use or refresh. Cache
I/O failures never substitute local data for Server or replay a model/tool request.

## Validation

The original integration was validated on main `b2f255f` (Mira 1.0.43).
The unified conversation release uses schema 36; released migrations 1–35 remain unchanged.
Regression validation passed the full Go suite, 109 JavaScript unit tests,
Windows/Android compile checks, PostgreSQL migration/import/channel tests,
v1/v2 storage, Web/Node capabilities, and native Codex CLI/App Server resume,
active-turn steering, account handoff and persisted subagent scenarios.
Both native engine test suites use loopback simulated model endpoints.

`TestClaudeManagedSDK` runs the actual official SDK/native Claude subprocess
against a real Mira HTTP Server, PostgreSQL, two authenticated outbound Node
channels, and a simulated Anthropic Messages endpoint. It verifies device MCP
execution, exact-operation retry after a committed response is lost, restored
context after deleting local history, native questions/answers, native subagent
transcripts, cross-Node ownership/resume, interruption, and permanent mirror
failure reporting. It adds input to running turns both at a tool boundary and during
the final answer, and verifies the model reads it once and a retry replays the
verdict. Model discovery also uses the native SDK. An unknown turn from a previous runtime
instance remains reserved instead of being mistaken for a stopped process.
The delayed-background regression holds a native child until the parent has
emitted an interim result, then verifies that its completion wakes the parent
and produces a final synthesis before Mira releases turn ownership.
The background Bash regression waits for native foreground idle, adds a message
while the command is still waiting, and verifies deduplication and the final
continuation after the command completes.

Browser acceptance covers creating/sending a conversation through the Web UI,
restoring drafts after reload, native history/images/child selection, and the
narrow-screen drawer/composer layout. The existing Web/Node regression suite
also passes against the native test Server.

```sh
MIRA_HISTORY_UPLOAD_TEST_DATABASE_URL="$DISPOSABLE_POSTGRES_URL" \
MIRA_CLAUDE_SDK_TEST=1 \
  go -C node test ./internal/miraserver -run '^TestClaude' -count=1 -v
```

`TestClaudeNativeStorage` covers raw unknown/NUL data, UUID-less retry behavior,
subpath separation/traversal rejection, stale writers, mirror degradation and CSRF.
The earlier isolated [SDK probe](../experiments/claude-code/README.md) remains
available; its direct PostgreSQL adapter is test scaffolding only.

Local acceptance covers Linux amd64. Windows amd64 and Android arm64 are compile
checks; Android advertises no Claude runtime. Real-provider Linux acceptance verified local Claude tool execution and resume,
managed MCP tools, acknowledged persistence and restoration after Node restart
and deletion of local history through both Messages and Bedrock gateways.
Native Windows execution, platform-to-platform filesystem portability and
hours-long background workload stress testing remain outside this acceptance.

Official references: [programmatic usage](https://code.claude.com/docs/en/headless),
[custom tools](https://code.claude.com/docs/en/agent-sdk/custom-tools),
[SessionStore](https://code.claude.com/docs/en/agent-sdk/session-storage).

Subscription and official Anthropic accounts set the selected default with `ANTHROPIC_MODEL`. Claude Code resolves native Opus, Sonnet and Haiku aliases independently. Single-model custom providers retain their family overrides.
