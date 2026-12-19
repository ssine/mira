package com.ssine.codexnode;

import static org.junit.Assert.*;

import android.app.AlertDialog;
import android.content.Context;
import android.content.SharedPreferences;
import android.view.View;
import android.view.ViewGroup;
import android.widget.EditText;
import android.widget.FrameLayout;

import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowAlertDialog;
import org.robolectric.shadows.ShadowBuild;
import org.robolectric.shadows.ShadowLooper;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 35)
public class DeviceSettingsTest {
    private Context context;
    private SharedPreferences prefs;

    @Before public void setUp() {
        context = RuntimeEnvironment.getApplication();
        prefs = context.getSharedPreferences(NodeConfig.PREFS, Context.MODE_PRIVATE);
        prefs.edit().clear().commit();
    }

    private static DeviceSettingsView view(MainActivity activity) {
        FrameLayout content = activity.findViewById(android.R.id.content);
        return (DeviceSettingsView) content.getChildAt(0);
    }

    private static void click(AlertDialog dialog, int which) {
        dialog.getButton(which).performClick();
        ShadowLooper.idleMainLooper();
    }

    private static void select(AlertDialog dialog, int which) {
        dialog.getListView().performItemClick(null, which, which);
        ShadowLooper.idleMainLooper();
    }

    private static void vivo() {
        ShadowBuild.setManufacturer("vivo");
        ShadowBuild.setModel("V2436A");
    }

    private NodeConfig saved(String mode) {
        NodeConfig config = new NodeConfig("https://example.test", "test", mode, false);
        config.save(context);
        return config;
    }

    @Test public void freshInstallAndLegacyAutoNeverSelectRoot() {
        assertEquals("app", NodeConfig.load(context).requestedMode);
        saved("auto");
        prefs.edit().putString("effective_mode", "root").putBoolean(NodeConfig.KEY_USER_STOPPED, true).apply();
        NodeConfig config = NodeConfig.load(context);
        assertEquals("app", config.requestedMode);
        assertEquals("app", prefs.getString(NodeConfig.KEY_MODE, ""));
        assertEquals("test", config.nodeKey);
        assertTrue(NodeConfig.isUserStopped(context));
        assertEquals("https://example.test", config.serverUrl);
        assertEquals("root", saved("root").requestedMode);
        assertEquals("root", NodeConfig.load(context).requestedMode);
    }

