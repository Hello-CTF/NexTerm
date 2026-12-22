package com.wails.app;

import android.annotation.SuppressLint;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.res.Configuration;
import android.database.Cursor;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.Uri;
import android.os.BatteryManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.os.PowerManager;
import android.content.pm.PackageManager;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.provider.MediaStore;
import android.provider.OpenableColumns;
import android.text.TextUtils;
import android.util.Base64;
import android.util.Log;
import android.content.pm.PackageInfo;
import android.graphics.Rect;
import android.view.View;
import android.view.ViewGroup;
import android.view.WindowManager;
import android.webkit.MimeTypeMap;
import android.webkit.PermissionRequest;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;

import androidx.activity.OnBackPressedCallback;
import androidx.annotation.Nullable;
import androidx.appcompat.app.AlertDialog;
import androidx.appcompat.app.AppCompatActivity;
import androidx.core.content.FileProvider;
import androidx.core.view.WindowCompat;
import androidx.webkit.WebViewAssetLoader;
import androidx.webkit.WebViewCompat;
import androidx.webkit.WebViewFeature;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Set;

/**
 * MainActivity hosts the WebView and manages the Wails application lifecycle.
 * It uses WebViewAssetLoader to serve assets from the Go library without
 * requiring a network server.
 */
public class MainActivity extends AppCompatActivity {
    private static final String TAG = "WailsActivity";
    private static final boolean DEBUG = BuildConfig.DEBUG;
    private static final String WAILS_SCHEME = "https";
    private static final String WAILS_HOST = "wails.localhost";
    private static final int FILE_PICKER_REQUEST = 7001;

    // View.post on a view that is never attached, such as the sink of a new window, never runs.
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private WebView webView;
    private WailsBridge bridge;
    private boolean bridgeInstalled = false;
    private WailsFoldTracker foldTracker;
    // The page's <input type="file"> waiting for the document picker.
    private ValueCallback<Uri[]> pendingFileChooser;
    private static final int FILE_CHOOSER_REQUEST = 7004;
    // Android System WebView major version the frontend build targets (vite build target chrome105).
    private static final int MIN_WEBVIEW_MAJOR = 105;
    private static final int GESTURE_EXCLUSION_WIDTH_DP = 24;
    private static final int GESTURE_EXCLUSION_HEIGHT_DP = 200;
    // Battery: system-event receivers are registered only while the activity is
    // in the foreground (onStart) and torn down in onStop, so background battery/
    // network/screen broadcasts don't wake the app.
    private boolean systemReceiversRegistered = false;
    private WebViewAssetLoader assetLoader;

    // The Go-side dialog ID of the in-flight file picker (-1 when idle)
    private int pendingFilePickerCallbackID = -1;
    private static final int PHOTO_CAPTURE_REQUEST = 7002;
    private static final int VIDEO_CAPTURE_REQUEST = 7003;
    private static final int CAMERA_PERMISSION_REQUEST = 7010;
    private static final int AUDIO_PERMISSION_REQUEST = 7011;
    // A page microphone request (voice input) waiting for the RECORD_AUDIO runtime permission.
    private PermissionRequest pendingAudioRequest;
    private File pendingCaptureFile;
    private boolean pendingCaptureIsVideo;

