# Agent device tools v1

The engine-independent tool catalog and invocation API reuse Mira's existing
CapabilityService. These are HTTP JSON endpoints, not an MCP transport. A runtime
adapter exposes the catalog through its own tool protocol, such as Claude's MCP.

Authentication is the existing approved Node Bearer userential or administrator
cookie. Every browser POST requires `X-Mira-CSRF`. No new identity or userential
is introduced. Revocation, allowed roots, operation bounds, execution-context
selection, output cursors and capability audit behavior remain unchanged.

## Catalog

`GET /v1/agent-tools` returns:

```json
{
  "namespace": "home_nodes",
  "description": "Inspect and operate trusted computers connected to the home control server.",
  "tools": [
    {
      "name": "status",
      "description": "List connected nodes or refresh detailed status for one node.",
      "inputSchema": {
        "type": "object",
        "properties": {
          "action": {"type": "string", "enum": ["list", "get"]},
          "nodeId": {"type": "string"}
        },
        "required": ["action"],
        "additionalProperties": false
      }
    }
  ]
}
```

The example abbreviates the full catalog and property descriptions. The shared
catalog in `node/internal/agenttools/tools.json` contains `status`, `file`,
`process`, `pty` and `screen`. Runtime adapters pass through complete input
schemas, including bounds and Windows execution-context options. SSH/SCP/SFTP
remain ordinary CLI commands and are not additional tools.

## Invocation

`POST /v1/agent-tools/call` accepts the same arguments as the Codex compatibility
endpoint. Optional `timeoutMs`, `X-Request-Id` and `X-Mira-Thread-Id` use the
existing capability timeout and audit semantics.

```json
{"tool":"status","arguments":{"action":"list"}}
```

A successful response uses MCP-compatible text/image content:

```json
{"content":[{"type":"text","text":"{\"nodes\":[]}"}],"isError":false}
```

Screenshot responses contain metadata text plus a separate
`{"type":"image","data":"<base64>","mimeType":"image/png"}` block. Other
results are serialized as text without interpreting unknown fields. Screenshots
must remain typed images when forwarded to a model.

Errors use Mira's normal non-2xx `{error, code}` envelope. Runtime adapters may
translate them into tool errors. **Do not automatically retry calls:** losing a
response does not prove that its side effects did not occur.

## Codex compatibility

`GET /v1/dynamic-tools` retains its `dynamicTools` namespace/function wrapper.
`POST /v1/dynamic-tools/call` retains its raw `{result: ...}` response. The App
Server broker still emits Codex `inputText` and data-URL `inputImage` items.
All these paths share the same definitions and capability dispatch; Codex's
WebSocket, thread store, account routes and session lifecycle are unchanged.

Read-only ZIP fields, directory pagination and the binary Web preview data plane
are specified in [file-preview-v1](file-preview-v1.md). Binary payloads are not
Agent tool results or JSON control-message bodies.

File capability calls remain bounded to 4 MiB per read/write. The local
`mira file write --input/--stdin` and `mira file read --output` adapters stream
complete files through sequential calls without a total byte ceiling. Uploads
use offset-checked append after the first chunk and require the existing
`fileChunkedWrite` advertisement for multi-chunk inputs; they never retry lost
write responses. Downloads publish their local output only after all chunks
succeed. Explicit CLI read lengths select a total byte range across chunks.
Legacy transfer timeouts apply per request. Negotiated binary transfers use
progress deadlines. Caller cancellation stops subsequent chunks. Managed-runtime instructions direct Agents to these adapters for large
files instead of exposing chunk management to the user.

## Android service interface mode

The service interface is carried by Android's ADB Shell provider. Only local app settings
select `privilegeMode: "shell"`. This adds no caller-selectable
execution context or ADB endpoint. The Android Node reports its own app UID in `native.uid`,
the worker's target UID in `androidShell.targetUid` and availability in `androidShell.state`.
The capability advertisement includes `screenBackend: "adb-shell"` and `androidShellState`.

When ready, the worker handles `file`, preview streams, managed `process` and system
`screen` operations. File and managed process execution metadata report
`executionContext: "shell"` and `osIdentity: "uid:2000"`. The same roots, limits and
validation apply. Unicode, control characters and literal `%s` text continue through
the app's granted accessibility service. SSH, SCP and SFTP retain the app UID.

