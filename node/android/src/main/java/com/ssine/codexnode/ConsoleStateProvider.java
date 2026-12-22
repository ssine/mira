package com.ssine.codexnode;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.content.Context;
import android.content.SharedPreferences;
import android.database.Cursor;
import android.net.Uri;
import android.os.Binder;
import android.os.Build;
import android.os.Bundle;
import android.os.Process;
import org.json.JSONObject;

/** Private IPC. Node preferences, notification consent and live status belong to the default process. */
public final class ConsoleStateProvider extends ContentProvider {
    static final String SETUP = "console_setup";

    static JSONObject request(Context context, String operation, String expectedServer, Bundle options) {
        Uri uri = Uri.parse("content://" + context.getPackageName() + ".console-state");
        Bundle result = context.getContentResolver().call(uri, operation, expectedServer, options);
        if (result == null) throw new IllegalStateException("暂时无法读取设备设置");
        if (result.containsKey("error")) throw new IllegalStateException(result.getString("error"));
        try { return new JSONObject(result.getString("value")); }
        catch (Exception error) { throw new IllegalStateException("设备状态无效", error); }
    }

    @Override public boolean onCreate() { return true; }

    @Override public synchronized Bundle call(String method, String server, Bundle options) {
        if (Binder.getCallingUid() != Process.myUid()) throw new SecurityException("Private device settings");
        Bundle result = new Bundle();
        try {
            result.putString("value", dispatch(getContext(), method, server, options).toString());
        } catch (Exception error) {
            result.putString("error", error.getMessage() == null ? "无法更新设备状态" : error.getMessage());
        }
        return result;
    }

    static JSONObject dispatch(Context context, String method, String server, Bundle options) throws Exception {
        SharedPreferences prefs = context.getSharedPreferences(NodeConfig.PREFS, Context.MODE_PRIVATE);
        NodeConfig config = NodeConfig.load(context);
        boolean configured = prefs.contains(NodeConfig.KEY_SERVER);
        String current = configured ? config.serverUrl : "";
        if ("config".equals(method)) return new JSONObject().put("server", current);
        if (!current.equals(server)) throw new IllegalStateException("服务器已切换，请重新打开控制台");
        String setup = prefs.getString(SETUP, "configured"); // Existing installs keep their previous behavior.
        boolean fresh = "offer".equals(setup) || "console".equals(setup);
        if ("setServer".equals(method)) {
            String target = options.getString("url", "");
            if (MiraNodeService.isRunning() || (configured && !fresh) ||
                    target.isEmpty() || !target.equals(ConsoleActivity.originOf(target))) {
                throw new IllegalArgumentException("请输入有效的 Mira 服务器地址");
            }
            prefs.edit().putString(NodeConfig.KEY_SERVER, target).putString(SETUP, "offer")
                    .putBoolean(NodeConfig.KEY_AUTO_START, false)
                    .putBoolean(NodeConfig.KEY_USER_STOPPED, true).apply();
            return new JSONObject();
        }
        if (!configured) throw new IllegalStateException("请先设置服务器地址");
        switch (method) {
            case "resume" -> { if (!fresh) MiraNodeService.ensureStarted(context); }
            case "skip" -> {
                if (fresh) prefs.edit().putString(SETUP, "console").apply();
            }
            case "connect" -> {
                // Only the native confirmation dialog supplies these fields. No caller-provided
                // enrollment ID, server URL, or privileged mode is accepted from Web content.
                if (!setup.equals(options.getString("setup")) || !config.requestedMode.equals(options.getString("originalMode"))) {
                    throw new IllegalStateException("节点配置已改变，请重新确认");
                }
                if (fresh && !MiraNodeService.isRunning()) {
                    String mode = options.getBoolean("shell") && Build.VERSION.SDK_INT >= 30 ? "shell" : "app";
                    NodeConfig next = new NodeConfig(current, options.getString("key", ""), mode, options.getBoolean("auto"));
                    if (next.validate() != null) throw new IllegalArgumentException(next.validate());
                    next.save(context);
                    config = next;
                } else if (!config.nodeKey.equals(options.getString("key"))) {
                    throw new IllegalStateException("设备标识已更改，请重试");
                }
                if (!MiraNodeService.isRunning()) MiraNodeService.start(context);
            }
            case "permission", "enabled" -> {
                boolean permission = "permission".equals(method);
                if (fresh && (permission || options.getBoolean("enabled"))) {
                    throw new IllegalStateException("请先连接本机节点才能接收通知");
                }
                if (permission) CompletionNotifications.channels(context);
                else CompletionNotifications.setEnabled(context, options.getBoolean("enabled"));
            }
            case "context", "confirmation", "registration" -> { }
            default -> throw new IllegalArgumentException("未知的设备操作");
        }
        if ("resume".equals(method) || "skip".equals(method)) return new JSONObject();
        MiraNodeService.Status status = MiraNodeService.status();
        JSONObject result = CompletionNotifications.state(context)
                .put("setup", prefs.getString(SETUP, "configured"))
                .put("device", Build.MANUFACTURER + " " + Build.MODEL)
                .put("mode", SettingsStatus.modeName(config.requestedMode))
                .put("autoStart", config.autoStart)
                .put("phase", status.phase().name());
        if ("confirmation".equals(method)) result.put("originalMode", config.requestedMode);
        MiraNodeService.Registration live = MiraNodeService.registration(config);
        if ("registration".equals(method)) {
            String detail = status.detail();
            if (detail.contains("enrollment_conflict")) result.put("failure", "设备标识已被占用，请在节点设置中修改");
            if (detail.contains("enrollment was rejected")) result.put("failure", "接入申请已被拒绝，请在高级设置中重置节点身份");
            if (detail.contains("enrollment expired")) result.put("failure", "接入申请已过期，请重新确认");
        }
        if (live != null && "registration".equals(method) && !NodeConfig.isUserStopped(context)
                && (status.phase() == MiraNodeService.Phase.APPROVAL || status.phase() == MiraNodeService.Phase.CONNECTED)) {
            result.put("enrollmentId", live.enrollmentId()).put("verificationCode", live.code())
                    .put("nodeId", live.nodeId());
        }
        return result;
    }

    @Override public String getType(Uri uri) { return null; }
    @Override public Cursor query(Uri u, String[] p, String s, String[] a, String o) { throw new UnsupportedOperationException(); }
    @Override public int delete(Uri u, String s, String[] a) { throw new UnsupportedOperationException(); }
    @Override public int update(Uri u, ContentValues v, String s, String[] a) { throw new UnsupportedOperationException(); }
    @Override public Uri insert(Uri u, ContentValues v) { throw new UnsupportedOperationException(); }
}
