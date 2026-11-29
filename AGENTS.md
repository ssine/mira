# Mira repository guide

This file records the project goals and architecture decisions that should remain stable while Mira
evolves. It is both design documentation and working guidance for coding agents in this repository.

## Product goal

Mira turns a user's Windows desktop, WSL distributions, Linux home servers, Linux NAS devices and
Android phones into one trusted personal execution fabric for Codex.

The desired user experience is:

1. Mira Node runs natively on every device and makes an outbound connection to Mira Server.
2. A user can submit work from a local CLI, Codex Desktop, a future Web/mobile UI or an external
   integration such as Feishu.
3. The user or scheduler chooses the node on which a Codex Agent and its App Server run.
4. That Codex Agent can use centrally injected `dynamicTools` to inspect or operate any authorized
   online node.
5. The same thread can be opened from different clients and resumed on a different execution node.
6. PostgreSQL on the user's Home Server remains the authority for conversations: every history row,
   its ordering, metadata and hot bodies. Optional cold history keeps immutable, hash-addressed
   bodies of idle conversations in an S3-compatible bucket (see `docs/cold-history.md`).

Android participates as a device node for files, processes, screen capture and input. It does not
need to run Codex itself.

## Terminology

- **Mira Server**: the central control plane, App Server broker and persistence API.
- **Mira Node**: infrastructure software running on a physical or logical device.
- **Mira Supervisor**: the long-running local owner of Node/Server workers and the transactional update boundary.
- **node**: one registered Mira Node instance, such as Windows, WSL, Linux, NAS or Android.
- **Codex Agent**: the AI execution associated with a Codex thread.
- **Codex subagent**: a child Codex Agent/thread created by the multi-agent system.

Do not call Mira Node an "agent" in user-facing text or new identifiers. This avoids confusing the
infrastructure process with Codex Agent. Existing official Codex names such as `multi_agent_v2`,
`subagent` and upstream crate names must not be rewritten.

The source component directory is singular `node/` because it contains one software implementation.
Collections remain plural: `/v1/nodes`, database resources and variables holding node lists.

## Architectural boundaries

```text
Clients
  -> Mira Server worker
       -> PostgreSQL authoritative thread store
       -> node registry and desired/reported state
       -> App Server WebSocket proxy and dynamicTools broker
       -> outbound-connected Mira Nodes
            -> local file/process/PTY/screen capabilities
            -> optional local Codex App Server

Local service ownership
  -> Server host Supervisor -> Server worker + Node worker
  -> Device Supervisor      -> Node worker
```

Linux auto installation probes usable systemd/procd and otherwise selects the builtin background
Supervisor. Builtin has no guardian parent or boot integration. Its lifetime lock survives exec;
worker recovery and transactional updates remain owned by that Supervisor. Container restart or
Supervisor death requires an external start. HTTPS fallback uses bounded, ephemeral sequenced frames
for control, App Server, file streams and SSH, preserving the existing application protocols. Retry
only identical frames inside one live session; never replay an operation after session loss. See
`protocol/https-transport-v1.md`.

Server, Node, CLI, Supervisor and embedded Web assets ship as one native Mira image and one version.
The `server` install role runs both Server and Node workers under one Supervisor. PostgreSQL remains
external: Mira may migrate its schema but never installs, upgrades or rolls back the database service.
An update is owned end-to-end by the old local Supervisor, not by Server, Node, an SSH session or the
bootstrap scripts. It stops old workers before starting candidates; Server updates accept a short
outage instead of running two database writers. Failed candidate health checks restore the old workers.

The 1.0 support contract covers one Supervisor state directory at a time and accepts a short worker
outage during replacement. Cluster-wide rollout orchestration and boot-level recovery when the
Supervisor executable itself cannot start are explicitly outside the 1.0 contract. Do not imply
otherwise in user-facing documentation or release notes.

Mira Server does not mount devices or initiate network connections into them. Mira Nodes maintain
outbound control connections. SSH v1 is an additional end-to-end SSH byte transport over dedicated
outbound binary WebSocket/HTTPS streams, not a replacement for the JSON control/App Server protocols. The Server
coordinates connections and relays encrypted bytes; it does not log in through system sshd.
See `protocol/ssh-v1.md` for identity, wire protocol, bounds and current feature limits.

