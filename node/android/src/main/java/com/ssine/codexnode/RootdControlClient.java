package com.ssine.codexnode;

import android.content.Context;
import android.net.LocalSocket;
import android.net.LocalSocketAddress;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;

/** One-request client for the app-private Go Node rootd control socket. */
final class RootdControlClient {
    private RootdControlClient() {}

    static JSONObject request(Context context, JSONObject request) throws Exception {
        File socketPath = new File(context.getNoBackupFilesDir(), "rootd-control.sock");
        try (LocalSocket socket = new LocalSocket()) {
            socket.connect(new LocalSocketAddress(
                    socketPath.getAbsolutePath(),
                    LocalSocketAddress.Namespace.FILESYSTEM));
            socket.setSoTimeout("status".equals(request.optString("action")) ? 1500 : 180_000);
            OutputStream output = socket.getOutputStream();
            output.write((request.toString() + "\n").getBytes(StandardCharsets.UTF_8));
            output.flush();
            BufferedReader reader = new BufferedReader(
                    new InputStreamReader(socket.getInputStream(), StandardCharsets.UTF_8));
            String line = reader.readLine();
            if (line == null) throw new Exception("rootd control returned no response");
            JSONObject response = new JSONObject(line);
            if (!response.optBoolean("ok", false)) {
                throw new Exception(response.optString("error", "rootd control failed"));
            }
            return response;
        }
    }
}
