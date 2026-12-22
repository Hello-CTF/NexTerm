package com.wails.app;

import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.ContentResolver;
import android.content.Context;
import android.content.Intent;
import android.database.Cursor;
import android.net.Uri;
import android.provider.DocumentsContract;
import android.provider.DocumentsContract.Document;
import android.util.Log;

import androidx.annotation.Nullable;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Uploads of whole folders. The user picks a folder in the system picker, the page gets the list of the files below
 * it, and asks for a copy of one file at a time when its upload starts, so a large folder is never in the cache as a
 * whole. The page names a folder by a token and a file by its position in the list: it can reach nothing the user did
 * not pick.
 *
 * The state belongs to the process, like the bridge: an Activity can be recreated while an upload runs.
 */
final class DocumentFolders {
    private static final String TAG = "DocumentFolders";
    static final int REQUEST = 7020;
    // The same limit as a folder download (folderDownload.ts).
    private static final int MAX_ENTRIES = 19999;
    private static final int MAX_DEPTH = 100;
    /** Space a copy leaves free: Android misbehaves on a full disk. */
    private static final long RESERVED_BYTES = 64L * 1024 * 1024;

    private static final ExecutorService executor = Executors.newCachedThreadPool();
    private static final Map<String, Folder> folders = new ConcurrentHashMap<>();
    /** Waits for the picker; read and written on the UI thread only. */
    private static Answer pendingPick;

    interface Answer {
        void send(Object value);
    }

    private DocumentFolders() {
    }

    private static final class Folder {
        final Uri tree;
        volatile boolean released;
        volatile List<Item> files = new ArrayList<>();
        final Set<Integer> cancelled = ConcurrentHashMap.newKeySet();

        Folder(Uri tree) {
            this.tree = tree;
        }
    }

    private static final class Item {
        final Uri uri;
        final String name;
        final long size;
        final long modified;

        Item(Uri uri, String name, long size, long modified) {
            this.uri = uri;
            this.name = name;
            this.size = size;
            this.modified = modified;
        }
    }

    /** Run a method of window.wails that belongs here; false when it does not. The answer may come much later. */
    static boolean call(@Nullable Activity activity, String method, String payload, Answer answer) {
        switch (method) {
            case "pickFolder":
            case "listFolder":
            case "copyDocument":
            case "cancelDocument":
            case "releaseFolder":
                break;
            default:
                return false;
        }
        try {
            JSONArray args = new JSONArray(payload);
            if (method.equals("pickFolder")) {
                if (activity == null) answer.send(null);
                else activity.runOnUiThread(() -> pick(activity, answer));
                return true;
            }
            String token = args.getString(0);
            Folder folder = folders.get(token);
            if (method.equals("releaseFolder")) {
                folders.remove(token);
                if (folder != null) folder.released = true;
                answer.send(folder != null);
                return true;
            }
            if (folder == null || activity == null) {
                answer.send(null);
                return true;
            }
            if (method.equals("cancelDocument")) {
                folder.cancelled.add(args.getInt(1));
                answer.send(true);
                return true;
            }
            Context context = activity.getApplicationContext();
            int index = method.equals("copyDocument") ? args.getInt(1) : -1;
            // Clear an earlier cancel before the copy is queued, or it could swallow one that follows this request.
            if (index >= 0) folder.cancelled.remove(index);
            executor.execute(() -> {
                Object value = null;
                try {
                    value = index >= 0 ? copy(context, folder, index) : list(context, folder);
                } catch (Exception e) {
                    Log.e(TAG, method + " failed", e);
                }
                answer.send(value);
            });
        } catch (JSONException | RuntimeException e) {
            Log.e(TAG, method + " failed", e);
            answer.send(null);
        }
        return true;
    }

