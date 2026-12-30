package hub

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// API lokal hanya untuk halaman aplikasi ini: loopback + Host loopback + token proses ini (header, atau ?bdt= untuk
// gambar) + X-BD untuk POST. Program / pengguna Windows lain di PC yang sama bisa membuka 127.0.0.1, tapi tanpa token
// ditolak.
func TestLocalOnlyToken(t *testing.T) {
	useLocalToken(t, "tok-uji")
	h := LocalOnly(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	call := func(method, target string, edit func(*http.Request)) int {
		r := httptest.NewRequest(method, "http://127.0.0.1:8780"+target, nil)
		r.RemoteAddr = "127.0.0.1:5555"
		r.Header.Set("X-BD", "1")
		r.Header.Set("X-BD-Token", "tok-uji")
		if edit != nil {
			edit(r)
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w.Code
	}
	if c := call("GET", "/api/local", nil); c != http.StatusNoContent {
		t.Fatalf("halaman aplikasi ditolak: %d", c)
	}
	if c := call("POST", "/api/local/settings", nil); c != http.StatusNoContent {
		t.Fatalf("POST halaman aplikasi ditolak: %d", c)
	}
	if c := call("GET", "/api/local/wallpaper?t=1&bdt=tok-uji", func(r *http.Request) { r.Header.Del("X-BD-Token") }); c != http.StatusNoContent {
		t.Fatalf("gambar dengan ?bdt= ditolak: %d", c)
	}
	for name, edit := range map[string]func(*http.Request){
		"tanpa token (browser biasa / tamu)": func(r *http.Request) { r.Header.Del("X-BD-Token") },
		"token salah":                        func(r *http.Request) { r.Header.Set("X-BD-Token", "tebakan") },
		"?bdt= salah":                        func(r *http.Request) { r.Header.Del("X-BD-Token"); r.URL.RawQuery = "bdt=tebakan" },
		"bukan loopback":                     func(r *http.Request) { r.RemoteAddr = "192.168.1.9:5555" },
		"DNS rebinding":                      func(r *http.Request) { r.Host = "jahat.contoh:8780" },
	} {
		if c := call("GET", "/api/local", edit); c != http.StatusForbidden {
			t.Errorf("%s: %d, harusnya 403", name, c)
		}
	}
	if c := call("POST", "/api/local/settings", func(r *http.Request) { r.Header.Del("X-BD") }); c != http.StatusForbidden {
		t.Errorf("POST tanpa X-BD: %d", c)
	}
	useLocalToken(t, "") // token kosong tidak pernah cocok, juga dengan permintaan tanpa token
	if c := call("GET", "/api/local", func(r *http.Request) { r.Header.Del("X-BD-Token") }); c != http.StatusForbidden {
		t.Errorf("token kosong: %d", c)
	}
}

// /api/local (ID, password PC ini, dst.) di hub lokal: tanpa token tidak membocorkan apa pun, juga dari 127.0.0.1.
func TestLocalInfoNeedsToken(t *testing.T) {
	useLocalToken(t, "tok-uji")
	hub := NewHub(nil)
	hub.Local = func() any { return map[string]string{"id": "111222333", "password": "rahasia-pc"} }
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	get := func(tok string) (int, string) {
		req, _ := http.NewRequest("GET", srv.URL+"/api/local", nil)
		req.Host = "127.0.0.1"
		if tok != "" {
			req.Header.Set("X-BD-Token", tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if c, b := get(""); c != http.StatusForbidden || strings.Contains(b, "rahasia-pc") {
		t.Fatalf("tanpa token: %d %q", c, b)
	}
	if c, b := get("tebakan"); c != http.StatusForbidden || strings.Contains(b, "rahasia-pc") {
		t.Fatalf("token salah: %d %q", c, b)
	}
	if c, b := get("tok-uji"); c != http.StatusOK || !strings.Contains(b, "rahasia-pc") {
		t.Fatalf("halaman aplikasi: %d %q", c, b)
	}
}

// API lokal yang membaca / menulis berkas atau membuka File Explorer dan dialog tidak ada di host SYSTEM: StartHost
// mendaftarkannya hanya di dalam "if !SystemMode".
func TestSystemHostLocalAPI(t *testing.T) {
	src, err := testkit.ReadRepo("host_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "host_windows.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	userOnly := ""
	ast.Inspect(f, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncDecl); ok {
			return fn.Name.Name == "StartHost"
		}
		if i, ok := n.(*ast.IfStmt); ok {
			if not, ok := i.Cond.(*ast.UnaryExpr); ok && not.Op == token.NOT {
				if id, ok := not.X.(*ast.SelectorExpr); ok && id.Sel.Name == "SystemMode" {
					userOnly += string(src[fset.Position(i.Body.Pos()).Offset:fset.Position(i.Body.End()).Offset])
				}
			}
		}
		return true
	})
	for _, s := range []string{`"/api/local/push"`, `"/api/local/openfiles"`, `"/api/local/openlog"`, `"/api/local/opensource"`, `"/api/local/feedback"`, `"/api/local/diag"`,
		"h.Fs.Routes(hub.Handle)"} {
		if in, all := strings.Count(userOnly, s), strings.Count(string(src), s); in != 1 || all != 1 {
			t.Errorf("%s: %d kali di host_windows.go, %d di antaranya khusus aplikasi pengguna; harusnya 1 dan 1", s, all, in)
		}
	}
}
