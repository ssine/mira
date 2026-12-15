# Codex patch

Mira currently needs a small patch on top of the official Codex source tree so that CLI and
App Server processes can use the remote PostgreSQL-backed ThreadStore adapter.

- Upstream: <https://github.com/openai/codex>
- Base tag: `rust-v0.177.4` (pinned in repository-root `CODEX_VERSION`)
- Base commit: `50c90d2e9294` (annotated tag object: `14cc20e95e9a`)
- Patch source commit: `80d868da1284`

Apply it to a clean checkout:

```bash
git clone --branch rust-v0.177.4 https://github.com/openai/codex.git codex
git -C codex am ../patches/codex/0001-feat-thread-store-add-remote-PostgreSQL-adapter.patch
```

Build Codex using the upstream instructions. The resulting CLI and App Server understand the
`[experimental_thread_store]` configuration documented in the repository root README.

Mira's release workflow performs this application and uses Codex's canonical package builder for
Linux amd64 and Windows amd64. The resulting `mira-codex-package` includes the entrypoint,
`codex-code-mode-host`, `codex-exec-server`, platform sandbox resources, `rg` and `codex-package.json`; it is published
as an independent Codex runtime, downloaded by the Node on demand. The Node probes the remote ThreadStore configuration before advertising a build
as compatible. Updating `CODEX_VERSION` therefore requires rebasing this patch and passing both
release matrix builds, not just changing the version file.

Runtime `0.177.4-mira.1` keeps a bounded ordinal cursor for each acknowledged thread prefix.
It negotiates per-history media dictionaries and checkpoint references with Mira Server.
An older Server receives ordinary records. Restores verify object and canonical row hashes
before passing the original items to Codex.

Runtime `0.177.3-mira.1` rebases the adapter onto upstream Codex 0.177.3.
Its bundled catalog defaults to `gpt-6.3-astra`. Remote stores persist
model-facing aliases under the root session and initialize forked sessions
with the inherited mappings. The canonical packages include the standalone
execution server on both supported platforms.

Runtime `0.170.0-mira.4` appends the actual retry delay to the user-facing
`Reconnecting...` stream error so Mira Web can show the real reason and count
down a server-directed backoff. Retry telemetry and the sleep now share one
clock sample. The request payload, model, conversation and retry policy are
unchanged.

Runtime `0.170.0-mira.3` restores official upstream Codex behavior by default
on OpenAI accounts: `features.mira_plaintext_context` defaults to `false`, so
built-in OpenAI accounts use upstream's native `collaboration` tool schemas
(with `encrypted` message parameters), upstream remote/token-budget/async
compaction, and upstream `responses_retry.rs` / `protocol/error.rs` retry
timing and limits (`ServerOverloaded` and `429`). Non-OpenAI custom API
providers (and accounts that explicitly opt in via Mira's per-account
`plaintextContext` toggle, passing `features.mira_plaintext_context=true`)
retain plaintext collaboration aliases, plaintext compaction summaries,
bounded 30/60/120/300 second `ServerOverloaded` backoff, and persistent
cancellable rate-limit retries. The release workflow also stamps
`STABLE_GIT_COMMIT` from the upstream `rust-v<CODEX_VERSION>` commit rather
than Mira's repository commit.

Runtime `0.170.0-mira.2` shortens the same-turn retry cadence for
`ServerOverloaded` capacity errors to 30, 60, 120 and 300 seconds, retaining
the final delay for later attempts. Shorter server `Retry-After` advice still
wins. This only changes capacity wait timing: the request payload, model,
conversation, completed tools, five-attempt limit and full-context rebuild after
a lost WebSocket remain unchanged. Other rate-limit and transport retry policies
are untouched, and there are no protocol, database or schema changes.

