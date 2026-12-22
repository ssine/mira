package com.ssine.codexnode;

import android.app.Activity;
import android.app.AlertDialog;
import android.os.Build;
import android.os.Bundle;
import android.text.InputType;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import org.json.JSONObject;
import java.util.function.Consumer;

/** Android owns both confirmations. The page never supplies a device key, mode or server. */
final class ConsoleSetup {
    private final Activity activity;
    private final LinearLayout column;
    private final ScrollView scroll;
    private final String server;

    ConsoleSetup(Activity activity, String server) {
        this.activity = activity;
        this.server = server;
        scroll = new ScrollView(activity);
        column = new LinearLayout(activity);
        column.setOrientation(LinearLayout.VERTICAL);
        int unit = Math.round(activity.getResources().getDisplayMetrics().density * 8);
        column.setPadding(unit * 3, unit * 2, unit * 3, unit);
        scroll.addView(column);
    }

    private void label(String text) {
        TextView view = new TextView(activity);
        view.setText(text);
        view.setTextSize(15);
        column.addView(view);
    }

    private EditText field(String hint, String value) {
        EditText view = new EditText(activity);
        view.setHint(hint);
        view.setSingleLine();
        view.setText(value);
        column.addView(view);
        return view;
    }

    private CheckBox option(String text, boolean checked) {
        CheckBox view = new CheckBox(activity);
        view.setText(text);
        view.setChecked(checked);
        column.addView(view);
        return view;
    }

    static String normalize(String text) {
        String url = text.trim().replaceAll("/+$", "");
        if (!url.contains("://")) url = "https://" + url;
        String origin = ConsoleActivity.originOf(url);
        if (origin.isEmpty() || !(url.equalsIgnoreCase(origin)
                || (origin.startsWith("https://") && url.equalsIgnoreCase(origin + ":443")))) return "";
        return origin;
    }

    void chooseServer(Runnable advanced) {
        label("输入你的 Mira 服务器地址，下一步登录管理员账号。");
        EditText input = field("https://mira.example.com", server);
        input.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        AlertDialog dialog = new AlertDialog.Builder(activity).setTitle("连接 Mira").setView(scroll)
                .setPositiveButton("继续登录", null).setNegativeButton("设备设置", (d, w) -> advanced.run())
                .setOnCancelListener(d -> { if (server.isEmpty()) activity.finish(); }).create();
        dialog.show();
        dialog.getButton(AlertDialog.BUTTON_POSITIVE).setOnClickListener(v -> {
            String target = normalize(input.getText().toString());
            if (target.isEmpty()) { input.setError("请输入 HTTPS 站点地址，不含路径、参数或账号"); return; }
            Bundle data = new Bundle();
            data.putString("url", target);
            try {
                ConsoleStateProvider.request(activity, "setServer", server, data);
                dialog.dismiss();
                activity.recreate();
            } catch (RuntimeException error) { input.setError(error.getMessage()); }
        });
    }

    AlertDialog confirm(JSONObject state, Consumer<JSONObject> done) {
        boolean fresh = !"configured".equals(state.optString("setup"));
        label(server + "\n" + state.optString("device"));
        label("接入后，此服务器上的可信节点可在所选权限内访问本机文件、运行命令。请只连接你信任的服务器。");
        EditText key = field("设备标识", state.optString("nodeKey"));
        key.setEnabled(fresh);
        CheckBox shell = fresh && Build.VERSION.SDK_INT >= 30
                ? option("使用 ADB Shell（需另行配对）", false) : null;
        if (!fresh) label("运行模式 · " + state.optString("mode"));
        else label("默认使用普通应用权限。");
        CheckBox auto = option("开机或更新后自动启动节点", fresh || state.optBoolean("autoStart"));
        auto.setEnabled(fresh);
        CheckBox notifications = option("接收任务完成通知和系统提醒", state.optBoolean("enabled"));
        if (state.optBoolean("enabled")) notifications.setEnabled(false);
        AlertDialog dialog = new AlertDialog.Builder(activity).setTitle("将这台手机接入 Mira？").setView(scroll)
                .setPositiveButton("连接并进入", null).setNegativeButton(fresh ? "仅使用控制台" : "取消", (d, w) -> {
                    if (fresh) {
                        try { ConsoleStateProvider.request(activity, "skip", server, null); }
                        catch (RuntimeException ignored) { /* No consent, never start a node. */ }
                    }
                    done.accept(new JSONObject());
                }).setOnCancelListener(d -> done.accept(new JSONObject())).create();
        dialog.show();
        dialog.getButton(AlertDialog.BUTTON_POSITIVE).setOnClickListener(v -> {
            Bundle data = new Bundle();
            data.putString("key", key.getText().toString().trim());
            data.putBoolean("shell", shell != null && shell.isChecked());
            data.putBoolean("auto", auto.isChecked());
            data.putString("setup", state.optString("setup"));
            data.putString("originalMode", state.optString("originalMode"));
            try {
                JSONObject result = ConsoleStateProvider.request(activity, "connect", server, data);
                result.put("connect", true).put("notify", notifications.isChecked());
                dialog.dismiss();
                done.accept(result);
            } catch (Exception error) { key.setError(error.getMessage()); }
        });
        return dialog;
    }
}
