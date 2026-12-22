# Mira authentication protocol v1

Mira v1 has exactly two security identities: one human administrator and one long-lived identity per
approved device. Every process inside an approved device boundary (`mira-node`, `mira`, local Codex,
and a local Codex App Server) reuses that device's Node credential. `clientType` is audit metadata,
not an authorization boundary.

## Administrator

Create or reset the sole administrator on the Server host:

```bash
mira server admin set-password admin
```

The command reads a password from a hidden TTY, stdin, or `MIRA_ADMIN_PASSWORD_FILE`, hashes it with
Argon2id, and revokes existing sessions on reset. The running Server has no default password and does
not bootstrap one from its environment.

`POST /v1/admin/login` creates a random database-backed cookie session. By default production cookies use the
`__Host-` prefix with `Secure`, `HttpOnly`, `SameSite=Strict`, and `Path=/`. Browser mutations require
the per-session `X-Mira-CSRF` value returned by login/session refresh. Login failures are throttled.

[Dual HTTPS ingress](../docs/web-console-design.md#optional-dual-https-ingress) is opt-in.
It uses one `__Secure-mira_session_<cookieDomain>` cookie with the same flags and an explicit
`Domain` equal to the narrowest shared DNS suffix. Public suffixes, IPs, unrelated sites and
console hosts captured by preview suffixes are invalid. Both origins authenticate the same
database row and renew or clear the identical cookie scope. Duplicate session cookies fail
authentication. The prior host-only cookie is ignored in this mode.

Credentialed CORS covers `/healthz` and `/v1/` only on the two configured HTTPS origins.
Login and browser mutations require a matching Origin. The same allowlist applies to
administrator WebSockets and HTTPS frame writes. Node credentials and CSRF checks are unchanged.
The browser also sends the shared cookie to matching HTTPS subdomains regardless of port.
Mira strips the reserved cookie namespace before dispatching previews and port sites, and
filters upstream Set-Cookie responses. Any separate backend or proxy under that suffix can
receive the cookie directly and must be trusted.

Administrator sessions and their cookies last 30 days. Authorized HTTP requests renew both to
30 days from use, after permission and CSRF validation; logout only revokes the session and clears
its cookie. Renewal preserves the token and CSRF value across tabs. Unexpired older sessions renew
on their next request; expired or revoked sessions require a fresh login. Server restarts preserve
valid database sessions. Browser connection failures and HTTP 403 permission failures do not imply
an expired login; the console treats `401 authentication_required` as requiring login.

Only the administrator may list/decide enrollments, revoke/restore Nodes, and read security audit
events. It may also perform the operations available to trusted Nodes.

## Node credential and enrollment

Before the first request, a Node atomically writes a protected local identity file containing:

- a UUID credential ID;
- a random 256-bit secret in `mira_node_<credential-id>_<base64url-secret>` format;
- a stable display `nodeKey`;
- the canonical Server URL.

The Node sends `POST /v1/node-enrollments` with its descriptor, credential ID, and SHA-256 of the
decoded secret. The plaintext secret never reaches Server storage, logs, URLs, heartbeat data, or
desired state. The response contains an expiring enrollment ID and six-digit verification code.

The Node polls `GET /v1/node-enrollments/{id}` with its original token. Before approval that token is
recognized only as an unapproved identity and cannot register, heartbeat, or connect. An
administrator checks the code and calls one of the following endpoints.

```text
POST /v1/admin/enrollments/{id}/approve
POST /v1/admin/enrollments/{id}/reject
```

In the Android console the administrator can explicitly confirm the local phone
in a native dialog after login. The page matches the running worker's request ID,
six-digit code and Node key against a pending Android enrollment and rechecks
the local request immediately before approval. A changed request or login requires
a new confirmation. Approval still uses the administrator cookie and CSRF proof.
The Node credential cannot create a console session. No password, cookie or Node
secret passes through the WebMessage listener.

Approval creates (or re-enrolls) the stable Node record and binds the submitted credential hash. The
poll response then includes the Server-assigned `nodeId`; no activation request or Server-generated
secret is required.

Enrollment states are `pending`, `approved`, `rejected`, and `expired`. Approval and online state are
separate: an approved Node is online only while its reverse channel and fresh heartbeat are present.

Node authentication reads the current credential hash, revocation and approval status on every
request. Successful checks do not update the legacy `last_used_at` or `last_authenticated_at`
columns; those unused timestamps are retained only for schema rollback compatibility. Heartbeats
continue to maintain Node liveness, and authorization results are not cached.

## Trusted-device permissions

Every approved Node may list and inspect approved Nodes, invoke their advertised capabilities, use
the PostgreSQL ThreadStore, manage desired App Server state, and connect to an App Server proxy. It
may register, heartbeat, or establish a reverse WebSocket only for the `nodeId` bound to its own
credential. A Node cannot call administrator routes.

There is intentionally no v1 Node ACL, CLI sub-credential, global ThreadStore token, task ticket,
OAuth, mTLS, or multi-user policy. Target-side OS permissions, optional allowed-root narrowing, symlink resolution, output/file limits,
Android permissions, and OS privileges remain mandatory and can only narrow access.

Revocation marks the Node and every credential revoked, closes its reverse channel, closes proxies
where it is caller or target, preserves threads/audit history, and returns HTTP 403 for subsequent
requests. Re-enrollment generates a new credential. `POST /v1/admin/nodes/{id}/restore` only accepts
a fresh pending enrollment ID, so restoration also rotates the credential.

## WebSocket authentication

Non-browser clients authenticate in WebSocket subprotocols:

```text
mira-node-v1    or mira-client-v1
auth.<base64url-encoded-full-node-token>
```

The durable token is never accepted in a query parameter. The administrator website uses its cookie
session. The reverse route enforces that the URL Node ID equals the credential's Node ID.

When Mira brokers a Codex App Server, dynamic tool audit identity is the Node running that App
Server, while `targetNodeId` is the tool argument. Parent/subagent thread metadata may be attached to
the same audit event.

## Identity file

Defaults are `~/.config/mira/identity.json` on Linux/WSL,
`%LOCALAPPDATA%\\Mira\\identity.json` on Windows, APK-private no-backup storage on Android, and a
deployment-selected path such as `/var/lib/mira/identity.json` for system services.
`MIRA_IDENTITY_FILE` overrides the path. User files are atomically replaced with mode `0600`.

## Status codes

| Status | Meaning |
| ---: | --- |
| 401 | Missing, malformed, or secret-mismatched credential |
| 403 | Unapproved/revoked Node, wrong actor type, route identity mismatch, or CSRF failure |
| 404 | Node, enrollment, or resource does not exist |
| 409 | Enrollment/state conflict or unavailable advertised capability |
| 503 | Target Node reverse channel is offline |
| 504 | Capability or client operation timed out |

Security audit rows are append-only. Metadata records action, actor/client type, target, request,
thread, outcome, and bounded non-secret context; it excludes tokens, file contents, environment
values, screenshots, and command output.
