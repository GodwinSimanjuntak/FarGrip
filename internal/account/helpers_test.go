package account

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/hub/acctlive_test.go

// inbox = pesan dari hub untuk satu host, dibaca goroutine sendiri (batas waktu baca gorilla/websocket merusak
// koneksinya, jadi "tidak ada pesan" diperiksa lewat channel, bukan SetReadDeadline).
type inbox chan proto.Msg

func hubInbox(c *websocket.Conn) inbox {
	ch := make(inbox, 32)
	go func() {
		defer close(ch)
		for {
			var m proto.Msg
			if err := c.ReadJSON(&m); err != nil {
				return
			}
			ch <- m
		}
	}()
	return ch
}

// expect: pesan jenis want datang dalam 3 detik (pesan lain dilewati).
func (ch inbox) expect(t *testing.T, want string) proto.Msg {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				t.Fatalf("menunggu %q: koneksi tertutup", want)
			}
			if m.T == want {
				return m
			}
		case <-deadline:
			t.Fatalf("menunggu %q: tidak datang", want)
		}
	}
}

// none: tidak ada pesan jenis want dalam waktu d.
func (ch inbox) none(t *testing.T, want string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case m, ok := <-ch:
			if ok && m.T == want {
				t.Fatalf("pesan %q tidak diharapkan", want)
			}
			if !ok {
				return
			}
		case <-deadline:
			return
		}
	}
}

// from internal/hub/accttoken_test.go

// tokHub = hub sungguhan dengan akun; add memajukan jamnya. every = jeda pemeriksaan umur token.
func tokHub(t *testing.T, every time.Duration) (srv *testkit.FakeHub, st *hub.AccountStore, add func(time.Duration)) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-token") // lihat revokeHub: hub masih menulis saat koneksi uji ditutup
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	hub := hub.NewHub(nil)
	hub.RenewEvery = every
	hub.RegLim.Near.N, hub.ClaimLim.Near.N = 1000, 1000
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	if err := hub.EnableReports(filepath.Join(dir, "laporan"), []string{"a@contoh.id"}); err != nil { // halaman /admin
		t.Fatal(err)
	}
	st = hub.Accts
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), st, moveClock(st)
}

func moveClock(st *hub.AccountStore) func(time.Duration) {
	var off atomic.Int64
	st.Mu.Lock()
	st.Now = func() time.Time { return time.Now().Add(time.Duration(off.Load())) }
	st.Mu.Unlock()
	return func(d time.Duration) { off.Add(int64(d)) }
}

// from internal/config/configfile_test.go

// save menulis c utuh ke config.json uji. Program sungguhan menyimpan lewat ConfigDisk miliknya.
func saveConfig(c *config.Config) { new(config.ConfigDisk).Save(c) }

// from internal/access/connauth_test.go

type fakeWS struct {
	mu  sync.Mutex
	out []proto.Msg
}

func (f *fakeWS) Send(m any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out = append(f.out, m.(proto.Msg))
	return nil
}

func (f *fakeWS) last() proto.Msg {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.out) == 0 {
		return proto.Msg{}
	}
	return f.out[len(f.out)-1]
}

// from internal/hub/google_test.go

// gHub = hub sungguhan dengan akun, email, dan Google tiruan.
type gHub struct {
	t    *testing.T
	srv  *testkit.FakeHub
	hub  *hub.Hub
	st   *hub.AccountStore
	g    *testkit.FakeGoogle
	code func() string // kode dari email terakhir
}

