package com.wails.app;

import android.Manifest;
import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.hardware.display.DisplayManager;
import android.net.Uri;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.provider.Settings;
import android.util.Log;
import android.util.Size;
import android.view.Display;
import android.view.Gravity;
import android.view.ViewGroup;
import android.view.Window;
import android.view.WindowManager;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.TextView;

import androidx.activity.ComponentActivity;
import androidx.activity.ComponentDialog;
import androidx.activity.result.ActivityResultLauncher;
import androidx.activity.result.contract.ActivityResultContracts;
import androidx.annotation.NonNull;
import androidx.annotation.Nullable;
import androidx.camera.core.CameraInfo;
import androidx.camera.core.CameraInfoUnavailableException;
import androidx.camera.core.CameraSelector;
import androidx.camera.core.CameraState;
import androidx.camera.core.ImageAnalysis;
import androidx.camera.core.ImageProxy;
import androidx.camera.core.Preview;
import androidx.camera.core.resolutionselector.ResolutionSelector;
import androidx.camera.core.resolutionselector.ResolutionStrategy;
import androidx.camera.lifecycle.ProcessCameraProvider;
import androidx.camera.view.PreviewView;
import androidx.core.content.ContextCompat;
import androidx.core.graphics.Insets;
import androidx.core.view.ViewCompat;
import androidx.core.view.WindowCompat;
import androidx.core.view.WindowInsetsCompat;
import androidx.lifecycle.DefaultLifecycleObserver;
import androidx.lifecycle.Lifecycle;
import androidx.lifecycle.LifecycleOwner;
import androidx.lifecycle.LiveData;
import androidx.lifecycle.Observer;

import com.google.common.util.concurrent.ListenableFuture;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * Scans one QR code for the page (src/features/qr/qrScan.ts) in a full-screen dialog over the page. A dialog and not
 * an Activity: the app stays in the foreground, so its connections do, and MainActivity handles rotation, folding and
 * resizing without being recreated. The camera follows the lifecycle of the Activity: it is closed while the app is not
 * visible and opened again when it is.
 *
 * The text may be a one-time secret. It goes back as the reply to the page that asked and nowhere else: it is not
 * logged, stored or sent as an event.
 */
final class QrScanner implements DefaultLifecycleObserver {
    private static final String TAG = "QrScanner";

    // The scan in progress, or null. Main thread.
    private static QrScanner current;

    private final ComponentActivity activity;
    private final JSONObject labels;
    private final DocumentFolders.Answer answer;
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private final ExecutorService frames = Executors.newSingleThreadExecutor();

    // Main thread.
    private boolean finished;
    private ActivityResultLauncher<String> permissionLauncher;
    private ComponentDialog dialog;
    private TextView message;
    private ProcessCameraProvider provider;
    private Preview preview;
    private ImageAnalysis analysis;
    private LiveData<CameraState> cameraState;
    private final Observer<CameraState> cameraObserver = this::onCameraState;
    private DisplayManager.DisplayListener displayListener;

    private QrScanner(ComponentActivity activity, JSONObject labels, DocumentFolders.Answer answer) {
        this.activity = activity;
        this.labels = labels;
        this.answer = answer;
    }

    /** Run a method of window.wails that belongs here; false when it does not. The answer comes when the scan ends. */
    static boolean call(@Nullable Activity activity, String method, String payload, DocumentFolders.Answer answer) {
        if (method.equals("openAppSettings")) {
            answer.send(activity != null && openAppSettings(activity));
            return true;
        }
        if (!method.equals("scanQr")) return false;
        JSONObject labels;
        try {
            labels = new JSONArray(payload).getJSONObject(0);
        } catch (JSONException e) {
            answer.send(null);
            return true;
        }
        if (!(activity instanceof ComponentActivity)) {
            answer.send(null);
            return true;
        }
        activity.runOnUiThread(() -> {
            // A page that was reloaded asks again while the scanner of the old one is open.
            if (current != null) current.finish("cancelled");
            current = new QrScanner((ComponentActivity) activity, labels, answer);
            try {
                current.start();
            } catch (RuntimeException e) {
                Log.e(TAG, "The scanner did not start", e);
                if (current != null) current.finish("failed");
            }
        });
        return true;
    }

