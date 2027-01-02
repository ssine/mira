# Managed Codex runtime

## Broker and launchers

Codex and its App Server run natively on the selected execution Node. The Node
binds App Server to loopback. Treat configured account gateway ports as occupied even
when the account is idle. If the desired port is occupied, including through
Windows/WSL localhost forwarding, select a free, unreserved loopback port and
report the actual listener to Mira Server. Android reports App Server as unsupported.

- Apply `desiredAppServer.defaultCwd` only when `thread/start` omits `cwd`.
  Resume uses the persisted thread directory. Keep credentials out of desired state.
- On start and resume, default each omitted field independently to
  `approvalPolicy: never` and `sandbox: danger-full-access`. Honor explicit client
  values. `mira codex` passes the same defaults as early `-c` arguments so user
  arguments retain precedence. Execution still has the Node's OS identity.
- Supply the absolute local Mira CLI path and usage to managed threads, including
  subagents. SSH, SCP and SFTP use that CLI. When the Node has a
  `desiredAppServer.developerInstructionsFile`, read it through its bounded file
  capability, validate UTF-8 and merge it into Developer instructions on managed
  start, resume and fork. A read or validation failure stops the request.
  Tool-free ephemeral title threads skip the file. Managed Claude appends it to
  its system prompt on each turn.
- `mira codex`, `mira claude` and `mira agy` use the selected Node-local account's home,
  credentials and egress. Their loopback gateway leases last for the launcher's
  lifetime. Online launches fetch the same Server-rendered CLI block and instructions
  file with a bounded request. A file error warns and explicit user arguments take
  precedence. Offline launches and `--no-mira-instructions` skip injection.
  See [local account launchers](local-account-launchers.md) for account selection,
  the disposable local index and offline behavior.

When changing the broker's thread creation or steering path, preserve the
[Web submission and active-turn contract](web-console-design.md#submission-and-conversation-history).

## Distribution and preparation

Mira releases use `v<VERSION>` and the optional Codex runtime uses
`codex-v<upstream>-mira.<revision>`. Keep released runtime tags and assets
immutable and reserve GitHub's latest Mira release for Mira. Node archives and
containers install independently of Codex.

Keep `CODEX_VERSION`, `patches/codex/` and `node/internal/codex-runtime.json`
in agreement on the upstream baseline, Mira patch revision and patch SHA-256.
Ship the official entrypoint, code-mode host, exec server, sandbox helpers, `rg`, resources
and manifest together in one archive. Build and verify the companions as one
package. The fixed GitHub repository over HTTPS is the distribution trust anchor.
See the [Codex patch](../patches/codex/README.md) and [build runners](codex-build-runners.md).

On Linux and Windows amd64, `mira codex` and managed App Server can download the
pinned runtime on demand into
`<identity-directory>/runtimes/codex/<runtime-version>/<platform>/`. Honor an
absolute `MIRA_NODE_CODEX_CACHE` override. Preparation runs independently of Node
heartbeats and stops on cancellation or shutdown. Reuse verified caches offline
across Mira updates and retain older versions for rollback. Before copying an
old bundled runtime, verify every canonical file's size and SHA-256 against the
independent release manifest.

Honor explicit `CODEX_BINARY`, local `codexBinary` and desired `codexPath`
selections. Support ordinary official Codex installations and require the Node's
compatibility probe for remote ThreadStore execution. Online `mira codex` supplies
the Server endpoint, store ID and Node credential. Model authentication is separate.
Linux arm64 requires an explicit compatible build. Android neither downloads nor runs Codex.

## Local SQLite state

Managed compatible processes use a separate `sqlite_home` below the Node identity
directory. Key the pinned package by runtime version and an explicit binary by
its location, size and modification time. A Node pin change therefore leaves an
unchanged explicit binary's state available. On first start under a new key,
copy the newest older state for the same binary written after its modification time.

This SQLite data is derived upstream state. Keep it separate from Desktop's databases,
whose migration checksums can differ even with a change of source line endings.
Preserve `CODEX_HOME`, authentication and original rollouts. Honor explicit
`sqlite_home` arguments and `CODEX_SQLITE_HOME` overrides.

## ThreadStore transport with account egress

Managed App Servers and online account CLI sessions use the assigned account
gateway for a reserved HTTP origin, `threadstore.mira.invalid`. Its exact TCP
port 80 route terminates at a loopback HTTP handler in the gateway owner.
A random bearer is valid for the lifetime of the runtime's lease. The handler
accepts only that store's v2 head, history, commits, graph and staged uploads.
The owner supplies the upstream address, Node credential and account/runtime
headers and streams the original body and operation ID. Provider traffic keeps
its existing upstream and OS guard. A shared gateway serves concurrent runtimes
with independent leases. A local CLI borrows its lease from the resident Node
or owns the gateway when running standalone.
