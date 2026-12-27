# Mira repository guide

Mira lets a user run Codex or Claude Code on a chosen machine, operate approved
devices, and reopen a conversation from another client or compatible execution
node. Use the rules below for every change. Before changing a subsystem, read
the linked design or protocol for that subsystem. Keep implementation-specific
guidance with its design or protocol so the root instructions stay small enough
to load in full.

## Architecture and terminology

- **Mira Server** is the control plane, App Server broker and persistence API.
  Windows, WSL, Linux and Android **Mira Nodes** connect outbound. Server routes
  operations over those connections. It never mounts devices or dials into them.
  Server owns desired state. Nodes report what is actually running.
- A **node** is one registered Mira Node instance. Use singular `node/` for the
  implementation and plural names for collections such as `/v1/nodes`. Reserve
  **Codex Agent** for execution associated with a thread and **Codex subagent** for
  a child thread. Preserve official upstream names such as `multi_agent_v2`.
- The Agent runtime and optional App Server run on the selected execution Node.
  Codex dynamic tools and Claude MCP share one bounded device capability service.
  Android provides files, processes, screen capture and input. It does not run Codex.
- **Mira Supervisor** owns the local workers and their transactional updates.
  Server, Node, CLI, Supervisor and embedded Web ship in one versioned native
  image. The server install role runs both workers under one Supervisor.
  PostgreSQL is external. Mira migrates its schema, while the administrator owns
  database installation, upgrades and rollback.

## Security model

- Mira v1 has one human administrator and a credential per approved Node. Create
  or reset the administrator with the local admin command. The running Server has
  no default or environment-provided administrator password. Browser mutations
  require a database-backed cookie session and CSRF proof. Keep that password off
  Nodes and Codex clients. [Authentication protocol](protocol/auth-v1.md)
- A Node generates its credential UUID and 256-bit secret before enrollment.
  Server stores only the hash. The CLI, Node and local runtimes share the protected
  Node identity. Keep enrollment free of activation secrets, CLI logins and global
  ThreadStore tokens. Bind registration, heartbeat and reverse channels to the
  caller's Node. Administrator routes require the administrator identity. Carry
  durable WebSocket credentials in the `auth.*` subprotocol and keep them out of URLs.
- Approved Nodes mutually trust one another. The target's OS identity and
  resource limits bound execution. Resolve file paths and symlinks within the
  configured absolute roots and protect the roots themselves from move or removal.
  Roots default to `/` on Unix and visible drive roots on Windows. Narrowing
  `MIRA_NODE_ALLOWED_ROOTS` disables native SSH. Keep Docker sockets out of Node containers.
- Bound file reads and writes to 4 MiB per operation. Bound managed sessions,
  process/PTY output and telemetry, use output cursors, and attempt graceful
  termination before force killing. Exclude environment values and full system
  process command lines from telemetry. Append-only audit records cover
  enrollment, approval, login, capabilities and revocation. Keep request
  content, command output, screenshots, environment values and credentials out
  of audit records. Never commit tokens, device identifiers, private addresses,
  production dumps or Codex auth data.
- Keep default listeners, App Server and development databases on loopback.
  `compose.homeserver.yaml` publishes the backend on host loopback, with Caddy as
  the sole TLS/WSS ingress. Trust proxy headers only while the backend is
  unreachable directly. Production runtimes access storage through Mira Server
  using the Node identity. Direct PostgreSQL access by the Claude experiment is
  for disposable local validation only.
- Resolve one installation's state directory consistently for Supervisor, worker
  and CLI. Check `MIRA_STATE_DIR` first, then the executable's installation,
  then the default. Resolve identity via its `node.json` or explicit
  `MIRA_IDENTITY_FILE`. Expose only allowlisted Node settings from `mira.env` to
  CLI children. Commands are links to `current/mira` (additional installations
  use `mira-<name>`). Agents on Unix receive the absolute path through
  `current/mira`. Enrollment errors identify the installation and must not
  direct callers to start a worker. [Installation](INSTALL.md)