    private static void pick(Activity activity, Answer answer) {
        finishPick(null);
        pendingPick = answer;
        try {
            activity.startActivityForResult(new Intent(Intent.ACTION_OPEN_DOCUMENT_TREE)
                    .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION), REQUEST);
        } catch (ActivityNotFoundException | SecurityException e) {
            Log.w(TAG, "No folder picker", e);
            JSONObject failure = new JSONObject();
            try {
                failure.put("error", "unavailable");
            } catch (JSONException ignored) {
            }
            finishPick(failure);
        }
    }

    private static void finishPick(@Nullable Object value) {
        Answer answer = pendingPick;
        pendingPick = null;
        if (answer != null) answer.send(value);
    }

    /** The result of REQUEST: {token, name}, or null when the user picked nothing. */
    static void onActivityResult(Activity activity, int resultCode, @Nullable Intent data) {
        Uri tree = resultCode == Activity.RESULT_OK && data != null ? data.getData() : null;
        if (tree == null || !DocumentsContract.isTreeUri(tree) || pendingPick == null) {
            finishPick(null);
            return;
        }
        Context context = activity.getApplicationContext();
        Answer answer = pendingPick;
        pendingPick = null;
        executor.execute(() -> {
            Object value = null;
            try {
                String token = UUID.randomUUID().toString();
                value = new JSONObject().put("token", token).put("name", folderName(context, tree));
                folders.put(token, new Folder(tree));
            } catch (JSONException | RuntimeException e) {
                Log.e(TAG, "The picked folder cannot be used", e);
            }
            answer.send(value);
        });
    }

    /** The picker's result would reach the next Activity, whose page did not ask. */
    static void onDestroy() {
        finishPick(null);
    }

    private static String folderName(Context context, Uri tree) {
        Uri root = DocumentsContract.buildDocumentUriUsingTree(tree, DocumentsContract.getTreeDocumentId(tree));
        try (Cursor cursor = context.getContentResolver().query(root,
                new String[]{Document.COLUMN_DISPLAY_NAME}, null, null, null)) {
            if (cursor != null && cursor.moveToFirst() && isSegment(cursor.getString(0))) return cursor.getString(0);
        } catch (RuntimeException e) {
            Log.w(TAG, "The folder has no name", e);
        }
        return "folder";
    }

    /** Whether a name a provider reports is one plain path segment; any other could leave the target folder. */
    static boolean isSegment(@Nullable String name) {
        return name != null && !name.isEmpty() && !name.equals(".") && !name.equals("..")
                && name.indexOf('/') < 0 && name.indexOf('\0') < 0;
    }

    private static final class Pending {
        final String id;
        final String path;
        final int depth;

        Pending(String id, String path, int depth) {
            this.id = id;
            this.path = path;
            this.depth = depth;
        }
    }

    /**
     * Everything below the folder: {files: [[path, size, modified], ...], emptyDirs: [path], skipped: [{path, reason}],
     * tooMany}. size is -1 when the provider does not tell. reason is "name", "unreadable" or "virtual" (a cloud
     * document without content of its own). Null when the folder was released meanwhile.
     */
    @Nullable
    private static JSONObject list(Context context, Folder folder) throws JSONException {
        ContentResolver resolver = context.getContentResolver();
        List<Item> items = new ArrayList<>();
        JSONArray files = new JSONArray();
        JSONArray emptyDirs = new JSONArray();
        JSONArray skipped = new JSONArray();
        String rootId = DocumentsContract.getTreeDocumentId(folder.tree);
        Set<String> visited = new HashSet<>();
        visited.add(rootId);
        ArrayDeque<Pending> pending = new ArrayDeque<>();
        pending.add(new Pending(rootId, "", 0));
        int entries = 0;
        while (!pending.isEmpty()) {
            Pending dir = pending.poll();
            int children = 0;
            Uri uri = DocumentsContract.buildChildDocumentsUriUsingTree(folder.tree, dir.id);
            try (Cursor cursor = resolver.query(uri, new String[]{
                    Document.COLUMN_DOCUMENT_ID, Document.COLUMN_DISPLAY_NAME, Document.COLUMN_MIME_TYPE,
                    Document.COLUMN_SIZE, Document.COLUMN_LAST_MODIFIED, Document.COLUMN_FLAGS,
            }, null, null, null)) {
                if (cursor == null) throw new IllegalStateException("the provider returned nothing");
                while (cursor.moveToNext()) {
                    if (folder.released) return null;
                    children++;
                    String id = cursor.getString(0);
                    String name = cursor.getString(1);
                    if (id == null || !isSegment(name)) {
                        skipped.put(skip(dir.path + (name == null ? "?" : name.replace('\0', '?')), "name"));
                        continue;
                    }
                    String path = dir.path + name;
                    if (++entries > MAX_ENTRIES) return new JSONObject().put("tooMany", true);
                    if (Document.MIME_TYPE_DIR.equals(cursor.getString(2))) {
                        // A provider may list a folder below itself.
                        if (dir.depth >= MAX_DEPTH || !visited.add(id)) skipped.put(skip(path, "unreadable"));
                        else pending.add(new Pending(id, path + "/", dir.depth + 1));
                        continue;
                    }
                    if ((cursor.getInt(5) & Document.FLAG_VIRTUAL_DOCUMENT) != 0) {
                        skipped.put(skip(path, "virtual"));
                        continue;
                    }
                    long size = cursor.isNull(3) ? -1 : cursor.getLong(3);
                    long modified = cursor.isNull(4) ? 0 : cursor.getLong(4);
                    items.add(new Item(DocumentsContract.buildDocumentUriUsingTree(folder.tree, id), name, size, modified));
                    files.put(new JSONArray().put(path).put(size).put(modified));
                }
            } catch (RuntimeException e) {
                Log.w(TAG, "A folder cannot be listed", e);
                skipped.put(skip(dir.path.isEmpty() ? "." : dir.path, "unreadable"));
                continue;
            }
            if (children == 0 && !dir.path.isEmpty()) emptyDirs.put(dir.path.substring(0, dir.path.length() - 1));
        }
        folder.files = items;
        return new JSONObject().put("files", files).put("emptyDirs", emptyDirs).put("skipped", skipped)
                .put("tooMany", false);
    }

    private static JSONObject skip(String path, String reason) throws JSONException {
        return new JSONObject().put("path", path).put("reason", reason);
    }

    /**
     * Copy one listed file into the cache folder of picked files, which the Go side deletes after use and sweeps at the
     * next start (internal/platform/picked_files.go). {path}, or {error} being "space", "cancelled" or "unreadable";
     * nothing is left behind then.
     */
    private static JSONObject copy(Context context, Folder folder, int index) throws JSONException {
        List<Item> files = folder.files;
        if (index >= files.size()) return new JSONObject().put("error", "unreadable");
        Item item = files.get(index);
        File cache = new File(context.getCacheDir(), "wails-picker");
        cache.mkdirs();
        if (item.size > 0 && cache.getUsableSpace() - RESERVED_BYTES < item.size) {
            return new JSONObject().put("error", "space");
        }
        File dir = null;
        // Copies run side by side: a name another one took is tried again.
        for (int attempt = 0; attempt < 10 && dir == null; attempt++) {
            File candidate = new File(cache, "p" + System.nanoTime());
            if (candidate.mkdir()) dir = candidate;
        }
        if (dir == null) return new JSONObject().put("error", "space");
        File out = new File(dir, item.name);
        String error = "unreadable";
        try {
            if (!out.getCanonicalFile().getParentFile().equals(dir.getCanonicalFile())) throw new IOException("unsafe name");
            if (copyContent(context, folder, index, item.uri, out)) {
                // A retried upload continues only when the file it continues from looks the same.
                if (item.modified > 0) out.setLastModified(item.modified);
                error = null;
            } else {
                error = "cancelled";
            }
        } catch (IOException | RuntimeException e) {
            Log.w(TAG, "A document cannot be copied", e);
            if (cache.getUsableSpace() < RESERVED_BYTES / 2) error = "space";
        } finally {
            if (error != null) {
                out.delete();
                dir.delete();
            }
        }
        return error == null ? new JSONObject().put("path", out.getAbsolutePath()) : new JSONObject().put("error", error);
    }

    /** False when the copy was cancelled. */
    private static boolean copyContent(Context context, Folder folder, int index, Uri uri, File out) throws IOException {
        try (InputStream in = context.getContentResolver().openInputStream(uri); OutputStream os = new FileOutputStream(out)) {
            if (in == null) throw new IOException("no content");
            byte[] buffer = new byte[128 * 1024];
            int n;
            while ((n = in.read(buffer)) > 0) {
                if (folder.released || folder.cancelled.contains(index)) return false;
                os.write(buffer, 0, n);
            }
        }
        return !folder.released && !folder.cancelled.contains(index);
    }
}
