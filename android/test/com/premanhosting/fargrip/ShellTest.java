package com.premanhosting.fargrip;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNotSame;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.app.Application;
import android.app.Notification;
import android.content.ClipData;
import android.content.Intent;
import android.content.pm.ActivityInfo;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.os.Environment;
import android.os.Looper;
import android.util.Base64;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.PermissionRequest;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebView;
import android.webkit.WebViewClient;

import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowAlertDialog;
import org.robolectric.shadows.ShadowWebView;

import java.io.File;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.Arrays;
import java.util.HashMap;
import java.util.Map;

/** Bagian aplikasi Android di luar halamannya (halamannya sendiri: tests/ui/smoke.js, 'android: …'). Dijalankan android/uji.sh. */
@RunWith(RobolectricTestRunner.class)
@Config(sdk = {26, 28, 30, 35})
public class ShellTest {
    private static final String APP = "https://fargrip.com/app";
    private ActivityController<MainActivity> life;
    private MainActivity act;

    @Before public void open() { webView("130.0.6723.102", "com.google.android.webview"); start(); }

    private void start() { life = Robolectric.buildActivity(MainActivity.class).setup(); act = life.get(); }

    private static void webView(String version, String pkg) {
        PackageInfo p = new PackageInfo();
        p.packageName = pkg; p.versionName = version;
        ShadowWebView.setCurrentWebViewPackage(p);
    }

    private WebView web() {
        ViewGroup root = (ViewGroup) ((ViewGroup) act.findViewById(android.R.id.content)).getChildAt(0);
        return root.getChildCount() == 0 ? null : (WebView) root.getChildAt(0);
    }
    private WebViewClient client() { return shadowOf(web()).getWebViewClient(); }
    private WebChromeClient chrome() { return shadowOf(web()).getWebChromeClient(); }
    private Bridge bridge() { return (Bridge) shadowOf(web()).getJavascriptInterface("FarGripAndroid"); }
    private Intent started() { return shadowOf(act).getNextStartedActivity(); }
    private static void idle() { shadowOf(Looper.getMainLooper()).idle(); }

    private static WebResourceRequest req(String url, boolean main, String method) {
        return new WebResourceRequest() {
            @Override public Uri getUrl() { return Uri.parse(url); }
            @Override public boolean isForMainFrame() { return main; }
            @Override public boolean isRedirect() { return false; }
            @Override public boolean hasGesture() { return true; }
            @Override public String getMethod() { return method; }
            @Override public Map<String, String> getRequestHeaders() { return new HashMap<>(); }
        };
    }
    private WebResourceResponse load(String url, boolean main) { return client().shouldInterceptRequest(web(), req(url, main, "GET")); }
    private static String text(WebResourceResponse r) throws Exception { return new String(r.getData().readAllBytes(), StandardCharsets.UTF_8); }

    // ---------- halamannya ----------
    @Test public void bundledPages() throws Exception {
        assertEquals(APP, shadowOf(web()).getLastLoadedUrl());
        assertTrue(web().getSettings().getUserAgentString().endsWith(" FarGripAndroid/" + BuildInfo.VERSION));
        assertFalse(web().getSettings().getAllowFileAccess());

        WebResourceResponse page = load(APP, true);
        assertTrue(text(page).contains("<script src=\"droid.js\""));
        assertEquals("text/html", page.getMimeType());
        assertEquals("frame-ancestors 'none'", page.getResponseHeaders().get("Content-Security-Policy"));
        assertNotNull(load("https://fargrip.com/login?x=1", true));
        assertEquals("text/javascript", load("https://fargrip.com/app.js", false).getMimeType());
        assertEquals("font/woff2", load("https://fargrip.com/hanken.woff2", false).getMimeType());
        assertNotNull(load("https://fargrip.com/vendor/xterm/xterm.js", false));

        // dari hub: API, pemeriksaan versi, dan yang tidak ada di APK
        for (String u : new String[]{"/api/version", "/droid.js?hub", "/situs.css", "/tidak-ada.js", "/../AndroidManifest.xml", "/"}) assertNull(u, load("https://fargrip.com" + u, false));
        assertNull(load("https://contoh.id/app.js", false));
        assertNull(client().shouldInterceptRequest(web(), req("https://fargrip.com/app.js", false, "HEAD")));
        // halaman utama lain tidak pernah dimuat bersama jembatannya
        for (String u : new String[]{"https://contoh.id/app", "http://fargrip.com/app", "https://fargrip.com/", "https://fargrip.com.contoh.id/app"}) assertEquals(u, 403, load(u, true).getStatusCode());
    }