Runtime `0.170.0-mira.1` rebases the same adapter onto official Codex 0.170.0,
whose bundled model catalog adds GPT-6.2-Sol and GPT-6.2-Astra. Accounts whose
provider does not serve a Codex model catalog (API-key gateways such as the
default OpenAI provider behind a proxy) only list models from that bundled
catalog, so they need this runtime to select the new models. The Mira 429 policy
is expressed through upstream's new retry-policy classification (`RetryLimit` 429
uses server advice or backoff). Upstream's local and in-memory stores now record
the next model-facing ID ordinal in compaction checkpoints; the remote store does
the same before committing a checkpoint, so PostgreSQL holds the bytes a local
rollout would contain. Protocol bundles and Python SDK types are regenerated.

Runtime `0.169.0-mira.1` rebases the Mira adapter onto official Codex 0.169.0.
`ThreadStore::resume_thread` now returns the replay history; the remote store
returns the snapshot Core just loaded from PostgreSQL (the broker keeps one writer
per conversation tree). The store is built through upstream's new
`ThreadStoreBuilder`. Mira's compaction policy also gates the new background
(async) compaction, so the plaintext default never installs opaque checkpoints.
Image-count compaction, the pre-sampling flush barrier, task panic handling and
the persistent 429 policy are ported to the new step-context compaction and
sampling APIs. Subagents keep inheriting the parent's dynamic tools through
upstream's inheritance hook, regardless of multi-agent version or its feature
gate. Account handoff and memory residency use upstream's watch-based shutdown
drain and keyed pending-unload map. Protocol bundles, config schema and Python
SDK types are regenerated.

The durability barriers before sampling, before continuing after an image-count
checkpoint and at turn completion now require the store's history flush to
succeed. Upstream's derived thread-metadata sync stays best-effort: a failure is
logged and the patch remains pending for the next flush. A rejected tool result
still stops the turn. Upstream 0.169 also adds persistent Guardian reviewer
threads that save their transcript together with the terminal event, and that
pass exhausted retry advice to Guardian's own cancellable review retry. Private
reviewers therefore skip Mira's pre-sampling barrier and its persistent 429
wait. User and subagent turns keep both.

Upstream 0.169 also publishes a subagent's spawn edge before it creates the
child, while Mira Server accepts an edge only after both threads exist. The
remote store holds an edge for a child it has not yet created or resumed, and
writes it in the same ordered parent/child writer right after the child's
creation commits. A status change made in that window updates the held edge.
Durable `parent_thread_id` metadata still identifies the child. No Server change
or database migration is required.

Runtime `0.159.3-mira.1` rebases the existing Mira adapter and compatibility
behavior onto official Codex 0.159.3, including its GPT-6.1 Sol catalog. The port
retains upstream retry deadlines, multi-agent tool descriptions and execution
capacity checks while preserving remote persistence, account handoff, input
recovery and memory residency. Stable and experimental protocol bundles and the
Python SDK types are regenerated from the new baseline. Model access still
follows the selected account/provider.

Runtime `0.159.3-mira.2` adds an optional image-count compaction trigger:

```toml
mira_auto_compact_image_limit = 40
```

The setting counts typed images in the active model input, including user
attachments and tool screenshots, before each model step. At or above the
threshold, Codex summarizes the consumed history through native plaintext
compaction and preserves unread input and its paired tool calls verbatim. The
checkpoint is flushed to the remote store before sampling continues. This path
uses a summary even when opaque compaction or token-budget reset is selected.
Between checkpoints, input keeps its append-only prefix; each checkpoint has the
ordinary compaction cache cost. Canonical image records remain intact.

Omitting the setting or using `0` disables this trigger. It supports normal
config/profile precedence, CLI `-c mira_auto_compact_image_limit=40`, and the
App Server `config` override on thread start or cold resume. Live children inherit
the parent's effective configuration. It is a runtime setting, not a persisted
thread preference; configure it again when resuming through another runtime.

For providers with a 50-image request cap, 40 leaves room for incoming tool
results. This is a trigger, not an attachment/upload limit: unread image batches
are never silently reduced. A fresh batch exceeding the provider's own cap still
requires smaller batches. When restored history is already oversized, only the
compaction request substitutes older excess images with explanatory text while
retaining recent images, all text and the original durable history. Compaction
failure stops further sampling and does not rerun completed tools.

