package com.premanhosting.fargrip;

import android.content.res.AssetManager;
import android.net.Uri;
import android.webkit.WebResourceResponse;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.util.HashMap;
import java.util.Map;

/**
 * Halaman FarGrip yang ikut di dalam APK (web/ repo ini, di assets/web), disajikan di alamat hub sendiri: aplikasinya langsung
 * terbuka, dan alamat itu tetap asal halamannya untuk akun, sambungan ke hub, dan izin mikrofon. /api dan yang tidak ada di sini
 * diambil dari hub.
 */
final class Pages {
    private static final Map<String, String> TYPES = new HashMap<>();
    static {
        String[] t = {"html", "text/html", "css", "text/css", "js", "text/javascript", "json", "application/json", "svg", "image/svg+xml",
            "png", "image/png", "jpg", "image/jpeg", "webp", "image/webp", "ico", "image/x-icon", "woff2", "font/woff2",
            "wasm", "application/wasm", "txt", "text/plain"};
        for (int i = 0; i < t.length; i += 2) TYPES.put(t[i], t[i + 1]);
    }

    private Pages() { }

    /** Halaman aplikasinya sendiri; alamat lain di hub (halaman depan, unduhan, bantuan) dibuka di browser. */
    static boolean isApp(Uri u) {
        String p = u.getPath();
        return "/app".equals(p) || "/login".equals(p);
    }

    /** null = tidak ada di dalam APK, ambil dari hub. */
    static WebResourceResponse get(AssetManager assets, Uri u) {
        String p = u.getPath();
        boolean app = isApp(u);
        if (p == null || p.startsWith("/api/") || p.contains("..") || (!app && u.getQuery() != null)) return null;
        String name = app ? "index.html" : p.substring(1);
        String mime = TYPES.get(name.substring(name.lastIndexOf('.') + 1));
        if (mime == null) return null;
        InputStream in;
        try { in = assets.open("web/" + name); } catch (IOException e) { return null; }
        Map<String, String> h = new HashMap<>();
        h.put("Cache-Control", "no-cache");
        h.put("X-Content-Type-Options", "nosniff");
        if (app) { // sama dengan servePage di situs.go
            h.put("Content-Security-Policy", "frame-ancestors 'none'");
            h.put("X-Frame-Options", "DENY");
            h.put("Referrer-Policy", "no-referrer");
        }
        return new WebResourceResponse(mime, mime.startsWith("text/") || mime.endsWith("json") ? "utf-8" : null, 200, "OK", h, in);
    }

    /** Halaman utama selain dari hub tidak pernah dimuat di dalam aplikasi: jembatannya hanya untuk halaman FarGrip. */
    static WebResourceResponse none() {
        return new WebResourceResponse("text/plain", "utf-8", 403, "Forbidden", new HashMap<>(), new ByteArrayInputStream(new byte[0]));
    }
}
