package com.ssine.codexnode;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.database.Cursor;
import android.net.Uri;
import android.os.Binder;
import android.os.Bundle;

/** One-way proof from the worker. No data, credentials or commands are exposed. */
public final class ShellProofProvider extends ContentProvider {
    @Override public boolean onCreate() { return true; }

    @Override public Bundle call(String method, String arg, Bundle extras) {
        if (Binder.getCallingUid() != 2000 || !"confirm".equals(method)
                || arg == null || !arg.matches("[0-9a-f]{64}")) {
            throw new SecurityException("Only the Android shell can attest a launch");
        }
        WirelessShell shell = MiraNodeService.shell();
        if (shell != null) shell.attest(arg);
        return Bundle.EMPTY;
    }

    @Override public String getType(Uri uri) { return null; }
    @Override public Cursor query(Uri u, String[] p, String s, String[] a, String o) { return null; }
    @Override public int delete(Uri u, String s, String[] a) { throw new UnsupportedOperationException(); }
    @Override public int update(Uri u, ContentValues v, String s, String[] a) { throw new UnsupportedOperationException(); }
    @Override public Uri insert(Uri u, ContentValues v) { throw new UnsupportedOperationException(); }
}
