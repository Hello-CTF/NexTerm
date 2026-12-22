package com.wails.app;

import android.Manifest;
import android.app.Activity;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.speech.RecognitionListener;
import android.speech.RecognizerIntent;
import android.speech.SpeechRecognizer;
import android.util.Log;

import androidx.activity.ComponentActivity;
import androidx.activity.result.ActivityResultLauncher;
import androidx.activity.result.contract.ActivityResultContracts;
import androidx.annotation.NonNull;
import androidx.lifecycle.DefaultLifecycleObserver;
import androidx.lifecycle.LifecycleOwner;

import org.json.JSONException;
import org.json.JSONObject;

import java.util.ArrayList;

/**
 * The speech recognizer of the system for the page (src/features/voice/androidSpeech.ts). It recognizes one utterance
 * per start(); the page chains them and interprets the errors. Everything it reports is a "common:speech" event
 * {session, type, ...}. The recognizer runs on the main thread and is released when the page is done, when the app
 * leaves the screen and when its Activity goes.
 */
final class WailsSpeech {
    private static final String TAG = "WailsSpeech";
    // A page that was reloaded never says that it is done.
    private static final long IDLE_RELEASE_MS = 5000;

    // Process-wide like the bridge, so a new page cannot open a second recognizer beside an old one.
    private static WailsSpeech instance;

    private final WailsBridge bridge;
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private final Runnable releaseIdle = this::release;

    // Main thread.
    private SpeechRecognizer recognizer;
    private boolean recognizerOnDevice;
    private Activity recognizerOwner;
    // The utterance being recognized, or null.
    private String session;
    private Activity observed;
    private String permissionSession;
    private ActivityResultLauncher<String> permissionLauncher;

    private WailsSpeech(WailsBridge bridge) {
        this.bridge = bridge;
    }

    static synchronized WailsSpeech of(WailsBridge bridge) {
        if (instance == null) instance = new WailsSpeech(bridge);
        return instance;
    }

    /** {available, onDevice, service}: a recognition service, recognition that keeps the audio here, and its name. */
    JSONObject status() throws JSONException {
        Activity activity = bridge.getActivity();
        return new JSONObject()
                .put("available", SpeechRecognizer.isRecognitionAvailable(activity))
                .put("onDevice", onDeviceAvailable(activity))
                .put("service", serviceName(activity));
    }

    private static boolean onDeviceAvailable(Context context) {
        return Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && SpeechRecognizer.isOnDeviceRecognitionAvailable(context);
    }

    private static String serviceName(Context context) {
        try {
            // Not a public constant, but readable: the service createSpeechRecognizer uses.
            String value = Settings.Secure.getString(context.getContentResolver(), "voice_recognition_service");
            ComponentName service = value != null ? ComponentName.unflattenFromString(value) : null;
            if (service == null) return "";
            PackageManager packages = context.getPackageManager();
            return packages.getApplicationLabel(packages.getApplicationInfo(service.getPackageName(), 0)).toString();
        } catch (Exception e) {
            Log.w(TAG, "The recognition service has no name", e);
            return "";
        }
    }

    /** True when the microphone may be used; otherwise the user is asked and a "permission" event answers. */
    boolean requestPermission(String id) {
        final Activity activity = bridge.getActivity();
        if (activity.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED) return true;
        mainHandler.post(() -> askPermission(id, activity));
        return false;
    }

    private void askPermission(String id, Activity activity) {
        answerPermission(false);
        permissionSession = id;
        if (activity.isDestroyed()) {
            answerPermission(false);
            return;
        }
        observe(activity);
        permissionLauncher = ((ComponentActivity) activity).getActivityResultRegistry().register("nexterm-speech",
                new ActivityResultContracts.RequestPermission(), this::answerPermission);
        permissionLauncher.launch(Manifest.permission.RECORD_AUDIO);
    }

    private void answerPermission(boolean granted) {
        String id = permissionSession;
        permissionSession = null;
        if (permissionLauncher != null) permissionLauncher.unregister();
        permissionLauncher = null;
        if (id != null) emit(id, "permission", "granted", granted);
    }

    /** Listens for one utterance; an earlier one is dropped. */
    boolean start(String id, String language, boolean onDevice) {
        mainHandler.post(() -> {
            try {
                listen(id, language, onDevice);
            } catch (RuntimeException e) {
                Log.e(TAG, "Recognition did not start", e);
                release();
                emit(id, "error", "code", SpeechRecognizer.ERROR_CLIENT);
            }
        });
        return true;
    }

