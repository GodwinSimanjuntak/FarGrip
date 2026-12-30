package account

import (
	"os"
	"path/filepath"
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
