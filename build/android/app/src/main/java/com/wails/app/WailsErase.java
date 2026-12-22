package com.wails.app;

import android.app.ActivityManager;
import android.app.NotificationManager;
import android.content.Context;
import android.os.Process;
import android.util.Log;

import java.io.File;
import java.nio.file.Files;
import java.security.KeyStore;
import java.util.Collections;

/**
 * Finishes "Sign out and erase local data". The Go side writes a marker once the user confirmed twice
 * (internal/platform/reset.go) and erases its own files; the rest of what the app stored is out of its reach: the
 * WebView profile, preferences, Keystore keys, notifications and scheduled work.
 */
final class WailsErase {
    private static final String TAG = "WailsErase";
    // The data directory of internal/platform/paths.go and LocalResetMarkerName of reset.go.
    private static final String MARKER = "nexterm/reset-pending";

    private WailsErase() {
    }

    /**
     * Without a marker this does nothing. With one, the system clears all data of the app, as "Clear storage" in the
     * system settings does; it also ends the process, so this normally does not return. The system does the work, so
     * it completes although this process is gone, and the marker is erased with the rest. When the system refuses (a
     * device policy can forbid it), what the Go side cannot reach is removed here, and the Go side removes its files at
     * its start. starting tells that this process has no WebView yet, so the files of the WebView can go too.
     */
    static void finishPending(Context context, boolean starting) {
        if (!new File(context.getFilesDir(), MARKER).exists()) return;
        try {
            ActivityManager manager = (ActivityManager) context.getSystemService(Context.ACTIVITY_SERVICE);
            if (manager != null && manager.clearApplicationUserData()) {
                // The old data must not be opened again in the moment before the system ends the process.
                Process.killProcess(Process.myPid());
                return;
            }
        } catch (RuntimeException e) {
            Log.e(TAG, "The system did not clear the app data", e);
        }
        Log.w(TAG, "The system refused to clear the app data; removing it here");
        deleteKeys();
        clearPreferences(context);
        NotificationManager notifications =
                (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (notifications != null) notifications.cancelAll();
        if (starting) deleteWebViewFiles(context);
    }

    /** Every key of this app, whatever its alias: the Keystore only shows an app its own. */
    private static void deleteKeys() {
        try {
            KeyStore store = KeyStore.getInstance("AndroidKeyStore");
            store.load(null);
            for (String alias : Collections.list(store.aliases())) {
                try {
                    store.deleteEntry(alias);
                } catch (Exception e) {
                    Log.e(TAG, "A Keystore key was not deleted", e);
                }
            }
        } catch (Exception e) {
            Log.e(TAG, "The Keystore could not be read", e);
        }
    }

    /** The WebView profile (site storage, cookies) and every cached file. */
    private static void deleteWebViewFiles(Context context) {
        File[] entries = context.getDataDir().listFiles();
        if (entries != null) {
            for (File entry : entries) if (entry.getName().startsWith("app_webview")) deleteTree(entry);
        }
        File[] cached = context.getCacheDir().listFiles();
        if (cached != null) for (File entry : cached) deleteTree(entry);
    }

    private static void deleteTree(File file) {
        // A link is deleted, never followed.
        if (!Files.isSymbolicLink(file.toPath())) {
            File[] children = file.listFiles();
            if (children != null) for (File child : children) deleteTree(child);
        }
        if (!file.delete()) Log.e(TAG, "A file was not deleted");
    }

    /** Every preference file of this app, found in its folder. */
    private static void clearPreferences(Context context) {
        File[] files = new File(context.getDataDir(), "shared_prefs").listFiles();
        if (files == null) return;
        for (File file : files) {
            String name = file.getName();
            if (!name.endsWith(".xml")) continue;
            name = name.substring(0, name.length() - 4);
            // Clearing first empties the copy in memory, which would be written back otherwise.
            boolean cleared = context.getSharedPreferences(name, Context.MODE_PRIVATE).edit().clear().commit();
            if (!context.deleteSharedPreferences(name) && !cleared) Log.e(TAG, "A preference file was not deleted");
        }
    }
}
