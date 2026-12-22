package com.wails.app;

import android.app.Activity;
import android.app.KeyguardManager;
import android.content.Context;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyPermanentlyInvalidatedException;
import android.security.keystore.KeyProperties;
import android.util.Base64;
import android.util.Log;

import androidx.annotation.NonNull;
import androidx.biometric.BiometricManager;
import androidx.biometric.BiometricPrompt;
import androidx.core.content.ContextCompat;
import androidx.fragment.app.FragmentActivity;

import org.json.JSONException;
import org.json.JSONObject;

import java.security.GeneralSecurityException;
import java.security.KeyStore;
import java.security.ProviderException;
import java.security.UnrecoverableKeyException;

import javax.crypto.AEADBadTagException;
import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;

/**
 * The unlock material behind the biometric prompt. It is encrypted with a Keystore key that the system releases for
 * one operation only, after the prompt for exactly that operation succeeded; without the user neither this app nor
 * other code in its process can decrypt it.
 *
 * internal/biometric/bound.go decides what to do; this class runs one step at a time and answers with codes. Requests
 * arrive through WailsBridge.secureGet, which only the Go side can call.
 */
final class BiometricVault {
    /** Marks a request in WailsBridge.secureGet; the rest of the key is JSON (biometric_android.go). */
    static final String REQUEST_PREFIX = "nexterm-biometric:";

    private static final String TAG = "BiometricVault";
    // Every place this class stores something. "Erase local data" removes all keys and preference files of the app.
    private static final String PREFERENCES = "nexterm_biometric";
    private static final String ALIAS_PREFIX = "nexterm_biometric_unlock_";
    private static final String LEGACY_ENTRY = "biometric-unlock";

    private static final String STRONG = "strong";
    private static final String CREDENTIAL = "credential";
    private static final String TRANSFORMATION = "AES/GCM/NoPadding";

    private final WailsBridge bridge;
    private final Handler mainHandler = new Handler(Looper.getMainLooper());

    /** One prompt and the cipher it releases. Guarded by this vault's lock. */
    private static final class Operation {
        long id;
        String mode;
        boolean seal;
        Cipher cipher;
        boolean released;
        boolean ended;
        Activity owner;
        BiometricPrompt prompt;
    }

    private Operation current;

    BiometricVault(WailsBridge bridge) {
        this.bridge = bridge;
    }

    /** A step that did not work; the code is one of those in bound.go. */
    private static final class Refused extends Exception {
        final String code;

        Refused(String code, Throwable cause) {
            super(cause != null ? cause.getMessage() : null, cause);
            this.code = code;
        }
    }

    /** Answers a request with JSON. */
    String handle(String request) throws JSONException {
        JSONObject reply = new JSONObject();
        try {
            JSONObject in = new JSONObject(request);
            switch (in.getString("op")) {
                case "status":
                    status(reply);
                    break;
                case "prompt":
                    prompt(in.getLong("id"), "seal".equals(in.getString("purpose")), in.getString("mode"));
                    break;
                case "finish":
                    finish(in.getLong("id"), in.optString("value", ""), reply);
                    break;
                case "cancel":
                    cancel(in.getLong("id"));
                    break;
                case "remove":
                    remove(in.getString("target"));
                    break;
                default:
                    throw new Refused("system", null);
            }
        } catch (Refused e) {
            Log.w(TAG, "Refused: " + e.code, e.getCause());
            reply.put("code", e.code);
        } catch (Exception e) {
            Log.e(TAG, "Request failed", e);
            reply.put("code", "system");
        }
        return reply.toString();
    }

    private void status(JSONObject reply) throws JSONException {
        Context context = bridge.getActivity();
        SharedPreferences sealed = sealed(context);
        SharedPreferences legacy = bridge.securePrefs();
        KeyguardManager keyguard = (KeyguardManager) context.getSystemService(Context.KEYGUARD_SERVICE);
        reply.put("strong", BiometricManager.from(context).canAuthenticate(BiometricManager.Authenticators.BIOMETRIC_STRONG)
                == BiometricManager.BIOMETRIC_SUCCESS);
        // Before Android 11 the screen lock cannot release a single operation of a key.
        reply.put("credential", Build.VERSION.SDK_INT >= Build.VERSION_CODES.R && keyguard != null && keyguard.isDeviceSecure());
        reply.put("sealed", sealed.contains("data"));
        reply.put("mode", sealed.getString("mode", ""));
        reply.put("legacy", legacy != null && legacy.contains(LEGACY_ENTRY));
    }

    private static SharedPreferences sealed(Context context) {
        return context.getSharedPreferences(PREFERENCES, Context.MODE_PRIVATE);
    }

