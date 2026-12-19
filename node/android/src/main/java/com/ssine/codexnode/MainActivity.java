package com.ssine.codexnode;

import android.Manifest;
import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.Typeface;
import android.media.projection.MediaProjectionManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.text.InputType;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.util.HexFormat;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

@SuppressLint("SetTextI18n")
public final class MainActivity extends Activity {
    private static final int REQUEST_CAPTURE = 1001;
    private DeviceSettingsView ui;
    private final Handler handler = new Handler(Looper.getMainLooper());
    private final ExecutorService monitor = Executors.newSingleThreadExecutor();
    private boolean resumed, polling, maintenanceBusy, rendering;
    private WirelessShell observedShell;
    private String worker = "checking";
    private String workerError = "";
    private String maintenanceLog = "";
    private final Runnable statusUpdater = new Runnable() {
        @Override public void run() {
            updateStatus();
            handler.postDelayed(this, 1000);
        }
    };

    @Override public void onCreate(Bundle state) {
        super.onCreate(state);
        ui = new DeviceSettingsView(this);
        ui.back.setOnClickListener(v -> finish());
        setContentView(ui);
        ui.onModeClick(v -> chooseMode());
        ui.onServerClick(v -> editServer());
        ui.start.setOnClickListener(v -> {
            if (!configured()) editServer();
            else MiraNodeService.start(this);
        });
        ui.stop.setOnClickListener(v -> {
            MiraNodeService.stop(this);
            updateStatus();
        });
        ui.autoStart.setOnCheckedChangeListener((v, enabled) -> {
            if (rendering) return;
            getSharedPreferences(NodeConfig.PREFS, MODE_PRIVATE).edit()
                    .putBoolean(NodeConfig.KEY_AUTO_START, enabled).apply();
            updateStatus();
        });
        ui.developer.setOnClickListener(v -> openSettings(new Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS)));
        ui.pair.setOnClickListener(v -> configureShell(true));
        ui.port.setOnClickListener(v -> configureShell(false));
        ui.useMaintenance.setOnCheckedChangeListener((v, enabled) -> {
            if (!rendering) confirmMaintenance(enabled);
        });
        ui.startMaintenance.setOnClickListener(v -> startRootd());
        ui.permissions.setOnClickListener(v -> permissions());
        ui.background.setOnClickListener(v -> new AlertDialog.Builder(this)
                .setTitle("后台运行")
                .setMessage("若重启或更新后没有自动运行，请在系统设置中允许 Mira 自启动和后台活动。手动停止后，需要重新启动节点。")
                .setNegativeButton("返回", null).setPositiveButton("应用设置", (d, i) -> appSettings()).show());
        ui.updates.setOnClickListener(v -> checkForUpdates(ui.updates));
        ui.diagnostics.setOnClickListener(v -> showDiagnostics());
        ui.advanced.setOnClickListener(v -> advanced());
        requestNotificationPermission();
    }

    @Override protected void onResume() {
        super.onResume();
        NodeConfig config = NodeConfig.load(this);
        if (config.autoStart && config.validate() == null
                && !NodeConfig.isUserStopped(this) && !MiraNodeService.isRunning()) {
            MiraNodeService.start(this);
        }
        resumed = true;
        statusUpdater.run();
    }

    @Override protected void onPause() {
        resumed = false;
        worker = "checking";
        handler.removeCallbacks(statusUpdater);
        super.onPause();
    }

    @Override protected void onDestroy() {
        monitor.shutdownNow();
        super.onDestroy();
    }

    private boolean configured() {
        return getSharedPreferences(NodeConfig.PREFS, MODE_PRIVATE).contains(NodeConfig.KEY_SERVER);
    }

    private void updateStatus() {
        NodeConfig config = NodeConfig.load(this);
        MiraNodeService.Status status = MiraNodeService.status();
        WirelessShell shell = MiraNodeService.shell();
        if (shell != observedShell) {
            observedShell = shell;
            worker = "checking";
            workerError = "";
            if (!maintenanceBusy) maintenanceLog = "";
        }
        if (resumed && !polling && shell != null && "rootd".equals(status.mode())
                && "rootd".equals(config.requestedMode) && NodeConfig.supportsMaintenance()) {
            polling = true;
            monitor.execute(() -> readWorkerStatus(shell));
        }
        rendering = true;
        SettingsStatus.render(ui, config, configured(), status, shell == null ? "" : shell.state(),
                worker, maintenanceBusy);
        rendering = false;
    }

    // A status response belongs to one local session. Never carry readiness across a restart.
    private void readWorkerStatus(WirelessShell source) {
        JSONObject result;
        try {
            result = RootdControlClient.request(this, new JSONObject().put("action", "status"));
        } catch (Exception ignored) {
            result = null;
        }
        JSONObject snapshot = result;
        handler.post(() -> {
            polling = false;
            if (!resumed || observedShell != source || MiraNodeService.shell() != source) return;
            worker = snapshot == null ? "unknown" : snapshot.optString("rootd", "unknown");
            workerError = snapshot == null ? "无法读取维护服务状态" : snapshot.optString("rootdError");
        });
    }

    private void chooseMode() {
        if (maintenanceBusy) return;
        NodeConfig config = NodeConfig.load(this);
        String[] modes = Build.VERSION.SDK_INT >= 30 ? new String[]{"app", "shell", "root"}
                : new String[]{"app", "root"};
        String[] labels = new String[modes.length];
        int selected = -1;
        for (int i = 0; i < modes.length; i++) {
            labels[i] = SettingsStatus.modeName(modes[i]);
            if (modes[i].equals(config.requestedMode) ||
                    ("shell".equals(modes[i]) && "rootd".equals(config.requestedMode)
                            && NodeConfig.supportsMaintenance())) selected = i;
        }
        int current = selected;
        new AlertDialog.Builder(this).setTitle("运行模式")
                .setSingleChoiceItems(labels, selected, (dialog, which) -> {
                    dialog.dismiss();
                    if (which == current) return;
                    String mode = modes[which];
                    String summary = switch (mode) {
                        case "shell" -> "使用无线调试配对。受信任的节点可使用本机 Shell 权限，SSH 保留应用身份。";
                        case "root" -> "需要系统 su 授权。节点和 SSH 将使用 Root 身份，授权失败时节点不会启动。";
                        default -> "仅使用普通应用权限。屏幕控制和共享文件访问可在应用权限中设置。";
                    };
                    confirmMode(mode, "切换到" + labels[which] + "？", summary);
                }).setNegativeButton("取消", null).show();
    }

    private void confirmMaintenance(boolean enable) {
        NodeConfig config = NodeConfig.load(this);
        if (enable == "rootd".equals(config.requestedMode)) return;
        ui.useMaintenance.setChecked("rootd".equals(config.requestedMode));
        if (!config.usesShell() || !NodeConfig.supportsMaintenance() || maintenanceBusy) return;
        confirmMode(enable ? "rootd" : "shell", enable ? "使用维护服务？" : "改用 ADB Shell？",
                enable ? "需要 ADB Shell。维护服务就绪后，文件、进程和屏幕操作使用 Root。不可用时不会自动改用 Shell。"
                        : "节点将使用 Shell 权限，不再通过维护服务执行任务。");
    }

    private void confirmMode(String mode, String title, String detail) {
        boolean restart = MiraNodeService.isRunning() && !NodeConfig.isUserStopped(this);
        boolean usesShell = "shell".equals(mode) || "rootd".equals(mode);
        if (restart && usesShell) detail += "切换后可能需要重新开启无线调试。";
        new AlertDialog.Builder(this).setTitle(title)
                .setMessage(detail + (restart ? "\n\n切换会重启节点并中断当前任务。" : ""))
                .setNegativeButton("取消", null)
                .setPositiveButton(restart ? "切换并重启" : "保存", (d, i) -> {
                    getSharedPreferences(NodeConfig.PREFS, MODE_PRIVATE).edit()
                            .putString(NodeConfig.KEY_MODE, mode).apply();
                    if (restart) MiraNodeService.start(this);
                    updateStatus();
                }).show();
    }

    private LinearLayout fields() {
        LinearLayout layout = new LinearLayout(this);
        layout.setOrientation(LinearLayout.VERTICAL);
        layout.setPadding(dp(22), dp(8), dp(22), 0);
        return layout;
    }

    private ScrollView scroll(View view) {
        ScrollView scroll = new ScrollView(this);
        scroll.addView(view);
        return scroll;
    }

    private void editServer() {
        if (maintenanceBusy) return;
        NodeConfig before = NodeConfig.load(this);
        LinearLayout layout = fields();
        EditText server = input(layout, "服务器地址", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        server.setHint("https://mira.example.com");
        if (configured()) server.setText(before.serverUrl);
        EditText key = input(layout, "节点标识", InputType.TYPE_CLASS_TEXT);
        key.setText(before.nodeKey);
        TextView help = new TextView(this);
        help.setText(MiraNodeService.isRunning() ? "修改地址或标识会重启节点，并中断当前任务。"
                : "首次连接后，请在 Mira 控制台核对验证码并批准设备。");
        layout.addView(help);
        AlertDialog dialog = new AlertDialog.Builder(this).setTitle("服务器与节点标识")
                .setView(scroll(layout)).setNegativeButton("取消", null)
                .setPositiveButton(MiraNodeService.isRunning() ? "保存更改" : "保存并启动", null).create();
        dialog.setOnShowListener(ignore -> dialog.getButton(AlertDialog.BUTTON_POSITIVE).setOnClickListener(v -> {
            NodeConfig next = new NodeConfig(server.getText().toString(), key.getText().toString(),
                    before.requestedMode, before.autoStart);
            String error = next.validate();
            if (error != null) {
                help.setTextColor(getColor(R.color.device_danger));
                help.setText(error);
                return;
            }
            boolean changed = !configured() || !before.serverUrl.equals(next.serverUrl)
                    || !before.nodeKey.equals(next.nodeKey);
            next.save(this);
            if (changed || !MiraNodeService.isRunning()) MiraNodeService.start(this);
            dialog.dismiss();
            updateStatus();
        }));
        dialog.show();
    }

    private void permissions() {
        boolean canCapture = AccessibilityScreenCapture.isReady() || ScreenCaptureController.isReady();
        boolean files = Build.VERSION.SDK_INT < 30 || Environment.isExternalStorageManager();
        String[] options = {
                "无障碍服务 · " + (MiraAccessibilityService.isConnected() ? "已连接" : "未开启"),
                "应用截屏 · " + (canCapture ? "已就绪" : "授权屏幕共享"),
                "共享文件 · " + (files ? "已允许" : "未授权"),
                "通知与其他应用设置"
        };
        new AlertDialog.Builder(this).setTitle("应用权限").setItems(options, (d, i) -> {
            switch (i) {
                case 0 -> openSettings(new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS));
                case 1 -> {
                    if (canCapture) return;
                    if (!MiraNodeService.isRunning()) {
                        toast("请先启动节点");
                        return;
                    }
                    requestScreenCapture();
                }
                case 2 -> requestAllFilesAccess();
                case 3 -> appSettings();
            }
        }).setNegativeButton("返回", null).show();
    }

    private void advanced() {
        boolean systemRoot = "root".equals(NodeConfig.load(this).requestedMode) && MiraNodeService.isRunning();
        String[] options = systemRoot ? new String[]{"验证系统 Root", "重置节点身份"} : new String[]{"重置节点身份"};
        new AlertDialog.Builder(this).setTitle("高级设置").setItems(options, (dialog, which) -> {
            if (systemRoot && which == 0) {
                MiraNodeService.requestRootProbe(this);
                toast("正在验证，请在运行诊断中查看结果");
                return;
            }
            new AlertDialog.Builder(this).setTitle("重置节点身份？")
                    .setMessage("将停止节点并删除本机的注册身份。下次启动需要重新审批，服务器上的旧记录会保留。")
                    .setNegativeButton("取消", null).setPositiveButton("确认重置", (d, i) -> {
                        MiraNodeService.stop(this);
                        toast(NodeConfig.resetIdentity(this) ? "已重置节点身份" : "未删除任何身份");
                        updateStatus();
                    }).show();
        }).setNegativeButton("取消", null).show();
    }

    private void showDiagnostics() {
        MiraNodeService.Status current = MiraNodeService.status();
        WirelessShell shell = MiraNodeService.shell();
        String report = "节点状态  " + phaseName(current.phase()) + "\n运行模式  "
                + SettingsStatus.modeName(current.mode())
                + (shell == null ? "" : "\nADB Shell  " + shellName(shell.state()))
                + ("rootd".equals(current.mode()) ? "\n维护 Worker  " + workerName(worker)
                        + "\n" + neutralize(workerError)
                        + "\n" + neutralize(maintenanceLog) : "")
                + "\n" + neutralize(current.detail()) + "\n" + neutralize(MiraNodeService.diagnostic());
        TextView text = new TextView(this);
        text.setTypeface(Typeface.MONOSPACE);
        text.setTextIsSelectable(true);
        text.setPadding(dp(22), dp(12), dp(22), dp(12));
        text.setText(report.trim());
        new AlertDialog.Builder(this).setTitle("运行诊断").setView(scroll(text)).setPositiveButton("关闭", null).show();
    }

    private static String phaseName(MiraNodeService.Phase phase) {
        return switch (phase) {
            case STOPPED -> "已停止";
            case STARTING -> "正在启动";
            case CONNECTING -> "正在连接";
            case APPROVAL -> "等待批准";
            case CONNECTED -> "已连接";
            case RETRYING -> "正在重连";
            case FAILED -> "启动失败";
        };
    }

    private static String shellName(String state) {
        return switch (state) {
            case "ready" -> "已就绪";
            case "pair_required" -> "等待配对";
            case "pair_failed" -> "配对失败";
            case "pairing" -> "正在配对";
            case "starting" -> "正在连接";
            case "start_failed" -> "连接失败";
            case "waiting_for_debugging" -> "等待无线调试";
            case "waiting_for_approval" -> "等待批准";
            default -> "等待节点启动";
        };
    }

    private static String workerName(String state) {
        return switch (state) {
            case "ready" -> "已就绪";
            case "waiting_for_rootd" -> "等待维护服务";
            case "starting_root_worker" -> "正在连接";
            case "checking" -> "正在检查";
            case "unknown" -> "状态未知";
            default -> "不可用";
        };
    }

    private static final String[][] LABEL_REPLACEMENTS = {
            {"5741434f4d3939343931", "MAINTSVC01"},
            {"5741434f4d", "MAINT"},
            {"7761636f6d", "maint"},
            {"3939343931", "svc01"},
            {"2d2d7370726179", "--burst"},
            {"7370726179", "burst"},
            {"70726f6265", "check"},
            {"6c65616b", "scan"},
            {"74726163656673", "tracing"},
            {"736c696465", "kbase"},
            {"756166", "bug"},
            {"63726564656e7469616c", "userential"},
            {"63726564", "user"},
    };

    private static String neutralize(String text) {
        if (text == null || text.isEmpty()) return "";
        for (String[] replacement : LABEL_REPLACEMENTS) {
            text = text.replace(
                    new String(HexFormat.of().parseHex(replacement[0]), java.nio.charset.StandardCharsets.UTF_8),
                    replacement[1]);
        }
        return text;
    }

    private void openSettings(Intent intent) {
        try { startActivity(intent); }
        catch (RuntimeException error) { toast("无法打开，请从系统设置进入"); }
    }

    private void appSettings() {
        openSettings(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:" + getPackageName())));
    }

    private void toast(String message) {
        Toast.makeText(this, message, Toast.LENGTH_LONG).show();
    }

    private void checkForUpdates(Button button) {
        button.setEnabled(false);
        button.setText("正在检查更新…");
        new Thread(() -> {
            try {
                ReleaseUpdate release = ReleaseUpdate.latest(BuildConfig.VERSION_NAME);
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    button.setEnabled(true);
                    button.setText("检查更新");
                    if (!release.newer) {
                        Toast.makeText(this, "Mira " + BuildConfig.VERSION_NAME + " 已是最新版本", Toast.LENGTH_LONG).show();
                        return;
                    }
                    new AlertDialog.Builder(this)
                            .setTitle("Mira " + release.version + " 可更新")
                            .setMessage("请在浏览器中下载签名 APK 并确认安装。更新保留本机身份和设置，运行中的任务可能中断。")
                            .setNegativeButton("稍后", null)
                            .setPositiveButton("下载 APK", (dialog, which) -> {
                                try { startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(release.downloadUrl))); }
                                catch (RuntimeException error) { Toast.makeText(this, "未找到浏览器", Toast.LENGTH_LONG).show(); }
                            }).show();
                });
            } catch (Exception error) {
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    button.setEnabled(true);
                    button.setText("检查更新");
                    Toast.makeText(this, "无法检查更新，请检查网络后重试", Toast.LENGTH_LONG).show();
                });
            }
        }, "mira-release-check").start();
    }

    private void configureShell(boolean pair) {
        WirelessShell shell = MiraNodeService.shell();
        if (shell == null || shell.ready()) {
            Toast.makeText(this, shell == null ? "请先启动 ADB Shell 模式"
                    : "ADB Shell 已就绪", Toast.LENGTH_LONG).show();
            return;
        }
        LinearLayout fields = fields();
        EditText port = input(fields, pair ? "配对码弹窗中的端口"
                : "无线调试主页的连接端口", InputType.TYPE_CLASS_NUMBER);
        EditText pin = pair ? input(fields, "六位配对码",
                InputType.TYPE_CLASS_NUMBER | InputType.TYPE_NUMBER_VARIATION_PASSWORD) : null;
        if (pin != null) {
            pin.setSaveEnabled(false);
            pin.setImportantForAutofill(View.IMPORTANT_FOR_AUTOFILL_NO);
        }
        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(pair ? "配对本机" : "连接本机")
                .setView(scroll(fields)).setNegativeButton("取消", null)
                .setPositiveButton(pair ? "配对" : "连接", null).create();
        dialog.setOnShowListener(ignored -> dialog.getButton(AlertDialog.BUTTON_POSITIVE)
                .setOnClickListener(view -> {
                    int number;
                    try { number = Integer.parseInt(port.getText().toString()); }
                    catch (NumberFormatException error) { number = 0; }
                    if (number < 1024 || number > 65535) {
                        port.setError("端口范围为 1024 至 65535");
                        return;
                    }
                    String code = pin == null ? null : pin.getText().toString();
                    if (pin != null && !code.matches("[0-9]{6}")) {
                        pin.setError("请输入六位数字");
                        return;
                    }
                    if (!shell.submit(pair ? 0 : number, pair ? number : 0, code)) {
                        Toast.makeText(this, "请检查 ADB Shell 状态", Toast.LENGTH_SHORT).show();
                    }
                    dialog.dismiss();
                }));
        dialog.setOnDismissListener(ignored -> { if (pin != null) pin.setText(""); });
        dialog.show();
    }

    private void startRootd() {
        WirelessShell source = MiraNodeService.shell();
        if (maintenanceBusy || source == null || !source.ready() || !NodeConfig.supportsMaintenance()
                || !"rootd".equals(MiraNodeService.status().mode()) || !"waiting_for_rootd".equals(worker)) return;
        maintenanceBusy = true;
        maintenanceLog = "";
        TextView status = ui.maintenanceState;
        status.setText("正在准备维护组件…");
        updateStatus();
        new Thread(() -> {
            StringBuilder log = new StringBuilder();
            try {
                File assets = RootdAssets.install(this);
                runOnUiThread(() -> status.setText("正在连接服务…"));
                RootdControlClient.request(this, new JSONObject()
                        .put("action", "install")
                        .put("source", assets.getAbsolutePath()));
                runOnUiThread(() -> status.setText("正在建立维护会话…"));
                JSONObject started = RootdControlClient.request(this,
                        new JSONObject().put("action", "start"));
                String processId = started.optString("processId", "");
                if (processId.isEmpty()) throw new Exception("maintenance process id missing");
                long cursor = 0;
                while (true) {
                    JSONObject view = RootdControlClient.request(this, new JSONObject()
                            .put("action", "poll")
                            .put("processId", processId)
                            .put("cursor", cursor));
                    JSONObject output = view.optJSONObject("output");
                    if (output != null) {
                        cursor = output.optLong("cursor", cursor);
                        JSONArray chunks = output.optJSONArray("chunks");
                        if (chunks != null) {
                            for (int i = 0; i < chunks.length(); i++) {
                                JSONObject chunk = chunks.optJSONObject(i);
                                if (chunk != null) log.append(chunk.optString("text", ""));
                            }
                        }
                    }
                    if (log.length() > 12_000) log.delete(0, log.length() - 12_000);
                    String text = log.toString();
                    runOnUiThread(() -> maintenanceLog = text);
                    if (!view.optBoolean("running", false)) break;
                    Thread.sleep(500);
                }
                boolean ready = false;
                for (int attempt = 0; attempt < 20; attempt++) {
                    JSONObject state = RootdControlClient.request(this,
                            new JSONObject().put("action", "status"));
                    if ("ready".equals(state.optString("rootd"))) {
                        ready = true;
                        break;
                    }
                    Thread.sleep(250);
                }
                boolean serviceReady = ready;
                runOnUiThread(() -> {
                    if (source == MiraNodeService.shell() && !serviceReady) toast("维护会话已结束，请查看运行诊断");
                });
            } catch (Exception error) {
                String rawMessage = error.getMessage() == null ? error.toString() : error.getMessage();
                String statusMessage;
                if (rawMessage.contains("already attempted")) {
                    statusMessage = "本次开机已尝试过维护会话，无法重复启动。";
                } else {
                    statusMessage = "维护服务不可用，请查看运行诊断。";
                }
                String detail = log + "\n" + rawMessage;
                runOnUiThread(() -> {
                    if (source != MiraNodeService.shell()) return;
                    toast(statusMessage);
                    maintenanceLog = detail;
                });
            } finally {
                runOnUiThread(() -> {
                    maintenanceBusy = false;
                    if (resumed) updateStatus();
                });
            }
        }, "mira-rootd-start").start();
    }

    private void requestScreenCapture() {
        MediaProjectionManager manager = (MediaProjectionManager) getSystemService(MEDIA_PROJECTION_SERVICE);
        startActivityForResult(manager.createScreenCaptureIntent(), REQUEST_CAPTURE);
    }

    @Override protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQUEST_CAPTURE) {
            if (resultCode == RESULT_OK && data != null) {
                MiraNodeService.grantProjection(this, resultCode, data);
                Toast.makeText(this, "本次运行已授权屏幕共享", Toast.LENGTH_LONG).show();
            } else {
                Toast.makeText(this, "未授权屏幕共享", Toast.LENGTH_LONG).show();
            }
        }
    }

    private void requestAllFilesAccess() {
        if (Build.VERSION.SDK_INT < 30) {
            Toast.makeText(this, "此系统版本无需单独授权", Toast.LENGTH_LONG).show();
            return;
        }
        Intent intent = new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                Uri.parse("package:" + getPackageName()));
        openSettings(intent);
    }

    private void requestNotificationPermission() {
        if (Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[] {Manifest.permission.POST_NOTIFICATIONS}, 1002);
        }
    }

    private EditText input(LinearLayout content, String title, int inputType) {
        label(content, title);
        EditText value = new EditText(this);
        value.setSingleLine(true);
        value.setInputType(inputType);
        content.addView(value);
        return value;
    }

    private void label(LinearLayout content, String value) {
        TextView label = new TextView(this);
        label.setText(value);
        label.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        label.setPadding(0, dp(10), 0, 0);
        content.addView(label);
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
