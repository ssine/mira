package com.ssine.codexnode;

import java.net.URI;

// Keep native notification targets and the WebView listener on the same origin.
final class ConsoleOrigin {
    private ConsoleOrigin() {}
    static String originOf(String value) {
        try {
            URI uri = new URI(value);
            if (!"https".equals(uri.getScheme()) && !(BuildConfig.DEBUG && "http".equals(uri.getScheme()))) return "";
            if (uri.getHost() == null || uri.getRawUserInfo() != null) return "";
            int port = uri.getPort();
            if (port == 0 || port > 65535) return "";
            return uri.getScheme() + "://" + uri.getHost().toLowerCase(java.util.Locale.ROOT)
                    + (port < 0 || port == (uri.getScheme().equals("https") ? 443 : 80) ? "" : ":" + port);
        } catch (Exception error) { return ""; }
    }
    static boolean matches(String server, String link) {
        String origin = originOf(server);
        return !origin.isEmpty() && origin.equals(originOf(link));
    }
}