    /** Prepares the operation, then shows the prompt; "common:biometricVault" {id, code, message} reports its end. */
    private void prompt(long id, boolean seal, String mode) throws Refused {
        final Activity activity = bridge.getActivity();
        final Operation operation = new Operation();
        operation.id = id;
        operation.seal = seal;
        operation.mode = CREDENTIAL.equals(mode) ? CREDENTIAL : STRONG;
        operation.cipher = seal ? sealingCipher(activity, operation.mode) : openingCipher(activity, operation.mode);
        operation.owner = activity;
        synchronized (this) {
            current = operation;
        }
        mainHandler.post(() -> {
            // The Activity may have been replaced while the key was prepared.
            if (activity != bridge.getActivity() || activity.isDestroyed()) {
                end(operation, "canceled", null);
                return;
            }
            try {
                show(operation, (FragmentActivity) activity);
            } catch (RuntimeException e) {
                Log.e(TAG, "The prompt could not be shown", e);
                end(operation, "system", null);
            }
        });
    }

    private void show(Operation operation, FragmentActivity activity) {
        BiometricPrompt.PromptInfo.Builder info = new BiometricPrompt.PromptInfo.Builder()
                .setTitle(activity.getString(R.string.biometric_title))
                .setSubtitle(activity.getString(R.string.biometric_subtitle));
        if (CREDENTIAL.equals(operation.mode)) {
            info.setAllowedAuthenticators(BiometricManager.Authenticators.DEVICE_CREDENTIAL);
        } else {
            info.setAllowedAuthenticators(BiometricManager.Authenticators.BIOMETRIC_STRONG)
                    .setNegativeButtonText(activity.getString(operation.seal ? android.R.string.cancel
                            : R.string.biometric_use_password));
        }
        BiometricPrompt prompt = new BiometricPrompt(activity, ContextCompat.getMainExecutor(activity),
                new BiometricPrompt.AuthenticationCallback() {
                    @Override
                    public void onAuthenticationSucceeded(@NonNull BiometricPrompt.AuthenticationResult result) {
                        end(operation, "", null);
                    }

                    @Override
                    public void onAuthenticationError(int code, @NonNull CharSequence text) {
                        end(operation, errorCode(code), text.toString());
                    }
                });
        synchronized (this) {
            if (operation.ended) return;
            operation.prompt = prompt;
        }
        prompt.authenticate(info.build(), new BiometricPrompt.CryptoObject(operation.cipher));
    }

    private static String errorCode(int code) {
        switch (code) {
            case BiometricPrompt.ERROR_USER_CANCELED:
            case BiometricPrompt.ERROR_CANCELED:
            case BiometricPrompt.ERROR_NEGATIVE_BUTTON:
                return "canceled";
            case BiometricPrompt.ERROR_LOCKOUT:
            case BiometricPrompt.ERROR_LOCKOUT_PERMANENT:
                return "locked";
            case BiometricPrompt.ERROR_TIMEOUT:
                return "timeout";
            case BiometricPrompt.ERROR_NO_BIOMETRICS:
            case BiometricPrompt.ERROR_NO_DEVICE_CREDENTIAL:
                return "none";
            default:
                return "system";
        }
    }

    /** Reports the end of a prompt once; a later answer of the same prompt is dropped. */
    private void end(Operation operation, String code, String message) {
        synchronized (this) {
            if (operation.ended) return;
            operation.ended = true;
            operation.prompt = null;
            operation.released = code.isEmpty();
            if (!operation.released && current == operation) current = null;
        }
        try {
            JSONObject event = new JSONObject().put("id", operation.id).put("code", code);
            if (message != null) event.put("message", message);
            bridge.emitEvent("common:biometricVault", event.toString());
        } catch (JSONException e) {
            Log.e(TAG, "The result was not reported", e);
        }
    }

    private void cancel(long id) {
        final Operation operation;
        final BiometricPrompt prompt;
        synchronized (this) {
            operation = current;
            if (operation == null || operation.id != id) return;
            current = null;
            operation.ended = true;
            prompt = operation.prompt;
        }
        if (prompt != null) mainHandler.post(prompt::cancelAuthentication);
    }

    /** The prompt goes with its Activity and would never answer. */
    void detach(Activity owner) {
        Operation operation;
        synchronized (this) {
            operation = current;
        }
        if (operation != null && operation.owner == owner && !operation.released) end(operation, "canceled", null);
    }

