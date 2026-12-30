package app

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/config"
	hubpkg "fargrip/internal/hub"
	"fargrip/internal/lend"
	"fargrip/internal/testkit"
	"fargrip/internal/transfer"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/account/acctclient_test.go

// fakeSMTP menerima email dari hub (mail.go); isi tiap email masuk ke msgs.
func fakeSMTP(t *testing.T) (*hubpkg.Mailer, chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs := make(chan string, 8)
	serve := func(nc net.Conn) {
		c := textproto.NewConn(nc)
		defer c.Close()
		c.PrintfLine("220 uji")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch verb, _, _ := strings.Cut(strings.ToUpper(line), " "); verb {
			case "DATA":
				c.PrintfLine("354 lanjut")
				b, _ := c.ReadDotBytes()
				msgs <- string(b)
				c.PrintfLine("250 ok")
			case "QUIT":
				c.PrintfLine("221 selesai")
				return
			default:
				c.PrintfLine("250 ok")
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	m, err := hubpkg.ParseMailer(ln.Addr().String() + "|||FarGrip <noreply@contoh.id>")
	if err != nil {
		t.Fatal(err)
	}
	return m, msgs
}

// from internal/account/acctrevoke_test.go

// revokeHub = hub sungguhan dengan akun dan email; code = kode dari email terakhir.
func revokeHub(t *testing.T) (srv *testkit.FakeHub, hub *hubpkg.Hub, code func() string) {
	t.Helper()
	// hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes: folder dibersihkan sendiri (t.TempDir gagal)
	dir, err := os.MkdirTemp("", "bd-cabut")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	mail, msgs := fakeSMTP(t)
	hub = hubpkg.NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	code = func() string {
		_, rest, _ := strings.Cut(<-msgs, "akun FarGrip Anda: ")
		return rest[:min(6, len(rest))]
	}
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), hub, code
}

// from internal/config/configfile_test.go

// save menulis c utuh ke config.json uji. Program sungguhan menyimpan lewat ConfigDisk miliknya.
func saveConfig(c *config.Config) { new(config.ConfigDisk).Save(c) }

// from internal/transfer/fslocal_test.go

type fsLocalT struct {
	t   *testing.T
	mux *http.ServeMux
	fl  *transfer.FsLocal
}

// useLocalToken memasang token API lokal (hub.go) selama satu tes.
func useLocalToken(t *testing.T, tok string) {
	old := hubpkg.LocalToken
	hubpkg.LocalToken = tok
	t.Cleanup(func() { hubpkg.LocalToken = old })
}

func newFsLocalT(t *testing.T) *fsLocalT {
	useLocalToken(t, "rahasia-uji")
	mux := http.NewServeMux()
	fl := &transfer.FsLocal{Token: "rahasia-uji", W: map[string]*transfer.FsWrite{}}
	for p, h := range map[string]http.HandlerFunc{
		"/api/local/fs/ls": fl.Ls, "/api/local/fs/walk": fl.Walk, "/api/local/fs/read": fl.Read, "/api/local/fs/open": fl.Open,
		"/api/local/fs/chunk": fl.Chunk, "/api/local/fs/close": fl.Close, "/api/local/fs/mkdir": fl.Mkdir,
	} {
		mux.HandleFunc(p, fl.Guard(h)) // tanpa goroutine pembersih routes(); sweep dipanggil langsung
	}
	return &fsLocalT{t, mux, fl}
}

// do = permintaan dari halaman aplikasi (loopback, Host loopback, X-BD, token); edit mengubahnya dulu.
func (x *fsLocalT) do(method, path string, body []byte, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8780"+path, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("X-BD", "1")
	r.Header.Set("X-BD-Token", "rahasia-uji")
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	x.mux.ServeHTTP(w, r)
	return w
}

func (x *fsLocalT) json(method, path string, body any) map[string]any {
	x.t.Helper()
	b, _ := json.Marshal(body)
	w := x.do(method, path, b, nil)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		x.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return m
}

// from internal/lend/virtcam_test.go

func solid(w, h int, y byte) lend.CamPic {
	d := bytes.Repeat([]byte{128}, lend.Nv12Size(w, h))
	for i := range w * h {
		d[i] = y
	}
	return lend.CamPic{Kind: lend.PicNV12, W: w, H: h, Data: d}
}
