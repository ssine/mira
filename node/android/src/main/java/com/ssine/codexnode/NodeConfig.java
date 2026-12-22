package com.ssine.codexnode;

import android.content.Context;
import android.content.SharedPreferences;
import android.os.Build;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.Locale;

final class NodeConfig {
    static final String PREFS = "codex_node";
    static final String KEY_SERVER = "server_url";
    static final String KEY_NODE = "node_key";
    static final String KEY_MODE = "privilege_mode";
    static final String KEY_AUTO_START = "auto_start";
    static final String KEY_USER_STOPPED = "user_stopped";

    final String serverUrl;
    final String nodeKey;
    final String requestedMode;
    final boolean autoStart;

    NodeConfig(String serverUrl, String nodeKey, String requestedMode, boolean autoStart) {
        this.serverUrl = serverUrl.trim().replaceAll("/+$", "");
        this.nodeKey = nodeKey.trim();
        this.requestedMode = requestedMode;
        this.autoStart = autoStart;
    }

    static NodeConfig load(Context context) {
        SharedPreferences prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
        String mode = prefs.getString(KEY_MODE, "app");
        // Retire the implicit su probe. Keep the key, approval and start policy intact.
        if ("auto".equals(mode)) {
            mode = "app";
            prefs.edit().putString(KEY_MODE, mode).apply();
        }
        return new NodeConfig(
                prefs.getString(KEY_SERVER, "http://127.0.0.1:8787"),
                prefs.getString(KEY_NODE, defaultNodeKey()),
                mode,
                prefs.getBoolean(KEY_AUTO_START, false));
    }

    void save(Context context) {
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit()
                .remove(ConsoleStateProvider.SETUP)
                .putString(KEY_SERVER, serverUrl)
                .putString(KEY_NODE, nodeKey)
                .putString(KEY_MODE, requestedMode)
                .putBoolean(KEY_AUTO_START, autoStart)
                .apply();
    }

    static boolean supportsMaintenance() {
        return Build.VERSION.SDK_INT >= 30 && "vivo".equalsIgnoreCase(Build.MANUFACTURER)
                && "V2436A".equalsIgnoreCase(Build.MODEL);
    }

    boolean usesShell() {
        return "shell".equals(requestedMode) || "rootd".equals(requestedMode);
    }

    static boolean isUserStopped(Context context) {
        return context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
                .getBoolean(KEY_USER_STOPPED, false);
    }

    static void setUserStopped(Context context, boolean value) {
        SharedPreferences.Editor editor = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit();
        if (!value) editor.remove(ConsoleStateProvider.SETUP);
        editor.putBoolean(KEY_USER_STOPPED, value).apply();
    }

    String validate() {
        if (!(serverUrl.startsWith("http://") || serverUrl.startsWith("https://"))) {
            return "服务器地址须以 http:// 或 https:// 开头";
        }
        if (nodeKey.isEmpty() || nodeKey.length() > 200) {
            return "节点标识须为 1 到 200 个字符";
        }
        if (usesShell() && Build.VERSION.SDK_INT < 30) return "ADB Shell 需要 Android 11 或更高版本";
        if ("rootd".equals(requestedMode) && !supportsMaintenance()) {
            return "此设备不支持已保存的配置，请重新选择运行模式";
        }
        if (!usesShell() && !"root".equals(requestedMode) && !"app".equals(requestedMode)) {
            return "请重新选择运行模式";
        }
        return null;
    }

    File writeRuntimeFile(Context context, String effectiveMode, int bridgePort,
                          String bridgeToken) throws IOException, JSONException {
        JSONArray roots = new JSONArray();
        roots.put("/");

        JSONObject value = new JSONObject();
        value.put("serverUrl", serverUrl);
        value.put("identityFile", new File(context.getNoBackupFilesDir(), "identity.json").getAbsolutePath());
        value.put("nodeKey", nodeKey);
        value.put("allowedRoots", roots);
        value.put("heartbeatSeconds", 3);
        value.put("privilegeMode", effectiveMode);
        value.put("exitWithParent", true);
        // Root still needs app APIs for Unicode input and permission-safe
        // telemetry. The bridge retains its per-launch token in both modes.
        value.put("bridgeUrl", "http://127.0.0.1:" + bridgePort);
        value.put("bridgeToken", bridgeToken);
        value.put("rootdControlSocket",
                new File(context.getNoBackupFilesDir(), "rootd-control.sock").getAbsolutePath());

        File destination = new File(context.getNoBackupFilesDir(), "node-config.json");
        File temporary = new File(context.getNoBackupFilesDir(), "node-config.json.tmp");
        byte[] encoded = value.toString().getBytes(StandardCharsets.UTF_8);
        try (FileOutputStream output = new FileOutputStream(temporary)) {
            output.write(encoded);
            output.getFD().sync();
        }
        if (!temporary.setReadable(false, false)
                || !temporary.setReadable(true, true)
                || !temporary.setWritable(false, false)
                || !temporary.setWritable(true, true)) {
            throw new IOException("Could not restrict runtime config permissions");
        }
        if (!temporary.renameTo(destination)) {
            throw new IOException("Could not install runtime config");
        }
        return destination;
    }

    static boolean resetIdentity(Context context) {
        return new File(context.getNoBackupFilesDir(), "identity.json").delete();
    }

    private static String defaultNodeKey() {
        String label = (Build.MANUFACTURER + "-" + Build.MODEL).toLowerCase(Locale.ROOT);
        label = label.replaceAll("[^a-z0-9._-]+", "-").replaceAll("^-+|-+$", "");
        if (label.isEmpty()) {
            label = "android";
        }
        return "mira-android:" + label;
    }
}
