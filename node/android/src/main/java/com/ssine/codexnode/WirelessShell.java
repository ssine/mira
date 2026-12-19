package com.ssine.codexnode;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.nsd.NsdManager;
import android.net.nsd.NsdServiceInfo;
import android.os.SystemClock;

import org.json.JSONException;
import org.json.JSONObject;

import java.net.Inet4Address;
import java.net.InetAddress;
import java.util.ArrayList;
import java.util.List;

/** Local service-interface pairing UI and Android service discovery. */
final class WirelessShell {
    private static final String CONNECT = "_adb-tls-connect._tcp";
    private final Context context;
    private final NsdManager nsd;
    private NsdManager.DiscoveryListener listener;
    private long discoveryStarted;
    private String serviceName;
    private int discoveredPort;
    private int manualPort;
    private long manualUntil;
    private String code;
    private int pairPort;
    private long expires;
    private String proof;
    private String state = "waiting_for_approval";
    private boolean closed;

    WirelessShell(Context context) {
        this.context = context.getApplicationContext();
        nsd = context.getSystemService(NsdManager.class);
    }

    synchronized void attest(String digest) {
        if (!closed && "starting".equals(state)) proof = digest;
    }

    synchronized boolean submit(int connect, int pairing, String pin) {
        if (closed || "stopped".equals(state) || "ready".equals(state) || "pairing".equals(state)) return false;
        // Ports change. A manual override is temporary and never stored.
        manualPort = connect;
        manualUntil = SystemClock.elapsedRealtime() + 90000;
        pairPort = pairing;
        code = pin;
        expires = SystemClock.elapsedRealtime() + 60000;
        return true;
    }

    synchronized JSONObject exchange(JSONObject request) throws JSONException {
        if (closed) throw new IllegalStateException("Shell mode stopped");
        String expected = request.optString("proof", "");
        if (!expected.isEmpty()) {
            boolean confirmed = expected.equals(proof);
            if (confirmed) proof = null;
            return new JSONObject().put("confirmed", confirmed);
        }
        state = request.getString("state");
        long now = SystemClock.elapsedRealtime();
        if ("ready".equals(state) || "stopped".equals(state)) {
            stopDiscovery();
            manualPort = 0;
            code = null;
            proof = null;
            return new JSONObject();
        }
        proof = null;
        if ("starting".equals(state) || "pairing".equals(state)) return new JSONObject();
        if (now >= expires) code = null;
        List<InetAddress> local = wifiAddresses();
        if (listener != null && now - discoveryStarted > 45000) stopDiscovery();
        if ("pair_required".equals(state) || "pair_failed".equals(state)) stopDiscovery();
        else if (listener == null && now - discoveryStarted > 5000 && !local.isEmpty()) discover();
        int port = manualPort > 0 && now < manualUntil ? manualPort : discoveredPort;
        JSONObject result = new JSONObject().put("appId", context.getPackageName()).put("port", port);
        if (!local.isEmpty()) result.put("ip", local.get(0).getHostAddress());
        if (code != null) {
            result.put("pairPort", pairPort).put("code", code);
            code = null;
        }
        return result;
    }

    synchronized String description() {
        if (code != null && SystemClock.elapsedRealtime() < expires) return "Pairing requested";
        switch (state) {
            case "ready": return "Service interface ready · UID 2000 · Wireless debugging can now be turned off";
            case "waiting_for_approval": return "Waiting for Mira Server approval";
            case "stopped": return "Service interface stopped. Check Mira Server approval.";
            case "pair_required": return "Pair this phone to open the service interface";
            case "pairing": return "Pairing with this phone…";
            case "pair_failed": return "Pairing failed. Use a new pairing code and its pairing port.";
            case "starting": return "Opening the service interface…";
            case "start_failed": return "Service interface unavailable. Check the connection port or pair again.";
            default: return "Waiting for the system service interface. Enter the connection port if discovery fails.";
        }
    }

    synchronized boolean ready() { return "ready".equals(state) && !closed; }

    synchronized void close() {
        closed = true;
        code = proof = null;
        stopDiscovery();
    }

    private List<InetAddress> wifiAddresses() {
        List<InetAddress> result = new ArrayList<>();
        ConnectivityManager cm = context.getSystemService(ConnectivityManager.class);
        try {
            for (Network n : cm.getAllNetworks()) {
                NetworkCapabilities caps = cm.getNetworkCapabilities(n);
                if (caps == null || !caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) continue;
                LinkProperties links = cm.getLinkProperties(n);
                if (links == null) continue;
                for (LinkAddress address : links.getLinkAddresses()) {
                    if (address.getAddress() instanceof Inet4Address) result.add(address.getAddress());
                }
            }
        } catch (SecurityException ignored) { /* Manual loopback port still works. */ }
        return result;
    }

    private void stopDiscovery() {
        NsdManager.DiscoveryListener old = listener;
        listener = null;
        serviceName = null;
        discoveredPort = 0;
        if (old != null) {
            try { nsd.stopServiceDiscovery(old); } catch (RuntimeException ignored) {}
        }
    }

    private void discover() {
        discoveryStarted = SystemClock.elapsedRealtime();
        listener = new NsdManager.DiscoveryListener() {
            @Override public void onDiscoveryStarted(String type) {}
            @Override public void onDiscoveryStopped(String type) {}
            @Override public void onStopDiscoveryFailed(String type, int error) {}
            @Override public void onStartDiscoveryFailed(String type, int error) {
                synchronized (WirelessShell.this) {
                    if (listener == this) stopDiscovery();
                }
            }
            @Override public void onServiceLost(NsdServiceInfo info) {
                synchronized (WirelessShell.this) {
                    if (listener == this && info.getServiceName().equals(serviceName)) {
                        serviceName = null;
                        discoveredPort = 0;
                    }
                }
            }
            @Override public void onServiceFound(NsdServiceInfo info) {
                NsdManager.DiscoveryListener owner = this;
                try {
                    nsd.resolveService(info, new NsdManager.ResolveListener() {
                        @Override public void onResolveFailed(NsdServiceInfo service, int error) {}
                        @Override public void onServiceResolved(NsdServiceInfo service) {
                            // Never dial an advertised host. Accept a port only for this phone.
                            if (!wifiAddresses().contains(service.getHost())) return;
                            synchronized (WirelessShell.this) {
                                if (owner != listener) return;
                                discoveredPort = service.getPort();
                                serviceName = service.getServiceName();
                            }
                        }
                    });
                } catch (RuntimeException ignored) { /* Retry on the next discovery cycle. */ }
            }
        };
        try {
            nsd.discoverServices(CONNECT, NsdManager.PROTOCOL_DNS_SD, listener);
        } catch (RuntimeException ignored) { stopDiscovery(); }
    }
}
