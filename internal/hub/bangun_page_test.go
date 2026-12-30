package hub

// Halaman /bangun: di hub dengan akun saja, dengan pembatasan yang sama dengan /admin.

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

func TestWakerPage(t *testing.T) {
	get := func(srv *httptest.Server, path string) (int, http.Header, string) {
		t.Helper()
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Get(srv.URL + path)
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
	hub := serve(h)
	code, hdr, body := get(hub, "/bangun")
	if code != 200 || !strings.Contains(body, `src="bangun.js"`) || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") {
		t.Fatalf("/bangun: %d %v", code, hdr)
	}
	for k, want := range map[string]string{"Content-Security-Policy": adminCSP, "Referrer-Policy": "no-referrer", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-cache"} {
		if hdr.Get(k) != want {
			t.Errorf("/bangun: %s = %q, seharusnya %q", k, hdr.Get(k), want)
		}
	}
	for path, want := range map[string]string{"/bangun.html": "/bangun", "/admin.html": "/admin"} {
		if code, hdr, _ := get(hub, path); code != http.StatusFound || hdr.Get("Location") != want {
			t.Errorf("%s: %d ke %q, seharusnya ke %s", path, code, hdr.Get("Location"), want)
		}
	}

	// hub di dalam aplikasi: tanpa akun, jadi tidak ada yang bisa dipasangkan
	app := serve(NewHub(nil))
	if code, _, _ := get(app, "/bangun"); code != 404 {
		t.Errorf("hub di aplikasi menyajikan /bangun: %d", code)
	}
	if code, _, _ := get(app, "/bangun.html"); code != http.StatusFound {
		t.Errorf("hub di aplikasi menyajikan /bangun.html tanpa CSP: %d", code)
	}
}

// Tiap id yang dicari bangun.js ada, tepat satu kali, di bangun.html.
func TestWakerPageIDs(t *testing.T) {
	ids := map[string]int{}
	for _, m := range testkit.HtmlIDRe.FindAllStringSubmatch(readWeb(t, "bangun.html"), -1) {
		ids[m[1]]++
	}
	used := testkit.JsIDRe.FindAllStringSubmatch(readWeb(t, "bangun.js"), -1)
	if len(used) < 20 {
		t.Fatalf("hanya %d id terbaca dari bangun.js", len(used))
	}
	for _, m := range used {
		if m[1] == "#" && ids[m[2]] != 1 {
			t.Errorf("bangun.js memakai #%s, yang ada %d kali di bangun.html", m[2], ids[m[2]])
		}
	}
}