SSH architecture decisions: built-in Mira clients; one independently supervised worker per SSH
connection, launched from the same Node binary; statically linked upstream OpenSSH roles; no public port 22
or external sshd requirement. Reuse the approved Node identity and derive purpose-separated local
host/client keys; the database contains public keys only. Verify both host and caller keys. Revocation
must close active connections and reap children. Worker process isolation is not a privilege sandbox.
Bulk binary transfers must bypass JSON text buffers and apply bounded backpressure. Shell executes
as the Node OS user, not an arbitrary SSH username. Do not claim full OpenSSH extension compatibility,
automatic session recovery or Android PTY acceptance based only on cross-compilation.
The SSH relay defaults to 128 global connections and 32 connections involving one Node. Keep both
limits bounded and configurable; one source Node may legitimately fan out concurrent Agent work.
`mira ssh`, `mira scp` and `mira sftp` remain ordinary CLI commands rather than dynamic tools. A
managed App Server receives the local CLI's absolute path and concise usage through merged developer
instructions on every thread start/resume, so Codex and subagents can use the CLI without relying on
`PATH` or confusing the SSH byte transport with the CapabilityService.
The App Server broker defaults both thread start and resume to `approvalPolicy: never` and
`sandbox: danger-full-access` when the client omits either field. This prevents managed Codex CLI
network access and cross-directory work from being blocked by the Codex sandbox, including after an
older thread is resumed. Preserve an explicit client override. This policy removes the Codex sandbox;
it does not elevate beyond the Mira Node process' operating-system identity.
The `mira codex` wrapper applies the same defaults as early `-c` overrides, before user arguments, so
later explicit Codex CLI/config arguments retain precedence.
`mira codex` and `mira claude` select a Node-local account (menu, `--account`, never an implicit
default) and launch it with that account's home, credentials and egress. Node gateways are
reference-counted by managed turns and stop when idle, so a launcher never borrows their listener: it
runs a private gateway on its own loopback port for its lifetime. They read only local files plus a disposable
`accounts/local-index.json` cache of Server desired state, so they work while Mira Server is down.
Codex falls back to the account's local rollouts only when the Server is unreachable (or `--offline`);
Claude CLI sessions are always native local transcripts. These are emergency paths, not a second
authoritative store. See `docs/local-account-launchers.md`.
Web message submission is single-flight across App Server connection, thread creation and turn start.
Web-created threads carry a UUID `miraRequestId`; the broker strips the Mira-only field before Codex,
coalesces an in-flight duplicate, and persists successful replay data in PostgreSQL. Do not weaken
this to a button-only debounce: retries after a lost response must resolve to the original thread.
Native `turn/start` may append input to an active turn. Preserve its running state and turn ID when
steering on the same account/runtime; do not reject it as a duplicate turn or reset it to starting.
Managed App Server ports are desired state, not a globally reserved host port. A Node must keep the
listener on loopback and may choose another free loopback port when the requested one is occupied
(notably when Windows and WSL localhost forwarding overlap); report the actual listener to Server.

Codex remains a native process on the selected execution node. Mira does not reimplement Codex or
turn model execution into a central monolith. The central service coordinates nodes and persists
threads while execution stays close to the selected workspace.

Persistent public port sites reuse the preview wildcard ingress and route by Host to an
approved Node loopback HTTP/HTTPS port. PostgreSQL owns registration independently of
login and control epochs. Visitor authentication belongs to the upstream application;
management retains Mira identities/CSRF. Dedicated bounded outbound binary WSS/HTTPS
streams preserve request bodies, SSE and WebSocket without a Tailscale dependency.
Static file previews retain their own transient grants. See `protocol/port-sites-v1.md`.

## Persistence decisions

PostgreSQL is the durable authority for Codex thread state and history. The user explicitly
accepted (2026-11-14) that large, display-oriented bodies of conversations idle for 30 days may
move to an S3-compatible bucket. Every row stays in `codex_thread_events` with its ordering, commit,
hash and a typed placeholder; `cold_sha256` addresses the exact original bytes. Readers of
canonical bodies hydrate through `coldstore.Hydrate` and fail explicitly rather than return a
placeholder or partial history. Rows that a metadata view's SQL text predicate can select, assistant
messages and session/turn metadata never freeze, so those views read identical bytes. Claude sessions
(schema 50) freeze only `user` tool-result records of idle, fully indexed sessions. Objects are
immutable and deleted only after a grace period without references. See `docs/cold-history.md`.

- A node-local `CODEX_HOME`, JSONL file or UI cache must not become an authoritative history store.
- Store canonical raw rollout/thread items without discarding unknown fields. This preserves forward
  compatibility with newer Codex versions.
- Authoritative events and immutable history items are append-oriented. Derived views, indexes and
  snapshots are projections and must be rebuildable from authoritative data.
- A whole-thread JSON representation can be exposed as a compatibility snapshot, but routine writes
  use fine-grained state and history operations to avoid full-document contention and lost updates.
- Commits use expected store versions, operation UUIDs and idempotency. Non-conflicting commits may
  rebase; conflicting changes must return a conflict rather than silently overwrite data.
- Replacing or recreating a thread advances its generation. Reads must not combine items from
  different generations.
