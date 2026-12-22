package com.wails.app;

import android.app.Activity;
import android.content.ClipData;
import android.content.ContentResolver;
import android.content.ContentValues;
import android.content.Intent;
import android.net.Uri;
import android.os.Build;
import android.os.Environment;
import android.provider.MediaStore;
import android.util.Log;
import android.webkit.JavascriptInterface;
import android.webkit.MimeTypeMap;
import android.webkit.WebView;

import androidx.annotation.RequiresApi;
import androidx.core.content.FileProvider;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.Locale;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * WailsJSBridge provides the JavaScript interface that allows the web frontend
 * to communicate with the Go backend. This is exposed to JavaScript as the
 * `window.wails` object.
 *
 * Similar to iOS's WKScriptMessageHandler but using Android's addJavascriptInterface.
 */
public class WailsJSBridge {
    private static final String TAG = "WailsJSBridge";
    private static final boolean DEBUG = BuildConfig.DEBUG;
    // Pooled threads avoid unbounded thread creation under high call volume.
    private static final ExecutorService executor = Executors.newCachedThreadPool();

    private final WailsBridge bridge;
    private final WebView webView;
    // Whether the main frame shows the app origin. Updated on the UI thread from WebViewClient callbacks, read on
    // the JavaBridge thread that runs @JavascriptInterface methods (WebView.getUrl() is UI-thread only).
    private volatile boolean appOrigin = false;

    public WailsJSBridge(WailsBridge bridge, WebView webView) {
        this.bridge = bridge;
        this.webView = webView;
    }

    /**
     * Send a message to Go and return the response synchronously.
     * Called from JavaScript: wails.invoke(message)
     *
     * @param message The message to send (JSON string)
     * @return The response from Go (JSON string)
     */
    @JavascriptInterface
    public String invoke(String message) {
        if (!appOrigin) return "{\"error\":\"Not allowed\"}";
        if (DEBUG) Log.d(TAG, "Invoke called: " + message);
        return bridge.handleMessage(message);
    }

    /**
     * Send a message to Go asynchronously.
     * The response will be sent back via a callback.
     * Called from JavaScript: wails.invokeAsync(callbackId, message)
     *
     * @param callbackId The callback ID to use for the response
     * @param message The message to send (JSON string)
     */
    @JavascriptInterface
    public void invokeAsync(final String callbackId, final String payload) {
        if (!appOrigin) {
            Log.w(TAG, "invokeAsync refused: the page is not the app origin");
            sendCallback(callbackId, null, "Not allowed");
            return;
        }
        if (DEBUG) Log.d(TAG, "InvokeAsync called: " + payload);

        // Handle off the JS thread so we don't block the WebView.
        executor.execute(() -> {
            try {
                String response = bridge.handleRuntimeCall(payload);
                sendCallback(callbackId, response, null);
            } catch (Exception e) {
                Log.e(TAG, "Error in async invoke", e);
                sendCallback(callbackId, null, e.getMessage());
            }
        });
    }

    /**
     * Log a message from JavaScript to Android's logcat
     * Called from JavaScript: wails.log(level, message)
     *
     * @param level The log level (debug, info, warn, error)
     * @param message The message to log
     */
    @JavascriptInterface
    public void log(String level, String message) {
        switch (level.toLowerCase()) {
            case "debug":
                Log.d(TAG + "/JS", message);
                break;
            case "info":
                Log.i(TAG + "/JS", message);
                break;
            case "warn":
                Log.w(TAG + "/JS", message);
                break;
            case "error":
                Log.e(TAG + "/JS", message);
                break;
            default:
                Log.v(TAG + "/JS", message);
                break;
        }
    }

    /**
     * Get the platform name
     * Called from JavaScript: wails.platform()
     *
     * @return "android"
     */
    @JavascriptInterface
    public String platform() {
        return "android";
    }

    /**
     * Check if we're running in debug mode
     * Called from JavaScript: wails.isDebug()
     *
     * @return true if debug build, false otherwise
     */
    @JavascriptInterface
    public boolean isDebug() {
        return BuildConfig.DEBUG;
    }

    /**
     * The last "common:fold" payload as JSON, or "" when none was reported: a page that starts listening after the
     * event was sent reads it here.
     */
    @JavascriptInterface
    public String foldPosture() {
        return appOrigin ? bridge.foldPosture() : "";
    }

    /**
     * Record the main-frame URL the WebView now shows (UI thread): set before the app page loads, then from
     * WebViewClient callbacks. Child frames are not tracked: addJavascriptInterface exposes this object to every
     * frame of a page, so an iframe of the app page passes this check.
     */
    void onMainFrameUrl(String url) {
        appOrigin = MainActivity.isAppUrl(url);
    }

