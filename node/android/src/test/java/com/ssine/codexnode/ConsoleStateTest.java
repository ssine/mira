package com.ssine.codexnode;

import static org.junit.Assert.*;
import static org.robolectric.Shadows.shadowOf;

import android.app.Activity;
import android.app.AlertDialog;
import android.app.Application;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Bundle;
import android.webkit.WebView;

import org.json.JSONObject;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.util.ReflectionHelpers;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 35)
public class ConsoleStateTest {
    private static final String SERVER = "https://mira.example";
    private static final String ID = "abcdef01-2024-4000-8000-aabbccddeeff";
    private Application app;

    @Before public void setup() {
        app = RuntimeEnvironment.getApplication();
        app.getSharedPreferences(NodeConfig.PREFS, Context.MODE_PRIVATE).edit().clear().commit();
        app.getSharedPreferences("mira_completion_notifications", Context.MODE_PRIVATE).edit().clear().commit();
    }

    private JSONObject request(String method) {
        return ConsoleStateProvider.request(app, method, SERVER, null);
    }

    private void configure() {
        Bundle data = new Bundle();
        data.putString("url", SERVER);
        ConsoleStateProvider.request(app, "setServer", "", data);
    }

    @Test public void firstLoginAndConsoleOnlyNeverStartTheNode() {
        configure();
        assertEquals("offer", request("context").optString("setup"));
        request("resume");
        request("skip");
        request("resume");
        new BootReceiver().onReceive(app, new android.content.Intent(android.content.Intent.ACTION_MY_PACKAGE_REPLACED));
        assertEquals("console", request("context").optString("setup"));
        assertTrue(NodeConfig.isUserStopped(app));
        assertNull(shadowOf(app).getNextStartedService());
        assertThrows(IllegalStateException.class, () ->
                ConsoleStateProvider.request(app, "context", "https://elsewhere.example", null));
    }

    @Test public void nativeChoiceDoesNotGrantNotificationPermissionOrStartUntilConfirmed() {
        configure();
        try (var owner = Robolectric.buildActivity(Activity.class).setup()) {
            Activity activity = owner.get();
            var setup = new ConsoleSetup(activity, SERVER);
            AlertDialog dialog = setup.confirm(request("confirmation"), result -> assertFalse(result.optBoolean("connect")));
            dialog.getButton(AlertDialog.BUTTON_NEGATIVE).performClick();
            shadowOf(android.os.Looper.getMainLooper()).idle();
            assertEquals("console", request("context").optString("setup"));
            assertThrows(IllegalStateException.class, () -> request("permission"));
            assertNull(shadowOf(app).getNextStartedService());
            dialog = new ConsoleSetup(activity, SERVER).confirm(request("confirmation"), result -> assertTrue(result.optBoolean("connect")));
            dialog.getButton(AlertDialog.BUTTON_POSITIVE).performClick();
            assertEquals("configured", request("context").optString("setup"));
            assertEquals("app", NodeConfig.load(app).requestedMode);
            assertNotNull(shadowOf(app).getNextStartedService());
        }
    }

    @Test public void returningToConsoleNeverRestartsLiveNode() {
        new NodeConfig(SERVER, "phone", "app", true).save(app);
        ReflectionHelpers.setStaticField(MiraNodeService.class, "running", true);
        try {
            request("resume");
            new BootReceiver().onReceive(app, new android.content.Intent(android.content.Intent.ACTION_BOOT_COMPLETED));
            request("resume");
            assertNull(shadowOf(app).getNextStartedService());
        } finally {
            ReflectionHelpers.setStaticField(MiraNodeService.class, "running", false);
        }
        request("resume");
        assertEquals("com.ssine.codexnode.ENSURE", shadowOf(app).getNextStartedService().getAction());
    }

    @Test public void staleConfirmationAfterSettingsChangeIsRejected() {
        configure();
        Bundle options = new Bundle();
        options.putString("key", "test-phone");
        options.putString("setup", "offer");
        options.putString("originalMode", "app");
        new NodeConfig(SERVER, "test-phone", "shell", false).save(app);
        assertThrows(IllegalStateException.class, () -> ConsoleStateProvider.request(app, "connect", SERVER, options));
        assertNull(shadowOf(app).getNextStartedService());
    }