- Parent thread ID, source kind and subagent identity are durable metadata, not UI-only annotations.
- Every Codex process sees a platform-local in-memory projection of the canonical store. Filter cwd
  values that its native `AbsolutePathBuf` cannot deserialize (Windows drive/UNC versus absolute
  POSIX paths) without deleting or rewriting those threads in PostgreSQL. The central Web list stays
  complete and users resume the filtered thread on a compatible execution Node.

The v1 snapshot API is a compatibility adapter. The v2 event/delta API is the preferred persistence
contract. See `protocol/thread-store-v2.md`.

Remote persistence retries must reuse the exact operation UUID and body until acknowledged;
never retry a tool's side effects to compensate for a lost storage response. Cancelling a turn
must not discard already-started writes. Permanent persistence failures must stop further model
sampling, and task panics must finish the correct turn with an explicit error. See
`docs/runtime-reliability.md` for guarantees, failure boundaries and fault-injection tests.
Build caches are performance aids, never release authority: warm trusted main caches, key native
inputs by the actual toolchain/source/flags, and freshly link/version/verify every final package.

Desktop/CLI imports and Web attachments must not impose arbitrary total byte/count ceilings. Use
bounded chunks, visible progress and cancellation instead. Raw import staging is transactional;
canonical publication must remain atomic even when the user cancels. Chunk limits are backpressure,
not file-size limits. Never buffer a whole upload in the browser or a whole imported thread in the
Server. Images use uploaded `localImage` paths. Schema 13 uses PostgreSQL JSON for raw rollout,
provenance and snapshot payloads because JSONB rejects escaped NUL present in real tool output;
retain JSONB for indexed metadata and do not strip characters from canonical history.
Referenced Desktop forks follow upstream RolloutLineage: resolve immutable rollout IDs in the same
Codex home, validate exact byte/ordinal cutoffs, skip ancestor metadata, and materialize a copied
history under the child's identity. Preserve raw references and segment provenance (schema 14).
Missing, ambiguous, cyclic or inconsistent sources fail without publishing a partial live thread.
Treat the machine that stores a Desktop rollout separately from the machine that can execute it.
Codex Desktop may store a WSL-originated rollout under Windows while its absolute POSIX `cwd` still
requires the matching WSL Node. Scan results carry an execution-mode hint and imports bind that
thread to the matching approved App Server Node when one is known.
Web submission feedback is ephemeral UI state scoped to thread and turn: show it immediately and
remove it on the first non-empty assistant prose, failure, completion or disconnect. Empty reasoning
and ordinary lifecycle events must not become transcript cards.
Inline conversation images come only from typed image content in canonical model-facing response
items. Render them independently of tool details, ordered and keyed by raw record sequence and
content position, and lazily load their saved data from PostgreSQL in the active generation.
Do not reconstruct historical images from tool arguments, event notifications or current Node files.
Expanded tool detail updates must preserve existing bodies and the user's reading position.
A path written in Agent output becomes a link only after the Node that produced that output confirms
it; the Node, not the browser, resolves `~` and the turn's working directory. Keep the grammar for
bare prose conservative, never link fenced code, cache answers only in memory, and never let an
unresolved relative target navigate the console origin. Both engines record the Node and cwd of each
output as a projection. References are real links with one shared action list (preview, workspace,
website, reveal, copy, download) on every surface; opening a workspace or a website must not depend
on a script popup or `prompt()`, which mobile browsers and WebViews withhold. See
`docs/file-preview-design.md`.
The conversation index (schema 48, `docs/conversation-index.md`) is a derived, rebuildable copy of
displayed prose and tool skeletons for whole-conversation outlines, search, the message rail and
timelines. Never make it authoritative or read tool bodies from it; bump its projector version
when slimming rules change. Permanent deletion must remove its rows in the same transaction, and
search/outline reads must join the active generation. `pg_trgm` stays optional.
Transcript work per read, scroll or token must not grow with conversation length, and a message in
view must never be empty: reconcile rows incrementally, never force layout per row, and decide what
to render from geometry before paint. See `docs/transcript-rendering.md`.
The Web sidebar paginates root conversations per project and loads direct subagent children on
expansion. Preserve the complete project directory, merge loaded pages during refresh, and keep
Token/cost totals independent of which rows are loaded. See `docs/thread-list-pagination.md`.
A new conversation is a state of the main composer, not a separate dialog. While it is unsent the
console offers working directories and earlier conversations from a lexical match of the draft
against a derived, disposable corpus (`docs/new-conversation.md`). Keep this off the message path:
never rewrite or delay the user's text, never inject an earlier conversation unasked, and move the
selected directory only on strong evidence and never after a manual choice or a creation request.
A new conversation follows the account of the last message sent on its machine.
The browser keeps disposable, version-bound IndexedDB copies of the sidebar, Node list, model
catalogs, residency and recently opened transcripts (`client-cache.js`), rendered first and then
revalidated. PostgreSQL stays authoritative; never derive running state or account bindings from a
cached copy. See `docs/web-client-cache.md`.
Conversation token totals and cost estimates include each thread's own usage and all descendant subagent threads from
PostgreSQL, including archived children, without counting copied pre-fork history again. Show self
and descendant amounts separately, preserve partial/unavailable statistics, and refresh child usage and costs
even when the parent history is unchanged. Per-turn cost remains local to that thread's requests.

