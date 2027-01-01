package host

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDoorURL(t *testing.T) {
	for base, want := range map[string]string{
		"wss://fargrip.com":              "wss://fargrip.com/ws/client",
		"ws://192.168.1.5:8780/":         "ws://192.168.1.5:8780/ws/client",
		"ws://[fd00::5]:8780":            "ws://[fd00::5]:8780/ws/client",
		"https://fargrip.com":            "",
		"wss://fargrip.com/api/x":        "",
		"wss://fargrip.com?x=1":          "",
		"wss://u:p@fargrip.com":          "",
		"wss://fargrip.com#x":            "",
		"file:///C:/Windows/System32/at": "",
		"wss://":                         "",
		"":                               "",
	} {
		got, err := doorURL(base)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v; harusnya %q", base, got, err, want)
		}
	}
}

// doorHub = hub tiruan: percobaan ke-0 sampai stuck-1 tidak pernah dijawab, seperti paket pertama yang hilang.
func doorHub(t *testing.T, stuck int32) (base string, asked *atomic.Int32, closed chan struct{}) {
	t.Helper()
	asked, closed = &atomic.Int32{}, make(chan struct{}, 64)
	var up websocket.Upgrader
	quit := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/client" {
			http.NotFound(w, r)
			return
		}
		if asked.Add(1) <= stuck {
			select {
			case <-r.Context().Done():
			case <-quit:
			}
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			kind, b, err := c.ReadMessage()
			if err != nil {
				closed <- struct{}{}
				return
			}
			c.WriteMessage(kind, b)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(quit) })
	return "ws" + strings.TrimPrefix(srv.URL, "http"), asked, closed
}

func TestOpenDoor(t *testing.T) {
	ctx := context.Background()
	t.Run("yang macet tidak ditunggu", func(t *testing.T) {
		base, asked, _ := doorHub(t, 2)
		start := time.Now()
		c, at, err := openDoor(ctx, &addrBook{}, nil, []string{base})
		if err != nil || at != base {
			t.Fatalf("%q, %v", at, err)
		}
		defer c.Close()
		if took := time.Since(start); took > 3*doorEvery+300*time.Millisecond || asked.Load() != 3 {
			t.Errorf("terbuka sesudah %v dan %d percobaan", took, asked.Load())
		}
		if err := c.WriteMessage(websocket.TextMessage, []byte("halo")); err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, b, err := c.ReadMessage(); err != nil || string(b) != "halo" {
			t.Errorf("sesudah percobaan yang lain dibatalkan: %q, %v", b, err)
		}
	})
	t.Run("hub yang lain lebih dulu", func(t *testing.T) {
		dead, _, _ := doorHub(t, 1000)
		base, _, _ := doorHub(t, 0)
		c, at, err := openDoor(ctx, &addrBook{}, nil, []string{dead, "http://salah", base})
		if err != nil || at != base {
			t.Fatalf("%q, %v; harusnya %q", at, err, base)
		}
		c.Close()
	})
	t.Run("nama yang tidak ditemukan", func(t *testing.T) { // server DNS ikut berganti bersama VPN-nya
		base, _, _ := doorHub(t, 0)
		at := strings.TrimPrefix(base, "ws://")
		_, port, _ := net.SplitHostPort(at)
		name := net.JoinHostPort("hub.invalid", port)
		c, _, err := openDoor(ctx, &addrBook{last: map[string]string{name: at}}, nil, []string{"ws://" + name})
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	})
	t.Run("jendelanya ditutup", func(t *testing.T) {
		dead, _, _ := doorHub(t, 1000)
		ctx, stop := context.WithCancel(ctx)
		time.AfterFunc(100*time.Millisecond, stop)
		start := time.Now()
		if _, _, err := openDoor(ctx, &addrBook{}, nil, []string{dead}); !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
			t.Errorf("sesudah %v: %v", time.Since(start), err)
		}
	})
	t.Run("tanpa hub", func(t *testing.T) {
		if _, _, err := openDoor(ctx, &addrBook{}, nil, []string{"", "fargrip.com"}); !errors.Is(err, errDoorBase) {
			t.Error(err)
		}
	})
}