- On an installed Windows Node, `file` and managed `process/start` default to
  the active interactive user. LocalSystem requires an explicit `system` request
  and a LocalSystem Node. Keep this context selection separate from SSH, PTY and
  service identity. Embedded SSH maps the LocalSystem SID to `system` and reuses
  only its own LocalSystem process token. [Windows execution context](protocol/agent-tools-v1.md#windows-execution-context)
- File `probe` and `reveal` are administrator-only and excluded from Agent tool
  schemas. Only `reveal` may launch a fixed desktop file manager to show an
  authorized path. Android root requires explicit authorization through an
  installed provider. Honor Android permissions, private app data and
  MediaProjection consent. Keep WebView administrator cookies separate from
  Node credentials and the bridge scoped to its origin. [File preview protocol](protocol/file-preview-v1.md) · [Android console](docs/android-console.md)

## Persistence and compatibility

- PostgreSQL owns Codex thread state, every history row, ordering, metadata and
  hot bodies. Preserve raw upstream items, unknown fields, event format and
  Codex version. Append canonical events. Keep indexes, snapshots, Node caches,
  browser caches and platform-specific cwd filtering rebuildable. Native cwd
  filtering must preserve the complete central list and canonical records.
  The cold-history decision of 2026-11-14 allows eligible bodies of conversations
  idle for 30 days to move to immutable, hash-addressed storage. Canonical reads
  hydrate the exact bytes or fail explicitly. Schema 66 also permits content-addressed
  media in active records and opaque Antigravity chunks under the same read guarantee.
  [Media storage](docs/media-storage.md) · [ThreadStore v2](protocol/thread-store-v2.md) · [Cold history](docs/cold-history.md)
- Use v2 fine-grained commits and keep v1 snapshot compatibility. Check the
  expected version and operation UUID. Rebase non-conflicting changes and
  return conflicts for incompatible ones. Replacements advance the generation.
  Keep reads within one generation. Retry persistence with the same UUID **and
  body**. Finish writes already started on cancellation, stop model sampling on
  permanent storage failure, and fail the correct turn on panic. Never replay
  tool side effects to repair a lost response. [Runtime reliability](docs/runtime-reliability.md)
- Persist each Codex subagent as an independent thread with parent ID, source
  kind, identity, generation and history. Cross-node resume reconstructs the tree.
  Account handoff atomically moves the root's entire current-generation subagent
  tree, including archived and closed descendants. Ordinary forks and unrelated
  conversations stay independent. Drain the selected tree before acquiring storage
  locks. Require explicit unload/flush acknowledgement and hold thread gates
  through the binding commit. Use account protocol 2 for handoff and retain
  protocol 1 readers. Automatic input recovery preserves native owners, active
  siblings, completed tools and canonical history.
  [Account handoff](docs/codex-accounts-design.md) · [Input recovery](docs/runtime-reliability.md#encrypted-input-failures)
- Managed Claude Code uses native local transcripts with best-effort SessionStore
  mirroring. Persist acknowledged raw entries, report incomplete mirrors and
  retain native resume semantics. Keep Claude sessions separate from Codex
  ThreadStore. The Go worker launches the pinned native CLI with `stream-json`.
  Ordered event batches persist complete events and relay ephemeral
  deltas over SSE. Share the Web conversation page and device tools. Account
  switches stay within the engine, and each engine has its own cost namespace.
  [Claude integration](docs/claude-code-integration.md) · [Session protocol](protocol/claude-sessions-v1.md)
- Keep old events replayable. Version protocols and ship compatible readers
  before changing emitted formats. Append ordered, transactional, checksum-verified
  migrations. Released migration SQL is immutable. Each migration must preserve
  the previous Server's SQL contract for rollback. Split expansion and destructive
  cleanup across releases. Consider the rebuild path for every persistent field.
- Desktop/CLI discovery is read-only. Imports need an explicit administrator action.
  Preserve every source record and fork provenance. Publish atomically, including
  on cancellation, and reject divergent history. Stream imports and Web attachments
  in bounded chunks with progress and cancellation, without total byte/count caps.
  The rollout's storage machine can differ from the execution Node required by its
  cwd. [Import and attachment protocol](protocol/codex-session-import-v1.md)

## Where to work

| Change | Implementation and required reading |
| --- | --- |
| Server, storage and broker | `node/internal/miraserver/`. Read the [storage design](docs/thread-storage-redesign.md) for writes and rebuilds, and [read streaming](docs/thread-store-read-streaming.md) for canonical reads. |
| Codex, accounts and CLI | `node/cmd/mira/`, `node/internal/`, `patches/codex/`. Read [managed Codex runtime](docs/managed-codex-runtime.md) for App Server defaults, injected instructions, package pins and SQLite isolation. Read [local launchers](docs/local-account-launchers.md) for account selection, egress and offline behavior. |
| Device tools and transport | Shared Go code and build-tagged platform adapters live directly under `node/internal/` in one module. WSL uses the Linux build. Read the [tool protocol](protocol/agent-tools-v1.md) and [HTTPS fallback](protocol/https-transport-v1.md). Retry only identical frames in the same live session. |
| SSH, SCP and SFTP | `node/openssh/` is the sole backend. These are CLI commands. Read the [SSH protocol](protocol/ssh-v1.md) for caller/host verification, same-identity execution, bounded binary streams, worker revocation and relay limits, and the [component README](node/openssh/README.md) for native builds and tests. |
| Android | Java under `node/android/src/main/` owns Framework permissions, services and process lifecycle. Go owns the common protocol. Keep a single Gradle application and APK. Read the [Android README](node/android/README.md) and [WebView and notifications](docs/android-console.md). |
| Bots | See [Bots, automations and the decision inbox](docs/bots.md) for the shared Web and CLI contract, scheduling, quiet runs and recovery. |
| Web console | Edit `server/public/` and sync `node/internal/webassets/web/`. Read [Web console design](docs/web-console-design.md) for shell, submission, transcript and browser regression rules. It links the feature-specific guides. |
| File previews and public port sites | Read [file references and previews](docs/file-preview-design.md) and the [port site protocol](protocol/port-sites-v1.md). Static previews use transient grants. Port sites route by Host to approved loopback ports, persist in PostgreSQL and leave visitor authentication to the upstream app. |

## Development rules

- Preserve user changes and avoid unrelated rewrites. A new Node capability
  needs protocol validation, a bounded implementation, a tool schema update and
  an end-to-end test. Keep shared registration, heartbeat, file/process and
  output lifecycle logic in Go. Use `MIRA_NODE_*` for new configuration. Retain
  `NODE_AGENT_*` and `ANDROID_NATIVE_*` aliases for existing installations.
- Storage changes must test v1 compatibility, v2 commits, App Server resume and
  subagent persistence. Keep the Codex patch focused on the ThreadStore boundary.
  Test CLI, App Server resume and subagents before changing its upstream baseline.
- Common Node changes must pass native Go tests and cross-compile for Windows
  amd64 and Android arm64. Test Windows ConPTY on native Windows, including
  bounded output and UTF-8 decoding across chunks. The Windows service hosts the
  Supervisor, background workers run without consoles, and `--tray` is manual
  diagnostics only. Bound and rotate diagnostic logs and exclude conversations.
- For Android changes, build the debug APK when an SDK is available. Deployable
  APKs use `node/build-android.sh` with the pinned NDK and cgo/system DNS.
  Pure-Go cross-compilation checks compilation only. Real-device enrollment and
  domain WSS checks are recommended when a device is available. Releases require
  automated checks, native builds, installer acceptance and signed APK validation.
  Preserve the production signing identity. [Device acceptance](tests/ANDROID_ACCEPTANCE.md)
- `VERSION` is the unified Mira release SemVer. Keep its mirrors, Android version
  metadata and release build metadata consistent. Codex and wire protocol versions
  are independent. Production ships a unified release or its matching container.
  Plain Go builds are development checks. For release changes, build native
  bundles with `node/openssh/build.sh`, then run `scripts/build-release.sh dist`
  and `node tests/installers_e2e.mjs`. Exercise linked images with
  `node/openssh/tests/e2e.mjs`. Mira roles are explicit subcommands. Only private
  OpenSSH role aliases select behavior by executable name. Preserve system SSH
  services and configuration.
- [Server/Web CI](.github/workflows/ci.yml) covers Go, PostgreSQL, auth, APIs and
  Node channels. [Release-image CI](.github/workflows/node-ci.yml) covers program,
  installer and transport changes, cross-builds and linked-image E2E. Signed APK
  acceptance runs for `node/**` changes or manually. Only owner pushes/dispatches
  may reach self-hosted Codex build runners. Never add pull-request triggers to
  workflows using those labels. Warm trusted main caches keyed by toolchain,
  sources and flags, and freshly link, version and verify final packages.
  [Runner and cache rules](docs/codex-build-runners.md)

Run the baseline checks from the repository root.

```bash
node scripts/check-version.mjs
diff -qr --exclude vendor server/public node/internal/webassets/web
(cd node && go test ./...)
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go -C node build ./cmd/mira
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go -C node build ./cmd/mira
for file in tests/*.mjs; do node --check "$file"; done
python3 -m compileall -q tests
docker compose -f compose.yaml config --quiet
MIRA_VERSION="$(cat VERSION)" DATABASE_URL=postgresql://mira:test@postgres.example/mira \
MIRA_CODEX_STORE_ENDPOINT=https://mira.example.test \
docker compose -f compose.homeserver.yaml config --quiet
```

## Installation and update ownership

- Bootstrap scripts perform first install only. The old local Supervisor owns
  `mira update` end to end for one state directory. Verify checksums, retain old
  binaries, identity and configuration, stop old workers before starting candidates,
  and restore the old workers if candidate health checks fail. A short outage is expected.
  When updating your own connection, warn the user and verify version and health
  after reconnecting. Manual transfers go only to a new immutable
  `versions/<version>/`, then through `mira update --version <version>`. Never
  overwrite `current/mira`, kill workers ahead of the transaction or depend on
  the initiating SSH/WebSocket session. [Installation and rollback](INSTALL.md)
- Linux selects usable systemd/procd or falls back to the builtin Supervisor.
  Builtin holds its lifetime lock across exec and needs an external start after
  Supervisor death or container restart. OpenWrt/FriendlyWrt procd is for
  Mira-owned system Node installs, with `/etc/init.d/mira` pointing to
  `current/mira supervisor`. Preserve unrelated services.
- Keep Nix and Mira service ownership exclusive per state directory. The installer
  may generate a reviewable module but cannot modify external repositories.
  For requested Nix host configuration changes, edit the owning repository and
  deploy only through its existing `nixops deploy` workflow. This excludes direct
  `nixos-rebuild` and manual systemd overrides.
  Mira image updates stay with the Supervisor.
- For a first production cutover, explicitly stop and remove the legacy Server/Node
  units or Compose stack before enabling `mira.service`. Run only one Server writer
  against the database. Changes here do not authorize downstream deployment.

The 1.0 support contract covers one Supervisor state directory and a short
replacement outage. Fleet upgrades and boot recovery from an unstartable
Supervisor are outside that contract. The console serves one administrator.
Mira supports [scheduled scripts](docs/scheduled-scripts.md),
[scheduled wakes for existing conversations](docs/conversation-wakes.md) and
[Bot automations for new or recurring Agent tasks](docs/bots.md).
Fenced writer leases, a multi-version Codex compatibility matrix, scheduled
credential rotation, hardware-backed keys, distributed login limits,
backup/restore tooling, metrics and alerting remain open.