func newGHub(t *testing.T) *gHub {
	mail, _ := fakeSMTP(t)
	h := &gHub{t: t, g: testkit.NewFakeGoogle(t), hub: hub.NewHub(nil)}
	if err := h.hub.EnableAccounts(filepath.Join(t.TempDir(), "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	h.st = h.hub.Accts
	h.srv = testkit.NewFakeHub(t, h.hub.Handler().ServeHTTP)
	if err := h.hub.EnableGoogle(testkit.GClient, testkit.GSecret, h.srv.URL); err != nil {
		t.Fatal(err)
	}
	h.hub.Google.Auth, h.hub.Google.Token = h.g.URL+"/auth", h.g.URL+"/token"
	return h
}

func (h *gHub) post(path, tok string, body map[string]string) (int, map[string]any) {
	h.t.Helper()
	return hubPost(h.t, h.srv.URL, path, tok, body)
}

func (h *gHub) ok(path, tok string, body map[string]string) map[string]any {
	h.t.Helper()
	code, out := h.post(path, tok, body)
	if code != 200 {
		h.t.Fatalf("%s %v: %d %v", path, body, code, out)
	}
	return out
}

// get = satu kunjungan browser, tanpa mengikuti pengalihannya.
func (h *gHub) get(to string) (int, string) {
	h.t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := c.Get(to)
	if err != nil {
		h.t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode, r.Header.Get("Location")
}

// ask = tombolnya ditekan; hasilnya isi yang dikirim peminta sesudah itu (flow dan secret), dan alamat yang dibuka browser.
func (h *gHub) ask(app, tok string, more map[string]string) (map[string]string, string) {
	h.t.Helper()
	body := map[string]string{"app": app, "name": "PC-UJI", "port": "8780", "lang": "id", "hub": h.srv.URL}
	maps.Copy(body, more)
	out := h.ok("google/start", tok, body)
	return map[string]string{"flow": out["flow"].(string), "secret": out["secret"].(string), "id": testkit.AcctPC}, out["url"].(string)
}

// toGoogle: browser membuka tautannya, dan sampai di halaman Google dengan permintaan ini.
func (h *gHub) toGoogle(link string) url.Values {
	h.t.Helper()
	code, to := h.get(link)
	if code != 303 || !strings.HasPrefix(to, h.g.URL+"/auth?") {
		h.t.Fatalf("%s: %d %s", link, code, to)
	}
	u, _ := url.Parse(to)
	return u.Query()
}

// pick: orangnya memilih akun Google sub; hasilnya alamat balik yang dibuka browsernya.
func (h *gHub) pick(q url.Values, sub, email string) string {
	h.g.Mu.Lock()
	defer h.g.Mu.Unlock()
	h.g.N++
	code := fmt.Sprintf("kode-%d", h.g.N)
	q.Set("x-sub", sub)
	q.Set("x-email", email)
	h.g.Codes[code] = q
	return q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "code": {code}}.Encode()
}

// visit = seluruh perjalanan browser; hasilnya tiket di alamat terakhirnya.
func (h *gHub) visit(link, sub, email string) string {
	h.t.Helper()
	return h.ticket(h.pick(h.toGoogle(link), sub, email))
}

func (h *gHub) ticket(back string) string {
	h.t.Helper()
	code, to := h.get(back)
	i := strings.LastIndexAny(to, ".=")
	if code != 303 || i < 0 || !proto.TicketRe.MatchString(to[i+1:]) {
		h.t.Fatalf("sesudah Google: %d %s", code, to)
	}
	return to[i+1:]
}

// signedIn = masuk lengkap di perangkat baru dengan akun Google sub.
func (h *gHub) signedIn(sub, email string) string {
	h.t.Helper()
	in, link := h.ask(hub.AskWeb, "", nil)
	return h.ok("google/finish", "", testkit.With(in, "ticket", h.visit(link, sub, email), "create", "1"))["token"].(string)
}

// visitLate: seperti visit, untuk jam hub yang sudah digeser tes (tokennya dibuat menurut jam itu).
func (h *gHub) visitLate(link string) string {
	h.g.Edit = func(c map[string]any) { c["exp"] = h.hub.Google.Now().Add(time.Hour).Unix() }
	defer func() { h.g.Edit = nil }()
	return h.visit(link, testkit.GSub, testkit.GMail)
}