## Protocol and upgrade policy

### Additional Agent runtimes

Managed Claude Code runs alongside the existing Codex runtime.
Keep device tool definitions and capability execution independent of the runtime;
Codex dynamicTools and Claude MCP are adapters over the same bounded capabilities.
Managed runtime, native storage, Web experience and reproducible SDK validation
are described in `docs/claude-code-integration.md` and `protocol/claude-sessions-v1.md`.
The Web conversation page and account selector are shared by both engines. New conversations
choose an engine through their account; existing conversations only switch same-engine accounts.
Keep account cost namespaces separate, even when names match. Claude SDK cumulative costs
include resumed history and subagents; difference snapshots before account/date aggregation.
Claude sessions remain separate from Codex ThreadStore; never translate native
Claude history into authoritative Codex rollout records. SDK preparation is optional
and asynchronous on the execution Node, with pinned dependencies and bounded workers.

For Claude Code, the user explicitly accepted local transcripts with best-effort
external SessionStore mirroring (2026-09-23). Persist acknowledged raw entries in
PostgreSQL, surface mirror failures as incomplete persistence, and never replay
tool side effects to repair a missing batch. Do not claim Codex's pre-sampling
durability barrier for Claude or weaken the existing Codex guarantees. Keep the
engine's native history and resume semantics; shared views are projections.
Claude streaming deltas are ephemeral: workers batch SDK events in order, store
complete events and relay deltas through the Server's in-memory SSE stream. Never
make a live relay or browser copy authoritative, and never await one Server round
trip per streamed event again.
Production Agent runtimes access storage through Mira Server with their Node
identity, not with direct database credentials. The direct PostgreSQL adapter in
`experiments/claude-code/` is restricted to disposable local validation.

### Codex compatibility

Mira should follow official Codex ThreadStore and App Server semantics instead of inventing a
parallel conversation model.

- Preserve raw upstream payloads and record event format and Codex version metadata.
- Keep adapters at the boundary. Internal projections may evolve independently and be rebuilt.
- Old authoritative events must remain replayable after upgrades.
- Add explicit protocol versions and backward-compatible readers before changing emitted formats.
- Database migrations are ordered, transactional and checksum-verified.
- Never edit SQL text in an already released migration; append a new migration instead.
- A candidate Server may migrate before its health check completes, so every release migration must
  preserve the immediately previous Server's SQL contract. Use expand/contract across releases;
  destructive constraint/column cleanup cannot ship in the same rollback window as its replacement.
- Test a supported Codex baseline through CLI, App Server resume and subagent scenarios before
  changing the baseline in `patches/codex/`.
- The patch should stay narrowly focused on replacing the ThreadStore persistence boundary. Avoid
  broad forks of unrelated Codex behavior.

## Subagent model

Account handoff starts from the root conversation and atomically moves its current-generation
subagent tree, including closed/archived descendants; ordinary forks remain independent. Drain and unload only the selected conversation tree before acquiring canonical storage locks;
keep other conversations and their account processes running. Hold Node-side thread gates through
the binding commit, require an explicit Codex unload/flush acknowledgement, and never treat
thread/unsubscribe as release. Manual input compatibility reload uses the same scoped handoff.
Negotiated automatic input recovery refreshes only the failed idle native session from a
Server-confirmed model-input projection, retaining its parent/child owner and active siblings.
Validate the failure and terminal turn in the native submission queue; newer or queued tasks and
closed children supersede recovery. Preserve canonical history and completed tools, restore cold
owners before their children, and never use direct child turn input to bypass native ownership.
Child-only account switches must not split
the tree. Managed runtime provider selection is a read projection at the ThreadStore boundary;
keep each child's model and all canonical metadata/history intact. Require account protocol 2
before switching a tree to a runtime, while retaining protocol 1 readers for older clients.

A Codex subagent is not an in-memory detail of its parent. Persist it as its own thread with a parent
thread ID and source kind. Parent and children share the same PostgreSQL store and can receive the
same dynamic tools, but their histories and generations remain independent.

Do not flatten a subagent tree into one JSON document. Cross-node resume must reconstruct the same
tree from durable metadata even if parent and child ran on different nodes.

## Mira Node design

