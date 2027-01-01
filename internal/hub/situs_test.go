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
		pages[p] = look{mark, adminCSP, en}
		if p == "/privacy" || p == "/terms" {
			pages["/id"+p] = look{mark, adminCSP, id}
		}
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
			if to := map[string]string{"/source": common.SourceURL, "/discord": common.DiscordURL}[m[1]]; to != "" { // ke GitHub dan Discord
				if code, hdr, _ := get(hub, m[1]); code != http.StatusFound || hdr.Get("Location") != to {
					t.Errorf("%s: %d ke %q", m[1], code, hdr.Get("Location"))
				}
				continue
			}
			if code, _, _ := get(hub, "/"+strings.TrimPrefix(m[1], "/")); code != 200 {
				t.Errorf("%s menautkan %s: %d", path, m[1], code)
			}
		}
		// juga gambar per lebar layar dan filmnya, yang alamatnya harus berlaku dari /id/
		for _, m := range regexp.MustCompile(`\s(?:srcset|data-film)="([^"]*)"`).FindAllStringSubmatch(body, -1) {
			for _, one := range strings.Split(m[1], ",") {
				file, _, _ := strings.Cut(strings.TrimSpace(one), " ")
				if code, _, _ := get(hub, file); code != 200 || !strings.HasPrefix(file, "/") {
					t.Errorf("%s memakai %q: %d", path, file, code)
				}
			}
		}
		if p.csp == adminCSP && strings.Contains(body, `href="/bangun`) { // menyalakan PC hanya lewat akun, atau HP yang dipasangkan
			t.Errorf("%s menautkan /bangun", path)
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

	// berkas yang sudah dimiliki browser tidak dikirim lagi, dan film di halaman depan bisa diambil sebagian (Safari memintanya begitu)
	for _, c := range []struct {
		key, val string
		code     int
	}{{"If-None-Match", `"` + webBuild() + `"`, http.StatusNotModified}, {"If-None-Match", `"lain"`, http.StatusOK}, {"Range", "bytes=0-1", http.StatusPartialContent}} {
		req, _ := http.NewRequest("GET", hub.URL+"/situs/session.mp4", nil)
		req.Header.Set(c.key, c.val)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.code || (c.code != http.StatusNotModified && resp.Header.Get("Content-Type") != "video/mp4") {
			t.Errorf("%s %s: %d %v, seharusnya %d", c.key, c.val, resp.StatusCode, resp.Header, c.code)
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
