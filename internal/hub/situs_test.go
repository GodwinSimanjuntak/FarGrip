package hub

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/web"
)

// Hub dengan akun: "/" halaman depannya, aplikasinya di /login dan /app. Hub tanpa akun (di dalam aplikasi) tetap menyajikan
// aplikasinya di "/", dan tidak punya halaman umum.
func TestSitePages(t *testing.T) {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(srv *httptest.Server, path string) (int, http.Header, string) {
		t.Helper()
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		resp.Write(&b)
		return resp.StatusCode, resp.Header, b.String()
	}
	serve := func(h *Hub) *httptest.Server {
		srv := httptest.NewServer(h.Handler())
		t.Cleanup(srv.Close)
		return srv
	}
	h := NewHub(nil)
	if err := h.EnableAccounts(filepath.Join(t.TempDir(), "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	hub, app := serve(h), serve(NewHub(nil))

	link := regexp.MustCompile(`\s(?:href|src)="(/?[^"#:]*)"`)
	const en, id, app0 = `<html lang="en" data-katalog="situs" data-isi="en">`, `<html lang="id" data-katalog="situs" data-isi="id">`, `<html lang="id" data-utama="en"`
	type look struct{ mark, csp, lang string }
	pages := map[string]look{"/login": {`src="webhub.js"`, appCSP, app0}, "/app": {`src="webhub.js"`, appCSP, app0}}
	for _, p := range []string{"/", "/download", "/security", "/help", "/license", "/privacy", "/terms"} {
		mark := `src="/situs.js"`
		if p == "/download" {
			mark = `src="/unduh.js"`
		}
		pages[p], pages["/id"+p] = look{mark, adminCSP, en}, look{mark, adminCSP, id}
	}
	for path, p := range pages {
		code, hdr, body := get(hub, path)
		if code != 200 || !strings.Contains(body, p.mark) || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %v", path, code, hdr)
		}
		if !strings.Contains(body, p.lang) {
			t.Errorf("%s tanpa %s", path, p.lang)
		}
		for k, want := range map[string]string{"Content-Security-Policy": p.csp, "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-cache"} {
			if hdr.Get(k) != want {
				t.Errorf("%s: %s = %q, seharusnya %q", path, k, hdr.Get(k), want)
			}
		}
		// tiap berkas dan halaman yang ditautkan ada; installernya baru ada bila hub punya folder rilis
		for _, m := range link.FindAllStringSubmatch(body, -1) {
			if strings.HasPrefix(m[1], "/dl/") {
				continue
			}
			if m[1] == "/source" { // ke GitHub
				if code, hdr, _ := get(hub, m[1]); code != http.StatusFound || hdr.Get("Location") != common.SourceURL {
					t.Errorf("%s: %d ke %q", m[1], code, hdr.Get("Location"))
				}
				continue
			}
			if code, _, _ := get(hub, "/"+strings.TrimPrefix(m[1], "/")); code != 200 {
				t.Errorf("%s menautkan %s: %d", path, m[1], code)
			}
		}
		if p.csp == adminCSP && regexp.MustCompile(`<style|\sstyle=|\son\w+=|<script>`).MatchString(body) {
			t.Errorf("%s memuat gaya atau skrip di dalam halaman, yang ditolak CSP-nya", path)
		}
	}
	for file, want := range pageAddr {
		if code, hdr, _ := get(hub, file); code != http.StatusFound || hdr.Get("Location") != want {
			t.Errorf("%s: %d ke %q, seharusnya ke %s", file, code, hdr.Get("Location"), want)
		}
	}

	if code, _, body := get(app, "/"); code != 200 || !strings.Contains(body, `src="webhub.js"`) || strings.Contains(body, "data-utama") {
		t.Errorf("hub di aplikasi: \"/\" bukan aplikasinya (%d)", code)
	}
	for _, path := range []string{"/download", "/security", "/help", "/license", "/privacy", "/terms", "/login", "/app"} {
		if code, _, _ := get(app, path); code != 404 {
			t.Errorf("hub di aplikasi menyajikan %s: %d", path, code)
		}
	}
}

// Ikonnya berkas sungguhan, bukan gambar yang ditanam di halamannya: Google, iPhone, dan pratinjau tautan di aplikasi lain mengambilnya dari
// alamatnya, dan banyak yang langsung meminta /favicon.ico tanpa membaca halamannya.
func TestSiteIcons(t *testing.T) {
	h := NewHub(nil)
	for path, head := range map[string]string{"/favicon.ico": "\x00\x00\x01\x00", "/favicon.svg": "<svg ", "/icon-192.png": "\x89PNG", "/apple-touch-icon.png": "\x89PNG"} {
		w := httptest.NewRecorder()
		h.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.HasPrefix(w.Body.String(), head) || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
			t.Errorf("%s: %d %s, %d byte", path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}
	pages, err := fs.Glob(web.FS, "*.html")
	if err != nil || len(pages) < 11 {
		t.Fatal(pages, err)
	}
	for _, p := range pages {
		b, _ := fs.ReadFile(web.FS, p)
		for _, want := range []string{`<link rel="icon" href="/favicon.ico" sizes="48x48">`, `<link rel="icon" href="/favicon.svg" type="image/svg+xml" sizes="any">`, `<link rel="apple-touch-icon" href="/apple-touch-icon.png">`} {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s tanpa %s", p, want)
			}
		}
	}
}