`tests/image_compaction_runtime_e2e.py` covers threshold and oversized cold
restore, failed compaction, fresh images, paired screenshot tools, checkpoint
persistence and stable subsequent prefixes in canonical platform packages.
The account runtime scenario also verifies PostgreSQL history and cold account
resume alongside CLI and subagent persistence.

Runtime `0.155.1-mira.3` defaults to portable plaintext context for every provider,
including built-in OpenAI, Azure and restored subagents. No per-account setting
is needed. Message-bearing collaboration tools use Mira's existing plaintext
aliases in direct calls and Code Mode. Manual, pre-turn, mid-turn and
model-downshift compaction share one policy and use ordinary model requests to
produce a readable summary checkpoint. This policy also takes precedence over
the experimental token-budget context-reset path. Provider identity, model,
authentication, compaction hooks and durable history remain unchanged.
Plaintext compaction also uses the shared Responses retry policy: permanent
encrypted-input/quota errors stop immediately, temporary 429s wait with cancellable
backoff, and exhausted WebSocket retries can fall back to HTTP.
The gateway diagnostic `ratelimiter: tpm acquire project: tpm peek tpm:project:…:
context deadline exceeded` is treated as a temporary rate limit even when the
gateway labels it HTTP 401. The match is limited to that complete diagnostic;
other authentication failures retain their existing handling.

`features.mira_plaintext_context = false` explicitly restores the upstream
selection policy for compatibility testing. The older custom-provider
`plaintext_agent_messages = true` opt-in remains supported in that mode.
Existing encrypted messages/checkpoints are still readable by compatible
providers and are never silently deleted or decrypted. The model's separate
`reasoning.encrypted_content` mechanism is unchanged; this release does not
promise unrestricted account switching for previously encrypted history.

Runtime `0.155.1-mira.6` adds `mira/thread/recover` for Mira Server's automatic
input recovery. Its `probe` request negotiates version 1 without starting work.
The real request accepts only `threadId`, `expectedTurnId` and `failureId`; it
refreshes the Server-confirmed model-facing projection through the selected
thread's writer queue, then retries within the existing native session. Active
or queued work, a changed terminal turn, and missing or different consent reject
the request. Ordinary direct-input restrictions on native v2 children remain.
No user message is inserted and completed tool results and raw canonical history
are retained. Server 1.0.55 restores cold owners before their children and keeps
running parents and siblings loaded. No database migration is required.

Run `MIRA_TEST_SUBAGENT_RECOVERY=1 node tests/codex_accounts_runtime_e2e.mjs`
against a disposable Server and the actual runtime to verify active-family and
cold-child recovery, stale rejection, no added user message or duplicate tool,
the 20-consecutive-failure limit, account handoff and CLI resume together.

Runtime `0.155.1-mira.5` adds the local Node-controlled memory-residency lease.
The Node shares a configurable RSS budget across managed accounts and asks the
runtime to reclaim idle, unsubscribed sessions under pressure. The runtime
revalidates opaque candidates, protects active/subscribed loaded families, and
reserves the family during a selected leaf's native teardown. A 60-second lease
falls back to upstream idle timing when Node memory accounting stops; explicit
account handoff continues to use the existing unload/flush acknowledgement.
Monitor connections never auto-subscribe to new conversations. Identical injected
developer instructions and reasoning effort reuse an existing warm session,
while changed or unknown overrides retain the upstream reload behavior.
See the repository README for `codexMemoryBudget` and the automatic formula.

Runtime `0.155.1-mira.4` adds opt-in, conversation-owned reasoning recovery.
Pass `"config": {"mira_auto_reasoning_recovery": true}` on `thread/start` or
on a cold `thread/resume` to enable it for that conversation. Normal requests
still request and reuse encrypted reasoning. Only a structured
`invalid_encrypted_content` error identifying exactly one encrypted reasoning
item in the failed request can exclude that item and retry within the same turn.
Completed tools are not rerun. Ordinary sampling and plaintext compaction use
the same policy; encrypted compaction checkpoints are not automatically removed.

