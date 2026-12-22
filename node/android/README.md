# Mira Node for Android

Users should install the signed APK from [GitHub Releases](https://github.com/ssine/mira/releases/latest).
The app displays its unified Mira version and provides **检查更新**. Android confirms
installation and verifies the existing signing identity; official upgrades retain app data and Node
credentials. Migrating from a debug-signed APK requires a one-time reinstall and enrollment.
See [INSTALL.md](../../INSTALL.md) for the complete installation and update flow.

The APK also opens the Server console and supports native completion notifications without Google push. See [Android console](../../docs/android-console.md) for setup, authentication, notification delivery and background limits.

The Android distribution of Mira Node is one deployable APK with two internal components:

- `src/main/` is the Android application source in this single Gradle project. It owns the Activity, foreground service,
  AccessibilityService, MediaProjection permission flow, boot receiver, configuration UI and
  native process lifecycle.
- `../internal/` is the shared Go data plane also used by Windows, WSL and Linux. It owns the
  Mira control protocol, reverse WebSocket, heartbeat, status, file and process capability dispatch.

The root `build-android.sh` cross-compiles the same `mira-node` command as an Android ARM64
executable. The application packages it as a native asset and starts it as a child process. This
separation is intentional: the same executable can run under the application UID or under a root
UID granted by KernelSU, Magisk or APatch.

In **普通应用** mode, Android framework operations flow through a token-protected loopback bridge:

```text
Mira Control Server
        |
        | WebSocket
        v
Mira Node data plane (app UID)
        |
        | 127.0.0.1 + per-launch token
        v
Java app layer
        |
        +-- AccessibilityService
        +-- MediaProjection
```

In root mode, the Java service launches the same Go executable through `su`. File, process and
system screen operations then execute directly under the granted root identity. Rootd mode keeps
the main Go Node at the app identity and starts a separate UID 0 capability worker through a
local maintenance service. All modes retain the token-protected app bridge for Android APIs and
Unicode text input.

`screen text` sets the focused editable field through accessibility in app mode and for
Unicode, control characters or literal `%s` in root and ADB Shell modes. Enable Mira's **Mira Node**
accessibility service for those text requests. This sets the field's whole value.
Printable ASCII in root and ADB Shell modes uses system key input at the current cursor.
Missing grants, a missing focused editable field and rejected text actions return an error.
Mira cannot repair Android's `/system/bin/input text` implementation when invoked as a raw process.

Battery status uses the app-accessible battery broadcast, and foreground package status uses
the granted accessibility service. Unavailable fields are omitted and reported under
`telemetryErrors`. Storage telemetry reports the volume containing app data rather than the
read-only `/` system image. These telemetry paths do not require root.

Android sends a heartbeat at the configured interval (normally three seconds). The Server
keeps the previous complete snapshot between samples. With stable state, the Node samples
every 15 seconds while interactive and every 60 seconds while non-interactive. The next
heartbeat refreshes the snapshot after a screen, permission, default-network or worker
state change. A fresh control connection starts with a full sample. Failed uploads do
not advance the sampling schedule.

The HTTP heartbeat carries the live control session ID. On a default-network
change it requests an early round-trip check over that same control connection.
An expired session or repeated failed heartbeats trigger reconnect with bounded
backoff. Reconnection keeps the local capability worker. Binary file transfers
open separate, temporary outbound connections and retain the configured file
execution identity. See the [transfer protocol](../../protocol/agent-tools-v1.md#file-transfer-and-control-health).

Boot properties are cached in the Node process. When the default-network callback is
available, background interface listings are reused for up to five minutes and invalidated
by network changes. An explicit device status request always reads live network, process
and permission data. Sampling does not alter the control channel or worker checks.

The file browser starts at `/` in every mode. Each identity is subject to Android permissions
and SELinux. Shell generally cannot access app-private files, including Mira's own data.

The APK does not need a shared Server token. Before its first request the embedded Node creates and
persists its own credential, submits only the credential hash with an enrollment request, and
reports the six-digit verification code in the app status. After an administrator approves the
request, the same credential becomes usable and the returned Node ID is atomically added to the
identity in the application's no-backup directory. **高级设置 → 重置节点身份** requires confirmation before deleting it.
The Server-side Node record remains revoked or historical until the administrator manages it.

## Device settings

On first launch, enter the HTTPS Server address and log in once in the app.
Review the native **将这台手机接入 Mira？** dialog to connect this phone or
choose **仅使用控制台**. Use **Mira → 账号与本机** to connect later, check
the current account and device, or manage notifications. **节点与系统权限**
opens the offline native settings screen. Manual setup via **配置服务器**
and code verification is still available.

Only the private `:console` process loads the WebView profile. The default
process owns Node and notification preferences and live service state.
Use `ConsoleStateProvider` for access from the console. Keep WebView and
preview code out of the service process.

**运行模式** offers **普通应用** (the default), **ADB Shell** (Android 11+) and **系统 Root**
(requires explicit su authorization). Legacy Auto settings migrate to the app UID without an su
check. Explicit choices, enrollment and automatic startup preferences are retained. Changing the
mode of a running Node requires confirmation and interrupts active jobs. Changing the startup
preference alone leaves the running worker intact.

The top of the screen reflects the live connection and execution identity. App-only grants are
under **应用权限**. **运行诊断** contains technical details and **高级设置** keeps identity reset
separate from routine operations.

## Service interface on Android 11 and later

The service interface uses Android's ADB Shell provider as a local maintenance endpoint.
It grants every trusted Mira Node the ability to use the phone's UID 2000 service identity.
Select it only on a trusted installation. ADB Shell is a complete standalone mode.
Mira includes a Go ADB client. Pairing needs no computer, Shizuku or separate ADB app.
The isolated debug APK and the signed release have separate app data. Pair the release
once even if you already paired the debug package. Updates of the same app retain its key.

1. Select **运行模式 → ADB Shell**. If stopped, tap **启动节点**.
   Complete normal Mira enrollment if required. The Mira Server verification code is separate from the Android pairing code.
2. On a trusted Wi-Fi network, open Android **Developer options → Wireless debugging**.
   Enable it and choose **Pair device with pairing code**. Keep the dialog visible in split screen.
3. In Mira tap **配对本机**. Enter the port in that dialog and its six-digit code.
   Mira keeps the code in memory for one pairing attempt. The reusable key stays in app-private
   no-backup storage. Android lists the paired client as `Mira@Android`.
4. Mira discovers the local connection port with Android NSD. If discovery fails, tap
   **手动输入连接端口** and use the port next to the IP address on the main Wireless
   debugging page. It differs from the pairing port and can change on each activation.
5. Wait for **已配对 · Shell 已就绪**. You can now switch off Wireless debugging. The worker
   stays connected to the app over loopback. **停止节点** in Mira or saving a different mode
   ends the worker. To remove future access, also forget the paired client in Android settings.

Wireless debugging starts a second copy of the APK's native executable as Android shell.
The app-UID Go Node owns the Server connection and credentials. It checks a one-time launch
proof via a Binder call from UID 2000 before using the local worker connection. ADB carries
no file operations, managed jobs or screen traffic after launch. SSH, SCP and SFTP retain
the Node's app identity. System screenshots, hierarchy and gestures in shell mode do not
need a MediaProjection session or Mira accessibility grant. Android can still restrict
secure windows, input or UI automation on a particular device.

Switching networks can interrupt the Server connection. A surviving worker keeps its jobs
through reconnects. A reboot, app restart, OS cleanup or some vendor debugging policies can
end the worker. Re-enable Wireless debugging to start another one. Pair again only if the
key was forgotten or expired. Mira never changes Android's debugging setting itself.
While the worker is unavailable, shell operations fail without replay or an automatic
change to app privileges. **普通应用** remains available as an explicit choice.

### Service mode

Service mode keeps the split-identity boundary. The app-UID Node owns the Server connection,
credentials and control-plane state. It starts the existing ADB Shell provider only to reach the
shell-domain rootd socket. That shell provider launches the same immutable Mira native image with
the `android-rootd-launch` role; rootd then starts `android-root-worker` as UID 0.

The launcher sends a one-time bootstrap over rootd's pipe. The root worker connects back to a
loopback HTTP/2 listener and proves the one-time secret before serving the existing bounded
file/process/screen handler. It never reads the Node config, enrolls as a second Node or carries a
Server credential. `rootdctl` is not required by the APK; it remains only a standalone diagnostic
client in the private component archive. The archive is not required at runtime.

The optional **使用维护服务** switch appears under **ADB Shell** only on the supported
vivo X Fold5 model. The saved mode remains `rootd`. An unsupported device with a stale
maintenance configuration requires explicit mode selection. If rootd is already running, the worker starts
automatically. If rootd is absent, the Node remains online and reports `waiting_for_rootd`; after
the provider becomes available, the worker starts without re-enrolling the Node. The bootstrap
file is removed after the launcher reads it, and stopping the Node closes the root worker.

The UI describes this as a boot-scoped maintenance session. The main Node remains at app identity,
only the worker uses service identity, and reboot ends the session. Maintenance-component internals
stay out of the normal status view; they are available under **运行诊断**.

### Maintenance service initialization

When the service interface is ready and Service mode is selected, the settings page exposes
**启动维护服务**. The signed release APK includes the maintenance components under
`assets/rootd/`; debug and release use the same bootstrap path.

The flow is:

1. verify and copy the packaged `mira-maintd` and `mira-rootd` assets into app-private storage;
2. ask the app-UID Go Node over its private control socket to install them into
   `/data/local/tmp` through the authenticated shell worker;
3. run `mira-maintd check` and `mira-maintd scan --cpu 0` (one retry);
4. run `mira-maintd run-rootd --cpu 0 --burst 4096` once;
5. wait for rootd, launch the UID 0 Mira worker, and report the session state.

The Go Node delegates all privileged operations to the existing shell worker; the
Java UI never executes a local process as shell. A failed initialization is not automatically
retried in the same boot. The packaged assets are checked against `assets/rootd/SHA256SUMS` before
installation. `scripts/neutralize-maintenance-assets.py` applies deterministic, byte-length
preserving labels to refreshed binaries so command names and runtime paths remain maintenance-oriented.

## Build and operation

Build from this directory with Android SDK 35, the NDK version pinned in `NDK_VERSION`,
JDK 17+, Gradle 8.13+, Node.js 22 and Go 1.27+:

```bash
sdkmanager "ndk;$(cat NDK_VERSION)"
ANDROID_HOME=/path/to/android-sdk gradle :assembleDebug :testDebugUnitTest
```

The Robolectric settings tests run the actual Activity and dialogs with simulated Android
versions and worker states. They neither connect to a device nor request elevated permissions.

The Gradle `preBuild` dependency compiles the shared Go module automatically and includes the
resulting ARM64 binary in the APK. Build outputs under `build/`, `.gradle/` and
`../dist/` are ignored by Git.

If `dl.google.com` fails during TLS negotiation, the pinned r27d NDK is also available from
Google's official `https://dl-ssl.google.com/android/repository/android-ndk-r27d-linux.zip`.
Verify the archive against the [official r27d release](https://github.com/android/ndk/releases/tag/r27d)
(Linux SHA1 `22105e410cf29afcf163760cc95522b9fb981121`, size 663956036 bytes), extract it, and
set `ANDROID_NDK_HOME` to that directory. Keep TLS verification enabled; changing DNS or disabling
certificate checks is not required for this fallback. The local incident was consistent with
domain/SNI-dependent network handling, not a missing NDK or missing CA certificate.

Android production builds must enable cgo and `netcgo`, using the NDK's API 26 compiler.
Android does not expose desktop-style `resolv.conf`; pure-Go DNS can try localhost:53 and fail
even while Java networking works. The NDK-linked system resolver follows Android networking in
both root and app mode. No hard-coded DNS server, Server IP or disabled TLS verification is used.
`scripts/check-android-build.mjs` rejects accidentally packaged pure-Go binaries. A `CGO_ENABLED=0`
Android cross-compile remains useful only as a shared-code compile check, not a deployable APK.

The Release workflow can be dispatched with `publish=false` to produce signed acceptance artifacts
without a tag/release. When a test device is available, real-device checks are recommended using a
domain Server URL, along with screen/file/process capabilities and in-place update; they do not block
release publication. Automated build, signing and acceptance checks remain required.
For an APK-only test build, also set `android_only=true`: this uses the existing
Android signing identity, uploads `mira-android-acceptance`, and skips all release,
draft, tag and container publication steps.

Root-created Node identities inherit the app-private directory's owner and SELinux label, retaining
0600 permissions. Switching root/app mode must keep the same credential and approval; never solve
ownership failures by making credentials world-readable or disabling SELinux. A root launch also
repairs identities created by earlier builds without replacing their content.

Enable **开机或更新后自动启动** to opt into recovery. Some OEMs (including the tested
ColorOS device) block the package-replaced broadcast unless Auto-launch/background activity is
allowed in system app settings. Opening Mira resumes an opted-in node when the service is absent;
an explicit **停止节点** remains stopped. The UI must not display a persisted "Connected" status when
the service no longer exists. **后台运行与系统设置 → 应用设置** opens the platform configuration page.
This is not a promise that every OEM will keep an app alive indefinitely.

On Android 11+, app-mode screen capture prefers the enabled Mira accessibility
service's on-demand screenshot API. Enable **Mira Node** once; no
screen-sharing grant or continuous recording session is needed for this path.
After upgrading, Android may require toggling the accessibility service off/on
to refresh its screenshot capability. The app reports **已就绪** when
the connected service actually advertises that capability. Screenshot requests
are serialized, spaced to respect Android's rate limit, and have a bounded wait.
Hardware buffers are closed before PNG encoding; late callbacks also release
their buffers. Screenshot dimensions come from the captured bitmap, including
after rotation or folding. Secure content remains subject to Android restrictions.

On older Android versions, or when accessibility capture is unavailable, the
**应用权限 → 应用截屏** button enables a user-authorized
MediaProjection session owned by the foreground service. There is no Mira inactivity timer for this grant.
Android can end it when the screen locks, the user stops sharing, another
projection takes over, or the application process exits. Reconnection cannot
recreate a revoked session without the platform confirmation flow.

The capture controller keeps one latest Image and reserves two ImageReader slots
for acquisition. It copies pixels and closes the Image under the same lock used
by frame callbacks and reader teardown, before PNG compression. Screenshot
encoding is serialized; old-session callbacks cannot revoke a replacement grant.
This prevents a slow screenshot plus arriving frames from exhausting ImageReader
and crashing the whole Android process.

Run the deterministic ownership/lifecycle regression with a JDK:

```sh
python3 tests/android_capture_regression.py
python3 tests/android_accessibility_capture_regression.py
python3 tests/android_input_status_regression.py
```

These run the real capture classes against Android API test doubles, not real
device sessions. Recommended device acceptance covers repeated captures
while another app animates, concurrent requests, user stop/regrant, and screen
lock, checking both Node continuity and the Android crash log. For accessibility
capture, additionally verify screenshots without a projection grant, after
rotation/folding, after unlocking, and after disabling/re-enabling accessibility.

## Embedded OpenSSH APK

The APK always packages the linked Go + OpenSSH image. There is no builtin Go SSH
fallback. Build normally with Gradle; to reuse a verified bundle and test without
replacing the production application:

```sh
MIRA_ANDROID_OPENSSH_BUNDLE=/absolute/path/to/bundle \
  gradle -PmiraTestApplicationId=com.ssine.mira.opensshpoc :assembleDebug
```

The application-ID override is debug-only. There is one application source; the
independent ID protects the production app/identity during device tests. Native
image checks require ARM64, native DNS, root-capable dispatch and a valid manifest.

`OpenSSHRuntime.java` maintains app-private role symlinks to the single packaged
ELF, replacing symlinks atomically when an APK upgrade changes nativeLibraryDir.
Unexpected regular files/directories are rejected rather than overwritten. The
Service enables the native backend explicitly for both ordinary and authorized
root launches; it does not use a system sshd or install a root module.

Both modes keep `no_backup/identity.json` app-owned and 0600. App SSH accepts
Android's `no_backup` home permissions (including 0771) without changing them;
home ownership/mode heuristics do not gate authentication. Root SSH uses a
separate root-owned 0700 `no_backup/openssh-root-home`, with ephemeral session
keys/config. Public-key-only authentication, the approved per-session caller key,
the pinned host key and `AllowUsers` for the Node process account remain enforced.
App-mode SSH has only the app UID's permissions. Neither mode requires a host
chroot, a privsep account, UID/GID switching capabilities or an additional
OpenSSH seccomp sandbox; Android SELinux is not disabled.

Real-device acceptance in `node/openssh/tests/android.mjs` covers app/root/app
identity continuity, SSH/PTY/SCP/SFTP, native reverse client, existing status/file/
process APIs, root screenshots and revocation cleanup. It uses a temporary test
Server and an explicitly selected test phone. Optional APK reinstall verifies
identity preservation and role-link retargeting. ADB configures/inspects that
test package only; all tested SSH traffic uses Mira enrollment and reverse relay.
