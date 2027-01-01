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
var pageAddr = func() map[string]string {
	at := map[string]string{"/admin.html": "/admin", "/bangun.html": "/bangun", "/google.html": "/google"}
	for _, p := range sitePages {
		at["/"+p.file] = p.path
	}
	return at
}()

// servePage menyajikan satu halaman aplikasi dari web/ di alamat tanpa ".html". Pengunjung yang belum memilih bahasa mendapat bahasa
// Inggris (data-utama, web/i18n.js). Halaman seperti ini tidak untuk mesin pencari; yang untuk umum lewat serveSite (halaman.go).
func servePage(name, csp string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := web.FS.ReadFile(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		noindex(w)
		writePage(w, bytes.Replace(b, []byte(`<html lang="id"`), []byte(`<html lang="id" data-utama="en"`), 1), csp)
	}
}

// writePage mengirim satu halaman. Halamannya tidak bisa dibingkai, dan alamatnya tidak dikirim ke situs lain; dengan adminCSP halaman
// itu juga hanya memuat berkas hub ini sendiri.
func writePage(w http.ResponseWriter, b []byte, csp string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

// moved mengantar ke alamat barunya, dengan pertanyaannya. Browser menanyakannya lagi tiap kali, jadi alamat lamanya masih bisa dipakai lagi.
func moved(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at := to
		if r.URL.RawQuery != "" {
			at += "?" + r.URL.RawQuery
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.Redirect(w, r, at, http.StatusMovedPermanently)
	}
}

// siteRoutes memasang halaman umum dan alamat aplikasinya. "/{$}" hanya alamat "/" persis; berkas lain tetap dari buildMux.
func (h *Hub) siteRoutes() {
	for _, p := range sitePages {
		end := map[bool]string{true: "{$}"}[p.path == "/"]
		for _, lang := range p.langs() {
			h.mux.HandleFunc(p.in(lang)+end, h.serveSite(p, lang))
		}
		if !p.id { // sampai 1 Januari 2027 semua halaman punya versi Indonesia, dan alamatnya sudah beredar
			h.mux.HandleFunc("/id"+p.path+end, moved(p.path))
		}
	}
	h.mux.HandleFunc("/id", moved("/"))
	h.serveRobots()
	h.mux.HandleFunc("/login", servePage("index.html", appCSP))
	h.mux.HandleFunc("/app", servePage("index.html", appCSP))
}
