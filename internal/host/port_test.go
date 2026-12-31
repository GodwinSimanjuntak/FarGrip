package host

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"fargrip/internal/hub"
)

// Port dasbor yang masih dipegang host SYSTEM ditunggu; yang dipegang program lain tidak, dan penggantinya berurutan.
func TestOpenPort(t *testing.T) {
	hold := func(addr string) net.Listener {
		t.Helper()
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		return ln
	}
	portOf := func(ln net.Listener) int { return ln.Addr().(*net.TCPAddr).Port }
	at := func(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }
	// row memegang satu port yang enam port sesudahnya kosong
	row := func() (net.Listener, int) {
		t.Helper()
		for range 50 {
			ln := hold("127.0.0.1:0")
			free := portOf(ln)+portSpare+1 < 65536
			for i := 1; free && i <= portSpare+1; i++ {
				next, err := net.Listen("tcp", at(portOf(ln)+i))
				if free = err == nil; free {
					next.Close()
				}
			}
			if free {
				return ln, portOf(ln)
			}
			ln.Close()
		}
		t.Skip("tidak ada deretan port kosong")
		return nil, 0
	}
	open := func(port int, ours bool, wait time.Duration) (int, time.Duration) {
		t.Helper()
		from := time.Now()
		ln, err := openPort(at(port), func(p string) bool {
			if p != strconv.Itoa(port) {
				t.Errorf("yang ditanya port %s, bukan %d", p, port)
			}
			return ours
		}, wait)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		return portOf(ln), time.Since(from)
	}

	ln, port := row()
	ln.Close()
	if got, took := open(port, true, time.Minute); got != port || took > 5*time.Second {
		t.Errorf("port kosong: dapat %d sesudah %v", got, took)
	}
	ln, port = row()
	time.AfterFunc(300*time.Millisecond, func() { ln.Close() })
	if got, took := open(port, true, time.Minute); got != port || took < 250*time.Millisecond {
		t.Errorf("dilepas host SYSTEM: dapat %d sesudah %v", got, took)
	}
	_, port = row()
	if got, took := open(port, false, time.Minute); got != port+1 || took > 5*time.Second {
		t.Errorf("dipegang program lain: dapat %d, harusnya %d, sesudah %v", got, port+1, took)
	}
	_, port = row()
	if got, took := open(port, true, 200*time.Millisecond); got != port+1 || took < 200*time.Millisecond {
		t.Errorf("tidak juga dilepas: dapat %d sesudah %v", got, took)
	}
	_, port = row()
	for i := 1; i <= portSpare; i++ {
		hold(at(port + i))
	}
	if got, _ := open(port, false, 0); got >= port && got <= port+portSpare {
		t.Errorf("semua penggantinya terpakai: dapat %d", got)
	}
	if _, err := openPort("bukan alamat", func(string) bool { return true }, time.Minute); err == nil {
		t.Error("alamat yang salah diterima")
	}
}

// Yang ditunggu hanya FarGrip dengan ID PC ini sendiri.
func TestOwnPort(t *testing.T) {
	h := hub.NewHub(nil)
	h.Ident = func() any { return map[string]string{"id": "123456789", "name": "PC"} }
	own := httptest.NewServer(h.Handler())
	defer own.Close()
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	port := func(s *httptest.Server) string { return s.URL[strings.LastIndex(s.URL, ":")+1:] }
	if !ownPort(port(own), "123456789") {
		t.Error("host PC ini sendiri tidak dikenali")
	}
	if ownPort(port(own), "987654321") || ownPort(port(own), "") || ownPort(port(other), "123456789") {
		t.Error("program lain dikira host PC ini")
	}
	own.Close()
	if ownPort(port(own), "123456789") {
		t.Error("port yang tidak menjawab dikira host PC ini")
	}
}
