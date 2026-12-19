package com.ssine.codexnode;

import android.content.Context;
import android.view.View;
import android.widget.TextView;

import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** The chosen mode describes intent. Only a live worker determines usable privileges. */
final class SettingsStatus {
    private static final Pattern APPROVAL_CODE = Pattern.compile("verification code ([0-9]{6})");

    static String modeName(String mode) {
        return switch (mode) {
            case "app" -> "普通应用";
            case "root" -> "系统 Root";
            case "shell", "rootd" -> "ADB Shell";
            default -> "未选择";
        };
    }

    static String execution(String mode, String shell, String worker) {
        return switch (mode) {
            case "app" -> "普通应用";
            case "root" -> "系统 Root · UID 0";
            case "shell" -> "ready".equals(shell) ? "ADB Shell · UID 2000" : "等待 ADB Shell";
            case "rootd" -> {
                if ("ready".equals(worker)) yield "维护服务 · Root · UID 0";
                if (!"ready".equals(shell)) yield "等待 ADB Shell";
                yield switch (worker) {
                    case "waiting_for_rootd" -> "等待维护服务";
                    case "starting_root_worker" -> "正在连接维护服务";
                    case "checking" -> "正在检查维护服务";
                    default -> "维护服务不可用";
                };
            }
            default -> "暂无执行权限";
        };
    }

    static void render(DeviceSettingsView ui, NodeConfig config, boolean configured,
                       MiraNodeService.Status status, String shell, String worker, boolean busy) {
        Context context = ui.getContext();
        boolean stopped = status.phase() == MiraNodeService.Phase.STOPPED;
        boolean failed = status.phase() == MiraNodeService.Phase.FAILED;
        boolean unsupported = config.usesShell() && (android.os.Build.VERSION.SDK_INT < 30 ||
                ("rootd".equals(config.requestedMode) && !NodeConfig.supportsMaintenance()));
        boolean active = config.requestedMode.equals(status.mode());
        boolean connected = status.phase() == MiraNodeService.Phase.CONNECTED;
        boolean available = active && switch (status.mode()) {
            case "rootd" -> "ready".equals(worker);
            case "shell" -> "ready".equals(shell);
            default -> true;
        };
        String title = switch (status.phase()) {
            case STOPPED -> configured ? "节点已停止" : "连接 Mira Server";
            case FAILED -> "节点启动失败";
            case STARTING -> "正在启动";
            case CONNECTING -> "正在连接";
            case APPROVAL -> "等待管理员批准";
            case CONNECTED -> "已连接";
            case RETRYING -> "正在重新连接";
        };
        int color = connected && available ? R.color.device_success
                : failed || (connected && !available) ? R.color.device_warning : R.color.device_accent;
        ui.stripe.setBackgroundColor(context.getColor(color));
        ui.connection.setText(title);
        String summary = execution(status.mode(), shell, worker);
        if (failed) summary = status.detail();
        if (stopped) summary = "已选 " + modeName(config.requestedMode)
                + ("rootd".equals(config.requestedMode) ? " · 维护服务" : "");
        if (!configured) summary = "填写服务器地址，在控制台批准本机接入";
        if (unsupported) summary = "此设备不支持已保存的配置，请重新选择运行模式";
        ui.execution.setText(summary);
        String message = "";
        if (status.phase() == MiraNodeService.Phase.APPROVAL) {
            Matcher code = APPROVAL_CODE.matcher(status.detail());
            message = code.find() ? "请在控制台核对验证码  " + code.group(1) : status.detail();
        } else if (status.phase() == MiraNodeService.Phase.RETRYING) message = "请检查服务器地址和网络，详情见运行诊断";
        else if (stopped && config.autoStart && NodeConfig.isUserStopped(context)) {
            message = "已手动停止，需再次启动才会恢复自动运行";
        }
        showText(ui.notice, message);
        visible(ui.start, (stopped || failed) && !unsupported);
        ui.start.setText(!configured ? "配置服务器" : failed ? "重试启动" : "启动节点");
        visible(ui.stop, !stopped && (!failed || MiraNodeService.isRunning()));
        ui.setEditingEnabled(!busy);
        ui.mode.setText(unsupported ? "请重新选择" : modeName(config.requestedMode));
        ui.server.setText(configured ? android.net.Uri.parse(config.serverUrl).getHost() : "未配置");
        ui.autoStart.setChecked(config.autoStart);
        ui.autoStart.setEnabled(configured);
        boolean showShell = config.usesShell() && !unsupported;
        visible(ui.shell, showShell);
        if (!showShell) return;

        boolean ready = "ready".equals(shell);
        boolean needsPair = "pair_required".equals(shell) || "pair_failed".equals(shell);
        boolean waiting = "waiting_for_debugging".equals(shell) || "start_failed".equals(shell);
        ui.shellState.setText(switch (shell) {
            case "ready" -> "已配对 · Shell 已就绪";
            case "pair_required" -> "尚未配对";
            case "pair_failed" -> "配对失败，请使用新的配对码";
            case "waiting_for_debugging" -> "已保存配对信息 · 等待无线调试";
            case "start_failed" -> "连接失败，请检查连接端口或重新配对";
            case "pairing" -> "正在配对";
            case "starting" -> "正在连接 ADB Shell";
            case "waiting_for_approval" -> "等待服务器批准";
            default -> "等待节点启动";
        });
        showText(ui.shellHint, ready ? "UID 2000 · 现在可以关闭无线调试"
                : needsPair ? "在开发者选项中打开无线调试，分屏查看配对码和配对端口。"
                : waiting ? "打开无线调试后将自动连接。手动连接请使用无线调试主页上的端口。" : "");
        visible(ui.developer, needsPair || waiting);
        visible(ui.pair, needsPair || waiting);
        ui.pair.setText(waiting ? "重新配对" : "配对本机");
        visible(ui.port, waiting);

        visible(ui.maintenance, NodeConfig.supportsMaintenance());
        boolean enabled = "rootd".equals(config.requestedMode);
        ui.useMaintenance.setChecked(enabled);
        String detail = !enabled ? "可选 · 依赖 ADB Shell，重启手机后会话结束"
                : !active ? "启动节点后检查 ADB Shell"
                : "ready".equals(worker) ? "已就绪 · 重启手机后会话结束"
                : !ready ? "需要先连接 ADB Shell"
                : "waiting_for_rootd".equals(worker) ? "等待维护服务，当前无法执行任务"
                : "starting_root_worker".equals(worker) ? "正在连接维护服务"
                : "checking".equals(worker) ? "正在检查服务状态"
                : "当前无法执行任务，请查看运行诊断";
        if (!busy) ui.maintenanceState.setText(detail);
        visible(ui.startMaintenance, enabled && active && ready && "waiting_for_rootd".equals(worker) && !busy);
    }

    static void visible(View view, boolean visible) {
        view.setVisibility(visible ? View.VISIBLE : View.GONE);
    }

    private static void showText(TextView view, String value) {
        visible(view, !value.isEmpty());
        if (!value.contentEquals(view.getText())) view.setText(value);
    }
}
