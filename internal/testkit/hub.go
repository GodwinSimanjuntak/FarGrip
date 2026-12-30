package testkit

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	utf16pkg "unicode/utf16"

	"github.com/gorilla/websocket"
)

const (
	AcctMail  = "pemilik@contoh.id"
	AcctPC    = "111222333"
	AcctPwOld = `Rahasia "lama" & <ñ>/+% 2026`
	AcctPwNew = `Rahasia 'baru' & <é>\+% 2027`
)

type hubReq struct {
	Path string
	Raw  string            // baris permintaan, header, dan isi seperti yang diterima hub
	Body map[string]string // isi JSON-nya, tanpa kolom kosong
}

// FakeHub mencatat setiap permintaan, lalu menyerahkannya ke answer.
type FakeHub struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []hubReq
}

func NewFakeHub(t *testing.T, answer http.HandlerFunc) *FakeHub {
	f := &FakeHub{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := httputil.DumpRequest(r, true)
		q := hubReq{Path: r.URL.Path, Raw: string(raw)}
		if _, body, ok := strings.Cut(q.Raw, "\r\n\r\n"); ok && body != "" {
			if err := json.Unmarshal([]byte(body), &q.Body); err != nil {
				t.Errorf("isi permintaan %s bukan JSON berisi teks: %v", q.Path, err)
			}
			maps.DeleteFunc(q.Body, func(_, v string) bool { return v == "" })
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, q)
		n := len(f.reqs)
		f.mu.Unlock()
		r.RemoteAddr = fmt.Sprintf("198.51.100.%d:5000", n%250+1) // batas percobaan per IP hub bukan yang diuji di sini
		answer(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

// Take = permintaan yang masuk sejak take terakhir.
func (f *FakeHub) Take() []hubReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.reqs
	f.reqs = nil
	return q
}

func HubSays(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(body))
	}
}

func PageCall(h http.HandlerFunc, method, target string, body map[string]string) (int, map[string]any) {
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(method, target, strings.NewReader(string(b))))
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// Leaked = nama bentuk (asli atau tersandi) salah satu rahasia yang ada di dalam s; "" = tidak ada.
func Leaked(s string, secrets ...string) string {
	s = strings.ToLower(s)
	for i, secret := range secrets {
		rev := []rune(secret)
		slices.Reverse(rev)
		js, _ := json.Marshal(secret)
		var wide []byte
		for _, u := range utf16pkg.Encode([]rune(secret)) {
			wide = append(wide, byte(u), byte(u>>8))
		}
		forms := map[string]string{
			"asli": secret, "terbalik": string(rev), "JSON": string(js[1 : len(js)-1]), "UTF-16": string(wide),
			"URL": url.QueryEscape(secret), "path URL": url.PathEscape(secret), "HTML": html.EscapeString(secret),
			"hex": hex.EncodeToString([]byte(secret)),
		}
		for off := 0; off < 3; off++ { // base64 di posisi mana pun dalam teks yang lebih panjang
			for name, enc := range map[string]*base64.Encoding{"base64": base64.RawStdEncoding, "base64 URL": base64.RawURLEncoding} {
				e := enc.EncodeToString(append(make([]byte, off), secret...))
				forms[fmt.Sprintf("%s +%d", name, off)] = e[off+min(off, 1) : len(e)-1]
			}
		}
		for name, form := range forms {
			if strings.Contains(s, strings.ToLower(form)) {
				return fmt.Sprintf("rahasia ke-%d (%s)", i+1, name)
			}
		}
	}
	return ""
}

func WsBase(u string) string { return "ws" + strings.TrimPrefix(u, "http") }

// StayDir mengarahkan config.json ke folder uji.
func StayDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir) // os.UserConfigDir di Linux
	t.Setenv("APPDATA", dir)         // di Windows
}

const Day = 24 * time.Hour

const HostIDForTest = "123456789"

func HubDial(t *testing.T, u string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(u, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

const (
	SidA = "S-1-5-21-1-2-3-1001" // pemilik
	SidB = "S-1-5-21-1-2-3-1002" // pengguna lain di PC yang sama
)

// Pesan pengontrol versi lama saat "Matikan layar" dipilih, persis seperti dikirim web/app.js-nya.
const OldPrivacyOff = `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"off":true}}`

var (
	KeyA = strings.Repeat("a", 32)
	KeyB = strings.Repeat("b", 32)
)

const PwOnce = "sekali-pakai"

var (
	HtmlIDRe = regexp.MustCompile(`\sid="([^"]+)"`)
	// $('#x'), $$('#x .y'), querySelector('#x'), openModal('#x', ...), getElementById('x')
	JsIDRe = regexp.MustCompile(`(?:\$\$?\(|querySelector(?:All)?\(|openModal\(|closeModal\(|getElementById\()\s*['"](#?)([A-Za-z][\w-]*)`)
)
