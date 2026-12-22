# Android APK acceptance

## Console process and first login

Use a disposable Server and a test phone. Test the updated Web assets and APK together.

1. Enter an incorrect Server origin, recover via settings and sign in to the intended
   Server. Choose **仅使用控制台**. Reopen the app and verify no Node, enrollment,
   notification permission request or repeat prompt.
2. Use **账号与本机 → 连接本机** with a second pending Android request using the
   same device key. Only the confirmed phone should be approved. Check that
   notification consent is optional and that the other request stays pending.
3. Record the service and worker PIDs. Open file preview, background the app and
   terminate only the test app's `:console` process. Check that the service and
   worker PIDs, active task and control connection survive. Open a notification
   to restore the WebView session. Repeat after a same-signature APK upgrade.
4. Stop the Node manually, reopen the console and verify that it stays stopped.
   Start it again, log out and check that the Node stays connected with native
   completion notifications disabled. Check native settings during a network outage.
5. Test a previous APK against the new Server and an updated APK against a previous
   Server. Check manual approval and verify that an existing Node is never re-enrolled.

## Service interface device checks (Android 11+)

During development of 1.0.189 the isolated debug APK was exercised on an Android 17
ARM64 foldable. The app-UID Node launched a UID 2000 worker. After an in-place test APK
update the same enrollment and pairing worked again. Switching Wireless debugging off
kept the worker PID unchanged. Managed commands, file metadata, hierarchy and a PNG with
valid chunk CRCs worked through Mira without an accessibility grant. USB debugging was
still enabled. This check did not cover reboot, prolonged idle or other vendors.

The release build must contain `assets/rootd/mira-maintd`, `assets/rootd/mira-rootd` and
`assets/rootd/SHA256SUMS`. `node/android/verify-maintenance-assets.sh` verifies the packaged bytes
against the manifest. The optional switch is limited to the supported vivo X Fold5 model in both build types.

### Repeatable test plan

Use a test Node with explicit device-owner approval. Follow the [pairing guide](../node/android/README.md#service-interface-on-android-11-and-later).
For the isolated debug APK pass `appId: "com.ssine.mira.opensshpoc"`. Keep **设备设置 → 运行模式** visible, with accessibility and screen sharing disabled.

1. Run `verifyAndroidDomainNode` in `android_domain_e2e.mjs` with `mode: "shell", screen: true`.
   Confirm the Node has the app UID, files report shell ownership, and `id` prints UID 2000.
2. Start a managed sleep, note its process ID, then turn off Wireless debugging after Ready.
   Check the same process can be polled and stopped. Repeat the full suite. Change Wi-Fi,
   wait for the Node to reconnect and check a second running job survives.
3. Stop Mira. Restart it with Wireless debugging off. Expect explicit shell unavailability
   for files, processes and screenshots. Check that the prior job and worker have exited.
4. Re-enable debugging and test automatic recovery with the saved key, then the manual port
   path. Repeat with a revoked pairing and confirm that a fresh pairing is needed.
   Verify a Server revocation ends the worker. Do not log pairing codes or device identifiers.
5. Verify a switch back to **普通应用** retains enrollment and the original app permission rules.
   Record OS and OEM behavior separately, including any cleanup on debugging shutdown.
6. On supported hardware with an approved maintenance session, verify that **使用维护服务**
   appears inside the Shell section. Check that the main Node and SSH retain the app UID and
   **已连接** shows the correct execution identity. Verify that a missing worker is never displayed
   as ready, diagnostics are hidden until requested and disabling maintenance restores Shell mode.
7. On other phones, confirm that standalone Shell has no maintenance controls. Verify that an
   upgrade from Auto selects **普通应用**, cancelling a mode change preserves the running session
   and cancelling **重置节点身份** preserves enrollment.

## Mira 0.9.4 — physical Android 15 / arm64 device

Tested on a OnePlus Ace 2 Pro with an existing KernelSU installation. Only Mira received root
authorization; the root manager and unrelated modules were retained. The old debug APK, Mira
runtime files and test data were removed before installing the official signing identity.

Signed candidate `a623df6` passed the following tests through the public HTTPS domain and the
Node's outbound WSS channel. ADB was used for installation and Android UI configuration, not for
the capability requests under test.

- Enrollment was approved after checking the verification code on the device and Server.
- Root mode: system status, memory, process count, filesystem roots, temporary Unicode file
  write/read/move/stat/remove, managed process start/poll/SIGTERM all passed.
- Screen: PNG signature and display size verified; a remote tap opened Mira's privilege selector,
  then a remote Back key dismissed it. UI hierarchy confirmed the actual result.
- App-only mode: domain reconnect, status, app-private file operations and managed processes
  passed with a non-root UID. Android exposed only the permitted process subset.
- Without Android screen grants, app mode returned `screen_capture_permission_required`.
  Listing `/data/system` returned permission denied, as expected.
- Root-created identity retained mode `0600`, inherited the app directory's UID/GID and complete
  SELinux label, and remained usable in app mode with the same Node ID and approval.
- In-place signed APK replacement retained configuration, Android UID and root authorization.
  One native Node process was observed after launch and mode switch.

The reusable test is `android_domain_e2e.mjs`, exporting `verifyAndroidDomainNode`. Supply an
authenticated `request(path, body?)`, HTTPS domain, explicitly approved node key and expected
version. Use `mode: "root", screen: true` with Mira foreground and the privilege selector visible;
use `mode: "app", screen: false` to test non-root core capabilities without screen grants. The
test creates a unique temporary directory and removes it in `finally`; never aim it at user files.

## Recovery limitation found during testing

ColorOS explicitly blocked `MY_PACKAGE_REPLACED` in its startup manager. A successful APK upgrade
therefore did not imply automatic service recovery. Allow Auto-launch/background activity in
Android settings where needed. Mira also resumes when opened if auto-start is enabled and the
user has not pressed Stop; absent services must not render a stale persisted Connected status.

Candidate `d5360ef` verified that fallback: after in-place upgrade, opening Mira alone reconnected
the same approved Node, and the full root capability suite passed again. Pressing Stop terminated
the native process; leaving and reopening the Activity kept the Node offline and displayed
Stopped by user. Save and start explicitly resumed it. Root capability calls also passed while
the Activity was in the background. ColorOS's per-app background battery restriction was relaxed
through its normal confirmation UI; this alone did not unblock the separate upgrade broadcast.

## Published artifact verification

The public `v0.9.4` APK (`b79e472`) was downloaded from GitHub Releases after publication. All
release asset checksums and the existing APK signing certificate were verified; the packaged Go
binary passed the native-DNS build check. In-place installation retained the same approved Node,
and the full root suite passed again. The app's Check for updates displayed **Mira 0.9.4 is up to
date**. The candidate's full root suite also passed with the ADB connection explicitly disconnected.

The deployed Server reported 0.9.4/schema 8 through both TLS ingress paths. Android 0.9.4 and the
existing Windows/Linux 0.9.3 Nodes all reconnected after the control-plane restart; desktop Nodes
were not unnecessarily upgraded for these Android-only fixes.

Not claimed by this run: reboot recovery, indefinite background survival, cellular/Wi-Fi handoff,
non-root Accessibility/MediaProjection end-to-end, all Android OEMs or all root providers.
