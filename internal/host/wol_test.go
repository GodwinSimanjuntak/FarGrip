package host

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
)

type wolHub struct {
	*hub.Hub
	t   *testing.T
	url string
}

func newWolHub(t *testing.T) *wolHub {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-wol") // hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	hub := hub.NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.Handler())
	t.Cleanup(srv.Close)
	return &wolHub{hub, t, srv.URL}
}

func (h *wolHub) token(email string) string {
	h.Accts.Mu.Lock()
	defer h.Accts.Mu.Unlock()
	if h.Accts.Users[email] == nil {
		h.Accts.Users[email] = &hub.AcctUser{Email: email}
	}
	return h.Accts.Issue(email)
}

// host mendaftarkan PC versi sekarang (key terisi) atau versi 15–21 Desember (key kosong: tanpa field baru).
func (h *wolHub) host(id, tok, key, home string, macs []string, relayOff bool) (inbox, func()) {
	h.t.Helper()
	m := proto.Msg{T: "register", ID: id, Key: strings.Repeat("k", 20) + id, Name: "PC-" + id[:3], Token: tok, Macs: macs}
	if key != "" {
		wake.WolRegister(&m, wake.WolConf{Ring: wake.OpenRing(key), Home: home, Off: relayOff}, macs)
	}
	c := testkit.HubDial(h.t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/host")
	if err := c.WriteJSON(m); err != nil {
		h.t.Fatal(err)
	}
	raw, in := hubInbox(c), make(inbox, 32)
	go func() { // penjaga versi sekarang memastikan perintah bangun
		defer close(in)
		for m := range raw {
			if m.T == "wol" && key != "" {
				c.WriteJSON(proto.Msg{T: "wol", SID: m.SID, Reason: "sent"})
			}
			in <- m
		}
	}()
	in.expect(h.t, "registered")
	return in, func() {
		h.t.Helper()
		c.Close()
		for i := 0; ; i++ {
			h.Mu.Lock()
			gone := h.Hosts[id] == nil
			h.Mu.Unlock()
			if gone {
				return
			}
			if i > 300 {
				h.t.Fatal("host tidak pernah offline di hub")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func (h *wolHub) wake(method, tok, id, sig string) (int, wake.WakeHub) {
	h.t.Helper()
	var out wake.WakeHub
	path, body := "wake?id="+id, any(nil)
	if method == http.MethodPost {
		path, body = "wake", map[string]string{"id": id}
		if sig != "" {
			body = map[string]string{"id": id, "sig": sig}
		}
	}
	code, err := proto.AcctDo(method, h.url, path, body, tok, &out)
	if err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(out.Relays)
	return code, out
}

// rested: jeda antarperintah per penjaga dianggap sudah lewat.
func (h *wolHub) rested() {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	for _, hh := range h.Hosts {
		hh.WokeAt = time.Time{}
	}
}

func (h *wolHub) dev(email, id string) hub.AcctDev {
	for _, d := range h.Accts.Devices(email) {
		if d.ID == id {
			return d
		}
	}
	return hub.AcctDev{}
}
