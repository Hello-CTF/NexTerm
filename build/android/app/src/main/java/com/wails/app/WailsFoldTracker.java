package com.wails.app;

import android.app.Activity;
import android.graphics.Rect;
import android.util.Log;
import android.view.View;

import androidx.annotation.Nullable;
import androidx.core.content.ContextCompat;
import androidx.core.util.Consumer;
import androidx.window.java.layout.WindowInfoTrackerCallbackAdapter;
import androidx.window.layout.DisplayFeature;
import androidx.window.layout.FoldingFeature;
import androidx.window.layout.WindowInfoTracker;
import androidx.window.layout.WindowLayoutInfo;

import org.json.JSONException;
import org.json.JSONObject;

/**
 * Follows the hinge of a foldable while its Activity is started and reports it to the page as "common:fold"
 * {separating, orientation, occluding, start, end}: the hinge's edges along the axis it divides, in CSS px from the
 * WebView's left (vertical hinge) or top (horizontal hinge). A hinge that divides nothing, such as a flat inner
 * screen without a gap, is {separating:false}. Main thread only.
 */
final class WailsFoldTracker {
    private static final String TAG = "WailsFoldTracker";
    private static final String NOT_SEPARATING = "{\"separating\":false}";

    private final Activity activity;
    private final WailsBridge bridge;
    private final WindowInfoTrackerCallbackAdapter tracker;
    private final Consumer<WindowLayoutInfo> listener = this::onLayoutInfo;
    private boolean started;
    @Nullable private WindowLayoutInfo info;
    @Nullable private View webView;

    WailsFoldTracker(Activity activity, WailsBridge bridge) {
        this.activity = activity;
        this.bridge = bridge;
        this.tracker = new WindowInfoTrackerCallbackAdapter(WindowInfoTracker.getOrCreate(activity));
    }

    void start() {
        if (started) return;
        started = true;
        tracker.addWindowLayoutInfoListener(activity, ContextCompat.getMainExecutor(activity), listener);
    }

    void stop() {
        if (!started) return;
        started = false;
        tracker.removeWindowLayoutInfoListener(listener);
    }

    private void onLayoutInfo(WindowLayoutInfo next) {
        // A result already queued when the listener was removed still arrives here.
        if (!started) return;
        info = next;
        View view = webView;
        // Measured after the layout pass the same posture change starts.
        if (view == null || !view.post(() -> report(false))) report(false);
    }

    /** Report the hinge again: after a page load (force), or when the window moved or changed density. */
    void report(boolean force) {
        if (info == null || webView == null) return;
        bridge.reportFold(activity, payload(info, webView), force);
    }

    /** The WebView showing the page: the first one, or its replacement after its renderer went away. */
    void setWebView(View view) {
        webView = view;
    }

    private static String payload(WindowLayoutInfo info, View view) {
        for (DisplayFeature feature : info.getDisplayFeatures()) {
            if (!(feature instanceof FoldingFeature)) continue;
            FoldingFeature fold = (FoldingFeature) feature;
            if (!fold.isSeparating()) continue;
            float density = view.getResources().getDisplayMetrics().density;
            if (density <= 0) continue;
            boolean vertical = fold.getOrientation() == FoldingFeature.Orientation.VERTICAL;
            // The feature is in window coordinates; the page's origin is the WebView's corner.
            Rect bounds = fold.getBounds();
            int[] origin = new int[2];
            view.getLocationInWindow(origin);
            int start = vertical ? bounds.left - origin[0] : bounds.top - origin[1];
            int end = vertical ? bounds.right - origin[0] : bounds.bottom - origin[1];
            try {
                return new JSONObject()
                        .put("separating", true)
                        .put("orientation", vertical ? "vertical" : "horizontal")
                        .put("occluding", fold.getOcclusionType() == FoldingFeature.OcclusionType.FULL)
                        .put("start", (double) start / density)
                        .put("end", (double) end / density)
                        .toString();
            } catch (JSONException e) {
                Log.e(TAG, "cannot describe the hinge", e);
            }
        }
        return NOT_SEPARATING;
    }
}
