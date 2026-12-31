package com.premanhosting.fargrip;

import android.Manifest;
import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ActivityInfo;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.graphics.Bitmap;
import android.graphics.Insets;
import android.graphics.Rect;
import android.media.AudioManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.view.DisplayCutout;
import android.view.View;
import android.view.ViewGroup;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;
import android.webkit.ConsoleMessage;
import android.webkit.JsPromptResult;
import android.webkit.JsResult;
import android.webkit.PermissionRequest;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.EditText;
import android.widget.FrameLayout;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;

/**
 * FarGrip untuk Android: dasbor dan jendela sesi yang sama dengan aplikasi Windows (web/), di WebView. Hanya untuk mengendalikan PC;
 * HP ini sendiri tidak bisa diremote. Yang tidak bisa dilakukan WebView dikerjakan kelas-kelas di folder ini lewat Bridge.
 */
public final class MainActivity extends Activity {
    private static final int FILES = 1, MEDIA = 2, SAVE = 3, NOTIFY = 4;
    private static final int OLDEST = 108; // versi Chrome di WebView yang mengenal semua CSS halamannya (:has, dvh)

    private FrameLayout root;
    private WebView web;
    private ValueCallback<Uri[]> picking;   // halamannya menunggu file
    private PermissionRequest asking;       // halamannya menunggu izin mikrofon / kamera
    private boolean session, dark;
    private volatile boolean fromHub, hubDown; // tampilan yang sedang dimuat dari hub, karena lebih baru daripada yang di dalam APK
    private String back = "";               // dari browser sesudah masuk dengan Google; belum diambil halamannya

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        dark = night(getResources().getConfiguration());
        root = new FrameLayout(this);
        root.setBackgroundColor(getColor(dark ? R.color.jendela_gelap : R.color.jendela));
        setContentView(root);
        edges();
        setVolumeControlStream(AudioManager.STREAM_MUSIC);
        Notes.add("FarGrip " + BuildInfo.VERSION + " dibuka, tampilan " + (newerAtHub() ? "dari hub" : BuildInfo.WEB));
        if (saved == null) came(getIntent()); // aplikasinya tertutup selagi browsernya di depan
        open();
    }

    private SharedPreferences prefs() { return getSharedPreferences("fargrip", MODE_PRIVATE); }

    /** Ditandai halamannya (useHub), dan hanya berlaku untuk APK ini: APK yang lebih baru mulai dari tampilannya sendiri lagi. */
    private boolean newerAtHub() { return !hubDown && BuildInfo.WEB.equals(prefs().getString("hub", "")); }

    private static boolean night(Configuration c) { return (c.uiMode & Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES; }

    static boolean ours(Uri u) { return u != null && "https".equals(u.getScheme()) && BuildInfo.HOST.equalsIgnoreCase(u.getHost()); }

    // ---------- WebView ----------
    @SuppressLint("SetJavaScriptEnabled") // yang dimuat hanya halaman FarGrip (Client)
    private void open() {
        PackageInfo p = WebView.getCurrentWebViewPackage();
        try { web = new WebView(this); } catch (RuntimeException e) { // tidak terpasang, dimatikan, atau sedang diperbarui
            Notes.add("WebView tidak ada: " + e);
            new AlertDialog.Builder(this).setMessage(R.string.none_text).setPositiveButton(android.R.string.ok, null).setOnDismissListener(d -> finish()).show();
            return;
        }
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setMediaPlaybackRequiresUserGesture(false);
        s.setAllowFileAccess(false);
        s.setAllowContentAccess(false);
        s.setUseWideViewPort(true);
        s.setSupportZoom(false);
        s.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
        s.setTextZoom(Math.min(s.getTextZoom(), 115)); // ukuran huruf HP diikuti, sejauh tombolnya masih muat
        s.setUserAgentString(s.getUserAgentString() + " FarGripAndroid/" + BuildInfo.VERSION);
        web.setBackgroundColor(getColor(dark ? R.color.jendela_gelap : R.color.jendela));
        web.setOverScrollMode(View.OVER_SCROLL_NEVER);
        web.setRendererPriorityPolicy(WebView.RENDERER_PRIORITY_IMPORTANT, false);
        web.addJavascriptInterface(new Bridge(this), "FarGripAndroid");
        web.setWebViewClient(new Client());
        web.setWebChromeClient(new Chrome());
        if (Build.VERSION.SDK_INT >= 29) web.addOnLayoutChangeListener((v, l, t, r, b, ol, ot, or, ob) -> gestures());
        root.addView(web, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        web.requestFocus();
        web.loadUrl("https://" + BuildInfo.HOST + "/app");
        int v = major(p);
        Notes.add("Android " + Build.VERSION.RELEASE + ", " + Build.MANUFACTURER + " " + Build.MODEL + ", WebView " + (p == null ? "?" : p.versionName));
        if (v > 0 && v < OLDEST) old(p, v);
    }

    static int major(PackageInfo p) {
        try { return Integer.parseInt(p.versionName.split("\\.")[0]); } catch (RuntimeException e) { return 0; }
    }

    /** Di Android 7 sampai 9, WebView-nya Chrome; di emulator tertentu bawaan AOSP, yang tidak ada di Play Store. */
    private void old(PackageInfo p, int have) {
        String pkg = p.packageName.equals("com.android.webview") ? "com.google.android.webview" : p.packageName;
        String name = p.applicationInfo == null ? "Android System WebView" : String.valueOf(getPackageManager().getApplicationLabel(p.applicationInfo));
        new AlertDialog.Builder(this).setTitle(getString(R.string.old_title, name)).setMessage(getString(R.string.old_text, name, OLDEST, have))
            .setPositiveButton(R.string.old_update, (d, w) -> {
                if (!start(new Intent(Intent.ACTION_VIEW, Uri.parse("market://details?id=" + pkg)))) start(new Intent(Intent.ACTION_VIEW, Uri.parse("https://play.google.com/store/apps/details?id=" + pkg)));
            })
            .setNegativeButton(R.string.old_try, null).show();
    }

    private boolean start(Intent i) {
        try { startActivity(i); return true; } catch (RuntimeException e) { Notes.add("tidak bisa dibuka: " + i.getAction() + " " + e.getClass().getSimpleName()); return false; }
    }

    // ---------- masuk dengan Google ----------
    /** Halaman /google hub di browser, sebagai tab di atas aplikasi ini bila browsernya bisa: ia tertutup sendiri begitu orangnya kembali. */
    void browse(String url) {
        if (!url.matches("https://[A-Za-z0-9.-]+(:[0-9]+)?/google/[0-9a-f]{32}")) { Notes.add("alamat masuk ditolak"); return; }
        Bundle tab = new Bundle();
        tab.putBinder("android.support.customtabs.extra.SESSION", null);
        start(new Intent(Intent.ACTION_VIEW, Uri.parse(url)).addCategory(Intent.CATEGORY_BROWSABLE).putExtras(tab));
    }

    /**
     * fargrip://google/permintaan/tiket. Aplikasi atau halaman mana pun bisa mengirimnya, tetapi hanya berguna bersama rahasia permintaan
     * yang sedang ditunggu halaman aplikasi ini sendiri.
     */
    private void came(Intent i) {
        Uri u = i == null || (i.getFlags() & Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) != 0 ? null : i.getData();
        if (u == null || !"fargrip".equals(u.getScheme()) || !"google".equals(u.getHost()) || !String.valueOf(u.getPath()).matches("/[0-9a-f]{32}/[0-9a-f]{64}")) return;
        synchronized (this) { back = u.getPath().substring(1); }
        i.setData(null);
        js("window.bdGoogle && bdGoogle()", null);
    }

    synchronized String takeBack() {
        String b = back;
        back = "";
        return b;
    }

    private void js(String code, ValueCallback<String> done) { if (web != null) web.evaluateJavascript(code, done); }

    /** Berlaku mulai halamannya dimuat lagi. */
    void useHub(boolean on) { prefs().edit().putString("hub", on ? BuildInfo.WEB : "").apply(); }

    private final class Client extends WebViewClient {
        @Override
        public WebResourceResponse shouldInterceptRequest(WebView v, WebResourceRequest r) {
            Uri u = r.getUrl();
            if (r.isForMainFrame()) {
                if (!ours(u) || !Pages.isApp(u)) return Pages.none();
                fromHub = newerAtHub(); // berkas lain di halaman itu ikut dari tempat yang sama
            }
            return ours(u) && !fromHub && "GET".equals(r.getMethod()) ? Pages.get(getAssets(), u) : null;
        }

        @Override
        public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest r) {
            Uri u = r.getUrl();
            if (ours(u) && Pages.isApp(u)) return false;
            String s = String.valueOf(u.getScheme());
            if (s.equals("https") || s.equals("http") || s.equals("mailto")) start(new Intent(Intent.ACTION_VIEW, u).addCategory(Intent.CATEGORY_BROWSABLE));
            return true;
        }

        @Override
        public void onReceivedError(WebView v, WebResourceRequest r, WebResourceError e) { if (r.isForMainFrame()) back(v, "galat " + e.getErrorCode()); }

        @Override
        public void onReceivedHttpError(WebView v, WebResourceRequest r, WebResourceResponse e) { if (r.isForMainFrame()) back(v, "HTTP " + e.getStatusCode()); }

        private void back(WebView v, String why) { // tanpa internet atau hub-nya mati: tampilan di dalam APK tetap terbuka
            Notes.add("tampilan dari hub gagal: " + why);
            if (!fromHub) return;
            hubDown = true;
            v.loadUrl("https://" + BuildInfo.HOST + "/app");
        }

        @Override
        public boolean onRenderProcessGone(WebView v, RenderProcessGoneDetail d) {
            Notes.add("WebView berhenti" + (d.didCrash() ? " (galat)" : " (memori HP habis)"));
            if (v == web) web = null;
            root.removeView(v);
            v.destroy();
            session(false, "");
            if (web == null && !isDestroyed()) open();
            return true;
        }
    }

    private final class Chrome extends WebChromeClient {
        @Override
        public boolean onShowFileChooser(WebView v, ValueCallback<Uri[]> cb, FileChooserParams p) {
            if (picking != null) picking.onReceiveValue(null);
            picking = cb;
            List<String> types = new ArrayList<>();
            for (String t : p.getAcceptTypes()) if (t.contains("/")) types.add(t);
            Intent i = new Intent(Intent.ACTION_GET_CONTENT).addCategory(Intent.CATEGORY_OPENABLE).setType(types.size() == 1 ? types.get(0) : "*/*")
                .putExtra(Intent.EXTRA_ALLOW_MULTIPLE, p.getMode() == FileChooserParams.MODE_OPEN_MULTIPLE);
            if (types.size() > 1) i.putExtra(Intent.EXTRA_MIME_TYPES, types.toArray(new String[0]));
            try { startActivityForResult(i, FILES); return true; } catch (RuntimeException e) {
                Notes.add("tidak ada pemilih file: " + e.getClass().getSimpleName());
                picking = null;
                return false;
            }
        }

        @Override
        public void onPermissionRequest(PermissionRequest r) {
            List<String> need = new ArrayList<>();
            for (String s : r.getResources()) {
                String p = PermissionRequest.RESOURCE_AUDIO_CAPTURE.equals(s) ? Manifest.permission.RECORD_AUDIO : PermissionRequest.RESOURCE_VIDEO_CAPTURE.equals(s) ? Manifest.permission.CAMERA : "";
                if (p.isEmpty() || !ours(r.getOrigin())) { r.deny(); return; }
                if (checkSelfPermission(p) != PackageManager.PERMISSION_GRANTED) need.add(p);
            }
            if (need.isEmpty()) { r.grant(r.getResources()); return; }
            if (asking != null) asking.deny();
            asking = r;
            requestPermissions(need.toArray(new String[0]), MEDIA);
        }

        @Override
        public void onPermissionRequestCanceled(PermissionRequest r) { if (asking == r) asking = null; }

        @Override
        public boolean onConsoleMessage(ConsoleMessage m) {
            if (m.messageLevel() == ConsoleMessage.MessageLevel.ERROR || m.messageLevel() == ConsoleMessage.MessageLevel.WARNING) {
                Notes.add("halaman: " + m.message() + " (" + String.valueOf(m.sourceId()).replaceAll("[?#].*$", "").replaceAll("^.*/", "") + ":" + m.lineNumber() + ")");
            }
            return false;
        }

        // Dialog halamannya tanpa alamat situs di judulnya
        @Override
        public boolean onJsAlert(WebView v, String url, String text, JsResult r) {
            new AlertDialog.Builder(MainActivity.this).setMessage(text).setPositiveButton(android.R.string.ok, null).setOnDismissListener(d -> r.confirm()).show();
            return true;
        }

        @Override
        public boolean onJsConfirm(WebView v, String url, String text, JsResult r) {
            boolean[] yes = {false};
            new AlertDialog.Builder(MainActivity.this).setMessage(text).setPositiveButton(android.R.string.ok, (d, w) -> yes[0] = true).setNegativeButton(android.R.string.cancel, null)
                .setOnDismissListener(d -> { if (yes[0]) r.confirm(); else r.cancel(); }).show();
            return true;
        }

        @Override
        public boolean onJsPrompt(WebView v, String url, String text, String def, JsPromptResult r) {
            boolean[] yes = {false};
            EditText in = new EditText(MainActivity.this);
            in.setSingleLine();
            in.setText(def);
            in.selectAll();
            FrameLayout box = new FrameLayout(MainActivity.this);
            int pad = Math.round(20 * getResources().getDisplayMetrics().density);
            box.setPadding(pad, pad / 4, pad, 0);
            box.addView(in);
            new AlertDialog.Builder(MainActivity.this).setTitle(text).setView(box).setPositiveButton(android.R.string.ok, (d, w) -> yes[0] = true).setNegativeButton(android.R.string.cancel, null)
                .setOnDismissListener(d -> { if (yes[0]) r.confirm(in.getText().toString()); else r.cancel(); }).show();
            in.requestFocus();
            return true;
        }

        @Override
        public boolean onJsBeforeUnload(WebView v, String url, String text, JsResult r) { r.confirm(); return true; }

        @Override
        public Bitmap getDefaultVideoPoster() { return Bitmap.createBitmap(1, 1, Bitmap.Config.ARGB_8888); } // bawaan WebView: tombol Play besar sebelum gambarnya datang
    }

    // ---------- jendela ----------
    /** Isinya sampai ke tepi layar; bagian yang tertutup bar HP, lubang kamera, atau keyboard menjadi tepi root yang mengikuti warna halamannya. */
    @SuppressWarnings("deprecation")
    private void edges() {
        if (Build.VERSION.SDK_INT >= 28) {
            WindowManager.LayoutParams a = getWindow().getAttributes();
            a.layoutInDisplayCutoutMode = Build.VERSION.SDK_INT >= 30 ? WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_ALWAYS : WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES;
            getWindow().setAttributes(a);
        }
        if (Build.VERSION.SDK_INT >= 29) { getWindow().setNavigationBarContrastEnforced(false); getWindow().setStatusBarContrastEnforced(false); }
        if (Build.VERSION.SDK_INT >= 30) getWindow().setDecorFitsSystemWindows(false);
        root.setOnApplyWindowInsetsListener((v, in) -> {
            if (Build.VERSION.SDK_INT >= 30) {
                Insets i = Insets.max(in.getInsets(WindowInsets.Type.displayCutout()), in.getInsets(WindowInsets.Type.ime()));
                if (!session) i = Insets.max(i, in.getInsets(WindowInsets.Type.systemBars()));
                v.setPadding(i.left, i.top, i.right, i.bottom);
                return WindowInsets.CONSUMED;
            }
            int l = in.getSystemWindowInsetLeft(), t = in.getSystemWindowInsetTop(), r = in.getSystemWindowInsetRight(), b = in.getSystemWindowInsetBottom();
            if (Build.VERSION.SDK_INT >= 28 && in.getDisplayCutout() != null) {
                DisplayCutout c = in.getDisplayCutout();
                l = Math.max(l, c.getSafeInsetLeft()); t = Math.max(t, c.getSafeInsetTop()); r = Math.max(r, c.getSafeInsetRight()); b = Math.max(b, c.getSafeInsetBottom());
            }
            v.setPadding(l, t, r, b);
            return in.consumeSystemWindowInsets();
        });
        show();
    }

    /** Bar HP: di sesi disembunyikan (usap dari tepi untuk memunculkannya), di dasbor tampil dengan ikon yang terbaca di atas warnanya. */
    @SuppressWarnings("deprecation")
    private void show() {
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController c = getWindow().getInsetsController();
            if (c == null) return;
            int light = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
            c.setSystemBarsAppearance(dark ? 0 : light, light);
            c.setSystemBarsBehavior(WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE);
            if (session) c.hide(WindowInsets.Type.systemBars()); else c.show(WindowInsets.Type.systemBars());
            return;
        }
        int f = View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION;
        if (!dark) f |= View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
        if (session) f |= View.SYSTEM_UI_FLAG_FULLSCREEN | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY;
        getWindow().getDecorView().setSystemUiVisibility(f);
    }

    /** Di sesi, geseran dari tepi layar untuk PC itu, bukan gestur Kembali. */
    private void gestures() {
        if (Build.VERSION.SDK_INT >= 29 && web != null) web.setSystemGestureExclusionRects(session ? Collections.singletonList(new Rect(0, 0, web.getWidth(), web.getHeight())) : Collections.emptyList());
    }

    void bars(int color, boolean toDark) {
        dark = toDark;
        root.setBackgroundColor(color);
        show();
    }

    void session(boolean on, String host) {
        if (on) SessionService.on(this, host); else if (session) SessionService.off(this);
        if (on == session) return;
        if (on) askNotify();
        session = on;
        Notes.add(on ? "sesi dimulai" : "sesi selesai");
        if (web != null) web.setKeepScreenOn(on);
        if (!on) setRequestedOrientation(ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED);
        show();
        gestures();
        root.requestApplyInsets();
    }

    void landscape(boolean on) { setRequestedOrientation(on && session ? ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE : ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED); }

    @Override
    public void onWindowFocusChanged(boolean has) {
        super.onWindowFocusChanged(has);
        if (has && session) show(); // dialog dan keyboard memunculkan bar HP lagi
    }

    @Override
    public void onConfigurationChanged(Configuration c) {
        super.onConfigurationChanged(c);
        getTheme().applyStyle(R.style.FarGrip, true); // tema HP berganti: WebView membaca terang / gelapnya dari tema aplikasi
        if (web != null) web.dispatchConfigurationChanged(c);
    }

    /** Sekali saja, di sesi pertama. Tanpa izin ini sesinya tetap jalan, hanya pemberitahuannya yang tidak tampil. */
    private void askNotify() {
        if (Build.VERSION.SDK_INT < 33 || checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED || prefs().getBoolean("notif", false)) return;
        prefs().edit().putBoolean("notif", true).apply();
        requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, NOTIFY);
    }

    // ---------- jawaban dari Android ----------
    void askSave() { requestPermissions(new String[]{Manifest.permission.WRITE_EXTERNAL_STORAGE}, SAVE); }

    @Override
    public void onRequestPermissionsResult(int req, String[] names, int[] got) {
        super.onRequestPermissionsResult(req, names, got);
        boolean ok = got.length > 0; // kosong = dialognya terputus
        for (int g : got) ok &= g == PackageManager.PERMISSION_GRANTED;
        if (req == NOTIFY && ok) js("window.droidNote && droidNote()", null); // pemberitahuan sesi ini dikirim ulang, sekarang tampil
        if (req == SAVE) js("window.droidMay && droidMay(" + ok + ")", null);
        if (req == MEDIA && asking != null) {
            PermissionRequest r = asking;
            asking = null;
            if (ok) r.grant(r.getResources()); else r.deny();
        }
    }

    @Override
    protected void onActivityResult(int req, int res, Intent data) {
        super.onActivityResult(req, res, data);
        if (req != FILES || picking == null) return;
        List<Uri> out = new ArrayList<>();
        if (res == RESULT_OK && data != null) {
            ClipData c = data.getClipData();
            if (c != null) for (int i = 0; i < c.getItemCount(); i++) out.add(c.getItemAt(i).getUri());
            else if (data.getData() != null) out.add(data.getData());
        }
        picking.onReceiveValue(out.isEmpty() ? null : out.toArray(new Uri[0]));
        picking = null;
    }

    @Override
    @SuppressWarnings("deprecation")
    public void onBackPressed() { // halamannya dulu (droid.js); sisanya ke latar belakang, bukan keluar
        if (web == null) { finish(); return; }
        js("!!(window.bdBack && bdBack())", v -> { if (!"true".equals(v)) moveTaskToBack(true); });
    }

    @Override
    protected void onNewIntent(Intent i) {
        super.onNewIntent(i);
        if (SessionService.END.equals(i.getAction())) js("endSession('')", null);
        came(i);
    }

    @Override
    protected void onResume() { super.onResume(); if (web != null) web.onResume(); }

    @Override
    protected void onPause() { if (web != null && !session) web.onPause(); super.onPause(); }

    @Override
    protected void onDestroy() {
        SessionService.off(this);
        if (web != null) { root.removeView(web); web.destroy(); web = null; }
        super.onDestroy();
    }
}