`node/` is one Go module. Release builds link it with OpenSSH into one canonical `mira` executable;
Node, Server, Supervisor and SSH worker are explicit subcommands. Only private OpenSSH role names are
aliases of that image. Android packages it in one APK.
When a linked image is copied without its archive aliases, create verified role links in a private,
versioned cache below the identity directory. Never replace adjacent system SSH programs.
Keep shared Go sources directly in `node/internal/` and Android application sources directly in
`node/android/src/main/`. The Android root project applies the application plugin itself; do not
add redundant implementation or application-module directory layers.
WSL uses the Linux build. Platform-specific behavior belongs behind build-tagged adapters under
`node/internal/`; registration, heartbeat, reverse WebSocket, file/process operations, output
cursors and lifecycle rules stay shared.

The Android APK also presents the existing HTTPS Server frontend in an origin-scoped WebView.
Keep administrator cookies separate from Node credentials; the WebMessage bridge must never expose
Node secrets or general device capabilities. Completion notifications travel over the existing Node
control connection as internal Server events, with persistent bounded delivery and deduplication;
they are not Agent tools. Explicit notification intents open the app's own console and preserve
warm-page drafts. Native settings and the foreground Node remain independent of WebView lifecycle.
See `docs/android-console.md`; OEM background restrictions can still delay notifications.

The Android APK under `node/android/` is a platform shell around the same Go binary. Java owns
Android Framework responsibilities: Activity, foreground service, Accessibility, MediaProjection,
permissions, boot recovery and child-process lifecycle. Go owns the Mira protocol and common data
plane. Do not introduce a separate Termux or ADB-specific Mira Node implementation.

Desktop/server nodes may discover and run Codex App Server. Android reports App Server as
unsupported. Desired state comes from Mira Server; reported state describes what is actually
running. Each execution Node may keep a Server-side `desiredAppServer.defaultCwd`; the broker applies
it only when `thread/start` omits `cwd`, never when resuming a persisted thread. Secrets such as server
tokens stay local and must not be included in desired state. A Node may also keep a Server-side
`desiredAppServer.developerInstructionsFile`. For managed App Server traffic only, the broker reads
that UTF-8 file through the Node's bounded file capability and injects its content as Developer
instructions on `thread/start`, `thread/resume` and `thread/fork`; read or validation failures stop the
request instead of silently dropping policy. Tool-free ephemeral title threads skip the file. Managed
Claude turns share the same file and append it to their system prompt on every turn. Online `mira codex`
and `mira claude` launches fetch the same Server-rendered CLI block and file for their own Node (bounded,
skipped offline or with `--no-mira-instructions`; a file error only warns) and merge them with the
user's own instructions; explicit user arguments still win. See `docs/local-account-launchers.md`.
Nodes also discover rollout JSONL files under their configured, environment and default Codex homes.
Discovery is read-only. Import is an explicit administrator action: preserve every original record in
append-only provenance storage, then adapt it into the versioned ThreadStore without silently replacing
divergent PostgreSQL history.

Windows installation uses one system service whose service dispatcher hosts the Supervisor. The
Supervisor launches Node and optional Server workers from the selected immutable image. Keep console
CLI/OpenSSH roles and foreground Node debugging intact; background workers must not create consoles.
For embedded SSH, the Windows service maps the well-known LocalSystem SID to `system` and may reuse
only its current LocalSystem process token; do not broaden this exception to arbitrary account types
or generate a different user's token for Mira's same-identity SSH sessions.
Windows `file` and managed `process/start` capabilities are a separate, explicit execution-context
boundary. An installed LocalSystem Node defaults these operations to an active interactive `user`
token and accepts `system` only as an explicit request; a user-run Node cannot synthesize LocalSystem.
Acquire an interactive token from the selected active WTS session for one operation/process start,
use its profile environment, report the resolved OS identity/session in results, and never persist
the token or accept a username/password. Prefer the active console session, require `userSessionId`
when multiple active sessions are ambiguous, and fail when no user is logged in rather than silently
falling back to LocalSystem. A captured background process must duplicate that token into the Node
process session before inheriting bounded stdio handles; retain and report the originating interactive
session ID, and do not turn this into interactive desktop access. Keep allowed-root checks in force.
This does not change SSH, PTY, App Server, Supervisor, or Node worker identity.
The `file` actions `probe` and `reveal` exist for the administrator console's file references and are
not Agent tools: the Server accepts them only from the administrator and they stay out of the tool
schema. `probe` lets the owning Node resolve `~` and cwd-relative references and report existence in
one bounded batch, disclosing nothing outside the roots. `reveal` shows one authorized path in that
machine's desktop file manager (Explorer through WSL interop, or on the interactive session's desktop
from the Windows service). It is the single sanctioned start of a program on the interactive desktop:
the program is fixed, its only argument is the path, the target is never opened or executed, and
`system` context or a logged-out machine fails instead of falling back. Do not widen it into opening
files with their default application or starting other programs. See `protocol/file-preview-v1.md`.
The interactive `--tray` Node mode remains a manual diagnostic UI, not installation ownership or a
second startup path. Local diagnostic logs rotate with bounded retention and never store conversations.