    private static boolean openAppSettings(Activity activity) {
        try {
            activity.startActivity(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                    Uri.fromParts("package", activity.getPackageName(), null)));
            return true;
        } catch (ActivityNotFoundException | SecurityException e) {
            Log.w(TAG, "The app settings did not open", e);
            return false;
        }
    }

    private void start() {
        // Nothing opens the camera behind the user's back.
        if (!activity.getLifecycle().getCurrentState().isAtLeast(Lifecycle.State.STARTED)) {
            finish("cancelled");
            return;
        }
        if (!activity.getPackageManager().hasSystemFeature(PackageManager.FEATURE_CAMERA_ANY)) {
            finish("no-camera");
            return;
        }
        activity.getLifecycle().addObserver(this);
        if (activity.checkSelfPermission(Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) open();
        else askPermission();
    }

    private void askPermission() {
        final boolean rationaleBefore = activity.shouldShowRequestPermissionRationale(Manifest.permission.CAMERA);
        final long asked = SystemClock.elapsedRealtime();
        permissionLauncher = activity.getActivityResultRegistry().register("nexterm-qr",
                new ActivityResultContracts.RequestPermission(), granted -> {
                    if (finished) return;
                    if (granted) {
                        try {
                            open();
                        } catch (RuntimeException e) {
                            Log.e(TAG, "The scanner did not open", e);
                            finish("failed");
                        }
                        return;
                    }
                    // The page decides from these whether the system will ask again.
                    JSONObject result = result("permission-denied");
                    try {
                        result.put("rationaleBefore", rationaleBefore)
                                .put("rationaleAfter", activity.shouldShowRequestPermissionRationale(Manifest.permission.CAMERA))
                                .put("elapsedMs", SystemClock.elapsedRealtime() - asked);
                    } catch (JSONException e) {
                        Log.e(TAG, "The permission answer is incomplete", e);
                    }
                    finish(result);
                });
        permissionLauncher.launch(Manifest.permission.CAMERA);
    }

    private void open() {
        dialog = new ComponentDialog(activity, android.R.style.Theme_Material_NoActionBar);
        PreviewView view = new PreviewView(activity);
        // A TextureView follows the resizing of split screens and foldables without a black frame.
        view.setImplementationMode(PreviewView.ImplementationMode.COMPATIBLE);
        FrameLayout root = new FrameLayout(activity);
        root.setBackgroundColor(Color.BLACK);
        root.addView(view, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        root.addView(controls(), new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.BOTTOM));
        dialog.setContentView(root);
        Window window = dialog.getWindow();
        if (window != null) {
            window.setLayout(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT);
            // The picture shows the secret code: keep it out of the app switcher and of screenshots.
            window.addFlags(WindowManager.LayoutParams.FLAG_SECURE | WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
            WindowCompat.setDecorFitsSystemWindows(window, false);
        }
        // System back and the back gesture cancel the dialog.
        dialog.setOnCancelListener(cancelled -> finish("cancelled"));
        dialog.show();

        ListenableFuture<ProcessCameraProvider> starting = ProcessCameraProvider.getInstance(activity);
        starting.addListener(() -> {
            if (finished) return;
            try {
                provider = starting.get();
                bind(view);
            } catch (Exception e) {
                Log.e(TAG, "The camera did not start", e);
                finish("failed");
            }
        }, ContextCompat.getMainExecutor(activity));
    }

    private LinearLayout controls() {
        final int space = dp(16);
        message = new TextView(activity);
        message.setText(labels.optString("hint"));
        message.setTextColor(Color.WHITE);
        message.setTextSize(16);
        message.setGravity(Gravity.CENTER);
        message.setAccessibilityLiveRegion(TextView.ACCESSIBILITY_LIVE_REGION_POLITE);
        Button cancel = new Button(activity);
        cancel.setText(labels.optString("cancel"));
        cancel.setAllCaps(false);
        cancel.setMinHeight(dp(48));
        cancel.setMinWidth(dp(160));
        cancel.setOnClickListener(clicked -> finish("cancelled"));
        LinearLayout bar = new LinearLayout(activity);
        bar.setOrientation(LinearLayout.VERTICAL);
        bar.setGravity(Gravity.CENTER_HORIZONTAL);
        bar.setBackgroundColor(0xB3000000);
        bar.setPadding(space, space, space, space);
        bar.addView(message, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        LinearLayout.LayoutParams below = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        below.topMargin = dp(12);
        bar.addView(cancel, below);
        // The window is drawn edge to edge: keep the controls clear of the system bars and a camera cutout.
        ViewCompat.setOnApplyWindowInsetsListener(bar, (v, insets) -> {
            Insets safe = insets.getInsets(WindowInsetsCompat.Type.systemBars() | WindowInsetsCompat.Type.displayCutout());
            v.setPadding(space + safe.left, space, space + safe.right, space + safe.bottom);
            return insets;
        });
        return bar;
    }

    private int dp(int value) {
        return Math.round(value * activity.getResources().getDisplayMetrics().density);
    }

    private void bind(PreviewView view) throws CameraInfoUnavailableException {
        CameraSelector selector = selectCamera(provider);
        if (selector == null) {
            finish("no-camera");
            return;
        }
        preview = new Preview.Builder().build();
        preview.setSurfaceProvider(view.getSurfaceProvider());
        analysis = new ImageAnalysis.Builder()
                .setResolutionSelector(new ResolutionSelector.Builder()
                        .setResolutionStrategy(new ResolutionStrategy(new Size(1280, 720),
                                ResolutionStrategy.FALLBACK_RULE_CLOSEST_HIGHER_THEN_LOWER))
                        .build())
                .setBackpressureStrategy(ImageAnalysis.STRATEGY_KEEP_ONLY_LATEST)
                .build();
        final QrFrames reader = new QrFrames();
        analysis.setAnalyzer(frames, image -> read(reader, image));
        watchRotation(view);
        cameraState = provider.bindToLifecycle(activity, selector, preview, analysis).getCameraInfo().getCameraState();
        cameraState.observe(activity, cameraObserver);
    }

    /** The back camera, else the front one, else any other, such as the USB camera of a Chromebook. */
    @Nullable
    private static CameraSelector selectCamera(ProcessCameraProvider provider) throws CameraInfoUnavailableException {
        if (provider.hasCamera(CameraSelector.DEFAULT_BACK_CAMERA)) return CameraSelector.DEFAULT_BACK_CAMERA;
        if (provider.hasCamera(CameraSelector.DEFAULT_FRONT_CAMERA)) return CameraSelector.DEFAULT_FRONT_CAMERA;
        List<CameraInfo> others = provider.getAvailableCameraInfos();
        return others.isEmpty() ? null : others.get(0).getCameraSelector();
    }

    /** MainActivity is not recreated on a rotation, so the picture is turned here. A code is read whichever way up. */
    private void watchRotation(PreviewView view) {
        DisplayManager displays = (DisplayManager) activity.getSystemService(Context.DISPLAY_SERVICE);
        if (displays == null) return;
        displayListener = new DisplayManager.DisplayListener() {
            @Override
            public void onDisplayChanged(int displayId) {
                Display display = view.getDisplay();
                if (!finished && display != null && display.getDisplayId() == displayId) preview.setTargetRotation(display.getRotation());
            }

            @Override
            public void onDisplayAdded(int displayId) {
            }

            @Override
            public void onDisplayRemoved(int displayId) {
            }
        };
        displays.registerDisplayListener(displayListener, mainHandler);
    }

    /** Frame thread. */
    private void read(QrFrames reader, ImageProxy image) {
        final String text;
        try {
            ImageProxy.PlaneProxy brightness = image.getPlanes()[0];
            text = reader.read(brightness.getBuffer(), brightness.getRowStride(), image.getWidth(), image.getHeight());
        } finally {
            image.close();
        }
        if (text == null) return;
        mainHandler.post(() -> {
            if (finished) return;
            JSONObject result = result("scanned");
            try {
                result.put("text", text);
            } catch (JSONException e) {
                result = result("failed");
            }
            finish(result);
        });
    }

    private void onCameraState(CameraState state) {
        CameraState.StateError error = state.getError();
        if (finished) return;
        if (error != null && error.getType() == CameraState.ErrorType.CRITICAL) {
            Log.w(TAG, "The camera stopped with error " + error.getCode());
            finish("failed");
            return;
        }
        // CameraX opens a camera that another app holds as soon as it is free.
        message.setText(labels.optString(error != null ? "unavailable" : "hint"));
    }

    @Override
    public void onDestroy(@NonNull LifecycleOwner owner) {
        finish("cancelled");
    }

    private static JSONObject result(String kind) {
        try {
            return new JSONObject().put("kind", kind);
        } catch (JSONException e) {
            throw new IllegalStateException(e);
        }
    }

    private void finish(String kind) {
        finish(result(kind));
    }

    /** Every way out of the scanner: releases the camera, closes the dialog and answers the page, once. */
    private void finish(JSONObject result) {
        if (finished) return;
        finished = true;
        if (current == this) current = null;
        try {
            activity.getLifecycle().removeObserver(this);
            if (permissionLauncher != null) permissionLauncher.unregister();
            if (cameraState != null) cameraState.removeObserver(cameraObserver);
            if (displayListener != null) {
                DisplayManager displays = (DisplayManager) activity.getSystemService(Context.DISPLAY_SERVICE);
                if (displays != null) displays.unregisterDisplayListener(displayListener);
            }
            if (analysis != null) analysis.clearAnalyzer();
            if (provider != null && preview != null) provider.unbind(preview, analysis);
        } catch (RuntimeException e) {
            Log.e(TAG, "The camera was not released cleanly", e);
        }
        frames.shutdown();
        if (dialog != null) {
            dialog.setOnCancelListener(null);
            try {
                dialog.dismiss();
            } catch (RuntimeException e) {
                Log.w(TAG, "The scanner was closed with its window", e);
            }
        }
        answer.send(result);
    }
}
