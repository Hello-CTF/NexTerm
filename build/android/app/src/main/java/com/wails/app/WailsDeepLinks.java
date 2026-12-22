package com.wails.app;

import android.content.Intent;

import org.json.JSONArray;

import java.util.ArrayList;
import java.util.List;

/**
 * nexterm:// links that open the app. They wait here until the page takes them: a cold start delivers the first one
 * before the Go side and the page exist, and a page can be loaded again at any time. The page parses them; a link comes
 * from any web page or app and is only bounded here.
 */
final class WailsDeepLinks {
    private static final String SCHEME = "nexterm://";
    // The limits of cmd/nexterm-desktop/deep_link.go.
    private static final int MAX_LENGTH = 2048;
    private static final int MAX_PENDING = 8;

    private static final List<String> pending = new ArrayList<>();

    private WailsDeepLinks() {
    }

    /** Keep the link of an intent, if it has one, and tell a running page through bridge that it can be taken. */
    static void offer(Intent intent, WailsBridge bridge) {
        if (intent == null || !Intent.ACTION_VIEW.equals(intent.getAction())) return;
        // Opened from the recent apps: the system repeats the intent of the first start.
        if ((intent.getFlags() & Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) != 0) return;
        String link = intent.getDataString();
        if (link == null || !link.startsWith(SCHEME)) return;
        // The page reports the bare scheme as an unrecognized link, so the user sees that something was refused.
        if (link.length() > MAX_LENGTH) link = SCHEME;
        synchronized (pending) {
            if (pending.size() < MAX_PENDING) pending.add(link);
        }
        if (bridge != null) bridge.emitEvent("common:deepLink", "{}");
    }

    static JSONArray take() {
        synchronized (pending) {
            JSONArray links = new JSONArray(pending);
            pending.clear();
            return links;
        }
    }
}