    @Test public void confirmationUsesNativeSettingsAndHonorsManualStop() {
        configure();
        Bundle data = new Bundle();
        data.putString("setup", "offer");
        data.putString("originalMode", "app");
        data.putString("key", "test-phone");
        data.putString("mode", "root");
        data.putBoolean("auto", true);
        ConsoleStateProvider.request(app, "connect", SERVER, data);
        assertEquals("configured", request("context").optString("setup"));
        NodeConfig saved = NodeConfig.load(app);
        assertEquals("app", saved.requestedMode);
        assertEquals("test-phone", saved.nodeKey);
        assertTrue(saved.autoStart);
        assertFalse(NodeConfig.isUserStopped(app));
        assertNotNull(shadowOf(app).getNextStartedService());
        MiraNodeService.stop(app);
        request("resume");
        assertNull(shadowOf(app).getNextStartedService());
    }

    @Test public void legacyInstallAndLivePreferencesRemainInMainProcess() {
        new NodeConfig(SERVER, "phone", "shell", false).save(app);
        assertEquals("configured", request("context").optString("setup"));
        assertEquals("ADB Shell", request("context").optString("mode"));
        assertFalse(request("context").has("enrollmentId"));
        assertFalse(request("context").has("verificationCode"));
        assertFalse(request("context").has("token"));
        request("resume");
        assertNull(shadowOf(app).getNextStartedService());
        new NodeConfig("https://changed.example", "new-phone", "app", false).save(app);
        assertThrows(IllegalStateException.class, () -> request("context"));
    }

    @Test public void requiresExactStructuredWorkerEvents() throws Exception {
        NodeConfig config = new NodeConfig(SERVER, "phone", "app", false);
        JSONObject event = new JSONObject().put("message", "Mira Node registration failed")
                .put("error", "waiting for administrator approval; verification code 000001")
                .put("enrollmentId", ID).put("verificationCode", "000001");
        var pending = MiraNodeService.Registration.parse(config, event);
        assertEquals(ID, pending.enrollmentId());
        assertEquals("000001", pending.code());
        assertNull(MiraNodeService.Registration.parse(config, event.put("verificationCode", "999999")));
        event.put("verificationCode", "000001");
        assertNull(MiraNodeService.Registration.parse(config, event.put("enrollmentId", "../other")));
        assertNull(MiraNodeService.Registration.parse(config, event.put("enrollmentId", ID).put("message", "error")));
        event.put("message", "registered Mira Node").put("nodeId", ID).put("nodeKey", "wrong");
        assertNull(MiraNodeService.Registration.parse(config, event));
        assertEquals(ID, MiraNodeService.Registration.parse(config, event.put("nodeKey", "phone")).nodeId());
    }

    @Test public void serverAddressMustBeOneOrigin() {
        assertEquals(SERVER, ConsoleSetup.normalize(" Mira.Example/ "));
        assertEquals(SERVER, ConsoleSetup.normalize(SERVER + ":443/"));
        assertEquals("", ConsoleSetup.normalize("https://u:p@mira.example"));
        assertEquals("", ConsoleSetup.normalize(SERVER + "/some-path"));
        assertEquals("", ConsoleSetup.normalize(SERVER + "?x=1"));
        assertEquals("", ConsoleSetup.normalize("javascript:alert(1)"));
    }

    @Test public void decisionLinksOpenInTheColdAndWarmConsole() {
        configure();
        String decision = SERVER + "/?view=inbox&decision=" + ID;
        Intent launch = new Intent(app, ConsoleActivity.class)
                .putExtra("serverUrl", SERVER).putExtra("consoleLink", decision);
        try (var owner = Robolectric.buildActivity(ConsoleActivity.class, launch).setup()) {
            ConsoleActivity console = owner.get();
            WebView web = ReflectionHelpers.getField(console, "web");
            assertEquals(decision, shadowOf(web).getLastLoadedUrl());
            ReflectionHelpers.setField(console, "ready", true);
            String next = SERVER + "/?view=bot&bot=office";
            console.onNewIntent(new Intent().putExtra("serverUrl", SERVER).putExtra("consoleLink", next));
            String script = shadowOf(web).getLastEvaluatedJavascript();
            assertTrue(script.contains("mira:native-link"));
            assertTrue(script.contains(JSONObject.quote(next)));
            assertEquals(decision, shadowOf(web).getLastLoadedUrl());
            web.evaluateJavascript("/* editor */", null);
            console.onNewIntent(new Intent().putExtra("serverUrl", SERVER)
                    .putExtra("consoleLink", "https://mira.example.invalid/"));
            assertEquals("/* editor */", shadowOf(web).getLastEvaluatedJavascript());
        }
    }

    @Test public void privateProviderBelongsToNodeProcess() throws Exception {
        PackageManager pm = app.getPackageManager();
        var provider = pm.getProviderInfo(new ComponentName(app, ConsoleStateProvider.class), 0);
        assertFalse(provider.exported);
        assertEquals(pm.getServiceInfo(new ComponentName(app, MiraNodeService.class), 0).processName,
                provider.processName);
    }
}