    @Test public void threeModesWithSeparateMaintenanceAndNoImplicitStart() {
        vivo();
        saved("app");
        NodeConfig.setUserStopped(context, true);
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            DeviceSettingsView ui = view(screen.get());
            assertFalse(ui.shell.isShown());
            ((View) ui.mode.getParent()).performClick();
            AlertDialog dialog = ShadowAlertDialog.getLatestAlertDialog();
            assertEquals(3, dialog.getListView().getCount());
            assertEquals("普通应用", dialog.getListView().getItemAtPosition(0));
            assertEquals("ADB Shell", dialog.getListView().getItemAtPosition(1));
            assertEquals("系统 Root", dialog.getListView().getItemAtPosition(2));
            select(dialog, 1);
            click(ShadowAlertDialog.getLatestAlertDialog(), AlertDialog.BUTTON_POSITIVE);
            assertEquals("shell", NodeConfig.load(context).requestedMode);
            assertTrue(ui.useMaintenance.isShown());
            assertFalse(ui.useMaintenance.isChecked());
            ui.useMaintenance.setChecked(true); // Dragging a Switch need not dispatch a click.
            click(ShadowAlertDialog.getLatestAlertDialog(), AlertDialog.BUTTON_NEGATIVE);
            assertFalse(ui.useMaintenance.isChecked());
            assertEquals("shell", NodeConfig.load(context).requestedMode);
            ui.useMaintenance.performClick();
            click(ShadowAlertDialog.getLatestAlertDialog(), AlertDialog.BUTTON_POSITIVE);
            assertEquals("rootd", NodeConfig.load(context).requestedMode);
            assertTrue(ui.useMaintenance.isChecked());
            assertFalse(ui.startMaintenance.isShown());
            ui.useMaintenance.performClick();
            click(ShadowAlertDialog.getLatestAlertDialog(), AlertDialog.BUTTON_POSITIVE);
            assertEquals("shell", NodeConfig.load(context).requestedMode);
            assertTrue(NodeConfig.isUserStopped(context));
        }
    }

    @Test public void otherDevicesSupportStandaloneShellOnly() {
        ShadowBuild.setManufacturer("vivo");
        ShadowBuild.setModel("Other");
        assertFalse(NodeConfig.supportsMaintenance());
        ShadowBuild.setManufacturer("Other");
        ShadowBuild.setModel("V2436A");
        assertNotNull(saved("rootd").validate());
        NodeConfig config = saved("shell");
        assertNull(config.validate());
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            DeviceSettingsView ui = view(screen.get());
            var status = new MiraNodeService.Status(MiraNodeService.Phase.CONNECTED, "shell", "");
            SettingsStatus.render(ui, config, true, status, "pair_required", "", false);
            assertTrue(ui.pair.isShown());
            assertFalse(ui.port.isShown());
            SettingsStatus.render(ui, config, true, status, "waiting_for_debugging", "", false);
            assertTrue(ui.port.isShown());
            SettingsStatus.render(ui, config, true, status, "ready", "", false);
            assertTrue(ui.execution.getText().toString().contains("2000"));
            assertFalse(ui.developer.isShown());
            assertFalse(ui.pair.isShown());
            assertFalse(ui.port.isShown());
            assertFalse(ui.maintenance.isShown());
        }
    }

    @Test @Config(qualifiers = "zh-rCN-w360dp-h740dp-night")
    public void rootRequiresReadyWorkerAndNeverReportsShellAsFallback() {
        vivo();
        NodeConfig config = saved("rootd");
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            DeviceSettingsView ui = view(screen.get());
            var status = new MiraNodeService.Status(MiraNodeService.Phase.CONNECTED, "rootd", "");
            SettingsStatus.render(ui, config, true, status, "pairing", "waiting_for_rootd", false);
            assertFalse(ui.startMaintenance.isShown());
            assertEquals("等待 ADB Shell", ui.execution.getText().toString());
            SettingsStatus.render(ui, config, true, status, "ready", "waiting_for_rootd", false);
            assertTrue(ui.startMaintenance.isShown());
            SettingsStatus.render(ui, config, true, status, "ready", "ready", false);
            assertTrue(ui.execution.getText().toString().contains("UID 0"));
            assertFalse(ui.startMaintenance.isShown());
            for (String state : new String[]{"unknown", "root_worker_unavailable", "checking", "waiting_for_rootd"}) {
                SettingsStatus.render(ui, config, true, status, "ready", state, false);
                assertFalse(ui.execution.getText().toString().contains("UID"));
            }
        }
    }

    @Test @Config(sdk = 28)
    public void olderAndroidDoesNotOfferUnsupportedShell() {
        vivo();
        assertFalse(NodeConfig.supportsMaintenance());
        assertNotNull(saved("shell").validate());
        saved("app");
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            ((View) view(screen.get()).mode.getParent()).performClick();
            assertEquals(2, ShadowAlertDialog.getLatestAlertDialog().getListView().getCount());
        }
    }

    @Test public void firstRunAndApprovalShowOnlyRelevantActions() {
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            DeviceSettingsView ui = view(screen.get());
            assertEquals("配置服务器", ui.start.getText().toString());
            assertFalse(ui.stop.isShown());
            assertFalse(ui.autoStart.isEnabled());
            NodeConfig config = saved("app");
            SettingsStatus.render(ui, config, true, new MiraNodeService.Status(
                    MiraNodeService.Phase.APPROVAL, "app", "waiting for administrator approval; verification code 000123"),
                    "", "", false);
            assertTrue(ui.notice.isShown());
            assertTrue(ui.notice.getText().toString().contains("000123"));
            assertFalse(ui.start.isShown());
            SettingsStatus.render(ui, config, true,
                    new MiraNodeService.Status(MiraNodeService.Phase.CONNECTED, "app", ""), "", "", false);
            assertEquals("已连接", ui.connection.getText().toString());
            assertFalse(ui.notice.isShown());
            assertFalse(ui.shell.isShown());
            ui.autoStart.setChecked(true);
            assertTrue(NodeConfig.load(context).autoStart);
            assertFalse(MiraNodeService.isRunning());
        }
    }

    @Test public void unsupportedSavedMaintenanceRequiresExplicitSelection() {
        ShadowBuild.setManufacturer("other");
        saved("rootd");
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            DeviceSettingsView ui = view(screen.get());
            assertFalse(ui.maintenance.isShown());
            assertFalse(ui.start.isShown());
            assertEquals("请重新选择", ui.mode.getText().toString());
            assertEquals("rootd", NodeConfig.load(context).requestedMode);
            ((View) ui.mode.getParent()).performClick();
            select(ShadowAlertDialog.getLatestAlertDialog(), 1);
            click(ShadowAlertDialog.getLatestAlertDialog(), AlertDialog.BUTTON_POSITIVE);
            assertEquals("shell", NodeConfig.load(context).requestedMode);
            assertTrue(ui.start.isShown());
        }
    }

    @Test public void invalidServerAndCancelledResetLeavePreferencesIntact() {
        saved("app");
        try (ActivityController<MainActivity> screen = Robolectric.buildActivity(MainActivity.class).setup()) {
            DeviceSettingsView ui = view(screen.get());
            ((View) ui.server.getParent()).performClick();
            ShadowLooper.idleMainLooper();
            AlertDialog dialog = ShadowAlertDialog.getLatestAlertDialog();
            EditText input = firstInput(dialog.getWindow().getDecorView());
            assertNotNull(input);
            input.setText("invalid");
            click(dialog, AlertDialog.BUTTON_POSITIVE);
            assertTrue(dialog.isShowing());
            assertEquals("https://example.test", NodeConfig.load(context).serverUrl);
            dialog.dismiss();
            ui.advanced.performClick();
            select(ShadowAlertDialog.getLatestAlertDialog(), 0);
            click(ShadowAlertDialog.getLatestAlertDialog(), AlertDialog.BUTTON_NEGATIVE);
            assertFalse(NodeConfig.isUserStopped(context));
        }
    }

    private static EditText firstInput(View view) {
        if (view instanceof EditText input) return input;
        if (view instanceof ViewGroup group) {
            for (int i = 0; i < group.getChildCount(); i++) {
                EditText found = firstInput(group.getChildAt(i));
                if (found != null) return found;
            }
        }
        return null;
    }
}
