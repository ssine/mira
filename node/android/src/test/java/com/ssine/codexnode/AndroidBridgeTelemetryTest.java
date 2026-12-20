package com.ssine.codexnode;

import static org.junit.Assert.*;
import static org.robolectric.Shadows.shadowOf;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.os.PowerManager;

import org.json.JSONObject;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.HashSet;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 35)
public class AndroidBridgeTelemetryTest {
    @Test public void statusProbeTracksScreenAndNetworkWithoutCollectingFullStatus() throws Exception {
        Context context = RuntimeEnvironment.getApplication();
        PowerManager power = context.getSystemService(PowerManager.class);
        ConnectivityManager connectivity = context.getSystemService(ConnectivityManager.class);
        var before = new HashSet<>(shadowOf(connectivity).getNetworkCallbacks());
        AndroidBridgeServer bridge = new AndroidBridgeServer(context, null, "fixture");
        int port = bridge.start();
        try {
            shadowOf(power).setIsInteractive(false);
            JSONObject idle = read(port, true);
            assertFalse(idle.getBoolean("interactive"));
            assertTrue(idle.has("androidPermissions"));
            assertFalse(idle.has("disk"));
            assertFalse(idle.has("display"));
            assertFalse(idle.has("battery"));
            assertFalse(idle.has("focus"));
            var added = new HashSet<>(shadowOf(connectivity).getNetworkCallbacks());
            added.removeAll(before);
            assertEquals(1, added.size());
            added.iterator().next().onLinkPropertiesChanged(null, new LinkProperties());
            shadowOf(power).setIsInteractive(true);
            JSONObject awake = read(port, true);
            assertTrue(awake.getBoolean("interactive"));
            assertTrue(awake.getLong("networkRevision") > idle.getLong("networkRevision"));
            JSONObject full = read(port, false);
            assertTrue(full.has("disk"));
            assertTrue(full.has("display"));
            assertTrue(full.has("androidPermissions"));
        } finally {
            bridge.close();
        }
        assertEquals(before, shadowOf(connectivity).getNetworkCallbacks());
    }

    private JSONObject read(int port, boolean probe) throws Exception {
        HttpURLConnection request = (HttpURLConnection)
                new URL("http://127.0.0.1:" + port + "/v1/status").openConnection();
        request.setConnectTimeout(3000);
        request.setReadTimeout(3000);
        request.setRequestProperty("Authorization", "Bearer fixture");
        request.setDoOutput(true);
        try {
            try (var output = request.getOutputStream()) {
                output.write(new JSONObject().put("probe", probe).toString().getBytes(StandardCharsets.UTF_8));
            }
            assertEquals(200, request.getResponseCode());
            try (var input = request.getInputStream()) {
                return new JSONObject(new String(input.readAllBytes(), StandardCharsets.UTF_8));
            }
        } finally {
            request.disconnect();
        }
    }
}
