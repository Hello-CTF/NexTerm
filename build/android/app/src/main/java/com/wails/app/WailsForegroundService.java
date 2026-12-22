package com.wails.app;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.os.Build;
import android.os.IBinder;
import android.util.Log;

import androidx.annotation.Nullable;
import androidx.core.app.NotificationCompat;
import androidx.core.content.ContextCompat;

/**
 * Keeps the process alive and connected while the app is in the background with live sessions. It does no work of
 * its own: WailsBridge starts it as the activity leaves the foreground and stops it when the user returns or the
 * last session ends. Main thread only.
 */
public class WailsForegroundService extends Service {
    private static final String TAG = "WailsForegroundService";
    private static final String CHANNEL_ID = "nexterm_background";
    private static final int NOTIFICATION_ID = 0x57A1;

    private static boolean wanted = false;
    // Start requests the system has not delivered yet. Stopping before one is answered with startForeground()
    // would crash the app, so such a stop waits for onStartCommand.
    private static int undelivered = 0;
    private static WailsForegroundService running;

    /** Call while the activity is still visible: Android 12 and later refuse a start from the background. */
    static void start(Context context) {
        if (wanted) return;
        wanted = true;
        try {
            ContextCompat.startForegroundService(context, new Intent(context, WailsForegroundService.class));
            undelivered++;
        } catch (RuntimeException e) {
            wanted = false;
            Log.w(TAG, "The system refused the background service", e);
        }
    }

    static void stop() {
        wanted = false;
        if (running != null && undelivered == 0) running.finish();
    }

    @Override
    public void onCreate() {
        super.onCreate();
        running = this;
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (undelivered > 0) undelivered--;
        try {
            Notification notification = buildNotification();
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                // User-started interactive connections fit no other type; dataSync would end after six hours.
                startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
            } else {
                startForeground(NOTIFICATION_ID, notification);
            }
        } catch (RuntimeException e) {
            Log.w(TAG, "The system refused to keep the app in the foreground", e);
            wanted = false;
        }
        if (!wanted && undelivered == 0) finish();
        // The sessions end with the process, so a restart by the system would keep nothing alive.
        return START_NOT_STICKY;
    }

    private Notification buildNotification() {
        NotificationManager manager = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        manager.createNotificationChannel(new NotificationChannel(
                CHANNEL_ID, getString(R.string.background_channel), NotificationManager.IMPORTANCE_LOW));
        Intent launch = getPackageManager().getLaunchIntentForPackage(getPackageName());
        PendingIntent open = launch == null ? null
                : PendingIntent.getActivity(this, 0, launch, PendingIntent.FLAG_IMMUTABLE);
        // Shown on the lock screen as well: it names no host.
        return new NotificationCompat.Builder(this, CHANNEL_ID)
                .setSmallIcon(android.R.drawable.stat_notify_sync_noanim)
                .setContentTitle(getString(R.string.background_title))
                .setContentText(getString(R.string.background_text))
                .setOngoing(true)
                .setContentIntent(open)
                .build();
    }

    private void finish() {
        stopForeground(STOP_FOREGROUND_REMOVE);
        stopSelf();
    }

    /** The system ends a type with a time limit; the app crashes unless the service stops now. */
    @Override
    public void onTimeout(int startId, int fgsType) {
        Log.w(TAG, "The background time limit was reached");
        wanted = false;
        finish();
    }

    @Override
    public void onDestroy() {
        if (running == this) running = null;
        super.onDestroy();
    }

    @Nullable
    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