    /**
     * Dark system bar icons for a light page theme (light = true), light icons for a dark one.
     * Called from JavaScript: wails.setSystemBarsLight(light)
     */
    @JavascriptInterface
    public void setSystemBarsLight(boolean light) {
        if (!appOrigin) return;
        bridge.setSystemBarsLight(light);
    }

    /**
     * Copy a file from the app download directory into the shared Downloads collection (Download/NexTerm), where
     * the Files app and other apps see it. name may carry subfolders ("docs/a.txt"). Returns whether the request was
     * accepted; it is refused when the file is not an app download, and before Android 10, where the collection
     * would need the storage permission. An accepted request copies in the background and always ends with one
     * "common:downloadPublished" event {requestId, uri}, uri being "" when the copy failed.
     * Called from JavaScript: wails.publishDownload(requestId, path, name, mime)
     */
    @JavascriptInterface
    public boolean publishDownload(String requestId, String path, String name, String mime) {
        if (!appOrigin || Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return false;
        if (requestId == null || requestId.isEmpty()) return false;
        final Activity activity = bridge.getActivity();
        final File file = appDownloadFile(activity, path);
        if (file == null) return false;
        final String[] target = publicName(name, file.getName());
        if (target == null) return false;
        final String type = mimeFor(target[1], mime);
        final ContentResolver resolver = activity.getApplicationContext().getContentResolver();
        try {
            executor.execute(() -> {
                String uri = "";
                try {
                    uri = copyToDownloads(resolver, file, target[0], target[1], type);
                } catch (Throwable e) {
                    Log.e(TAG, "publishDownload failed", e);
                } finally {
                    emitPublished(requestId, uri);
                }
            });
            return true;
        } catch (RuntimeException e) {
            Log.e(TAG, "publishDownload could not start", e);
            return false;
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

    /** Copy file into Download/NexTerm and return its content URI; an incomplete copy is removed. */
    @RequiresApi(Build.VERSION_CODES.Q)
    private static String copyToDownloads(ContentResolver resolver, File file, String folder, String name, String type)
            throws IOException {
        ContentValues values = new ContentValues();
        values.put(MediaStore.MediaColumns.DISPLAY_NAME, name);
        values.put(MediaStore.MediaColumns.MIME_TYPE, type);
        values.put(MediaStore.MediaColumns.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/NexTerm" + folder);
        values.put(MediaStore.MediaColumns.IS_PENDING, 1);
        Uri uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values);
        if (uri == null) throw new IOException("the Downloads collection refused the file");
        boolean complete = false;
        try {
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
            ContentValues done = new ContentValues();
            done.put(MediaStore.MediaColumns.IS_PENDING, 0);
            if (resolver.update(uri, done, null, null) < 1) throw new IOException("the file could not be made visible");
            complete = true;
            return uri.toString();
        } finally {
            if (!complete) {
                try {
                    resolver.delete(uri, null, null);
                } catch (Exception ignored) {
                }
            }
        }
    }

    /**
     * Delete a file of the app download directory, once its published copy replaced it, together with the folders
     * this leaves empty. Returns whether the file is gone.
     * Called from JavaScript: wails.deleteDownload(path)
     */
    @JavascriptInterface
    public boolean deleteDownload(String path) {
        if (!appOrigin) return false;
        Activity activity = bridge.getActivity();
        File file = appDownloadFile(activity, path);
        if (file == null || !file.delete()) return false;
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
    @JavascriptInterface
    public boolean shareFile(String pathOrUri, String mime) {
        if (!appOrigin || pathOrUri == null || pathOrUri.isEmpty()) return false;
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

    /**
     * Send a callback response to JavaScript
     */
    private void sendCallback(String callbackId, String result, String error) {
        final String js;
        if (error != null) {
            js = String.format(
                    "window._wailsAndroidCallback && window._wailsAndroidCallback('%s', null, '%s');",
                    escapeJsString(callbackId),
                    escapeJsString(error)
            );
        } else {
            js = String.format(
                    "window._wailsAndroidCallback && window._wailsAndroidCallback('%s', '%s', null);",
                    escapeJsString(callbackId),
                    escapeJsString(result != null ? result : "")
            );
        }

        webView.post(() -> webView.evaluateJavascript(js, null));
    }

    private String escapeJsString(String str) {
        if (str == null) return "";
        return str.replace("\\", "\\\\")
                .replace("'", "\\'")
                .replace("\n", "\\n")
                .replace("\r", "\\r")
                // JS line terminators (U+2028/U+2029) must be escaped too; built via
                // (char) casts so the Java lexer does not reinterpret them as newlines.
                .replace(String.valueOf((char) 0x2028), "\\u2028")
                .replace(String.valueOf((char) 0x2029), "\\u2029");
    }
}
