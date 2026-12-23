package com.wails.app;

import android.app.Activity;
import android.content.ClipData;
import android.content.ContentResolver;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.database.Cursor;
import android.net.Uri;
import android.os.Build;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.MediaStore;
import android.util.Log;
import android.webkit.MimeTypeMap;
import android.webkit.WebView;

import androidx.annotation.NonNull;
import androidx.annotation.RequiresApi;
import androidx.core.content.FileProvider;
import androidx.webkit.JavaScriptReplyProxy;
import androidx.webkit.WebMessageCompat;
import androidx.webkit.WebViewCompat;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Date;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Receives the messages of the page's window.wails object (res/raw/wails_bridge.js) and answers them.
 *
 * It is registered with WebViewCompat.addWebMessageListener, not addJavascriptInterface: the latter hands its object
 * to every frame of every page without telling the callee who called, so any embedded page could drive the Go
 * backend. Here the browser process names the sender of each message, and only the main frame of the app origin is
 * served.
 */
public class WailsJSBridge implements WebViewCompat.WebMessageListener {
    private static final String TAG = "WailsJSBridge";
    private static final boolean DEBUG = BuildConfig.DEBUG;
    // Pooled threads avoid unbounded thread creation under high call volume.
    private static final ExecutorService executor = Executors.newCachedThreadPool();
    // Messages whose order matters, and work too slow for the UI thread that delivers messages.
    private static final ExecutorService ordered = Executors.newSingleThreadExecutor();
    private static final Handler mainHandler = new Handler(Looper.getMainLooper());

    private final WailsBridge bridge;
    private final WailsSpeech speech;

    public WailsJSBridge(WailsBridge bridge) {
        this.bridge = bridge;
        this.speech = WailsSpeech.of(bridge);
    }

    /** One message, "method\nid\npayload"; wails_bridge.js documents the format and the replies. */
    @Override
    public void onPostMessage(@NonNull WebView view, @NonNull WebMessageCompat message, @NonNull Uri sourceOrigin,
                              boolean isMainFrame, @NonNull JavaScriptReplyProxy replyProxy) {
        if (!isMainFrame || !MainActivity.isAppUrl(sourceOrigin.toString())) {
            Log.w(TAG, "Refused a message that is not from the app page");
            return;
        }
        final String data = message.getType() == WebMessageCompat.TYPE_STRING ? message.getData() : null;
        final int first = data == null ? -1 : data.indexOf('\n');
        final int second = first < 0 ? -1 : data.indexOf('\n', first + 1);
        if (second < 0) {
            Log.w(TAG, "Refused a malformed message");
            return;
        }
        final String method = data.substring(0, first);
        final String id = data.substring(first + 1, second);
        final String payload = data.substring(second + 1);
        switch (method) {
            case "invoke":
                // Window messages of the Wails runtime; it reads no result.
                ordered.execute(() -> bridge.handleMessage(payload));
                break;
            case "invokeAsync":
                if (DEBUG) Log.d(TAG, "invokeAsync: " + payload);
                executor.execute(() -> {
                    try {
                        reply(replyProxy, "result", id, bridge.handleRuntimeCall(payload));
                    } catch (Exception e) {
                        Log.e(TAG, "Error in async invoke", e);
                        reply(replyProxy, "error", id, String.valueOf(e.getMessage()));
                    }
                });
                break;
            default:
                if (DocumentFolders.call(bridge.getActivity(), method, payload, value -> answer(replyProxy, id, value))) break;
                if (QrScanner.call(bridge.getActivity(), method, payload, value -> answer(replyProxy, id, value))) break;
                ordered.execute(() -> {
                    Object value = null;
                    try {
                        value = call(method, new JSONArray(payload));
                    } catch (Exception e) {
                        Log.e(TAG, method + " failed", e);
                    }
                    answer(replyProxy, id, value);
                });
        }
    }

    /** Every request is answered: the page awaits it. JSONArray encodes the bare value. */
    private static void answer(JavaScriptReplyProxy proxy, String id, Object value) {
        String json = new JSONArray().put(value == null ? JSONObject.NULL : value).toString();
        reply(proxy, "value", id, json.substring(1, json.length() - 1));
    }