The switch and rejected item IDs are saved in optional native thread settings
before another model request. Original response items stay in canonical history.
An omitted override on resume preserves the saved switch; explicit `false`
disables further recovery while retaining existing exclusions. Separate threads
remain disabled by default. At most eight items can be excluded per sampling
request, with at most 128 active exclusions retained per conversation. Ambiguous,
repeated or unrelated errors stop through the existing error path. This prevents
an endless retry loop while preserving healthy reasoning and tool results.
`tests/reasoning_recovery_runtime_e2e.py` verifies the actual Linux and Windows
App Server packages across HTTP/SSE errors, normal reasoning, cold resume,
conversation isolation, retry bounds and plaintext compaction.

`tests/plaintext_context_runtime_e2e.py` runs against both canonical platform
packages with no plaintext config overrides. It verifies built-in OpenAI,
Azure and custom-provider tool schemas, manual and automatic plaintext
checkpoints, token-budget precedence, cold resume and unchanged original
history. The account runtime E2E now verifies plaintext spawn/send/followup
and a native plaintext parent checkpoint across cold child account handoff
using the runtime defaults. Core integration tests also exercise direct,
flat-name and Code Mode delivery. The encrypted-context runtime regression
covers 44 sampling/compaction cases, including terminal structured errors,
temporary 429s and the mislabeled TPM timeout beyond the ordinary stream retry
budget. Root/subagent tests verify cancellation and retention of completed tools;
the account E2E injects both SSE and HTTP 401 TPM limits after a durable child spawn.

The patch is intentionally kept separate from the Mira control plane. When updating Codex, rebase
or regenerate it against the new upstream tag, run the `codex-thread-store` tests, and verify the
App Server, CLI resume and subagent E2E scenarios before changing the supported baseline.

`bearer_token` is optional in the remote store table. Mira Node starts App Server with the current
device credential in `MIRA_NODE_TOKEN`, so the credential stays out of argv and central desired
state. A manually launched patched Codex must receive that environment value from a wrapper that
reads the protected Mira identity file, or use an explicit token only in isolated development.

Runtime revision `0.153.1-mira.8` adds chunked history uploads and fork progress.
Deploy a Server with schema 27 before using the new runtime for large writes.
The adapter sends 4 MiB byte chunks, seals staged JSON records, then publishes
history with the ordinary atomic commit receipt. App Server waits for the fork's
rollout flush before reporting success and emits ephemeral, request-correlated
`mira/thread/fork/progress` notifications. Existing small commits remain compatible.

Regression coverage includes `codex-thread-store` unit tests, Mira's PostgreSQL
history upload integration tests, `tests/large_fork_e2e.py` (a >64 MiB fork followed
by cold-runtime resume), and `tests/fork_progress_browser.py` (Camoufox progress,
request isolation and cancellation). Runtime packages still use the full canonical
package build; the local development executable used by tests is not a release.

Runtime revision `0.153.1-mira.9` adds account/runtime request identity and
administrator-confirmed encrypted-input recovery and remote AgentGraphStore,
requiring Server schema 29. The adapter keeps canonical history and persistence diffs intact;
only resumed model context applies the binding-scoped, frozen-prefix policy.
Reasoning remains unchanged unless the Server supplies an explicit consent record.
Legacy CLI/App Server resume and restored subagents use the same input projection.
The client never retries a failed model turn as part of this recovery.
Spawn edges and open/closed status share the remote history writer's cancellation,
retry and permanent-failure fencing. Server events rebuild the graph independently
of account-local SQLite, with thread generations checked on reads and writes.

Validation includes 258 thread-store tests, 367 core session tests, PostgreSQL
v1/v2 account writer/receipt tests and `tests/codex_accounts_runtime_e2e.mjs` with
real Node/App Server processes and a synthetic Responses provider. The latter
covers separate keys, live handoff, compatible input, invalid_encrypted_content,
consent replay, unchanged canonical history, forks and cold subagent account handoff.

