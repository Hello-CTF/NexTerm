package com.wails.app;

import android.content.Context;
import android.database.Cursor;
import android.net.Uri;
import android.os.Build;
import android.os.Environment;
import android.provider.MediaStore;
import android.util.Log;

import java.io.File;

/** The folders of downloads in the shared Downloads collection (Download/NexTerm). */
final class DownloadFolders {
    private static final String TAG = "DownloadFolders";

    private DownloadFolders() {
    }

    /**
     * Whether a downloaded folder can appear as Download/NexTerm/name without mixing with another one: "free" or
     * "taken", and "unsupported" before Android 10, where publishing needs the storage permission.
     */
    static String state(Context context, String name) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return "unsupported";
        if (!DocumentFolders.isSegment(name)) return "taken";
        if (publicFile(name).exists()) return "taken";
        // Android 10 hides the file system, and a folder of another app stays unknown there.
        String prefix = Environment.DIRECTORY_DOWNLOADS + "/NexTerm/" + name + "/";
        String pattern = prefix.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_") + "%";
        Uri downloads = MediaStore.Downloads.EXTERNAL_CONTENT_URI;
        try (Cursor cursor = context.getContentResolver().query(downloads, new String[]{MediaStore.MediaColumns._ID},
                MediaStore.MediaColumns.RELATIVE_PATH + " LIKE ? ESCAPE '\\'", new String[]{pattern}, null)) {
            return cursor != null && cursor.moveToFirst() ? "taken" : "free";
        } catch (RuntimeException e) {
            Log.w(TAG, "Downloads cannot be searched", e);
            return "free";
        }
    }

    /** Create Download/NexTerm/path, a folder without files, which MediaStore cannot hold; possible from Android 11. */
    static boolean create(String path) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R || path == null) return false;
        for (String segment : path.split("/", -1)) if (!DocumentFolders.isSegment(segment)) return false;
        File dir = publicFile(path);
        return dir.isDirectory() || dir.mkdirs();
    }

    private static File publicFile(String path) {
        return new File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "NexTerm/" + path);
    }
}