Mira Node/Server/APK releases (`v<VERSION>`) and optional Codex runtime releases
(`codex-v<upstream>-mira.<revision>`) are independent. Never mark a Codex release as GitHub's latest
Mira release. Node archives and the Node container must not bundle/download Codex during installation.
`node/internal/codex-runtime.json` pins the upstream baseline, Mira patch revision and patch SHA-256;
`CODEX_VERSION` and `patches/codex/` must agree with it. Keep the entire official canonical package
(entrypoint, code-mode host, sandbox helpers, `rg`, resources, manifest) together in one runtime archive.
Do not update companions independently. Released runtime tags/assets are immutable.

On supported Linux/Windows amd64 nodes, `mira codex` and managed App Server download the pinned runtime
on demand into `<identity-directory>/runtimes/codex/<runtime-version>/<platform>/`, optionally overridden
by absolute `MIRA_NODE_CODEX_CACHE`. Runtime preparation must not block Node heartbeats; stop/shutdown
cancels preparation. A valid cache is reused offline across Mira updates. Old bundled packages may be
copied only after every canonical file matches the independent release manifest's size and SHA-256;
retain old version directories for rollback. Checksums and source locks protect against corruption and
wrong packages; the supply-chain trust anchor remains the fixed GitHub repository over HTTPS.

Explicit `CODEX_BINARY`/local `codexBinary`/desired `codexPath` overrides remain supported and are never
silently replaced by an automatic download. Keep ordinary official Codex installations usable, but
remote ThreadStore execution must pass the Node's compatibility probe. `mira codex` injects the
current Server endpoint, store ID and Node credential so CLI and web/App Server sessions share PostgreSQL.
Android never downloads or executes the Codex runtime; Linux arm64 currently requires an explicit
compatible build. Codex runtime installation does not grant model authentication.

Mira-managed compatible Codex processes use a separate `sqlite_home` under the Node identity
directory, scoped to the actual binary: the pinned managed package by its runtime version, any other
(explicit) binary by its own size and modification time plus location, so a Node pin change never
forces a cold migration for an unchanged binary. The first start under a new key copies the newest
older state of the same binary written after its modification time. This is derived upstream runtime
state, not authoritative history. Do not reuse Desktop's SQLite databases: even differing source line
endings can change upstream migration checksums. Preserve `CODEX_HOME`, authentication and original
rollouts; honor explicit `sqlite_home` arguments or `CODEX_SQLITE_HOME` overrides.

Node capabilities must retain these safety properties:

- file operations are confined to configured absolute roots; by default these are `/` on Unix-like systems and all visible drive roots on Windows;
- realpath/symlink resolution cannot escape those roots;
- allowed roots themselves cannot be moved or removed;
- reads and writes are bounded (currently 4 MiB per operation);
- process and PTY output buffers are bounded and cursor-based;
- machine telemetry is bounded and excludes environment values and full system process command lines;
- managed session counts are bounded;
- App Server listeners are loopback-only;
- shutdown attempts graceful process termination before force killing.

Use `MIRA_NODE_*` for new configuration names. Legacy `NODE_AGENT_*` and
`ANDROID_NATIVE_*` aliases are accepted only to make existing PoC deployments upgradeable.

## Security model

Mira v1 has exactly two security identities: one administrator and one credential per approved Node.

- Do not commit tokens, device identifiers, private addresses, production dumps or Codex auth data.
- Default listeners and development databases stay on loopback.
- A single human administrator authenticates with a password and a database-backed cookie session.
  Browser mutations require CSRF proof. Nodes and Codex clients never receive that password.
- Create/reset the administrator only with the local admin command. The running Server must not
  accept a default or environment-provided administrator password.
- A new Node generates a credential UUID and 256-bit secret before requesting enrollment. The
  Server stores only the secret hash; there is no activation secret or replacement token.
- `mira`, local Codex and local App Server share one protected identity file and Node
  credential. Do not introduce CLI login or a global ThreadStore token.
- One installation is one state directory, and `mira` always acts for the installation it runs
  from. Supervisor, Node worker and CLI locate it by one rule: `MIRA_STATE_DIR`, the installation
  containing the executable, then the default state directory. The CLI takes its identity from
  that directory's `node.json` (`MIRA_IDENTITY_FILE` remains an explicit override) and shares an
  allowlist of Node settings from its `mira.env`; other entries there, such as Server database
  credentials, never reach CLI children. Command entries are plain links to `current/mira`
  (`mira-<name>` for a further installation); do not add wrapper scripts or make a command depend
  on the caller's environment. Agents receive `<state>/current/mira` on Unix so the path follows
  updates. Enrollment errors name the installation and never tell the caller to start a worker.
