package com.ssine.codexnode;

import android.content.Context;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.HexFormat;
import java.util.Map;

/** Extracts the packaged maintenance components into app-private storage. */
final class RootdAssets {
    private static final String[] FILES = {"mira-maintd", "mira-rootd"};
    private static final Map<String, String> SHA256 = Map.of(
            "mira-maintd", "fd83b32977a70eb733dd3a3ed44185c305e87200fb899d90f9c5f9e787555297",
            "mira-rootd", "c6cba15b9e9bec9a4475bdcff388e9ce1a7c22e75d08c381b7052f0d1c7bd79b");

    private RootdAssets() {}

    static File install(Context context) throws IOException {
        File directory = new File(context.getNoBackupFilesDir(), "rootd-assets");
        if (!directory.isDirectory() && !directory.mkdirs()) {
            throw new IOException("Could not create maintenance asset directory");
        }
        for (String name : FILES) {
            File target = new File(directory, name);
            File temporary = new File(directory, name + ".tmp");
            MessageDigest digest;
            try {
                digest = MessageDigest.getInstance("SHA-256");
            } catch (NoSuchAlgorithmException impossible) {
                throw new IOException("SHA-256 is unavailable", impossible);
            }
            try (InputStream input = context.getAssets().open("rootd/" + name);
                 FileOutputStream output = new FileOutputStream(temporary)) {
                byte[] buffer = new byte[32 * 1024];
                int count;
                while ((count = input.read(buffer)) >= 0) {
                    digest.update(buffer, 0, count);
                    output.write(buffer, 0, count);
                }
                output.getFD().sync();
            }
            String actual = HexFormat.of().formatHex(digest.digest());
            if (!SHA256.get(name).equals(actual)) {
                if (!temporary.delete()) temporary.deleteOnExit();
                throw new IOException("Maintenance asset checksum mismatch: " + name);
            }
            if (!temporary.renameTo(target)) {
                throw new IOException("Could not install maintenance asset " + name);
            }
        }
        return directory;
    }
}