    /** Run an app method of window.wails; null for an unknown one. */
    private Object call(String method, JSONArray args) throws JSONException {
        switch (method) {
            case "foldPosture":
                // The last "common:fold" payload, or "" before the first report: a page that starts listening after
                // the event was sent reads it here.
                return bridge.foldPosture();
            case "speechStatus":
                return speech.status();
            case "requestSpeechPermission":
                return speech.requestPermission(args.getString(0));
            case "startSpeech":
                return speech.start(args.getString(0), args.getString(1), args.getBoolean(2));
            case "stopSpeech":
                return speech.stop(args.getString(0));
            case "cancelSpeech":
                return speech.cancel();
            case "takeDeepLinks":
                return WailsDeepLinks.take();
            case "setSystemBarsLight":
                // Dark system bar icons for a light page theme (true), light icons for a dark one.
                bridge.setSystemBarsLight(args.getBoolean(0));
                return true;
            case "setScreenProtect":
                bridge.setScreenProtect(args.getBoolean(0) ? 1 : 0);
                return true;
            case "openExternal":
                return openExternal(args.getString(0));
            case "publishDownload":
                return publishDownload(args.getString(0), args.getString(1), args.getString(2), args.getString(3));
            case "deleteDownload":
                return deleteDownload(args.getString(0));
            case "shareFile":
                return shareFile(args.getString(0), args.getString(1));
            case "downloadFolderState":
                return bridge.getActivity() == null ? null : DownloadFolders.state(bridge.getActivity(), args.getString(0));
            case "createDownloadFolder":
                return DownloadFolders.create(args.getString(0));
            default:
                Log.w(TAG, "Unknown method " + method);
                return null;
        }
    }

    /** Open a web or mail address in the app the user chose for it; false when it is refused or no app takes it. */
    private boolean openExternal(String address) {
        Activity activity = bridge.getActivity();
        Uri uri = Uri.parse(address).normalizeScheme();
        String scheme = uri.getScheme();
        if (activity == null || MainActivity.isAppUrl(uri.toString())) return false;
        Intent intent;
        if ("http".equals(scheme) || "https".equals(scheme)) {
            intent = new Intent(Intent.ACTION_VIEW, uri).addCategory(Intent.CATEGORY_BROWSABLE);
        } else if ("mailto".equals(scheme)) {
            intent = new Intent(Intent.ACTION_SENDTO, uri);
        } else {
            return false;
        }
        try {
            activity.startActivity(intent);
            return true;
        } catch (RuntimeException e) {
            Log.w(TAG, "No app can open the address", e);
            return false;
        }
    }

    /** Answer the document that sent the message; the reply is dropped when that document is gone. */
    private static void reply(JavaScriptReplyProxy proxy, String kind, String id, String payload) {
        mainHandler.post(() -> {
            try {
                proxy.postMessage(kind + "\n" + id + "\n" + (payload != null ? payload : ""));
            } catch (RuntimeException e) {
                Log.w(TAG, "Reply not delivered", e);
            }
        });
    }

