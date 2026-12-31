package com.premanhosting.fargrip;

import android.content.ClipData;
import android.content.ClipDescription;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.pm.PackageInfo;
import android.os.Build;
import android.webkit.JavascriptInterface;
import android.webkit.WebView;

import org.json.JSONException;
import org.json.JSONObject;

/** window.FarGripAndroid: yang dibutuhkan halamannya dari HP ini (dipakai web/droid.js). Dipanggil dari utas jembatan, bukan utas tampilan. */
final class Bridge {
    private final MainActivity act;
    private final Saves saves;
    private final ClipboardManager clips;

    Bridge(MainActivity a) {
        act = a;
        saves = new Saves(a);
        clips = (ClipboardManager) a.getSystemService(Context.CLIPBOARD_SERVICE);
    }

    @JavascriptInterface public String version() { return BuildInfo.VERSION; }

    /** Versi tampilan (web/) yang ikut di dalam APK. */
    @JavascriptInterface public String web() { return BuildInfo.WEB; }

    @JavascriptInterface public String lang() {
        String l = act.getResources().getConfiguration().getLocales().get(0).getLanguage();
        return "in".equals(l) || "id".equals(l) ? "id" : "en";
    }

    @JavascriptInterface public void useHub(boolean on) { act.useHub(on); }

    // ---------- jendela HP ----------
    @JavascriptInterface public void session(boolean on, String host) { act.runOnUiThread(() -> act.session(on, host)); }

    /** color = "rgb(r, g, b)" dari getComputedStyle; dark = ikon jam dan baterainya putih. */
    @JavascriptInterface public void bars(String color, boolean dark) {
        String[] p = color.replaceAll("[^0-9,]", "").split(",");
        if (p.length != 3) return;
        try {
            int c = 0xFF000000 | Integer.parseInt(p[0]) << 16 | Integer.parseInt(p[1]) << 8 | Integer.parseInt(p[2]);
            act.runOnUiThread(() -> act.bars(c, dark));
        } catch (NumberFormatException e) { Notes.add("warna tidak dikenal: " + color); }
    }

    @JavascriptInterface public void landscape(boolean on) { act.runOnUiThread(() -> act.landscape(on)); }

    // ---------- clipboard ----------
    @JavascriptInterface public void setClip(String text) {
        try { clips.setPrimaryClip(ClipData.newPlainText("FarGrip", text)); } catch (RuntimeException e) { Notes.add("clipboard menolak: " + e); }
    }

    /** Teks di clipboard HP. Android memberi tahu penggunanya tiap kali ini dibaca, jadi halamannya bertanya clipAt() dulu. */
    @JavascriptInterface public String clip() {
        try {
            ClipData c = clips.getPrimaryClip();
            CharSequence t = c == null || c.getItemCount() == 0 ? null : c.getItemAt(0).getText();
            return t == null ? "" : t.toString();
        } catch (RuntimeException e) { return ""; }
    }

    /** Kapan isi clipboard terakhir berganti; "" = tidak ada teks di sana, atau aplikasinya sedang tidak di depan. */
    @JavascriptInterface public String clipAt() {
        try {
            ClipDescription d = clips.getPrimaryClipDescription();
            return d == null || !d.hasMimeType("text/*") ? "" : String.valueOf(d.getTimestamp());
        } catch (RuntimeException e) { return ""; }
    }

    // ---------- file ----------
    @JavascriptInterface public boolean canSave() { return saves.may(); }

    /** Jawabannya lewat window.droidMay(true / false). */
    @JavascriptInterface public void askSave() { act.runOnUiThread(act::askSave); }

    @JavascriptInterface public String begin(String name, String mime) { return saves.begin(name, mime); }

    @JavascriptInterface public boolean chunk(String id, String b64) { return saves.chunk(id, b64); }

    @JavascriptInterface public boolean end(String id) { return saves.end(id); }

    @JavascriptInterface public void fail(String id) { saves.fail(id); }

    @JavascriptInterface public void view(String id) { act.runOnUiThread(() -> saves.view(id)); }

    // ---------- masuk dengan Google ----------
    /** Buka halaman masuk hub di browser HP ini: Google menolak halamannya di dalam WebView. */
    @JavascriptInterface public void browse(String url) { act.runOnUiThread(() -> act.browse(url)); }

    /** "permintaan/tiket" dari browser yang baru kembali, sekali saja; "" = tidak ada. Kabarnya lewat window.bdGoogle(). */
    @JavascriptInterface public String google() { return act.takeBack(); }

    // ---------- lapor bug ----------
    @JavascriptInterface public String sys() {
        PackageInfo w = WebView.getCurrentWebViewPackage();
        try {
            return new JSONObject().put("versi", "Android " + BuildInfo.VERSION).put("tampilan", BuildInfo.WEB)
                .put("android", Build.VERSION.RELEASE + " (API " + Build.VERSION.SDK_INT + ")").put("hp", Build.MANUFACTURER + " " + Build.MODEL)
                .put("webview", w == null ? "?" : String.valueOf(w.versionName)).toString();
        } catch (JSONException e) { return "{}"; }
    }

    @JavascriptInterface public String log() { return Notes.text(); }
}
