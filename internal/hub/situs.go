package hub

import (
	"bytes"
	"net/http"

	"fargrip/web"
)

// Halaman umum hub yang punya akun, mis. desk.domainmu.com: "/" halaman depannya, dan aplikasinya (web/index.html)
// di /login dan /app. Hub tanpa akun, termasuk yang di dalam aplikasi, tidak memasangnya: di sana "/" tetap aplikasinya.

// appCSP: halaman aplikasi tidak boleh dibingkai situs lain.
const appCSP = "frame-ancestors 'none'"

// pageAddr = alamat halaman yang berkasnya tidak disajikan langsung, karena punya CSP sendiri.
var pageAddr = map[string]string{
	"/admin.html":    "/admin",
	"/bangun.html":   "/bangun",
	"/google.html":   "/google",
	"/situs.html":    "/",
	"/unduh.html":    "/download",
	"/keamanan.html": "/security",
	"/bantuan.html":  "/help",
	"/lisensi.html":  "/license",
	"/privasi.html":  "/privacy",
	"/syarat.html":   "/terms",
}

// servePage menyajikan satu halaman web/ di alamat tanpa ".html". Halamannya tidak bisa dibingkai, dan alamatnya tidak
// dikirim ke situs lain; dengan adminCSP halaman itu juga hanya memuat berkas hub ini sendiri. Pengunjung yang belum memilih
// bahasa mendapat bahasa Inggris (data-utama, web/i18n.js).
func servePage(name, csp string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := web.FS.ReadFile(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		b = bytes.Replace(b, []byte(`<html lang="id"`), []byte(`<html lang="id" data-utama="en"`), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(b)
	}
}

// siteRoutes memasang halaman umum dan alamat aplikasinya. "/{$}" hanya alamat "/" persis; berkas lain tetap dari buildMux.
func (h *Hub) siteRoutes() {
	h.mux.HandleFunc("/{$}", servePage("situs.html", adminCSP))
	h.mux.HandleFunc("/download", servePage("unduh.html", adminCSP))
	h.mux.HandleFunc("/security", servePage("keamanan.html", adminCSP))
	h.mux.HandleFunc("/help", servePage("bantuan.html", adminCSP))
	h.mux.HandleFunc("/license", servePage("lisensi.html", adminCSP))
	h.mux.HandleFunc("/privacy", servePage("privasi.html", adminCSP)) // keduanya hanya tentang layanan di fargrip.com
	h.mux.HandleFunc("/terms", servePage("syarat.html", adminCSP))
	h.mux.HandleFunc("/login", servePage("index.html", appCSP))
	h.mux.HandleFunc("/app", servePage("index.html", appCSP))
}