    @Test public void newerPagesAtHub() {
        bridge().useHub(true);
        assertNull(load(APP, true));
        assertNull(load("https://fargrip.com/app.js", false));
        // hub-nya tidak menjawab: kembali ke yang di dalam APK, dan tidak bolak-balik
        web().loadUrl("about:blank");
        client().onReceivedHttpError(web(), req(APP, true, "GET"), new WebResourceResponse("text/html", null, 502, "Bad Gateway", null, null));
        assertEquals(APP, shadowOf(web()).getLastLoadedUrl());
        assertNotNull(load(APP, true));
        assertNotNull(load("https://fargrip.com/app.js", false));
        // berkas lain yang gagal bukan alasan memuat ulang
        web().loadUrl("about:blank");
        client().onReceivedHttpError(web(), req("https://fargrip.com/api/x", false, "GET"), new WebResourceResponse("text/html", null, 502, "Bad Gateway", null, null));
        assertEquals("about:blank", shadowOf(web()).getLastLoadedUrl());
        bridge().useHub(false);
    }

    @Test public void linksOpenInBrowser() {
        assertFalse(client().shouldOverrideUrlLoading(web(), req(APP + "#123456789", true, "GET")));
        assertTrue(client().shouldOverrideUrlLoading(web(), req("https://fargrip.com/help", true, "GET")));
        assertEquals("https://fargrip.com/help", started().getDataString());
        for (String u : new String[]{"javascript:alert(1)", "file:///etc/hosts", "intent://x#Intent;end", "content://x/y"}) assertTrue(client().shouldOverrideUrlLoading(web(), req(u, true, "GET")));
        assertNull(started());
    }

    // ---------- masuk dengan Google ----------
    private static final String ASK = "0123456789abcdef0123456789abcdef", TICKET = ASK + ASK;
    private static Intent link(String url) { return new Intent(Intent.ACTION_VIEW, Uri.parse(url)); }

    @Test public void googleOpensInBrowser() {
        bridge().browse("https://fargrip.com/google/" + ASK); idle();
        Intent i = started();
        assertEquals("https://fargrip.com/google/" + ASK, i.getDataString());
        assertTrue(i.getExtras().containsKey("android.support.customtabs.extra.SESSION"));
        for (String u : new String[]{"http://fargrip.com/google/" + ASK, "https://fargrip.com/google/" + ASK + "?x=1", "https://fargrip.com/download", "https://a@fargrip.com/google/" + ASK,
            "intent://google/" + ASK, "javascript:alert(1)", ""}) { bridge().browse(u); idle(); assertNull(u, started()); }
    }

