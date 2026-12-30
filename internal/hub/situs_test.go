package hub

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"fargrip/internal/common"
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
	for path, p := range map[string]struct{ mark, csp string }{
		"/":         {`src="situs.js"`, adminCSP},
		"/download": {`src="unduh.js"`, adminCSP},
		"/security": {`src="situs.js"`, adminCSP},
		"/help":     {`src="situs.js"`, adminCSP},
		"/license":  {`src="situs.js"`, adminCSP},
		"/privacy":  {`src="situs.js"`, adminCSP},
		"/terms":    {`src="situs.js"`, adminCSP},
		"/login":    {`src="webhub.js"`, appCSP},
		"/app":      {`src="webhub.js"`, appCSP},
	} {
		code, hdr, body := get(hub, path)
		if code != 200 || !strings.Contains(body, p.mark) || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %v", path, code, hdr)
		}
		if !strings.Contains(body, `<html lang="id" data-utama="en"`) {
			t.Errorf("%s tidak berbahasa utama Inggris", path)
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
