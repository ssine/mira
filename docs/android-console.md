# Android console and completion notifications

On first launch enter the HTTPS origin of the Mira Server and sign in to its
administrator console in Android System WebView. The app has its own persistent
cookie store. Signing in does not start a Node.

- **连接并进入** in the native dialog starts the local Node. Check the Server,
  device key, permissions and automatic startup preference first. Ordinary app
  permissions are the default. ADB Shell requires separate Android pairing.
  Opting into completion notifications requests permission after the Node connects.
- **仅使用控制台** remembers that choice and leaves the Node stopped. To connect
  later, open **Mira → 账号与本机 → 连接本机**. Other pages have a settings icon.
- **节点与系统权限** opens native settings, available offline. Stopping the Node
  leaves the Web session intact. Logging out disables local notifications and
  leaves a running Node alone. To revoke trust use **管理已接入设备**.
- Existing installations retain their Node identity, explicit mode, startup
  preference and manual stop state. With an older Server or APK, use native
  settings to start the Node and verify the six-digit code in the console.
  Connection errors expose retry and settings even when the page cannot load.

## Process lifetime

The WebView console and file preview run together in the private `:console`
process and use the existing WebView profile. The default process owns the
foreground service, Node child, native settings, permissions and notification
state. A non-exported provider checks the caller UID and configured Server on
device operations. Returning to the console can resume automatic startup and
never restarts a healthy worker. Changing the Server invalidates saved page history.

Reclaiming the WebView process alone leaves the Node running. The two processes
share the application UID. Android or OEM policy can still terminate the service
or the entire app. Process separation does not raise the OS priority of the Node.

The Android reading surface extends beneath the transparent status bar with a
light, theme-aware fade confined to the system status bar. The navigation row and
conversation text below the status bar remain unobscured. Native window insets keep controls below system icons and keep
the composer clear of navigation gestures, cutouts and the keyboard, including
after folding or rotating. Light/dark appearance also updates system bar icons.
Reduced-transparency and forced-color preferences use a solid top surface.

The online Web assets come from that Server. Compatible frontend changes arrive
with Server updates; changes to Android integration require an APK update. There is
no local conversation database, embedded model runtime, or offline conversation mode.

## Native notifications

Use **开启完成通知** inside the app after connecting this phone. Android must allow the app's
notification permission and **对话完成** channel. Allow background activity and
startup in the phone's system settings if its firmware restricts Mira. The existing
foreground Node maintains the outbound connection even when WebView is closed.
No Firebase/Google push registration is involved. Force-stop, OEM process killing,
Doze and lack of network can delay delivery; this is not a platform push wakeup service.

A successful root Codex turn creates a PostgreSQL delivery in the same transaction
as the completion history. Imports, replacement histories, failures, cancellation
and subagent completions do not notify. Notifications contain the conversation title
and an ID, never the final answer. Native and browser opt-ins are independent.

The Server sends `notification.deliver` on the existing authenticated Node channel.
It contains a request ID and bounded params: delivery UUID, thread UUID, title and
expiry (Unix milliseconds). This is an internal Server event, not a device capability
or an Agent dynamic tool. The receiving Node passes the configured Server URL and
payload to its protected Android bridge. Android validates scope, consent, permission
and expiry; it posts an explicit Activity notification and replies with the ordinary
correlated `response` frame, `ok: true`, `result: {accepted: true}`. Only the targeted
Node can acknowledge it. Older Nodes ignore this extension; existing control traffic
and protocol version 1 are unchanged.

Pending completions expire after 24 hours and retry after 30 seconds without holding SQL
locks during delivery. At most 128 unfinished events per device are retained; excess
oldest events are marked finished. IDs remain stable across retry/restart. Android
keeps up to 512 recent delivery IDs until expiry and reuses the same system notification
tag if interrupted between posting and saving its acknowledgement. This bounds local
state and prevents ordinary retries from alerting twice; Android notification display
and the local dedup write cannot be one atomic transaction.

Administrator session expiry/logout, device revocation and disabling the subscription
stop future delivery and remove pending entries. Explicit app logout also disables
local delivery and clears completion notifications. The generic foreground-service
notification is separate. A newly logged-in session does not inherit the preceding
session's queue.

Notification clicks explicitly open Mira's own Activity, including cold launch.
Warm navigation uses the shared frontend handler to save text/attachment drafts.
If an editor operation or modal is busy, a visible prompt waits for the user to retry.
The first version opens notifications only for the Node's configured Server; switching
that Server does not reuse another Server's cookies, opt-in or queued navigation.

### Dismissal after reading on another device