    @Test public void googleComesBack() {
        assertEquals("", bridge().google());
        life.newIntent(link("fargrip://google/" + ASK + "/" + TICKET)); idle();
        assertEquals("window.bdGoogle && bdGoogle()", shadowOf(web()).getLastEvaluatedJavascript());
        assertEquals(ASK + "/" + TICKET, bridge().google());
        assertEquals("", bridge().google()); // sekali saja
        for (String u : new String[]{"fargrip://google/" + ASK, "fargrip://google/" + ASK + "/" + TICKET + "x", "fargrip://google/');alert(1)//" + TICKET, "fargrip://lain/" + ASK + "/" + TICKET,
            "https://google/" + ASK + "/" + TICKET, "fargrip://google"}) { life.newIntent(link(u)); idle(); assertEquals(u, "", bridge().google()); }
        life.newIntent(link("fargrip://google/" + ASK + "/" + TICKET).addFlags(Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY)); idle();
        assertEquals("", bridge().google());
        // aplikasinya tertutup selagi browsernya di depan: halamannya mengambilnya sendiri begitu dimuat
        life.destroy();
        life = Robolectric.buildActivity(MainActivity.class, link("fargrip://google/" + ASK + "/" + TICKET)).setup(); act = life.get();
        assertEquals(ASK + "/" + TICKET, bridge().google());
    }

    @Test public void webViewVersions() {
        assertNull(ShadowAlertDialog.getLatestAlertDialog());
        life.destroy();
        webView("95.0.4638.74", "com.android.webview");
        start();
        AlertDialog d = ShadowAlertDialog.getLatestAlertDialog();
        assertTrue(String.valueOf(shadowOf(d).getMessage()).contains("95"));
        assertNotNull(web());
        d.getButton(AlertDialog.BUTTON_POSITIVE).performClick();
        idle();
        assertEquals("market://details?id=com.google.android.webview", started().getDataString());
        assertEquals(0, MainActivity.major(null));
    }

    @Test public void webViewCrash() {
        WebView old = web();
        act.session(true, "PC");
        assertTrue(client().onRenderProcessGone(old, new RenderProcessGoneDetail() {
            @Override public boolean didCrash() { return true; }
            @Override public int rendererPriorityAtExit() { return 0; }
        }));
        assertNotSame(old, web());
        assertEquals(APP, shadowOf(web()).getLastLoadedUrl());
        assertEquals(ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED, act.getRequestedOrientation());
    }

    // ---------- sesi ----------
    @Test public void session() {
        bridge().landscape(true); idle(); // di luar sesi: layarnya bebas
        assertEquals(ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED, act.getRequestedOrientation());
        bridge().session(true, "PC-KANTOR"); bridge().landscape(true); bridge().bars("rgb(11, 12, 14)", true); idle();
        assertEquals(ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE, act.getRequestedOrientation());
        assertTrue(web().getKeepScreenOn());
        assertEquals(SessionService.class.getName(), shadowOf((Application) RuntimeEnvironment.getApplication()).getNextStartedService().getComponent().getClassName());
        if (Build.VERSION.SDK_INT < 30) assertTrue((act.getWindow().getDecorView().getSystemUiVisibility() & View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY) != 0);
        // di sesi, pindah ke aplikasi lain tidak menghentikan halamannya
        life.pause().stop();
        assertFalse(shadowOf(web()).wasOnPauseCalled());
        life.restart().start().resume();

        bridge().session(false, ""); idle();
        assertEquals(ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED, act.getRequestedOrientation());
        assertFalse(web().getKeepScreenOn());
        life.pause();
        assertTrue(shadowOf(web()).wasOnPauseCalled());
        for (String bad : new String[]{"", "transparent", "rgb(1, 2)", "rgba(0, 0, 0, 0)"}) bridge().bars(bad, true);
    }

    @Test public void sessionNotification() {
        SessionService s = Robolectric.buildService(SessionService.class, new Intent().putExtra("pc", "PC-KANTOR")).create().startCommand(0, 1).get();
        Notification n = shadowOf(s).getLastForegroundNotification();
        assertEquals("Connected to PC-KANTOR", n.extras.getString(Notification.EXTRA_TITLE));
        assertEquals(1, n.actions.length);
        assertEquals(SessionService.END, shadowOf(n.actions[0].actionIntent).getSavedIntent().getAction());
        life.newIntent(new Intent(SessionService.END));
        assertEquals("endSession('')", shadowOf(web()).getLastEvaluatedJavascript());
    }