Wireless debugging is used for local startup. The Node and worker share one authenticated
loopback connection across Server reconnects. Worker loss invalidates managed process IDs.
Calls requiring the worker fail while unavailable. Never retry an interrupted operation
automatically or silently substitute an app-UID process. See the [Android guide](../node/android/README.md#service-interface-on-android-11-and-later).

`privilegeMode: "rootd"` is the public Service Mode variant. It uses the same shell provider only
as a maintenance-session bootstrap path. The
app-UID Node writes a one-time bootstrap, the shell worker runs the Mira
`android-rootd-launch` role, and rootd starts a separate UID 0
`android-root-worker`. The worker proves a one-time loopback secret and serves the same
bounded `file`, preview, managed `process` and system `screen` handler. It has no Node
identity and never connects to the Server. Capability status reports
`rootdWorkerState`, `screenBackend: "root-worker"` and `osIdentity: "uid:0"` for
operations routed to it. The main Node and SSH remain at the app UID.

## Windows execution context

For `file` and managed `process/start`, a LocalSystem Node defaults to the
active interactive `user`. Use LocalSystem only for explicit `system` requests.
A user-run Node cannot synthesize LocalSystem. Prefer the active console
session, require `userSessionId` when the choice is ambiguous and fail a
user-context request when nobody is logged in.

Acquire the selected WTS token for one operation or process start, use its
profile environment and report the resolved identity and session. Never
persist tokens or accept a username/password. For captured background
processes, duplicate the token into the Node process session before inheriting
bounded stdio handles. Report the originating interactive session ID. File
roots apply in both contexts.

SSH, PTY, App Server, Supervisor and Node worker identities are independent of
this selection. The administrator-only `reveal` action can show an authorized
path in the interactive desktop file manager. [File preview protocol](file-preview-v1.md)

## File transfer and control health

A capable Node sends a fresh random `sessionId` and `fileTransferV1: true` in
its control hello. The resolver returns top-level `fileTransferV1` only for a
Server and current control connection supporting that transport. Legacy clients
keep the JSON API. The Server also isolates JSON file reads and writes on the
target leg when negotiated. An older target continues to use control RPC.
Negotiation happens before the first write. Never fall back after submission.

The native CLI opens one `mira-file-transfer-v1` connection to
`/v1/nodes/<id>/file-transfer` as an approved Node, using the existing WebSocket
subprotocol or HTTPS transport authentication. A transfer holds one of four
slots per target and 32 globally, also counted against the preview stream
budget. After validation of the first operation the Server sends only
`file.transfer` and a transient session ID over the control channel. The
target connects outbound to `/v1/file-streams/<sessionId>` with the same
transfer protocol. The approved target identity, exact control socket and
one-time stream reservation must all match. Preview sockets remain read-only
and use their own protocol. Queued commands and checks take precedence over
file session signals.

Each operation starts with a JSON text message carrying `params`, `timeoutMs`
and optional `size`. The result has `result` and optional `size` or an error.
Metadata is bounded to 256 KiB. A nonzero size declares exactly that many
binary bytes, up to 4 MiB, in 64 KiB messages with a final short remainder.
Only write requests and read results carry data. Every operation goes through
the existing file authorization, validation, execution identity and audit
path. The Server buffers at most one operation per transfer in each direction.
The Node finishes receiving the operation before writing. A dropped reply is
ambiguous. Only a matching write result advances the confirmed offset.

Each hop renews the inactivity deadline per completed frame or batch. While
waiting for the result, strictly increasing `progress` records can extend it
only as the transfer advances. These records never acknowledge a disk write.
A stalled operation, caller cancellation, disconnect, revocation or control
replacement closes the stream. Between operations an idle stream expires
after two minutes. No file bytes, paths or command output enter diagnostics.

The Node includes `controlSession` on existing HTTP heartbeats. A missing or
mismatched link returns `reconnectControl` to that caller only. The Server
sends a correlated `control.ping` on the control link roughly every six seconds
at the default heartbeat interval, sooner on a reported network change.
The Node echoes the request ID in `control.pong`. A missing reply after eight
seconds or a failed write retires that exact socket, fails waiting requests
and triggers reconnect. Cleanup completes before publishing a replacement.
Older peers omit these fields. Node detail includes transient `controlHealth`
with online, degraded, reconnecting or offline state, last read/write times,
check RTT, write queue delay, reconnection statistics and bounded per-transfer
counters. The existing online/offline filter still works.