- All approved Nodes are mutually trusted in v1. The Mira Node process' OS identity and resource
  limits remain the effective boundary. File roots cover the filesystems visible to that identity by
  default and may be explicitly narrowed per Node.
- Node credentials can register, heartbeat and open the reverse channel only as their bound Node.
  They cannot call administrator routes.
- Durable WebSocket credentials use an `auth.*` subprotocol and are never accepted in a URL query.
- Enrollment, approval, login, capability and revocation events are append-only audit records that
  exclude request content, command output, screenshots, environment values and credentials.
- `compose.homeserver.yaml` publishes Mira Server on host loopback only; Caddy is the sole TLS/WSS
  ingress. Proxy headers may be trusted only while the backend port cannot be reached directly.
- Choose the desktop/server Mira Node OS identity deliberately because its visible filesystems are
  exposed by default. `MIRA_NODE_ALLOWED_ROOTS` remains an optional defense-in-depth restriction.
  Never mount the Docker socket into a node container.
- Android root access always comes from explicit user authorization through an installed provider
  such as KernelSU, Magisk or APatch. The APK cannot grant itself root.
- Non-root Android must honor platform permission flows and cannot silently bypass private app data
  or MediaProjection confirmation.

## Repository layout

- `node/internal/miraserver/`: native Go control plane, PostgreSQL migrations, persistence adapters and node broker.
- `node/internal/webassets/`: embedded administrator console and repository-controlled vendor assets.
- `server/public/`: framework-independent Web source; it is not a separate runtime.
- `node/cmd/mira/`: the single Go program entry point for CLI and explicit runtime roles.
- `node/internal/`: shared node runtime and platform adapters.
- `node/android/`: Android application shell.
- `node/openssh/`: the only SSH backend: native dispatch/linking, platform patches, source manifest and device regressions.
- `protocol/`: versioned wire-protocol documentation.
- `tests/`: JavaScript/Python integration and end-to-end scenarios.
- `patches/codex/`: exportable patch against an explicit official Codex baseline.
- `compose.yaml`: loopback local PostgreSQL development service.
- `compose.homeserver.yaml`: trusted-LAN Home Server deployment.

## Development rules

- Preserve user changes and avoid unrelated rewrites.
- Prefer compatibility adapters and migrations over destructive format changes.
- Keep server APIs explicit about desired versus reported state.
- A new node capability requires protocol validation, a bounded implementation, dynamic tool schema
  updates and an end-to-end test.
- A new persistent field requires an append-only migration and rebuild-path consideration.
- A change affecting thread storage must test v1 compatibility, v2 commits, App Server resume and
  subagent persistence.
- A change affecting common node code must pass native Go tests and cross-compile for Windows amd64
  and Android arm64.
- Android changes should also build the debug APK when an Android SDK is available.
- Deployable Android APKs must use `node/build-android.sh` with the pinned NDK and cgo/system DNS.
  The pure-Go Android cross-compile below is compile-only; it does not validate Android domain DNS.
  Real-device enrollment and domain WSS checks are recommended when a test device is available;
  they are not a release requirement. Automated checks, native builds, installer acceptance and
  signed APK validation remain required for releases.
- `VERSION` is the unified Mira release SemVer. Keep checked mirrors consistent and derive Android
  versionName/versionCode and release build metadata from it. Codex version and Node wire protocol
  version are separate concepts. Never regenerate the production Android signing identity.
- Install/update code must preserve Node identity and configuration, retain old binaries, verify
  release checksums, refuse unrelated service replacement and avoid silently interrupting sessions.
- Bootstrap scripts perform first install only. Never restore `scripts/install --update`; all later
  changes go through the running local Supervisor via `mira update`.
- An Agent updating the machine that currently carries its own Mira connection must expect a short
  disconnect. Warn the user, send the update to the local old Supervisor, then verify the version and
  health after reconnecting. Never overwrite `current/mira`, kill the old worker first, or make the
  transaction depend on the initiating SSH/WebSocket staying alive. If a release must be transferred
  manually, place it only in a new immutable `versions/<version>/` directory and still let
  `mira update --version <version>` perform validation, stop/start, pointer commit and rollback.
- OpenWrt/FriendlyWrt may auto-select procd only for Mira-owned, system-scoped Node installs. Keep
  `/etc/init.d/mira` pointed at `current/mira supervisor`; never add an installer-driven update path.
- Nix and Mira service ownership are mutually exclusive for one state directory. The Mira installer
  may generate a reviewable Nix module but must never run `nixos-rebuild` or mutate an external repository.
  For user-requested deployment configuration changes, coding agents may edit the owning Nix repository
  and run its existing `nixops deploy` workflow. This is the sole deployment entry point for Nix-managed
  host configuration; do not replace it with manual systemd overrides or direct `nixos-rebuild`.
  Preserve unrelated user changes. Mira image updates remain owned by the existing Supervisor.