    @Test public void notificationPermissionOnce() {
        act.session(true, "PC");
        String[] asked = shadowOf(act).getLastRequestedPermission() == null ? new String[0] : shadowOf(act).getLastRequestedPermission().requestedPermissions;
        assertArrayEquals(Build.VERSION.SDK_INT >= 33 ? new String[]{Manifest.permission.POST_NOTIFICATIONS} : new String[0], asked);
        assertEquals(Build.VERSION.SDK_INT >= 33, act.getSharedPreferences("fargrip", 0).getBoolean("notif", false));
    }

    @Test @SuppressWarnings("deprecation") public void backKey() {
        act.onBackPressed();
        assertEquals("!!(window.bdBack && bdBack())", shadowOf(web()).getLastEvaluatedJavascript());
        ValueCallback<String> answer = shadowOf(web()).getLastEvaluatedJavascriptCallback();
        answer.onReceiveValue("true");
        assertFalse(act.isFinishing());
        answer.onReceiveValue("false");
        assertFalse(act.isFinishing()); // ke latar belakang, bukan keluar
    }

    // ---------- izin dan file ----------
    private static final class Ask extends PermissionRequest {
        final String origin; final String[] want; String[] got; boolean denied;
        Ask(String origin, String... want) { this.origin = origin; this.want = want; }
        @Override public Uri getOrigin() { return Uri.parse(origin); }
        @Override public String[] getResources() { return want; }
        @Override public void grant(String[] r) { got = r; }
        @Override public void deny() { denied = true; }
    }

    @Test public void microphoneAndCamera() {
        Ask other = new Ask("https://contoh.id/", PermissionRequest.RESOURCE_AUDIO_CAPTURE);
        chrome().onPermissionRequest(other);
        assertTrue(other.denied);
        Ask drm = new Ask("https://fargrip.com/", PermissionRequest.RESOURCE_PROTECTED_MEDIA_ID);
        chrome().onPermissionRequest(drm);
        assertTrue(drm.denied);

        Ask both = new Ask("https://fargrip.com/", PermissionRequest.RESOURCE_AUDIO_CAPTURE, PermissionRequest.RESOURCE_VIDEO_CAPTURE);
        chrome().onPermissionRequest(both);
        String[] names = {Manifest.permission.RECORD_AUDIO, Manifest.permission.CAMERA};
        assertArrayEquals(names, shadowOf(act).getLastRequestedPermission().requestedPermissions);
        assertNull(both.got);
        act.onRequestPermissionsResult(2, names, new int[]{PackageManager.PERMISSION_GRANTED, PackageManager.PERMISSION_DENIED});
        assertTrue(both.denied && both.got == null);

        shadowOf((Application) RuntimeEnvironment.getApplication()).grantPermissions(names);
        Ask again = new Ask("https://fargrip.com/", PermissionRequest.RESOURCE_AUDIO_CAPTURE);
        chrome().onPermissionRequest(again);
        assertArrayEquals(again.want, again.got);
    }

    private static final class Params extends WebChromeClient.FileChooserParams {
        @Override public int getMode() { return MODE_OPEN_MULTIPLE; }
        @Override public String[] getAcceptTypes() { return new String[]{""}; }
        @Override public boolean isCaptureEnabled() { return false; }
        @Override public CharSequence getTitle() { return null; }
        @Override public String getFilenameHint() { return null; }
        @Override public Intent createIntent() { return null; }
    }