Runtime revision `0.153.1-mira.10` projects the selected managed account's provider
when reading a thread for restore. Existing subagents keep their saved model and
canonical metadata/history, while direct followup uses the new account's provider
and credentials. Account protocol 2 requires Mira Server 1.0.20 or later; the
Server still reads protocol 1. The baseline and database schema remain unchanged.

Validation adds provider-projection tests (260 thread-store tests total), atomic
current-generation family handoff in PostgreSQL, and direct cold-child followup
across different provider IDs, URLs and credentials in the actual runtime E2E.

Runtime revision `0.153.1-mira.11` adds experimental `mira/thread/unload` for an
idle conversation tree. Mira holds a Node-side execution gate through the route
commit. The App Server validates the complete tree, waits for each loaded
session's shutdown, listener drainage and ThreadStore flush, and confirms the
exact scope without terminating the account process or changing canonical
history/graph state. History compatibility confirmation uses the same path.
Local GNU/Linux canonical packages can be assembled with
`MIRA_CODEX_LOCAL_NATIVE=1 node scripts/build-codex-release.mjs ...` for explicit
offline deployment; their canonical target remains GNU/Linux. Published CI
packages continue to use musl.

Runtime revision `0.153.1-mira.12` separates metadata read scope from history
loading. Restoring subagent metadata requests the selected thread's state instead
of repeatedly downloading the entire store; canonical metadata, generation and
history remain unchanged. Regression coverage restores 220 children and asserts
one scoped metadata request per child with no history downloads.

Runtime revision `0.153.1-mira.13` retains the same persistence patch and requires
release-profile packaging. Local runtime builds must compile **all** canonical
companions with `cargo build --release`; symbol stripping does not turn a debug
build into a release build. The packager rejects the pinned upstream CLI's
debug-only diagnostic, including stripped binaries and foreign-platform inputs.
This matters for interrupted custom tool calls: upstream release builds project
an `aborted` result for sampling, while debug builds deliberately panic. Never
repair this condition by deleting or inventing canonical tool history.

Runtime revision `0.153.1-mira.14` adds persistent, cancellable retry for model
HTTP/wrapped-WebSocket 429 responses in sampling and remote compaction v2.
The runtime respects `Retry-After`, uses capped exponential backoff with jitter,
and reports rate-limit waits through existing retry notifications. Explicit
usage/quota/billing failures remain terminal. This targeted model-request fix
does not replay completed tools or alter ThreadStore persistence. No provider
configuration changes are required; the new runtime must be installed and the
account App Server must load it before existing conversations benefit.

Runtime revision `0.153.1-mira.15` confines a locally generated `ThreadNotFound`
write failure to the affected thread. A deleted thread missing from a successful
scoped head response previously latched a global error and disabled unrelated
reads, appends and thread creation until restart. The deleted thread stays fenced;
other conversations and subagents keep working. Regression coverage reproduces
this response path and verifies existing writes, new roots and child creation.
It also replaces the account-wide operation queue with bounded independent
thread scopes, retaining parent/child and graph ordering and cancellation-safe
durability barriers. Scoped memory caches reuse histories across unrelated writes
and metadata changes, and extend acknowledged local appends. Generation changes
and deletion invalidate cached histories. Regression tests hold a history read or
parent write open while unrelated creation/flush succeeds, and verify cache
reuse and generation isolation. See `docs/runtime-reliability.md` for cache bounds.

Runtime revision `0.153.1-mira.16` also invalidates a thread's cache on session
shutdown. Confirmed account input-recovery policies can change without a
canonical version change; a subsequent resume must reload that policy while
other active threads keep their cached histories. Regression coverage includes
267 thread-store tests and the real account runtime recovery/handoff scenario.

Runtime revision `0.153.1-mira.17` raises scoped in-memory history retention to
2 GiB of serialized payload, allocated on demand. Canonical validation and the
eight-scope bound remain unchanged.

Runtime revision `0.153.1-mira.18` adds an opt-in compatibility adapter for
Responses providers that cannot replay encrypted inter-agent message payloads:

```toml
[model_providers.example]
plaintext_agent_messages = true
```