    /**
     * Copy a file from the app download directory into the shared Downloads collection (Download/NexTerm), where
     * the Files app and other apps see it. name may carry subfolders ("docs/a.txt"). Returns whether the request was
     * accepted; it is refused when the file is not an app download, and before Android 10, where the collection
     * would need the storage permission. An accepted request copies in the background and always ends with one
     * "common:downloadPublished" event {requestId, uri}, uri being "" when the copy failed.
     * mime is not used: only the type MediaStore derives from the name keeps that name.
     * Called from JavaScript: wails.publishDownload(requestId, path, name, mime)
     */
    private boolean publishDownload(String requestId, String path, String name, String mime) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return false;
        if (requestId == null || requestId.isEmpty()) return false;
        final Activity activity = bridge.getActivity();
        final File file = appDownloadFile(activity, path);
        if (file == null) return false;
        final String[] target = publicName(name, file.getName());
        if (target == null) return false;
        final Context context = activity.getApplicationContext();
        final String key = file.getPath();
        synchronized (publishing) {
            // A page that was reloaded asks again for a file whose copy still runs: both get its result.
            List<String> waiting = publishing.get(key);
            if (waiting != null) {
                waiting.add(requestId);
                return true;
            }
            publishing.put(key, new ArrayList<>(Collections.singletonList(requestId)));
        }
        try {
            executor.execute(() -> {
                String uri = "";
                try {
                    uri = publishOnce(context, file, target[0], target[1]);
                } catch (Throwable e) {
                    Log.e(TAG, "publishDownload failed", e);
                } finally {
                    List<String> requests;
                    synchronized (publishing) {
                        requests = publishing.remove(key);
                    }
                    if (requests != null) for (String request : requests) emitPublished(request, uri);
                }
            });
            return true;
        } catch (RuntimeException e) {
            Log.e(TAG, "publishDownload could not start", e);
            synchronized (publishing) {
                publishing.remove(key);
            }
            return false;
        }
    }

    // Private path -> the requests waiting for its copy.
    private static final Map<String, List<String>> publishing = new HashMap<>();

    /** Private path -> "size\nmtime\npublished URI", so that a file is never published twice (see publishOnce). */
    private static SharedPreferences publishedFiles(Context context) {
        return context.getSharedPreferences("nexterm-published", Context.MODE_PRIVATE);
    }

    /**
     * Publish file unless an earlier attempt already did. The app can die between the moment the public copy is
     * complete and the moment the page deletes the private one, and then asks again: the URI is therefore stored
     * before the copy starts, and MediaStore tells whether that copy was completed.
     */
    @RequiresApi(Build.VERSION_CODES.Q)
    private static String publishOnce(Context context, File file, String folder, String name) throws IOException {
        ContentResolver resolver = context.getContentResolver();
        SharedPreferences published = publishedFiles(context);
        SharedPreferences.Editor cleanup = published.edit();
        for (String path : published.getAll().keySet()) if (!new File(path).exists()) cleanup.remove(path);
        cleanup.apply();

        String key = file.getPath();
        String identity = file.length() + "\n" + file.lastModified() + "\n";
        String known = published.getString(key, "");
        if (known.startsWith(identity)) {
            Uri uri = Uri.parse(known.substring(identity.length()));
            Boolean pending = isPending(resolver, uri);
            if (Boolean.FALSE.equals(pending)) return uri.toString();
            if (pending != null) deleteQuietly(resolver, uri);
        }
        return copyToDownloads(resolver, file, folder, name,
                uri -> published.edit().putString(key, identity + uri).commit());
    }

    /** Whether a MediaStore entry is still incomplete; null when it does not exist. */
    @RequiresApi(Build.VERSION_CODES.Q)
    @SuppressWarnings("deprecation")
    private static Boolean isPending(ContentResolver resolver, Uri uri) {
        // Without setIncludePending an incomplete entry looks like a missing one.
        try (Cursor cursor = resolver.query(MediaStore.setIncludePending(uri),
                new String[]{MediaStore.MediaColumns.IS_PENDING}, null, null, null)) {
            return cursor != null && cursor.moveToFirst() ? cursor.getInt(0) != 0 : null;
        }
    }

    private static void deleteQuietly(ContentResolver resolver, Uri uri) {
        try {
            resolver.delete(uri, null, null);
        } catch (Exception ignored) {
        }
    }

    private void emitPublished(String requestId, String uri) {
        try {
            bridge.emitEvent("common:downloadPublished",
                    new JSONObject().put("requestId", requestId).put("uri", uri).toString());
        } catch (JSONException e) {
            Log.e(TAG, "downloadPublished event failed", e);
        }
    }

    /** {relative folder, "" or "/docs"; file name} of a requested public name, or null when a segment is unsafe. */
    private static String[] publicName(String name, String fallback) {
        String wanted = name == null || name.trim().isEmpty() ? fallback : name.trim();
        String[] segments = wanted.split("/", -1);
        StringBuilder folder = new StringBuilder();
        for (int i = 0; i < segments.length; i++) {
            String segment = segments[i];
            if (segment.isEmpty() || segment.equals(".") || segment.equals("..") || segment.indexOf('\0') >= 0) return null;
            if (i < segments.length - 1) folder.append('/').append(segment);
        }
        return new String[]{folder.toString(), segments[segments.length - 1]};
    }

    /** The name with the current time in it: "a.tar.gz" becomes "a-20260102-030405-678.tar.gz". */
    static String timestampedName(String name) {
        int dot = name.lastIndexOf('.');
        if (dot > 4 && name.substring(0, dot).toLowerCase(Locale.ROOT).endsWith(".tar")) dot -= 4;
        if (dot <= 0) dot = name.length();
        String now = new SimpleDateFormat("yyyyMMdd-HHmmss-SSS", Locale.ROOT).format(new Date());
        return name.substring(0, dot) + "-" + now + name.substring(dot);
    }

    /**
     * The type MediaStore itself derives from the name. It appends an extension to a name that does not match its
     * type ("a.tgz" as application/gzip became "a.tgz.gz"), so no other type is safe here.
     */
    private static String mediaStoreType(String name) {
        String type = MimeTypeMap.getSingleton()
                .getMimeTypeFromExtension(name.substring(name.lastIndexOf('.') + 1).toLowerCase(Locale.ROOT));
        return name.indexOf('.') >= 0 && type != null ? type : "application/octet-stream";
    }

    private interface UriRecorder {
        boolean record(Uri uri);
    }

    @RequiresApi(Build.VERSION_CODES.Q)
    private static Uri insertPending(ContentResolver resolver, String folder, String name) throws IOException {
        ContentValues values = new ContentValues();
        values.put(MediaStore.MediaColumns.DISPLAY_NAME, name);
        values.put(MediaStore.MediaColumns.MIME_TYPE, mediaStoreType(name));
        values.put(MediaStore.MediaColumns.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/NexTerm" + folder);
        values.put(MediaStore.MediaColumns.IS_PENDING, 1);
        Uri uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values);
        if (uri == null) throw new IOException("the Downloads collection refused the file");
        return uri;
    }

    @RequiresApi(Build.VERSION_CODES.Q)
    private static void makeVisible(ContentResolver resolver, Uri uri, String newName) throws IOException {
        ContentValues done = new ContentValues();
        if (newName != null) done.put(MediaStore.MediaColumns.DISPLAY_NAME, newName);
        done.put(MediaStore.MediaColumns.IS_PENDING, 0);
        if (resolver.update(uri, done, null, null) < 1) throw new IOException("the file could not be made visible");
    }

    /**
     * Copy file into Download/NexTerm and return its content URI; an incomplete copy is removed. MediaStore numbers
     * files of the same name but gives up after 32, at either step; a name with the time in it is free then.
     */
    @RequiresApi(Build.VERSION_CODES.Q)
    private static String copyToDownloads(ContentResolver resolver, File file, String folder, String name,
                                          UriRecorder recorder) throws IOException {
        Uri uri;
        try {
            uri = insertPending(resolver, folder, name);
        } catch (IOException | RuntimeException e) {
            Log.w(TAG, "No free name in Downloads, adding the time", e);
            uri = insertPending(resolver, folder, timestampedName(name));
        }
        boolean complete = false;
        try {
            if (!recorder.record(uri)) throw new IOException("the copy could not be recorded");
            long expected = file.length();
            long copied = 0;
            try (InputStream in = new FileInputStream(file); OutputStream out = resolver.openOutputStream(uri)) {
                if (out == null) throw new IOException("no output stream");
                byte[] buf = new byte[64 * 1024];
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                    copied += n;
                }
            }
            // The page deletes the private copy after a success, so a short copy must never count as one.
            if (copied != expected || file.length() != expected) throw new IOException("the file changed while it was copied");
            try {
                makeVisible(resolver, uri, null);
            } catch (IOException | RuntimeException e) {
                Log.w(TAG, "No free name in Downloads, adding the time", e);
                makeVisible(resolver, uri, timestampedName(name));
            }
            complete = true;
            return uri.toString();
        } finally {
            if (!complete) deleteQuietly(resolver, uri);
        }
    }

    /**
     * Delete a file of the app download directory, once its published copy replaced it, together with the folders
     * this leaves empty. Returns whether the file is gone.
     * Called from JavaScript: wails.deleteDownload(path)
     */
    private boolean deleteDownload(String path) {
        Activity activity = bridge.getActivity();
        File file = appDownloadFile(activity, path);
        if (file == null || !file.delete()) return false;
        publishedFiles(activity).edit().remove(file.getPath()).apply();
        // delete() refuses a folder that still holds files; a download root is never a candidate.
        File parent = file.getParentFile();
        while (parent != null && insideDownloadRoot(activity, parent) && parent.delete()) {
            parent = parent.getParentFile();
        }
        return true;
    }

    /**
     * Open the share sheet for an app download (a path in the app download directory) or for a content URI that
     * publishDownload returned. Returns false when the target is refused.
     * Called from JavaScript: wails.shareFile(pathOrUri, mime)
     */
    private boolean shareFile(String pathOrUri, String mime) {
        if (pathOrUri == null || pathOrUri.isEmpty()) return false;
        final Activity activity = bridge.getActivity();
        if (activity == null) return false;
        final Uri uri;
        final String type;
        if (pathOrUri.startsWith("content://")) {
            Uri parsed = Uri.parse(pathOrUri);
            // Only the shared Downloads entries publishDownload creates (owned by this app) and this app's files.
            if (!MediaStore.AUTHORITY.equals(parsed.getAuthority())
                    && !(activity.getPackageName() + ".fileprovider").equals(parsed.getAuthority())) {
                return false;
            }
            uri = parsed;
            String resolved = null;
            try {
                resolved = activity.getContentResolver().getType(parsed);
            } catch (Exception ignored) {
            }
            type = mime != null && !mime.isEmpty() ? mime : (resolved != null ? resolved : "application/octet-stream");
        } else {
            File file = appDownloadFile(activity, pathOrUri);
            if (file == null) return false;
            try {
                uri = FileProvider.getUriForFile(activity, activity.getPackageName() + ".fileprovider", file);
            } catch (Exception e) {
                Log.e(TAG, "shareFile: no FileProvider path", e);
                return false;
            }
            type = mimeFor(file.getName(), mime);
        }
        activity.runOnUiThread(() -> {
            try {
                Intent send = new Intent(Intent.ACTION_SEND);
                send.setType(type);
                send.putExtra(Intent.EXTRA_STREAM, uri);
                send.setClipData(ClipData.newRawUri("", uri));
                send.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
                Intent chooser = Intent.createChooser(send, null);
                chooser.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
                activity.startActivity(chooser);
            } catch (Exception e) {
                Log.e(TAG, "shareFile failed", e);
            }
        });
        return true;
    }

    /**
     * The canonical file for path when it is a regular file inside the app download directory: the app-specific
     * external Download directory, or files/Download where the Go side falls back to it. Null otherwise.
     */
    static File appDownloadFile(Activity activity, String path) {
        if (activity == null || path == null || path.isEmpty() || path.startsWith("content:")) return null;
        try {
            File file = new File(path).getCanonicalFile();
            if (!file.isFile()) return null;
            if (insideDownloadRoot(activity, file)) return file;
        } catch (Exception e) {
            Log.w(TAG, "appDownloadFile: " + e.getMessage());
        }
        return null;
    }

    /** Whether a canonical path lies below (never at) one of the app download directories. */
    private static boolean insideDownloadRoot(Activity activity, File file) {
        File[] roots = {
                activity.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS),
                new File(activity.getFilesDir(), "Download"),
        };
        try {
            for (File root : roots) {
                if (root != null && file.getPath().startsWith(root.getCanonicalPath() + File.separator)) return true;
            }
        } catch (IOException e) {
            Log.w(TAG, "insideDownloadRoot: " + e.getMessage());
        }
        return false;
    }

    private static String mimeFor(String name, String mime) {
        if (mime != null && !mime.trim().isEmpty() && mime.contains("/")) return mime.trim();
        int dot = name.lastIndexOf('.');
        if (dot >= 0 && dot < name.length() - 1) {
            String guessed = MimeTypeMap.getSingleton()
                    .getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT));
            if (guessed != null) return guessed;
        }
        return "application/octet-stream";
    }
}