    // System-event sources (battery/power, screen lock, network). Registered in
    // onCreate, torn down in onDestroy. Each forwards a "system:*" event to JS
    // via the bridge.
    private BroadcastReceiver batteryReceiver;
    private BroadcastReceiver screenReceiver;
    private BroadcastReceiver powerSaveReceiver;
    private ConnectivityManager connectivityManager;
    private ConnectivityManager.NetworkCallback networkCallback;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        // Before anything opens the data that an unfinished erase left behind.
        WailsErase.finishPending(this, true);
        WindowCompat.setDecorFitsSystemWindows(getWindow(), false);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            // Draw under a camera cutout on any edge in both orientations; the page pads by "common:insets".
            WindowManager.LayoutParams attrs = getWindow().getAttributes();
            attrs.layoutInDisplayCutoutMode = WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES;
            getWindow().setAttributes(attrs);
        }
        setContentView(R.layout.activity_main);

        // The bridge and the Go application are process-wide: an Activity recreated while the process lives
        // (a configuration change not listed in the manifest, or the system reclaiming a background Activity)
        // re-attaches to them instead of starting main() again.
        bridge = WailsBridge.obtain(this);
        bridge.initialize();

        foldTracker = new WailsFoldTracker(this, bridge);

        // A recreated Activity gets the intent of its first start again, whose link was already taken.
        if (savedInstanceState == null) WailsDeepLinks.offer(getIntent(), null);
        addOnNewIntentListener(intent -> WailsDeepLinks.offer(intent, bridge));

        // Set up WebView
        setupWebView(findViewById(R.id.webview));

        // Edge to edge, adjustResize no longer shrinks the WebView: report the keyboard (and the safe area,
        // as "common:insets") to the page instead.
        bridge.setKeyboardWatch(1);

        // Back first asks the page to close its topmost layer; only an unhandled back leaves the app. It moves the
        // task to the background instead of finishing the Activity; WailsForegroundService keeps live sessions.
        getOnBackPressedDispatcher().addCallback(this, new OnBackPressedCallback(true) {
            @Override
            public void handleOnBackPressed() {
                handleBack();
            }
        });

        // Load the application
        if (loadApplication()) checkWebViewVersion();
    }

    private void handleBack() {
        if (webView == null || !isAppUrl(webView.getUrl())) {
            moveTaskToBack(true);
            return;
        }
        webView.evaluateJavascript("(function(){try{return window.__nexterm?.back?.() === true;}catch(e){return false;}})()",
                result -> {
                    if (!"true".equals(result)) moveTaskToBack(true);
                });
    }

    /** True for a URL of the app origin (https://wails.localhost). */
    static boolean isAppUrl(@Nullable String url) {
        if (url == null) return false;
        Uri uri = Uri.parse(url);
        return WAILS_SCHEME.equals(uri.getScheme()) && WAILS_HOST.equals(uri.getHost()) && uri.getPort() == -1;
    }

    /** Open an http(s) URL in the user's browser; other schemes are refused. */
    private void openExternal(@Nullable Uri uri) {
        if (uri == null) return;
        String scheme = uri.getScheme() != null ? uri.getScheme().toLowerCase(java.util.Locale.ROOT) : "";
        if (!"http".equals(scheme) && !"https".equals(scheme)) {
            Log.w(TAG, "Refused to open a " + scheme + " link");
            return;
        }
        if (isAppUrl(uri.toString())) return;
        try {
            Intent intent = new Intent(Intent.ACTION_VIEW, uri);
            intent.addCategory(Intent.CATEGORY_BROWSABLE);
            startActivity(intent);
        } catch (Exception e) {
            Log.w(TAG, "No app can open the link", e);
        }
    }

    /**
     * Keep the left and right edge strips for the page's own swipe gestures (sidebar) instead of system back.
     * The system honours at most 200dp per edge.
     */
    private void updateGestureExclusion(View view) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return;
        int w = view.getWidth(), h = view.getHeight();
        if (w <= 0 || h <= 0) return;
        float density = getResources().getDisplayMetrics().density;
        int stripW = Math.min(w / 2, Math.round(GESTURE_EXCLUSION_WIDTH_DP * density));
        int stripH = Math.min(h, Math.round(GESTURE_EXCLUSION_HEIGHT_DP * density));
        int top = (h - stripH) / 2;
        List<Rect> rects = new ArrayList<>(2);
        rects.add(new Rect(0, top, stripW, top + stripH));
        rects.add(new Rect(w - stripW, top, w, top + stripH));
        view.setSystemGestureExclusionRects(rects);
    }

    /**
     * Warn once per launch when Android System WebView is older than the frontend needs: the page would fail to
     * run on it, and the fix (updating WebView) happens outside the app.
     */
    private void checkWebViewVersion() {
        try {
            PackageInfo info = WebViewCompat.getCurrentWebViewPackage(this);
            if (info == null || info.versionName == null) return;
            String version = info.versionName;
            int dot = version.indexOf('.');
            int major = Integer.parseInt(dot > 0 ? version.substring(0, dot) : version);
            if (major >= MIN_WEBVIEW_MAJOR) return;
            final String pkg = info.packageName;
            new AlertDialog.Builder(this)
                    .setTitle(R.string.webview_outdated_title)
                    .setMessage(getString(R.string.webview_outdated_message, MIN_WEBVIEW_MAJOR, version))
                    .setPositiveButton(R.string.webview_outdated_update, (d, w) -> openStore(pkg))
                    .setNegativeButton(R.string.webview_outdated_continue, null)
                    .show();
        } catch (Exception e) {
            Log.w(TAG, "WebView version check failed", e);
        }
    }

    private void openStore(String pkg) {
        try {
            startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse("market://details?id=" + pkg)));
        } catch (Exception e) {
            openExternal(Uri.parse("https://play.google.com/store/apps/details?id=" + pkg));
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    private void setupWebView(WebView view) {
        webView = view;
        bridge.setWebView(webView);
        foldTracker.setWebView(webView);
        webView.addOnLayoutChangeListener((v, l, t, r, b, ol, ot, or, ob) -> {
            if (r - l != or - ol || b - t != ob - ot) updateGestureExclusion(v);
        });

        // Configure WebView settings
        WebSettings settings = webView.getSettings();
        settings.setJavaScriptEnabled(true);
        settings.setDomStorageEnabled(true);
        settings.setDatabaseEnabled(true);
        settings.setAllowFileAccess(false);
        settings.setAllowContentAccess(false);
        settings.setMediaPlaybackRequiresUserGesture(false);
        settings.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
        // The page scales its own text; matches WKWebView, which ignores the system text size.
        settings.setTextZoom(100);
        // target=_blank and window.open reach onCreateWindow, which opens them outside the app.
        settings.setSupportMultipleWindows(true);

        // Enable debugging in debug builds
        if (DEBUG) {
            WebView.setWebContentsDebuggingEnabled(true);
        }

        // Set up asset loader for serving local assets
        assetLoader = new WebViewAssetLoader.Builder()
                .setDomain(WAILS_HOST)
                .addPathHandler("/", new WailsPathHandler(bridge))
                .build();

        // Set up WebView client to intercept requests
        webView.setWebViewClient(new WebViewClient() {
            @Nullable
            @Override
            public WebResourceResponse shouldInterceptRequest(WebView view, WebResourceRequest request) {
                // Handle wails.localhost requests
                if (request.getUrl().getHost() != null &&
                        request.getUrl().getHost().equals(WAILS_HOST)) {
                    if (!mayServe(request)) {
                        Log.w(TAG, "Refused a request for an app address");
                        return new WebResourceResponse("text/plain", "UTF-8", 403, "Forbidden",
                                WailsPathHandler.responseHeaders(), new java.io.ByteArrayInputStream(new byte[0]));
                    }

                    // For wails API calls (event payloads etc.) pass the
                    // full URL including the query string, because
                    // WebViewAssetLoader.PathHandler strips query params
                    String path = request.getUrl().getPath();
                    if (path != null && path.startsWith("/wails/")) {
                        String fullPath = path;
                        String query = request.getUrl().getQuery();
                        if (query != null && !query.isEmpty()) {
                            fullPath = path + "?" + query;
                        }
                        if (DEBUG) Log.d(TAG, "Wails API call: " + fullPath);

                        byte[] data = bridge.serveAsset(fullPath, request.getMethod(), "{}");
                        if (data != null && data.length > 0) {
                            java.io.InputStream inputStream = new java.io.ByteArrayInputStream(data);
                            java.util.Map<String, String> headers = WailsPathHandler.responseHeaders();
                            headers.put("Content-Type", "application/json");

                            return new WebResourceResponse(
                                "application/json",
                                "UTF-8",
                                200,
                                "OK",
                                headers,
                                inputStream
                            );
                        }
                        // Return error response if data is null
                        return new WebResourceResponse(
                            "application/json",
                            "UTF-8",
                            500,
                            "Internal Error",
                            new java.util.HashMap<>(),
                            new java.io.ByteArrayInputStream("{}".getBytes())
                        );
                    }

                    // Stream captured photos/videos from the cache with HTTP Range
                    // support so <video> can seek/stream a clip of any length.
                    if (path != null && path.startsWith("/__capture__/")) {
                        return serveCaptureFile(path.substring("/__capture__/".length()), request);
                    }

                    // For regular assets, use the asset loader
                    WebResourceResponse asset = assetLoader.shouldInterceptRequest(request.getUrl());
                    // The Go side answers after at most ten seconds; a longer start gets a page that asks again.
                    return asset == null && request.isForMainFrame() && "/".equals(request.getUrl().getPath())
                            ? startingPage() : asset;
                }

                return super.shouldInterceptRequest(view, request);
            }

            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                // Child frames (the in-app browser pane) navigate freely; the main frame stays on the app.
                if (!request.isForMainFrame()) return false;
                if (isAppUrl(request.getUrl().toString())) return false;
                openExternal(request.getUrl());
                return true;
            }

            @Override
            public boolean onRenderProcessGone(WebView view, RenderProcessGoneDetail detail) {
                // The renderer crashed or was killed for memory: replace the WebView and reload the app instead
                // of letting the process crash. The Go side and its sessions are unaffected.
                Log.e(TAG, "WebView renderer gone (crashed=" + detail.didCrash() + "); reloading");
                if (view == webView) recreateWebView();
                else view.destroy();
                return true;
            }

            @Override
            public void onPageFinished(WebView view, String url) {
                super.onPageFinished(view, url);
                // An erase of the local data reloads the page once the Go side is done with it.
                WailsErase.finishPending(MainActivity.this, false);
                if (DEBUG) Log.d(TAG, "Page loaded: " + url);
                bridge.onPageFinished(url);
                // Now that JS listeners are mounted, push a snapshot of the
                // current battery / network / theme so the UI starts populated.
                emitSystemSnapshot();
                Configuration config = getResources().getConfiguration();
                bridge.emitCurrentInsets();
                foldTracker.report(true);
                bridge.emitHardwareKeyboard(config);
                bridge.emitFontScale(config);
                updateGestureExclusion(view);
            }
        });

        // Voice input uses getUserMedia, which a WebView denies unless the app grants it here. Only microphone
        // capture is granted, and only to the app's own origin; every other resource request is refused.
        webView.setWebChromeClient(new WebChromeClient() {
            @Override
            public void onPermissionRequest(final PermissionRequest request) {
                runOnUiThread(() -> handleWebPermissionRequest(request));
            }

            @Override
            public void onPermissionRequestCanceled(PermissionRequest request) {
                if (pendingAudioRequest == request) pendingAudioRequest = null;
            }

            @Override
            public boolean onShowFileChooser(WebView view, ValueCallback<Uri[]> callback,
                                             FileChooserParams params) {
                return showFileChooser(callback, params);
            }

            @Override
            public boolean onCreateWindow(WebView view, boolean isDialog, boolean isUserGesture,
                                          android.os.Message resultMsg) {
                // Never open a second in-app window: hand a throwaway WebView (no JavaScript, no bridge) to the
                // new window, catch its first navigation and open that URL in the browser.
                if (!isUserGesture) return false;
                final WebView sink = new WebView(MainActivity.this);
                sink.setWebViewClient(new WebViewClient() {
                    private boolean handled = false;

                    private void take(WebView v, Uri uri) {
                        if (handled) return;
                        handled = true;
                        openExternal(uri);
                        mainHandler.post(v::destroy);
                    }

                    @Override
                    public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest request) {
                        take(v, request.getUrl());
                        return true;
                    }

                    @Override
                    public void onPageStarted(WebView v, String url, Bitmap favicon) {
                        // window.open() may start on a blank page before its real address arrives.
                        if (url == null || url.startsWith("about:")) return;
                        v.stopLoading();
                        take(v, Uri.parse(url));
                    }
                });
                WebView.WebViewTransport transport = (WebView.WebViewTransport) resultMsg.obj;
                transport.setWebView(sink);
                resultMsg.sendToTarget();
                return true;
            }
        });

        installBridge(webView);
    }

    /**
     * Give the app page its window.wails object. Without both WebView features there is no way to tell the app page
     * from a page embedded in it, so bridgeInstalled stays false and loadApplication refuses to start.
     */
    private void installBridge(WebView view) {
        bridgeInstalled = false;
        if (!WebViewFeature.isFeatureSupported(WebViewFeature.WEB_MESSAGE_LISTENER)
                || !WebViewFeature.isFeatureSupported(WebViewFeature.DOCUMENT_START_SCRIPT)) {
            Log.e(TAG, "This WebView cannot restrict the bridge to the app page");
            return;
        }
        try {
            Set<String> appOnly = Collections.singleton(WAILS_SCHEME + "://" + WAILS_HOST);
            WebViewCompat.addWebMessageListener(view, "nextermNative", appOnly, new WailsJSBridge(bridge));
            WebViewCompat.addDocumentStartJavaScript(view, readBridgeScript(), appOnly);
            bridgeInstalled = true;
        } catch (Exception e) {
            Log.e(TAG, "Failed to install the page bridge", e);
        }
    }

    private WebResourceResponse startingPage() {
        String html = "<!doctype html><meta charset=utf-8><meta http-equiv=refresh content=1>"
                + "<meta name=viewport content='width=device-width'><meta name=color-scheme content='light dark'>"
                + "<body style='font-family:sans-serif;display:grid;place-items:center;height:90vh;margin:0'><p>"
                + TextUtils.htmlEncode(getString(R.string.startup_slow)) + "</p>";
        return new WebResourceResponse("text/html", "UTF-8", 200, "OK", WailsPathHandler.responseHeaders(),
                new ByteArrayInputStream(html.getBytes(StandardCharsets.UTF_8)));
    }

    private String readBridgeScript() throws IOException {
        try (InputStream in = getResources().openRawResource(R.raw.wails_bridge)) {
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            byte[] buf = new byte[8 * 1024];
            int n;
            while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
            return out.toString("UTF-8");
        }
    }

    /**
     * Whether a request for the app host gets an answer. Refused are: another scheme or port of the host; an app
     * document in a child frame, where an embedded page could show or script the app; and the runtime and stream
     * endpoints, which take calls from any frame and which the Android page does not use (window.wails carries its
     * calls, and shouldInterceptRequest cannot forward the headers and bodies those endpoints need).
     */
    private boolean mayServe(WebResourceRequest request) {
        Uri url = request.getUrl();
        if (!isAppUrl(url.toString())) return false;
        String path = url.getPath() == null || url.getPath().isEmpty() ? "/" : url.getPath();
        if (path.equals("/wails/runtime") || path.startsWith("/wails/stream/")) return false;
        return request.isForMainFrame()
                || !(path.endsWith("/") || "text/html".equals(bridge.getAssetMimeType(path)));
    }

    /** Replace a WebView whose renderer is gone with a fresh one and load the app again. */
    private void recreateWebView() {
        WebView old = webView;
        ViewGroup parent = old != null ? (ViewGroup) old.getParent() : null;
        if (parent == null) {
            finish();
            return;
        }
        int index = parent.indexOfChild(old);
        ViewGroup.LayoutParams params = old.getLayoutParams();
        parent.removeView(old);
        old.destroy();
        if (pendingFileChooser != null) {
            pendingFileChooser.onReceiveValue(null);
            pendingFileChooser = null;
        }
        WebView fresh = new WebView(this);
        fresh.setId(R.id.webview);
        parent.addView(fresh, index, params);
        setupWebView(fresh);
        loadApplication();
    }

    /** Show the document picker for an <input type="file">, honouring its accept list and multiple. */
    private boolean showFileChooser(ValueCallback<Uri[]> callback, WebChromeClient.FileChooserParams params) {
        if (pendingFileChooser != null) {
            pendingFileChooser.onReceiveValue(null);
        }
        pendingFileChooser = callback;
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        String[] mimeTypes = acceptedMimeTypes(params != null ? params.getAcceptTypes() : null);
        if (mimeTypes.length == 1) {
            intent.setType(mimeTypes[0]);
        } else {
            intent.setType("*/*");
            intent.putExtra(Intent.EXTRA_MIME_TYPES, mimeTypes);
        }
        if (params != null && params.getMode() == WebChromeClient.FileChooserParams.MODE_OPEN_MULTIPLE) {
            intent.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true);
        }
        try {
            startActivityForResult(intent, FILE_CHOOSER_REQUEST);
            return true;
        } catch (Exception e) {
            Log.e(TAG, "Failed to launch the file chooser", e);
            pendingFileChooser = null;
            callback.onReceiveValue(null);
            return true;
        }
    }

    /**
     * MIME types for an accept list (".pem", "image/*", "text/plain"). Any entry without a known type, such as a
     * kubeconfig or ssh_config extension, widens the picker to every file so the user can still choose it.
     */
    static String[] acceptedMimeTypes(@Nullable String[] accept) {
        java.util.LinkedHashSet<String> types = new java.util.LinkedHashSet<>();
        if (accept != null) {
            for (String raw : accept) {
                if (raw == null) continue;
                for (String part : raw.split(",")) {
                    String entry = part.trim().toLowerCase(java.util.Locale.ROOT);
                    if (entry.isEmpty()) continue;
                    String type = null;
                    if (entry.contains("/")) {
                        type = entry;
                    } else if (entry.startsWith(".") && entry.length() > 1) {
                        type = MimeTypeMap.getSingleton().getMimeTypeFromExtension(entry.substring(1));
                    }
                    if (type == null || type.equals("*/*")) return new String[]{"*/*"};
                    types.add(type);
                }
            }
        }
        if (types.isEmpty()) return new String[]{"*/*"};
        return types.toArray(new String[0]);
    }

    private void handleFileChooserResult(int resultCode, @Nullable Intent data) {
        ValueCallback<Uri[]> callback = pendingFileChooser;
        pendingFileChooser = null;
        if (callback == null) return;
        List<Uri> uris = new ArrayList<>();
        if (resultCode == RESULT_OK && data != null) {
            if (data.getClipData() != null) {
                for (int i = 0; i < data.getClipData().getItemCount(); i++) {
                    Uri uri = data.getClipData().getItemAt(i).getUri();
                    if (uri != null) uris.add(uri);
                }
            } else if (data.getData() != null) {
                uris.add(data.getData());
            }
        }
        callback.onReceiveValue(uris.isEmpty() ? null : uris.toArray(new Uri[0]));
    }

    private void handleWebPermissionRequest(PermissionRequest request) {
        Uri origin = request.getOrigin();
        boolean ownOrigin = origin != null && WAILS_HOST.equals(origin.getHost()) && WAILS_SCHEME.equals(origin.getScheme());
        boolean audioOnly = false;
        for (String resource : request.getResources()) {
            if (PermissionRequest.RESOURCE_AUDIO_CAPTURE.equals(resource)) {
                audioOnly = true;
            } else {
                audioOnly = false;
                break;
            }
        }
        if (!ownOrigin || !audioOnly) {
            request.deny();
            return;
        }
        if (checkSelfPermission("android.permission.RECORD_AUDIO") == PackageManager.PERMISSION_GRANTED) {
            request.grant(new String[]{PermissionRequest.RESOURCE_AUDIO_CAPTURE});
            return;
        }
        if (pendingAudioRequest != null) pendingAudioRequest.deny();
        pendingAudioRequest = request;
        requestPermissions(new String[]{"android.permission.RECORD_AUDIO"}, AUDIO_PERMISSION_REQUEST);
    }

    /** Load the app page; false, with a message to the user, when the page bridge could not be installed safely. */
    private boolean loadApplication() {
        if (!bridgeInstalled) {
            showWebViewUnsupported();
            return false;
        }
        String url = WAILS_SCHEME + "://" + WAILS_HOST + "/";
        if (DEBUG) Log.d(TAG, "Loading URL: " + url);
        webView.loadUrl(url);
        return true;
    }

    private void showWebViewUnsupported() {
        PackageInfo info = WebViewCompat.getCurrentWebViewPackage(this);
        final String pkg = info != null ? info.packageName : "com.google.android.webview";
        String version = info != null && info.versionName != null ? info.versionName : "?";
        new AlertDialog.Builder(this)
                .setTitle(R.string.webview_outdated_title)
                .setMessage(getString(R.string.webview_unsupported_message, version))
                .setPositiveButton(R.string.webview_outdated_update, (d, w) -> {
                    openStore(pkg);
                    finish();
                })
                .setNegativeButton(R.string.webview_unsupported_close, (d, w) -> finish())
                .setCancelable(false)
                .show();
    }

    /**
     * Launch the system camera to capture a photo (video=false) or a video
     * (video=true). The capture is written to a FileProvider URI in the cache and
     * the result is delivered to JS as a "common:capture" event.
     */
    public void launchCameraCapture(boolean video) {
        if (checkSelfPermission("android.permission.CAMERA") != PackageManager.PERMISSION_GRANTED) {
            pendingCaptureIsVideo = video;
            requestPermissions(new String[]{"android.permission.CAMERA"}, CAMERA_PERMISSION_REQUEST);
            return;
        }
        try {
            File dir = new File(getCacheDir(), "captures");
            if (!dir.exists()) dir.mkdirs();
            pendingCaptureFile = new File(dir, "capture_" + System.currentTimeMillis() + (video ? ".mp4" : ".jpg"));
            pendingCaptureIsVideo = video;
            Uri uri = FileProvider.getUriForFile(this, getPackageName() + ".fileprovider", pendingCaptureFile);
            Intent intent = new Intent(video ? MediaStore.ACTION_VIDEO_CAPTURE : MediaStore.ACTION_IMAGE_CAPTURE);
            intent.putExtra(MediaStore.EXTRA_OUTPUT, uri);
            intent.addFlags(Intent.FLAG_GRANT_WRITE_URI_PERMISSION);
            // Don't pre-check with resolveActivity(): Android 11+ package visibility
            // hides other apps' intents unless declared in <queries>, so it can
            // return null even when a camera app exists. Just launch and handle a miss.
            startActivityForResult(intent, video ? VIDEO_CAPTURE_REQUEST : PHOTO_CAPTURE_REQUEST);
        } catch (android.content.ActivityNotFoundException e) {
            bridge.emitEvent("common:capture", "{\"error\":\"no camera app available\"}");
        } catch (Exception e) {
            Log.e(TAG, "launchCameraCapture failed", e);
            bridge.emitEvent("common:capture", "{\"error\":\"capture failed\"}");
        }
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grantResults) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults);
        if (requestCode == AUDIO_PERMISSION_REQUEST) {
            PermissionRequest request = pendingAudioRequest;
            pendingAudioRequest = null;
            if (request != null) {
                if (grantResults.length > 0 && grantResults[0] == PackageManager.PERMISSION_GRANTED) {
                    request.grant(new String[]{PermissionRequest.RESOURCE_AUDIO_CAPTURE});
                } else {
                    request.deny();
                }
            }
            return;
        }
        if (requestCode == CAMERA_PERMISSION_REQUEST) {
            if (grantResults.length > 0 && grantResults[0] == PackageManager.PERMISSION_GRANTED) {
                launchCameraCapture(pendingCaptureIsVideo);
            } else {
                bridge.emitEvent("common:capture", "{\"error\":\"camera permission denied\"}");
            }
            return;
        }
        if (bridge != null) {
            bridge.onRequestPermissionsResult(requestCode, grantResults);
        }
    }

    private void handleCaptureResult(int resultCode, @Nullable Intent data) {
        File file = pendingCaptureFile;
        final boolean video = pendingCaptureIsVideo;
        pendingCaptureFile = null;
        if (resultCode != RESULT_OK) {
            bridge.emitEvent("common:capture", "{\"cancelled\":true}");
            return;
        }
        // Some camera apps (commonly for video) ignore EXTRA_OUTPUT and instead
        // return a content URI in the result data; copy that into our cache.
        if ((file == null || !file.exists() || file.length() == 0)
                && data != null && data.getData() != null) {
            String copied = copyUriToCache(data.getData());
            if (copied != null) file = new File(copied);
        }
        final File f = file;
        if (f == null || !f.exists() || f.length() == 0) {
            bridge.emitEvent("common:capture", "{\"cancelled\":true}");
            return;
        }
        new Thread(() -> {
            try {
                JSONObject o = new JSONObject();
                o.put("type", video ? "video" : "photo");
                o.put("path", f.getAbsolutePath());
                o.put("size", f.length());
                if (!video) {
                    String thumb = makePhotoThumbnail(f);
                    if (thumb != null) o.put("thumb", thumb);
                }
                // Stream URL works for both: <video>/<img> load it from the cache
                // via shouldInterceptRequest (Range-enabled), no size limit.
                o.put("streamUrl", captureStreamUrl(f));
                bridge.emitEvent("common:capture", o.toString());
            } catch (Exception e) {
                Log.e(TAG, "handleCaptureResult failed", e);
                bridge.emitEvent("common:capture", "{\"error\":\"result processing failed\"}");
            }
        }).start();
    }

    /** Downscale a captured photo into a base64 JPEG data URL for display in the webview. */
    @Nullable
    private String makePhotoThumbnail(File file) {
        try {
            BitmapFactory.Options bounds = new BitmapFactory.Options();
            bounds.inJustDecodeBounds = true;
            BitmapFactory.decodeFile(file.getAbsolutePath(), bounds);
            int sample = 1;
            while (Math.max(bounds.outWidth, bounds.outHeight) / sample > 640) sample *= 2;
            BitmapFactory.Options opts = new BitmapFactory.Options();
            opts.inSampleSize = sample;
            Bitmap bmp = BitmapFactory.decodeFile(file.getAbsolutePath(), opts);
            if (bmp == null) return null;
            ByteArrayOutputStream baos = new ByteArrayOutputStream();
            bmp.compress(Bitmap.CompressFormat.JPEG, 70, baos);
            bmp.recycle();
            return "data:image/jpeg;base64," + Base64.encodeToString(baos.toByteArray(), Base64.NO_WRAP);
        } catch (Exception e) {
            return null;
        }
    }

    /**
     * Build a same-origin URL the webview can stream a capture from. Served by
     * serveCaptureFile (via shouldInterceptRequest); the path is relative to the
     * cache dir so both camera files (captures/) and copied content URIs
     * (wails-picker/) resolve.
     */
    private String captureStreamUrl(File file) {
        String base = getCacheDir().getAbsolutePath() + File.separator;
        String abs = file.getAbsolutePath();
        String rel = abs.startsWith(base) ? abs.substring(base.length()) : file.getName();
        return "/__capture__/" + Uri.encode(rel, "/");
    }

    /**
     * Serve a captured file (under the app cache) to the webview with HTTP Range
     * support, so &lt;video&gt; can stream and seek a clip of any length without
     * inlining it as a data URL.
     */
    private WebResourceResponse serveCaptureFile(String relPath, WebResourceRequest request) {
        try {
            File cache = getCacheDir();
            File file = new File(cache, Uri.decode(relPath));
            // Path-traversal guard: only ever serve files under the cache dir.
            if (!file.getCanonicalPath().startsWith(cache.getCanonicalPath() + File.separator)
                    || !file.exists() || !file.isFile()) {
                return new WebResourceResponse("text/plain", "UTF-8", 404, "Not Found",
                        new java.util.HashMap<>(), new java.io.ByteArrayInputStream(new byte[0]));
            }
            String name = file.getName().toLowerCase();
            String mime = name.endsWith(".mp4") ? "video/mp4"
                    : name.endsWith(".mov") ? "video/quicktime"
                    : name.endsWith(".jpg") || name.endsWith(".jpeg") ? "image/jpeg"
                    : name.endsWith(".png") ? "image/png" : "application/octet-stream";
            long length = file.length();
            java.util.Map<String, String> reqHeaders = request.getRequestHeaders();
            String range = reqHeaders != null ? reqHeaders.get("Range") : null;
            if (range == null && reqHeaders != null) range = reqHeaders.get("range");

            java.util.Map<String, String> headers = new java.util.HashMap<>();
            headers.put("Accept-Ranges", "bytes");
            headers.put("Cache-Control", "no-store");

            if (range != null && range.startsWith("bytes=")) {
                long start = 0, end = length - 1;
                String spec = range.substring(6).trim();
                int dash = spec.indexOf('-');
                if (dash >= 0) {
                    try {
                        if (dash > 0) start = Long.parseLong(spec.substring(0, dash).trim());
                        String e = spec.substring(dash + 1).trim();
                        if (!e.isEmpty()) end = Long.parseLong(e);
                    } catch (NumberFormatException ignored) { }
                }
                if (start < 0) start = 0;
                if (end >= length) end = length - 1;
                if (start > end) { start = 0; end = length - 1; }
                long count = end - start + 1;
                java.io.InputStream in = new java.io.FileInputStream(file);
                long toSkip = start;
                while (toSkip > 0) {
                    long s = in.skip(toSkip);
                    if (s <= 0) break;
                    toSkip -= s;
                }
                headers.put("Content-Range", "bytes " + start + "-" + end + "/" + length);
                headers.put("Content-Length", String.valueOf(count));
                return new WebResourceResponse(mime, null, 206, "Partial Content",
                        headers, new LimitedInputStream(in, count));
            }
            headers.put("Content-Length", String.valueOf(length));
            return new WebResourceResponse(mime, null, 200, "OK", headers,
                    new java.io.FileInputStream(file));
        } catch (Exception e) {
            Log.e(TAG, "serveCaptureFile failed", e);
            return new WebResourceResponse("text/plain", "UTF-8", 500, "Error",
                    new java.util.HashMap<>(), new java.io.ByteArrayInputStream(new byte[0]));
        }
    }

    /** Wraps a stream to yield at most a fixed number of bytes (for Range responses). */
    private static final class LimitedInputStream extends java.io.FilterInputStream {
        private long remaining;
        LimitedInputStream(java.io.InputStream in, long limit) {
            super(in);
            this.remaining = limit;
        }
        @Override public int read() throws java.io.IOException {
            if (remaining <= 0) return -1;
            int b = super.read();
            if (b >= 0) remaining--;
            return b;
        }
        @Override public int read(byte[] b, int off, int len) throws java.io.IOException {
            if (remaining <= 0) return -1;
            int n = super.read(b, off, (int) Math.min(len, remaining));
            if (n > 0) remaining -= n;
            return n;
        }
    }

    /**
     * Launch the system document picker. Results are copied into the app's
     * cache directory so Go receives real filesystem paths. Called by
     * WailsBridge on the main thread.
     */
    public void launchFilePicker(int callbackID, boolean multiple) {
        synchronized (this) {
            if (pendingFilePickerCallbackID != -1) {
                // Only one picker can be in flight
                bridge.filePickerDone(callbackID);
                return;
            }
            pendingFilePickerCallbackID = callbackID;
        }

        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType("*/*");
        intent.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, multiple);
        try {
            startActivityForResult(intent, FILE_PICKER_REQUEST);
        } catch (Exception e) {
            Log.e(TAG, "Failed to launch file picker", e);
            pendingFilePickerCallbackID = -1;
            bridge.filePickerDone(callbackID);
        }
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, @Nullable Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == PHOTO_CAPTURE_REQUEST || requestCode == VIDEO_CAPTURE_REQUEST) {
            handleCaptureResult(resultCode, data);
            return;
        }
        if (requestCode == FILE_CHOOSER_REQUEST) {
            handleFileChooserResult(resultCode, data);
            return;
        }
        if (requestCode == DocumentFolders.REQUEST) {
            DocumentFolders.onActivityResult(this, resultCode, data);
            return;
        }
        if (requestCode != FILE_PICKER_REQUEST) {
            return;
        }
        final int callbackID = pendingFilePickerCallbackID;
        pendingFilePickerCallbackID = -1;
        if (callbackID == -1) {
            return;
        }

        final List<Uri> uris = new ArrayList<>();
        if (resultCode == RESULT_OK && data != null) {
            if (data.getClipData() != null) {
                for (int i = 0; i < data.getClipData().getItemCount(); i++) {
                    uris.add(data.getClipData().getItemAt(i).getUri());
                }
            } else if (data.getData() != null) {
                uris.add(data.getData());
            }
        }

        // Copy the documents off the main thread, then notify Go
        new Thread(() -> {
            JSONArray failed = new JSONArray();
            for (Uri uri : uris) {
                String path = copyUriToCache(uri);
                if (path != null) {
                    bridge.filePickerResult(callbackID, path);
                } else {
                    failed.put(describeDocument(uri).name);
                }
            }
            // Go only hears of the files that were copied; the page tells the user about the others.
            if (failed.length() > 0) emitPickEvent("common:pickFailed", "names", failed, -1);
            bridge.filePickerDone(callbackID);
        }).start();
    }

    /** Copying a document at least this large takes long enough to tell the user about it. */
    private static final long LARGE_DOCUMENT_BYTES = 32L * 1024 * 1024;

    private static final class DocumentInfo {
        String name = "document";
        long size = -1;
    }

    /** The display name of a document, without any folder, and its size (-1 when the provider does not tell). */
    private DocumentInfo describeDocument(Uri uri) {
        DocumentInfo info = new DocumentInfo();
        try (Cursor cursor = getContentResolver().query(uri, null, null, null, null)) {
            if (cursor != null && cursor.moveToFirst()) {
                int name = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME);
                if (name >= 0 && cursor.getString(name) != null) {
                    String base = new File(cursor.getString(name)).getName();
                    if (!base.isEmpty() && !base.equals(".") && !base.equals("..")) info.name = base;
                }
                int size = cursor.getColumnIndex(OpenableColumns.SIZE);
                if (size >= 0 && !cursor.isNull(size)) info.size = cursor.getLong(size);
            }
        } catch (Exception ignored) {
        }
        return info;
    }

    private void emitPickEvent(String event, String key, Object value, long size) {
        try {
            JSONObject payload = new JSONObject().put(key, value);
            if (size >= 0) payload.put("size", size);
            bridge.emitEvent(event, payload.toString());
        } catch (JSONException e) {
            Log.e(TAG, event + " failed", e);
        }
    }

    /**
     * Copy a content URI into the app cache and return its filesystem path, or null when it could not be copied
     * completely; nothing is left behind then. The Go side deletes the copy after use, and at the next start of the
     * process whatever is left (internal/platform/picked_files.go, which knows the folder names used here).
     */
    @Nullable
    private String copyUriToCache(Uri uri) {
        DocumentInfo info = describeDocument(uri);
        if (info.size >= LARGE_DOCUMENT_BYTES) emitPickEvent("common:pickPreparing", "name", info.name, info.size);
        File dir = new File(getCacheDir(), "wails-picker/p" + System.nanoTime());
        if (!dir.mkdirs()) {
            return null;
        }
        File out = new File(dir, info.name);
        boolean complete = false;
        try {
            try (InputStream in = getContentResolver().openInputStream(uri);
                 OutputStream os = new FileOutputStream(out)) {
                if (in == null) {
                    return null;
                }
                byte[] buf = new byte[64 * 1024];
                int n;
                while ((n = in.read(buf)) > 0) {
                    os.write(buf, 0, n);
                }
            }
            complete = true;
            return out.getAbsolutePath();
        } catch (Exception e) {
            Log.e(TAG, "Failed to copy picked document", e);
            return null;
        } finally {
            if (!complete) {
                out.delete();
                dir.delete();
            }
        }
    }

    // ---- System events ---------------------------------------------------
    // Battery/power, screen lock and network connectivity are surfaced to JS as
    // "system:*" events. The OS broadcasts used here (ACTION_BATTERY_CHANGED,
    // SCREEN_OFF, USER_PRESENT, POWER_SAVE_MODE_CHANGED) are protected system
    // broadcasts, so dynamic registration needs no RECEIVER_* export flag.

    private void registerSystemEventReceivers() {
        // Battery + charging state (sticky broadcast: the current value is
        // delivered to the receiver immediately on registration).
        batteryReceiver = new BroadcastReceiver() {
            @Override public void onReceive(Context context, Intent intent) {
                emitBattery(intent);
            }
        };
        registerReceiver(batteryReceiver, new IntentFilter(Intent.ACTION_BATTERY_CHANGED));

        // Low-power (battery saver) mode toggles → re-emit battery with the flag.
        powerSaveReceiver = new BroadcastReceiver() {
            @Override public void onReceive(Context context, Intent intent) {
                emitBattery(registerSticky(Intent.ACTION_BATTERY_CHANGED));
            }
        };
        registerReceiver(powerSaveReceiver,
                new IntentFilter(PowerManager.ACTION_POWER_SAVE_MODE_CHANGED));

        // Screen lock / unlock. SCREEN_OFF ≈ locked; USER_PRESENT = unlocked.
        screenReceiver = new BroadcastReceiver() {
            @Override public void onReceive(Context context, Intent intent) {
                String action = intent.getAction();
                if (Intent.ACTION_SCREEN_OFF.equals(action)) {
                    emitLock(true);
                } else if (Intent.ACTION_USER_PRESENT.equals(action)) {
                    emitLock(false);
                }
            }
        };
        IntentFilter screenFilter = new IntentFilter();
        screenFilter.addAction(Intent.ACTION_SCREEN_OFF);
        screenFilter.addAction(Intent.ACTION_USER_PRESENT);
        registerReceiver(screenReceiver, screenFilter);

        // Network connectivity / transport type / cellular signal strength.
        connectivityManager = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
        if (connectivityManager != null) {
            networkCallback = new ConnectivityManager.NetworkCallback() {
                @Override public void onAvailable(Network network) { emitNetwork(network); }
                @Override public void onLost(Network network) { emitNetworkDisconnected(); }
                @Override public void onCapabilitiesChanged(Network network, NetworkCapabilities caps) {
                    emitNetwork(network);
                }
            };
            try {
                connectivityManager.registerDefaultNetworkCallback(networkCallback);
            } catch (Exception e) {
                Log.e(TAG, "registerDefaultNetworkCallback failed", e);
            }
        }
    }

    private void unregisterSystemEventReceivers() {
        safeUnregister(batteryReceiver);
        batteryReceiver = null;
        safeUnregister(powerSaveReceiver);
        powerSaveReceiver = null;
        safeUnregister(screenReceiver);
        screenReceiver = null;
        if (connectivityManager != null && networkCallback != null) {
            try {
                connectivityManager.unregisterNetworkCallback(networkCallback);
            } catch (Exception ignored) {
            }
            networkCallback = null;
        }
    }

    private void safeUnregister(BroadcastReceiver r) {
        if (r != null) {
            try {
                unregisterReceiver(r);
            } catch (Exception ignored) {
            }
        }
    }

    /** Read the current sticky value for an action without a standing receiver. */
    @Nullable
    private Intent registerSticky(String action) {
        return registerReceiver(null, new IntentFilter(action));
    }

    /** Push current battery / network / theme so a freshly-loaded UI is populated. */
    private void emitSystemSnapshot() {
        emitBattery(registerSticky(Intent.ACTION_BATTERY_CHANGED));
        if (connectivityManager != null) {
            Network active = connectivityManager.getActiveNetwork();
            if (active != null) {
                emitNetwork(active);
            } else {
                emitNetworkDisconnected();
            }
        }
        emitTheme();
    }

    private void emitBattery(@Nullable Intent batteryStatus) {
        try {
            float level = -1f;
            String state = "unknown";
            if (batteryStatus != null) {
                int lvl = batteryStatus.getIntExtra(BatteryManager.EXTRA_LEVEL, -1);
                int scale = batteryStatus.getIntExtra(BatteryManager.EXTRA_SCALE, -1);
                if (lvl >= 0 && scale > 0) {
                    level = lvl / (float) scale;
                }
                switch (batteryStatus.getIntExtra(BatteryManager.EXTRA_STATUS, -1)) {
                    case BatteryManager.BATTERY_STATUS_CHARGING: state = "charging"; break;
                    case BatteryManager.BATTERY_STATUS_FULL: state = "full"; break;
                    case BatteryManager.BATTERY_STATUS_DISCHARGING:
                    case BatteryManager.BATTERY_STATUS_NOT_CHARGING: state = "unplugged"; break;
                    default: state = "unknown"; break;
                }
            }
            boolean lowPower = false;
            PowerManager pm = (PowerManager) getSystemService(Context.POWER_SERVICE);
            if (pm != null) {
                lowPower = pm.isPowerSaveMode();
            }
            JSONObject o = new JSONObject();
            o.put("level", (double) level);
            o.put("state", state);
            o.put("lowPowerMode", lowPower);
            if (bridge != null) bridge.emitSystemEvent("android:BatteryChanged", o.toString());
        } catch (Exception e) {
            Log.e(TAG, "emitBattery failed", e);
        }
    }

    private void emitNetwork(@Nullable Network network) {
        try {
            boolean connected = false;
            String type = "none";
            boolean metered = false;
            Integer signal = null;
            if (connectivityManager != null && network != null) {
                NetworkCapabilities caps = connectivityManager.getNetworkCapabilities(network);
                if (caps != null) {
                    connected = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET);
                    if (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) {
                        type = "wifi";
                    } else if (caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)) {
                        type = "cellular";
                    } else if (caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)) {
                        type = "wired";
                    } else {
                        type = "other";
                    }
                    metered = !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED);
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                        int s = caps.getSignalStrength();
                        if (s != Integer.MIN_VALUE) {
                            signal = s; // dBm; closer to 0 is a stronger signal
                        }
                    }
                }
            }
            JSONObject o = new JSONObject();
            o.put("connected", connected);
            o.put("type", type);
            o.put("metered", metered);
            if (signal != null) {
                o.put("signal", (int) signal);
            }
            if (bridge != null) bridge.emitSystemEvent("android:NetworkChanged", o.toString());
        } catch (Exception e) {
            Log.e(TAG, "emitNetwork failed", e);
        }
    }

    private void emitNetworkDisconnected() {
        try {
            JSONObject o = new JSONObject();
            o.put("connected", false);
            o.put("type", "none");
            o.put("metered", false);
            if (bridge != null) bridge.emitSystemEvent("android:NetworkChanged", o.toString());
        } catch (Exception ignored) {
        }
    }

    private void emitLock(boolean locked) {
        // Lock/unlock are signals (no payload); name carries the state.
        if (bridge != null) {
            bridge.emitSystemEvent(locked ? "android:ScreenLocked" : "android:ScreenUnlocked", "{}");
        }
    }

    private void emitTheme() {
        try {
            int mode = getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK;
            JSONObject o = new JSONObject();
            // "isDarkMode" matches the context key the desktop platforms use.
            o.put("isDarkMode", mode == Configuration.UI_MODE_NIGHT_YES);
            if (bridge != null) bridge.emitSystemEvent("android:ThemeChanged", o.toString());
        } catch (Exception ignored) {
        }
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        // Fires for theme, size (rotation, split screen, freeform, fold/unfold), density, font scale, keyboard
        // and locale changes because the manifest lists them in android:configChanges, so the Activity, the
        // WebView and its page survive them.
        emitTheme();
        if (bridge != null) {
            bridge.emitHardwareKeyboard(newConfig);
            bridge.emitFontScale(newConfig);
        }
        View decor = getWindow().getDecorView();
        decor.requestApplyInsets();
        if (webView != null) {
            webView.requestApplyInsets();
            webView.post(() -> {
                if (bridge != null) bridge.emitCurrentInsets();
                foldTracker.report(false);
                if (webView != null) updateGestureExclusion(webView);
            });
        }
    }

    @Override
    protected void onStart() {
        super.onStart();
        // Battery: only monitor system events while the app is visible.
        if (!systemReceiversRegistered) {
            registerSystemEventReceivers();
            systemReceiversRegistered = true;
        }
        foldTracker.start();
        if (bridge != null) {
            bridge.onStart();
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (bridge != null) {
            bridge.onResume();
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        if (bridge != null) {
            bridge.onPause();
        }
    }

    @Override
    protected void onStop() {
        super.onStop();
        if (systemReceiversRegistered) {
            unregisterSystemEventReceivers();
            systemReceiversRegistered = false;
        }
        foldTracker.stop();
        if (bridge != null) {
            bridge.onStop();
        }
    }

    @Override
    public void onLowMemory() {
        super.onLowMemory();
        if (bridge != null) {
            bridge.onLowMemory();
        }
    }

    @Override
    protected void onDestroy() {
        super.onDestroy();
        if (systemReceiversRegistered) {
            unregisterSystemEventReceivers();
            systemReceiversRegistered = false;
        }
        foldTracker.stop();
        if (pendingFileChooser != null) {
            pendingFileChooser.onReceiveValue(null);
            pendingFileChooser = null;
        }
        DocumentFolders.onDestroy();
        // The picker's result would reach the next Activity, which does not know the request: Go stops waiting now.
        if (pendingFilePickerCallbackID != -1 && bridge != null) {
            bridge.filePickerDone(pendingFilePickerCallbackID);
            pendingFilePickerCallbackID = -1;
        }
        // The Go application is process-wide and keeps running: a recreated Activity re-attaches to it, and the
        // process ends with the app. nativeShutdown is not called here: Wails' Android Quit does not stop the Go
        // side, and marking the bridge uninitialised would make the next Activity unable to reach it.
        if (bridge != null) {
            bridge.detach(this, webView);
        }
        if (webView != null) {
            webView.destroy();
        }
    }
}
