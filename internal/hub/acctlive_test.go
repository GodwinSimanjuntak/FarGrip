package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// No. 4: PC yang pernah masuk akun lain pindah ke akun barunya (dulu ditolak diam-diam dan tidak pernah muncul).
func TestAccountDeviceMovesToNewAccount(t *testing.T) {
	st, err := openAccounts(filepath.Join(t.TempDir(), "acc.json"))
	if err != nil {
		t.Fatal(err)
	}
	tokA, _ := st.Register("a@contoh.id", "password-kuat")
	tokB, _ := st.Register("b@contoh.id", "password-kuat")
	if prev, _ := st.TouchDevice("a@contoh.id", "111222333", "PC", tokA, nil); prev != "" {
		t.Fatalf("mesin baru: pindah dari %q", prev)
	}
	os.MkdirAll(filepath.Dir(st.wallpaperFile("111222333")), 0o755)
	os.WriteFile(st.wallpaperFile("111222333"), []byte("jpg akun lama"), 0o644)
	if prev, _ := st.TouchDevice("b@contoh.id", "111222333", "PC", tokB, nil); prev != "a@contoh.id" {
		t.Fatalf("pindah akun: prev %q", prev)
	}
	if st.Owns("a@contoh.id", "111222333") || !st.Owns("b@contoh.id", "111222333") {
		t.Fatal("mesin tidak pindah ke akun baru")
	}
	if st.Who(tokA) != "" || st.Who(tokB) != "b@contoh.id" {
		t.Fatal("token mesin itu di akun lama harus dicabut, token akun baru tetap")
	}
	if _, err := os.Stat(st.wallpaperFile("111222333")); err == nil {
		t.Fatal("wallpaper dari akun lama tertinggal")
	}
	// tersimpan: dibuka ulang tetap di akun baru
	st2, _ := openAccounts(st.Path)
	if st2.Owns("a@contoh.id", "111222333") || !st2.Owns("b@contoh.id", "111222333") {
		t.Fatal("perpindahan tidak tersimpan")
	}
}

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

// No. 4: hub langsung mengabari PC akun yang sedang online saat ada mesin akun itu masuk, berubah jumlah sesinya,
// offline, pindah akun, atau dihapus; akun lain tidak ikut dikabari.
func TestHubNotifiesAccountHosts(t *testing.T) {
	// hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes: folder dibersihkan sendiri (t.TempDir gagal)
	dir, err := os.MkdirTemp("", "bd-acct")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	hub := NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/host"
	st := hub.Accts
	tokA, _ := st.Register("a@contoh.id", "password-kuat")
	tokB, _ := st.Register("b@contoh.id", "password-kuat")
	login := func(email string) string { tok, _, _ := st.Login(email, "password-kuat"); return tok }
	host := func(id, key, tok string) (*websocket.Conn, inbox) {
		c := testkit.HubDial(t, wsURL)
		if err := c.WriteJSON(proto.Msg{T: "register", ID: id, Key: key, Name: "PC-" + id[:3], Token: tok}); err != nil {
			t.Fatal(err)
		}
		in := hubInbox(c)
		in.expect(t, "registered")
		return c, in
	}
	devs := func(tok string) map[string]bool {
		req, _ := http.NewRequest("GET", srv.URL+"/api/account/devices", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Devices []struct {
				ID     string
				Online bool
				Near   bool
			}
		}
		json.NewDecoder(resp.Body).Decode(&out)
		m := map[string]bool{}
		for _, d := range out.Devices {
			if d.Near != d.Online { // semuanya dari 127.0.0.1
				t.Errorf("%s: near %v, online %v", d.ID, d.Near, d.Online)
			}
			m[d.ID] = d.Online
		}
		return m
	}

	_, x := host("111111111", strings.Repeat("x", 32), tokA)
	_, y := host("222222222", strings.Repeat("y", 32), tokB)
	host("333333333", strings.Repeat("z", 32), login("b@contoh.id"))
	y.expect(t, "acct-devs") // Z masuk akun B
	x.none(t, "acct-devs", 200*time.Millisecond)

	// PC baru masuk akun A: X langsung dikabari, akun B tidak, PC baru itu sendiri tidak perlu
	w, wi := host("444444444", strings.Repeat("w", 32), login("a@contoh.id"))
	x.expect(t, "acct-devs")
	y.none(t, "acct-devs", 200*time.Millisecond)
	wi.none(t, "acct-devs", 100*time.Millisecond)
	if d := devs(tokA); !d["444444444"] {
		t.Fatalf("daftar akun A: %v", d)
	}
	// jumlah sesi W berubah (tanda "sedang dikendalikan"); laporan yang sama tidak mengabari lagi
	w.WriteJSON(proto.Msg{T: "status", Count: 1})
	x.expect(t, "acct-devs")
	w.WriteJSON(proto.Msg{T: "status", Count: 1})
	x.none(t, "acct-devs", 200*time.Millisecond)
	// W offline
	w.Close()
	x.expect(t, "acct-devs")

	// mesin Z (kunci host yang sama) masuk akun A: pindah; kedua akun dikabari
	host("333333333", strings.Repeat("z", 32), login("a@contoh.id"))
	x.expect(t, "acct-devs")
	y.expect(t, "acct-devs")
	if a, b := devs(tokA), devs(tokB); !a["333333333"] || len(b) != 1 {
		t.Fatalf("setelah pindah: akun A %v, akun B %v", a, b)
	}
	// mesin lain tanpa kunci host Z tidak bisa memakai ID-nya untuk "memindahkan"-nya
	c := testkit.HubDial(t, wsURL)
	c.WriteJSON(proto.Msg{T: "register", ID: "333333333", Key: strings.Repeat("q", 32), Token: tokB})
	if m := hubExpect(t, c, "error"); m.Reason != "id-taken" {
		t.Fatalf("ID orang lain: %+v", m)
	}
	if b := devs(tokB); len(b) != 1 {
		t.Fatalf("akun B berubah oleh mesin tanpa kunci: %v", b)
	}
	// dihapus dari akun lewat API: PC akun itu dikabari
	req, _ := http.NewRequest("POST", srv.URL+"/api/account/devices", strings.NewReader(`{"id":"333333333"}`))
	req.Header.Set("Authorization", "Bearer "+tokA)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	x.expect(t, "acct-devs")
}
