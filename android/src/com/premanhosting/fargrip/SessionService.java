package com.premanhosting.fargrip;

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

/**
 * Selama sesi remote: Android tidak membekukan aplikasinya saat penggunanya pindah sebentar ke aplikasi lain. Tanpa layanan ini
 * sesinya tetap jalan, hanya saja bisa terputus begitu layarnya ditinggal. Batas lamanya ada di halamannya (droid.js).
 */
public final class SessionService extends Service {
    static final String END = "com.premanhosting.fargrip.PUTUS";
    private static final String CHANNEL = "sesi", HOST = "pc";

    static void on(Context c, String host) {
        try { c.startService(new Intent(c, SessionService.class).putExtra(HOST, host)); } catch (RuntimeException e) { Notes.add("layanan sesi ditolak: " + e); }
    }

    static void off(Context c) { c.stopService(new Intent(c, SessionService.class)); }

    @Override
    public int onStartCommand(Intent i, int flags, int id) {
        try {
            Notification n = note(i == null ? null : i.getStringExtra(HOST));
            if (Build.VERSION.SDK_INT >= 29) startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK);
            else startForeground(1, n);
        } catch (RuntimeException e) { // tidak boleh jadi layanan latar depan sekarang: sesinya sendiri tidak terganggu
            Notes.add("layanan sesi: " + e);
            stopSelf();
        }
        return START_NOT_STICKY;
    }

    private Notification note(String host) {
        NotificationManager m = getSystemService(NotificationManager.class);
        m.createNotificationChannel(new NotificationChannel(CHANNEL, getString(R.string.session_channel), NotificationManager.IMPORTANCE_LOW));
        Intent open = new Intent(this, MainActivity.class).setAction(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER);
        Intent end = new Intent(this, MainActivity.class).setAction(END);
        int f = PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT;
        return new Notification.Builder(this, CHANNEL)
            .setSmallIcon(R.drawable.ic_notif).setColor(getColor(R.color.biru))
            .setContentTitle(getString(R.string.session_on, host == null || host.isEmpty() ? "PC" : host)).setContentText(getString(R.string.session_back))
            .setContentIntent(PendingIntent.getActivity(this, 0, open, f))
            .addAction(new Notification.Action.Builder(null, getString(R.string.session_end), PendingIntent.getActivity(this, 1, end, f)).build())
            .setOngoing(true).setShowWhen(false).setCategory(Notification.CATEGORY_SERVICE).build();
    }

    @Override
    public IBinder onBind(Intent i) { return null; }
}