    @Test public void pickFiles() {
        Uri[][] got = {{Uri.EMPTY}};
        assertTrue(chrome().onShowFileChooser(web(), v -> got[0] = v, new Params()));
        Intent i = started();
        assertTrue(i.getBooleanExtra(Intent.EXTRA_ALLOW_MULTIPLE, false));
        assertEquals("*/*", i.getType());
        ClipData c = ClipData.newRawUri("", Uri.parse("content://a/1"));
        c.addItem(new ClipData.Item(Uri.parse("content://a/2")));
        Intent data = new Intent();
        data.setClipData(c);
        act.onActivityResult(1, Activity.RESULT_OK, data);
        assertEquals("[content://a/1, content://a/2]", Arrays.toString(got[0]));
        // dibatalkan: halamannya harus diberi tahu, kalau tidak tombolnya mati
        got[0] = new Uri[]{Uri.EMPTY};
        chrome().onShowFileChooser(web(), v -> got[0] = v, new Params());
        act.onActivityResult(1, Activity.RESULT_CANCELED, null);
        assertNull(got[0]);
    }

    @Test public void saveToDownload() throws Exception {
        boolean old = Build.VERSION.SDK_INT < 29;
        assertEquals(!old, bridge().canSave());
        if (old) {
            bridge().askSave(); idle();
            assertArrayEquals(new String[]{Manifest.permission.WRITE_EXTERNAL_STORAGE}, shadowOf(act).getLastRequestedPermission().requestedPermissions);
            shadowOf((Application) RuntimeEnvironment.getApplication()).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE);
            act.onRequestPermissionsResult(3, new String[]{Manifest.permission.WRITE_EXTERNAL_STORAGE}, new int[]{PackageManager.PERMISSION_GRANTED});
            assertEquals("window.droidMay && droidMay(true)", shadowOf(web()).getLastEvaluatedJavascript());
            assertTrue(bridge().canSave());
        }
        byte[] part = "setengah ".getBytes(StandardCharsets.UTF_8);
        for (int n = 0; n < 2; n++) {
            String id = bridge().begin("laporan/2026.txt", "application/octet-stream");
            assertFalse(id.isEmpty());
            assertTrue(bridge().chunk(id, Base64.encodeToString(part, Base64.NO_WRAP)));
            assertTrue(bridge().chunk(id, Base64.encodeToString(part, Base64.NO_WRAP)));
            assertTrue(bridge().end(id));
            assertFalse(bridge().chunk(id, "AAAA"));
            bridge().view(id); idle();
        }
        String cut = bridge().begin("batal.txt", "text/plain");
        bridge().chunk(cut, "AAAA");
        bridge().fail(cut);
        assertFalse(bridge().end(cut));
        if (old) {
            File dir = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS);
            assertEquals("[laporan_2026 (1).txt, laporan_2026.txt]", Arrays.toString(Arrays.stream(dir.list()).sorted().toArray()));
            assertEquals("setengah setengah ", new String(Files.readAllBytes(new File(dir, "laporan_2026.txt").toPath()), StandardCharsets.UTF_8));
        }
    }

    @Test public void fileNames() {
        assertEquals("fargrip", Saves.clean(null));
        assertEquals("fargrip", Saves.clean("..."));
        assertEquals("_.._etc_passwd", Saves.clean("/../etc/passwd"));
        String full = Saves.clean("a".repeat(300) + ".docx");
        assertTrue(full.length() == 120 && full.endsWith(".docx"));
        assertEquals("application/octet-stream", Saves.type("catatan.zzzz", "text/plain"));
        assertEquals("image/png", Saves.type("gambar", "image/png"));
        assertEquals("application/octet-stream", Saves.type("gambar", "bukan jenis"));
    }

    @Test public void clipboardAndReport() throws Exception {
        bridge().setClip("dari PC");
        assertEquals("dari PC", bridge().clip());
        assertFalse(bridge().clipAt().isEmpty());
        assertTrue(new org.json.JSONObject(bridge().sys()).getString("webview").startsWith("130."));
        assertTrue(bridge().log().contains("FarGrip " + BuildInfo.VERSION));
        assertEquals("en", bridge().lang());
        RuntimeEnvironment.setQualifiers("+in");
        act.getResources().getConfiguration();
        assertEquals("id", new Bridge(Robolectric.buildActivity(MainActivity.class).setup().get()).lang());
    }
}
