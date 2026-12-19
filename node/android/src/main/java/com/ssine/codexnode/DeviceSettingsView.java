package com.ssine.codexnode;

import android.annotation.SuppressLint;
import android.content.Context;
import android.graphics.Typeface;
import android.text.TextUtils;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;

/** Local settings stay available even when the console cannot connect. */
@SuppressLint("SetTextI18n")
final class DeviceSettingsView extends ScrollView {
    final TextView connection, execution, notice, mode, server, shellState, shellHint, maintenanceState;
    final View stripe;
    final LinearLayout shell, maintenance;
    final Switch useMaintenance, autoStart;
    final Button back, start, stop, developer, pair, port, startMaintenance, permissions, background,
            updates, diagnostics, advanced;
    private final LinearLayout content;
    private final int accent, muted, ink;

    DeviceSettingsView(Context context) {
        super(context);
        android.util.TypedValue color = new android.util.TypedValue();
        context.getTheme().resolveAttribute(android.R.attr.textColorPrimary, color, true);
        ink = color.resourceId != 0 ? context.getColor(color.resourceId) : color.data;
        accent = context.getColor(R.color.device_accent);
        muted = context.getColor(R.color.device_muted);
        setOnApplyWindowInsetsListener((view, insets) -> {
            view.setPadding(insets.getSystemWindowInsetLeft(), insets.getSystemWindowInsetTop(),
                    insets.getSystemWindowInsetRight(), insets.getSystemWindowInsetBottom());
            return insets;
        });
        content = column();
        addView(content);
        int side = dp(20);
        content.setPadding(side, dp(10), side, dp(28));

        LinearLayout header = horizontal(content);
        back = button(header, "‹");
        back.setContentDescription("返回");
        back.setGravity(Gravity.CENTER);
        back.setTextSize(30);
        back.setPadding(0, 0, 0, 0);
        back.setLayoutParams(new LinearLayout.LayoutParams(dp(48), dp(48)));
        expand(text(header, "设备设置", 24));
        secondary(header, "v" + BuildConfig.VERSION_NAME);

        LinearLayout banner = horizontal(content);
        banner.setBackgroundColor(context.getColor(R.color.device_surface));
        ((LinearLayout.LayoutParams) banner.getLayoutParams()).topMargin = dp(12);
        stripe = new View(context);
        banner.addView(stripe, dp(4), -1);
        LinearLayout info = column();
        info.setPadding(dp(16), dp(14), dp(16), dp(14));
        banner.addView(info);
        connection = text(info, "", 21);
        execution = text(info, "", 15);
        execution.setPadding(0, dp(4), 0, 0);
        notice = hint(info);
        notice.setTextIsSelectable(true);
        start = button(info, "");

        section("节点");
        mode = item("运行模式");
        server = item("服务器与节点标识");
        autoStart = toggle(content, "开机或更新后自动启动");

        shell = column();
        content.addView(shell);
        section(shell, "ADB Shell");
        shellState = text(shell, "", 16);
        shellHint = hint(shell);
        developer = button(shell, "打开开发者选项");
        pair = button(shell, "配对本机");
        port = button(shell, "手动输入连接端口");

        maintenance = column();
        shell.addView(maintenance);
        useMaintenance = toggle(maintenance, "使用维护服务");
        maintenanceState = hint(maintenance);
        startMaintenance = button(maintenance, "启动维护服务");

        section("系统");
        permissions = button(content, "应用权限");
        background = button(content, "后台运行与系统设置");
        updates = button(content, "检查更新");
        section("更多");
        diagnostics = button(content, "运行诊断");
        advanced = button(content, "高级设置");
        stop = button(content, "停止节点");
        stop.setTextColor(context.getColor(R.color.device_danger));
    }

    void setEditingEnabled(boolean enabled) {
        ((View) mode.getParent()).setEnabled(enabled);
        ((View) server.getParent()).setEnabled(enabled);
        useMaintenance.setEnabled(enabled);
    }

    void onModeClick(OnClickListener listener) {
        ((View) mode.getParent()).setOnClickListener(listener);
    }

    void onServerClick(OnClickListener listener) {
        ((View) server.getParent()).setOnClickListener(listener);
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    private LinearLayout column() {
        LinearLayout layout = new LinearLayout(getContext());
        layout.setOrientation(LinearLayout.VERTICAL);
        return layout;
    }

    private LinearLayout horizontal(LinearLayout parent) {
        LinearLayout row = new LinearLayout(getContext());
        row.setGravity(Gravity.CENTER_VERTICAL);
        parent.addView(row, -1, -2);
        return row;
    }

    private TextView text(LinearLayout parent, String title, int size) {
        TextView view = new TextView(getContext());
        view.setText(title);
        view.setTextSize(size);
        view.setTextColor(ink);
        parent.addView(view);
        return view;
    }

    private TextView secondary(LinearLayout parent, String title) {
        TextView view = text(parent, title, 14);
        view.setTextColor(muted);
        return view;
    }

    private TextView hint(LinearLayout parent) {
        TextView view = secondary(parent, "");
        view.setPadding(0, dp(5), 0, dp(4));
        return view;
    }

    private void section(String title) { section(content, title); }

    private void section(LinearLayout parent, String title) {
        TextView label = text(parent, title, 14);
        label.setPadding(0, dp(22), 0, dp(6));
        label.setTypeface(Typeface.DEFAULT_BOLD);
        label.setTextColor(accent);
    }

    private void expand(View view) {
        view.setLayoutParams(new LinearLayout.LayoutParams(0, -2, 1));
    }

    private TextView item(String title) {
        LinearLayout row = horizontal(content);
        row.setMinimumHeight(dp(50));
        row.setFocusable(true);
        android.util.TypedValue ripple = new android.util.TypedValue();
        getContext().getTheme().resolveAttribute(android.R.attr.selectableItemBackground, ripple, true);
        row.setBackgroundResource(ripple.resourceId);
        text(row, title, 16);
        TextView value = secondary(row, "");
        expand(value);
        value.setGravity(Gravity.END);
        value.setPadding(dp(12), 0, dp(10), 0);
        value.setSingleLine();
        value.setEllipsize(TextUtils.TruncateAt.END);
        TextView arrow = text(row, "›", 22);
        arrow.setTextColor(muted);
        arrow.setImportantForAccessibility(IMPORTANT_FOR_ACCESSIBILITY_NO);
        return value;
    }

    private Switch toggle(LinearLayout parent, String title) {
        Switch control = new Switch(getContext());
        control.setText(title);
        control.setTextSize(16);
        control.setMinHeight(dp(50));
        control.setSwitchPadding(dp(10));
        parent.addView(control, -1, -2);
        return control;
    }

    private Button button(LinearLayout parent, String title) {
        Button button = new Button(getContext(), null, android.R.attr.borderlessButtonStyle);
        button.setText(title);
        button.setTextSize(16);
        button.setAllCaps(false);
        button.setGravity(Gravity.START | Gravity.CENTER_VERTICAL);
        button.setMinHeight(dp(48));
        button.setPadding(0, dp(6), 0, dp(6));
        if (parent != content) button.setTextColor(accent);
        parent.addView(button, -1, -2);
        return button;
    }
}