The three message-bearing v2 tools (`spawn_agent`, `send_message`, `followup_task`)
use the custom `mira_collaboration` namespace without encrypted parameters.
Providers without namespace tools receive `mira_`-prefixed function names.
The existing handlers retain spawning, delivery and scheduling semantics;
direct calls and Code Mode both deliver readable message content even when the
provider omits `encrypted_function_args`. Other tools retain their names.
The adapter preserves the actual tool names and invocation provenance in history.
Default provider behavior is unchanged. This does not recover ciphertext already
stored by an incompatible provider: use a new conversation with verified handoff
information and retain the original history for reference.

Core integration coverage exercises plaintext delivery, queueing, follow-up,
history replay and Code Mode alongside upstream encrypted-message regressions.
Run `MIRA_TEST_PLAINTEXT_AGENT_MESSAGES=1 node tests/codex_accounts_runtime_e2e.mjs`
against a disposable local Server and the new runtime to cover canonical
PostgreSQL history and cold subagent resume during account handoff.

Runtime revision `0.153.1-mira.19` recognizes standalone Responses SSE `error`
events, including flat fields and a nested `error` object sent after HTTP 200.
It shares the existing `response.failed` classification, so temporary
`rate_limit_exceeded` responses use the cancellable 5–60 second backoff already
used for HTTP 429. The current turn and completed tool results remain intact;
quota and context-window failures retain their terminal semantics. Unknown
stream failures still use the ordinary bounded retry policy.

Run `MIRA_TEST_PLAINTEXT_AGENT_MESSAGES=1 MIRA_TEST_SSE_RATE_LIMIT=1 node tests/codex_accounts_runtime_e2e.mjs` against a disposable Server to verify an
HTTP 200 rate-limit event after a persisted child spawn, followed by recovery and
cold child handoff without repeating the spawn.

Runtime revision `0.155.1-mira.1` rebases the complete adapter onto upstream
0.155.1. It preserves upstream reasoning-effort recording before Mira's durable
sampling barrier and adopts the new fork options without dropping fork progress
or the final flush. Remote resume still works without a node-local rollout path.
The native read projection now filters incompatible `runtime_workspace_roots`
alongside `cwd`, retaining the original cross-platform metadata in PostgreSQL.
Thread deletion acknowledges the canonical remote write before cleaning the
upstream SQLite projection; cancellation and lost acknowledgements retain the
same owned writer and exact retry body. Rejected remote deletion leaves the
local projection intact.

Temporary HTTP/SSE rate limits retain Mira's cancellable retry behavior; upstream
quota classification remains terminal. Stable and experimental App Server schema
bundles, TypeScript exports and the derived Python notification models are
regenerated together. No new Mira database migration or account protocol is
required. Upstream thread attachment APIs remain unsupported by this adapter.

The account runtime regression accepts `CODEX_PREVIOUS_TEST_BINARY` to create
CLI history with `0.153.1-mira.19` and resume it through the new App Server.
Run it with `MIRA_TEST_PLAINTEXT_AGENT_MESSAGES=1` and
`MIRA_TEST_SSE_RATE_LIMIT=1` against a disposable Server, in addition to the
large-fork and interrupted-tool scenarios described above.

Runtime revision `0.155.1-mira.2` recognizes structured `invalid_encrypted_content`
and `unknown_reasoning_pool` errors before HTTP status-based retries. Gateways
sometimes return these permanent input failures as HTTP 500; both HTTP and
sampling retry layers now stop after the first rejected request and preserve
the error code for Mira's existing administrator-confirmed recovery action.
Responses `response.failed` and nested/flat SSE `error` events follow the same
rule. Plain message text alone does not trigger this classification; ordinary
429 and 5xx behavior is unchanged. Canonical history and recovery consent remain
unchanged.

Release acceptance runs `tests/encrypted_context_runtime_e2e.py` against both
canonical platform packages, covering terminal HTTP/SSE errors and transient
retry success. `tests/codex_accounts_runtime_e2e.mjs` additionally verifies one
HTTP 500 rejection exposes recovery, scoped consent reloads the same account
runtime, and canonical history and unrelated active turns survive.