    /** Runs the operation the user released: encrypts and stores value, or answers with the decrypted material. */
    private void finish(long id, String value, JSONObject reply) throws Refused, JSONException {
        Operation operation;
        synchronized (this) {
            operation = current;
            if (operation == null || operation.id != id || !operation.released) throw new Refused("system", null);
            current = null;
        }
        SharedPreferences sealed = sealed(bridge.getActivity());
        try {
            if (operation.seal) {
                byte[] data = operation.cipher.doFinal(Base64.decode(value, Base64.NO_WRAP));
                boolean stored = sealed.edit()
                        .putString("mode", operation.mode)
                        .putString("iv", Base64.encodeToString(operation.cipher.getIV(), Base64.NO_WRAP))
                        .putString("data", Base64.encodeToString(data, Base64.NO_WRAP))
                        .commit();
                if (!stored) throw new Refused("system", null);
            } else {
                byte[] data = operation.cipher.doFinal(Base64.decode(sealed.getString("data", ""), Base64.NO_WRAP));
                reply.put("value", Base64.encodeToString(data, Base64.NO_WRAP));
            }
        } catch (AEADBadTagException | IllegalArgumentException e) {
            throw new Refused("corrupt", e);
        } catch (GeneralSecurityException | ProviderException e) {
            throw new Refused("system", e);
        }
    }

    private void remove(String target) throws Refused {
        Context context = bridge.getActivity();
        boolean removed = true;
        if (!"legacy".equals(target)) {
            removed = sealed(context).edit().clear().commit();
            try {
                deleteKey(STRONG);
                deleteKey(CREDENTIAL);
            } catch (Exception e) {
                // Without the data the key protects nothing; the next enrolment replaces it.
                Log.w(TAG, "A key was not deleted", e);
            }
        }
        if (!"sealed".equals(target)) {
            SharedPreferences legacy = bridge.securePrefs();
            if (legacy != null && legacy.contains(LEGACY_ENTRY)) {
                removed &= legacy.edit().remove(LEGACY_ENTRY).commit();
            }
        }
        if (!removed) throw new Refused("system", null);
    }

    private static KeyStore keyStore() throws Exception {
        KeyStore store = KeyStore.getInstance("AndroidKeyStore");
        store.load(null);
        return store;
    }

    private static void deleteKey(String mode) throws Exception {
        keyStore().deleteEntry(ALIAS_PREFIX + mode);
    }

    private static Cipher openingCipher(Context context, String mode) throws Refused {
        SharedPreferences sealed = sealed(context);
        try {
            SecretKey key = (SecretKey) keyStore().getKey(ALIAS_PREFIX + mode, null);
            // The system deletes the key when the screen lock is removed.
            if (key == null) throw new Refused("invalidated", null);
            Cipher cipher = Cipher.getInstance(TRANSFORMATION);
            cipher.init(Cipher.DECRYPT_MODE, key,
                    new GCMParameterSpec(128, Base64.decode(sealed.getString("iv", ""), Base64.NO_WRAP)));
            return cipher;
        } catch (KeyPermanentlyInvalidatedException | UnrecoverableKeyException e) {
            throw new Refused("invalidated", e);
        } catch (Refused e) {
            throw e;
        } catch (Exception e) {
            throw new Refused("system", e);
        }
    }

    /** Always a new key: one that an enrolment change destroyed cannot be used, and nothing else needs the old one. */
    private static Cipher sealingCipher(Context context, String mode) throws Refused {
        try {
            deleteKey(mode);
            Cipher cipher = Cipher.getInstance(TRANSFORMATION);
            cipher.init(Cipher.ENCRYPT_MODE, createKey(context, mode));
            return cipher;
        } catch (Exception e) {
            throw new Refused("keystore", e);
        }
    }

    private static SecretKey createKey(Context context, String mode) throws GeneralSecurityException {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P
                && context.getPackageManager().hasSystemFeature(PackageManager.FEATURE_STRONGBOX_KEYSTORE)) {
            try {
                return createKey(mode, true);
            } catch (ProviderException e) {
                // StrongBoxUnavailableException, or a chip that failed: the trusted environment holds the key instead.
                Log.w(TAG, "StrongBox did not create the key", e);
            }
        }
        return createKey(mode, false);
    }

    private static SecretKey createKey(String mode, boolean strongBox) throws GeneralSecurityException {
        KeyGenParameterSpec.Builder spec = new KeyGenParameterSpec.Builder(ALIAS_PREFIX + mode,
                KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                // Without a validity period every single use needs a prompt.
                .setUserAuthenticationRequired(true)
                .setInvalidatedByBiometricEnrollment(true);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            spec.setUserAuthenticationParameters(0, CREDENTIAL.equals(mode)
                    ? KeyProperties.AUTH_DEVICE_CREDENTIAL : KeyProperties.AUTH_BIOMETRIC_STRONG);
        }
        if (strongBox && Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) spec.setIsStrongBoxBacked(true);
        KeyGenerator generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore");
        generator.init(spec.build());
        return generator.generateKey();
    }
}