When a Mira console [acknowledges a reply](web-read-state.md), the Server skips
any unsent Android notification for that reply. It also asks subscribed phones
to remove the matching notification, even with the WebView closed. The Node
must be connected. An offline phone catches up on retry. Reading an earlier
reply leaves later unread replies, system alerts and the service notification
alone. Swiping away a notification does not mark the conversation read.

Schema 62 records the last visible assistant item for each completed turn in
the same store, thread and generation. A reply can be read before its completion
marker arrives. If no qualifying reply is found within the last 32 candidates
of the turn, the marker's own sequence is used. The worker compares this
boundary with the shared read position on each delivery or dismissal attempt.

Updated APKs acknowledge a posted or deduplicated completion with
`{accepted: true, dismissible: true}`. The Server drops the title and keeps
the delivery ID and matching metadata for up to 30 days from creation while
the subscription remains valid. After a read it sends `notification.deliver`
with just `{kind: "dismiss", deliveryId}` and retries every 30 seconds until
acknowledged or expired. A lost posting acknowledgement can also trigger a
dismissal during the original 24-hour delivery window. Android cancels the
exact `completion:<deliveryId>` tag and remembers the ID against late retries.
An already absent notification is a successful dismissal.

This requires both the Server and APK updates for posted notifications.
Older APKs omit the acknowledgement flag and reject dismissals without a
thread ID. Existing rows without a read position remain on the previous
delivery path. Browser Web Push is independent.

## System alerts (`mira notify`)

Any trusted local client can raise a system alert through the same queue:

```bash
mira notify --title "iOA 代理故障" --body "心跳 5 分钟未更新" --level critical --url https://portal.example/work/?tab=status
```

`POST /v1/notifications/alerts` (CLI/Node credential, schema 51) queues one delivery per Android
device whose administrator enabled native notifications — the same opt-in as completion notifications,
so logout, session expiry or device revocation stop alerts too. With no such device the request fails
with `409 no_notification_device` instead of silently dropping the alert. Title is 1–120 characters,
body up to 1000, `url` must be `https` without credentials, and the three together stay under 3000
bytes so the Node's 4 KiB control limit is never hit. Alerts expire after 12 hours and reuse the
30-second retry, 128-pending bound and 512-ID dedup of completion delivery.

The `notification.deliver` params gain `kind: "alert"` with `title`, `body`, `level` and `url`, and no
`threadId`; the Server skips thread validation for them. Android posts them on three channels —
`系统故障` (critical, high importance), `系统提醒` (warning, default) and `系统消息` (info, low) — so
their sound can be adjusted per level. Turning a channel off suppresses delivery.
Tapping opens Mira for an empty link or a link on the configured Server origin.
External HTTPS links use Android's `ACTION_VIEW`. The Activity revalidates the
configured Server and origin on launch and on a new Intent. An open console
receives `mira:native-link` and acknowledges navigation. A busy editor can defer it.
APKs predating alert support reject alert payloads. The Server keeps retrying
until the alert expires, so update the APK with the Server.
After a rollback to a pre-51 Server, queued alerts are finished without delivery.

Posted and deduplicated alerts acknowledge `dismissible: true`. The Server sends
`{kind: "dismiss", deliveryId, targetKind: "alert"}` to cancel only the
`alert:<deliveryId>` tag. Omitting `targetKind` still selects the completion tag.
An older APK that cancels only completions may leave the alert visible.
Bot decisions use the warning channel and a generic prompt. Answering, withdrawing,
superseding or closing the Item requests dismissal on subscribed devices. Reading
the card leaves the question open. See [Mira Bots](bots.md).

## WebView boundary

Only the exact configured HTTPS origin's main frame receives an AndroidX WebKit
WebMessage listener. The bridge exposes notification context/permission/consent,
navigation acknowledgement, system-bar appearance/insets, native settings and
confirmation dialogs, local enrollment progress and user-selected streamed downloads.
Only a native confirmation opens a one-minute window for the current page to read
the local request ID and verification code. The Web session checks the exact
[local request](../protocol/auth-v1.md#node-credential-and-enrollment) and sends
the existing administrator approval once. It waits for the live Node connection
before reporting success. The listener does not expose
Node tokens, passwords, arbitrary files/processes or the Go loopback bridge. External
links go to another app without the listener; untrusted navigation and mixed content
are blocked. Release WebView debugging is disabled. TLS errors are never bypassed.

Uploads use Android's document picker. HTTPS downloads remain same-origin across
redirects. Blob downloads stream acknowledged 48 KiB chunks to a user-selected document;
there is no total-size limit or whole-file JavaScript/native bridge buffer. Downloads
show progress and allow cancellation. Leaving/destroying the Activity can cancel an
in-progress download. Ordinary Web/PWA behavior continues to use Web Push.
