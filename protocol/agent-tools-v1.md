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
Transfer timeouts apply per request, and caller cancellation stops subsequent
chunks. Managed-runtime instructions direct Agents to these adapters for large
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