- Windows PTY uses real ConPTY behind a build-tagged adapter. Test native Windows, not just cross
  compilation. Keep UTF-8 decoding state across output chunks and bound all retained data.
- Plain Go builds are compile/development checks, never release artifacts; there is no Go SSH/SFTP fallback.
- Keep OpenSSH role aliases inside immutable version directories and verify they refer to the canonical
  `mira` image. Mira's own roles must be explicit arguments and must never depend on the executable
  filename. Never install system SSH services or mutate user SSH config.
- Narrow file roots disable native SSH instead of silently widening policy.
- For release changes, first build native bundles via `node/openssh/build.sh`; then run `scripts/build-release.sh dist` and `node tests/installers_e2e.mjs`. Test linked images with `node/openssh/tests/e2e.mjs`; see the component README for real Windows/Android hooks.
- Native Codex runtime builds run only on the owner's self-hosted Desktop WSL/Windows runners and only
  for the owner's own pushes/dispatches (`docs/codex-build-runners.md`). Never add `pull_request` or
  `pull_request_target` triggers to a workflow that can reach self-hosted labels.
- `.github/workflows/ci.yml` is the Go Server/Web fast path: it validates native packages,
  PostgreSQL, authentication, Web APIs and Node channels without rebuilding native OpenSSH.
- `.github/workflows/node-ci.yml` is the unified release-image path: program, installer or SSH transport changes run
  native Go tests, Windows/Android cross-compiles, embedded OpenSSH builds and linked-image E2E.
  Android signed acceptance runs automatically only for `node/**` changes, or manually.
- Server implementation changes do not have a separate Node.js deployment path. Production deployment
  uses a unified `v<VERSION>` release or its matching container image; PostgreSQL stays external.
- A first production cutover from the legacy source/Node.js deployment must explicitly stop and remove
  the old Server/Node units or Compose stack before enabling `mira.service`; never let both Servers write
  the same PostgreSQL database. Do not infer or mutate a downstream production deployment from this repo.

Run the baseline checks from the repository root:

```bash
node scripts/check-version.mjs
diff -qr --exclude vendor server/public node/internal/webassets/web
(cd node && go test ./...)
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go -C node build ./cmd/mira
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go -C node build ./cmd/mira
for file in tests/*.mjs; do node --check "$file"; done
python3 -m compileall -q tests
docker compose -f compose.yaml config --quiet
DATABASE_URL=postgresql://mira:test@postgres.example/mira \
MIRA_CODEX_STORE_ENDPOINT=https://mira.example.test \
docker compose -f compose.homeserver.yaml config --quiet
```

## Web design language

The administrator console uses one coherent visual language across device operations, Agent chat and
long-form output: clear, lightweight and engineering-oriented without looking ornamental or dense by
default. Preserve these rules when adding UI:

- use semantic CSS tokens for canvas, surfaces, text, state and accent colors; light is the default and
  dark is a first-class persisted theme;
- keep the global shell compact, use small control radii and thin borders, and reserve translucent
  material for narrow navigation or temporary floating feedback;
- treat device lists, audit data and debuggers as high-density workbenches with continuous surfaces;
  cards are for real objects such as one Node, not for every paragraph or metric;
- treat conversation prose as a reading surface: an approximately 808 px measure, comfortable line
  height, restrained user bubbles, collapsible tool evidence and a composer anchored to the workspace;
- show routine conversation activity, including thinking, through the composer's top-edge highlight
  and input placeholder. Do not add a separate status text row; the edge opens the existing details.
  Visible notices remain reserved for conditions that require attention, such as uncertain activity
  or a pending question;
- use list/detail or list/Inspector layouts for files and tools, and keep selection, hover, status and
  focus meanings consistent across views;
- responsive layouts must preserve primary navigation, logout, progress/cancel and destructive-action
  access. Respect reduced motion, reduced transparency and forced-color preferences.

The implementation is framework-independent HTML/CSS/JavaScript under `server/public/`; do not add a
frontend framework solely to reproduce a component skin. Visual changes must retain stable control IDs,
API behavior, CSP compatibility and the real-browser shell/activity regressions.

## Known gaps

The architecture records the most recent runtime Node for each thread and supports persistent
scheduled scripts (see `docs/scheduled-scripts.md`). It still needs scheduled Agent tasks,
writer leases with fencing for network partitions, a multi-version Codex compatibility matrix,
server-orchestrated fleet upgrades, scheduled credential rotation and hardware-backed key storage,
distributed login limits for multi-Server deployments, backup/restore tooling,
metrics and alerting. The current Agent console is an administrator-facing single-user UI, not a
multi-user collaboration product. Do not describe these gaps as already implemented.