    boolean stop(String id) {
        mainHandler.post(() -> {
            if (recognizer != null && id.equals(session)) recognizer.stopListening();
        });
        return true;
    }

    boolean cancel() {
        mainHandler.post(this::release);
        return true;
    }

    private void listen(String id, String language, boolean onDevice) {
        mainHandler.removeCallbacks(releaseIdle);
        Activity activity = bridge.getActivity();
        if (recognizer != null && (session != null || recognizerOnDevice != onDevice || recognizerOwner != activity)) {
            release();
        }
        // Nothing records behind the user's back.
        if (activity.isDestroyed() || !((ComponentActivity) activity).getLifecycle().getCurrentState()
                .isAtLeast(androidx.lifecycle.Lifecycle.State.STARTED)) {
            emit(id, "interrupted", null, null);
            return;
        }
        observe(activity);
        if (recognizer == null) {
            recognizer = onDevice && Build.VERSION.SDK_INT >= Build.VERSION_CODES.S
                    ? SpeechRecognizer.createOnDeviceSpeechRecognizer(activity)
                    : SpeechRecognizer.createSpeechRecognizer(activity);
            recognizerOnDevice = onDevice;
            recognizerOwner = activity;
        }
        session = id;
        recognizer.setRecognitionListener(new Listener(id));
        recognizer.startListening(new Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH)
                .putExtra(RecognizerIntent.EXTRA_LANGUAGE_MODEL, RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
                .putExtra(RecognizerIntent.EXTRA_LANGUAGE, language)
                .putExtra(RecognizerIntent.EXTRA_PARTIAL_RESULTS, true)
                .putExtra(RecognizerIntent.EXTRA_CALLING_PACKAGE, activity.getPackageName()));
    }

    private void release() {
        mainHandler.removeCallbacks(releaseIdle);
        session = null;
        SpeechRecognizer old = recognizer;
        recognizer = null;
        recognizerOwner = null;
        if (old == null) return;
        try {
            old.cancel();
            old.destroy();
        } catch (RuntimeException e) {
            Log.w(TAG, "The recognizer was not released cleanly", e);
        }
    }

    /** The app leaves the screen: the microphone is freed at once, and the page keeps what it has heard. */
    private void interrupt() {
        String id = session;
        release();
        if (id != null) emit(id, "interrupted", null, null);
    }

    private void observe(Activity activity) {
        if (observed == activity) return;
        observed = activity;
        ((ComponentActivity) activity).getLifecycle().addObserver(new DefaultLifecycleObserver() {
            @Override
            public void onStop(@NonNull LifecycleOwner owner) {
                if (recognizerOwner == activity) interrupt();
            }

            @Override
            public void onDestroy(@NonNull LifecycleOwner owner) {
                if (observed != activity) return;
                observed = null;
                answerPermission(false);
            }
        });
    }

    private void emit(String id, String type, String key, Object value) {
        try {
            JSONObject event = new JSONObject().put("session", id).put("type", type);
            if (key != null) event.put(key, value);
            bridge.emitEvent("common:speech", event.toString());
        } catch (JSONException e) {
            Log.e(TAG, type + " was not reported", e);
        }
    }

    private final class Listener implements RecognitionListener {
        private final String id;

        Listener(String id) {
            this.id = id;
        }

        private void end(String type, String key, Object value) {
            if (!id.equals(session)) return;
            session = null;
            mainHandler.postDelayed(releaseIdle, IDLE_RELEASE_MS);
            emit(id, type, key, value);
        }

        private String text(Bundle results) {
            ArrayList<String> texts = results != null
                    ? results.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION) : null;
            return texts != null && !texts.isEmpty() && texts.get(0) != null ? texts.get(0) : "";
        }

        @Override
        public void onPartialResults(Bundle results) {
            if (id.equals(session)) emit(id, "partial", "text", text(results));
        }

        @Override
        public void onResults(Bundle results) {
            end("result", "text", text(results));
        }

        @Override
        public void onError(int error) {
            end("error", "code", error);
        }

        @Override
        public void onReadyForSpeech(Bundle params) {
        }

        @Override
        public void onBeginningOfSpeech() {
        }

        @Override
        public void onRmsChanged(float level) {
        }

        @Override
        public void onBufferReceived(byte[] buffer) {
        }

        @Override
        public void onEndOfSpeech() {
        }

        @Override
        public void onEvent(int type, Bundle params) {
        }
    }
}
