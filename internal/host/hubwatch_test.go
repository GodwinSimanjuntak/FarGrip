package host

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/proto"

	"github.com/gorilla/websocket"
)

// cable = kabel TCP ke addr yang bisa mati tanpa kabar: sesudah cut, koneksi yang sudah ada tidak meneruskan apa pun dan tidak ditutup,
// seperti koneksi yang tertinggal di VPN yang baru dimatikan. Koneksi yang baru tetap jalan.
type cable struct {
	ln   net.Listener
	mu   sync.Mutex
	dead []*atomic.Bool
	n    atomic.Int64 // koneksi yang pernah dibuka
}

func newCable(t *testing.T, addr string) *cable {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &cable{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", addr)
			if err != nil {
				in.Close()
				continue
			}
			t.Cleanup(func() { in.Close(); out.Close() })
			off := &atomic.Bool{}
			c.mu.Lock()
			c.dead = append(c.dead, off)
			c.mu.Unlock()
			c.n.Add(1)
			for _, d := range [][2]net.Conn{{in, out}, {out, in}} {
				go func() {
					buf := make([]byte, 32<<10)
					for {
						n, err := d[0].Read(buf)
						if off.Load() {
							if err != nil && err != io.EOF {
								return
							}
							time.Sleep(10 * time.Millisecond)
							continue
						}
						if n > 0 {
							d[1].Write(buf[:n])
						}
						if err != nil {
							d[1].Close()
							return
						}
					}
				}()
			}
		}
	}()
	return c
}

func (c *cable) url() string { return "http://" + c.ln.Addr().String() }

func (c *cable) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range c.dead {
		d.Store(true)
	}
}

// echoHub = hub yang hanya menjawab ping.
func echoHub(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// Koneksi ke hub yang mati tanpa kabar, mis. karena VPN PC ini berganti, langsung ketahuan: begitu jalannya berganti, begitu jalur sebuah
// sesi terputus, atau paling lambat di pertanyaan berkalanya. Yang masih hidup dibiarkan walau jalannya berganti.
func TestHubWatch(t *testing.T) {
	look, reply, slow, ask, soon := proto.HubLook, proto.HubReply, proto.HubSlow, proto.HubAsk, proto.HubSoon
	defer func() {
		proto.HubLook, proto.HubReply, proto.HubSlow, proto.HubAsk, proto.HubSoon = look, reply, slow, ask, soon
	}()
	proto.HubLook, proto.HubReply, proto.HubSlow, proto.HubAsk, proto.HubSoon = 20*time.Millisecond, 250*time.Millisecond, 250*time.Millisecond, time.Second, 250*time.Millisecond
	for _, x := range []struct {
		name         string
		cut          bool
		route, doubt bool
		dead         bool
		within       time.Duration
		busy         bool // ada sesi yang jalan: dilihat lebih sering, dan jawabannya ditunggu lebih pendek
	}{
		{"jalannya berganti, koneksinya mati", true, true, false, true, 700 * time.Millisecond, false},
		{"jalur sesinya terputus, koneksinya mati", true, false, true, true, 700 * time.Millisecond, false},
		{"tidak ada tanda, koneksinya mati", true, false, false, true, 2 * time.Second, false},
		{"jalannya berganti, koneksinya masih jalan", false, true, false, false, 1500 * time.Millisecond, false},
		{"jalur sesinya terputus, koneksinya masih jalan", false, false, true, false, 1500 * time.Millisecond, false},
		{"ada sesi, jalannya berganti, koneksinya mati", true, true, false, true, 700 * time.Millisecond, true},
		{"ada sesi, koneksinya masih jalan", false, true, false, false, 1500 * time.Millisecond, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			proto.HubReply = 250 * time.Millisecond
			if x.busy {
				proto.HubReply = 20 * time.Second // yang dipakai HubSoon
			}
			line := newCable(t, echoHub(t))
			c, _, err := websocket.DefaultDialer.Dial(strings.Replace(line.url(), "http", "ws", 1), nil)
			if err != nil {
				t.Fatal(err)
			}
			ws := proto.NewWS(c)
			go func() { // jawaban ping hanya sampai selagi koneksinya dibaca
				for {
					if _, _, err := c.ReadMessage(); err != nil {
						return
					}
				}
			}()
			var way atomic.Value
			way.Store("192.168.1.5")
			doubt, dead := make(chan struct{}, 1), make(chan time.Time, 1)
			ended := make(chan struct{})
			go func() {
				ws.Watch(func() string { return way.Load().(string) }, func() bool { return x.busy }, doubt, func() { dead <- time.Now() })
				close(ended)
			}()
			time.Sleep(100 * time.Millisecond)
			if x.cut {
				line.cut()
			}
			start := time.Now()
			if x.route {
				way.Store("10.5.0.2")
			}
			if x.doubt {
				doubt <- struct{}{}
			}
			select {
			case at := <-dead:
				if !x.dead {
					t.Fatalf("dianggap mati sesudah %v", at.Sub(start))
				}
			case <-time.After(x.within):
				if x.dead {
					t.Fatalf("belum ketahuan sesudah %v", x.within)
				}
			}
			ws.Close()
			select {
			case <-ended:
			case <-time.After(time.Second):
				t.Error("penjaganya masih jalan sesudah koneksinya ditutup")
			}
			if len(dead) > 0 {
				t.Error("yang ditutup di sini dianggap mati")
			}
		})
	}
}

func TestRouteTo(t *testing.T) {
	if got := routeTo("127.0.0.1:9"); got != "127.0.0.1" {
		t.Errorf("jalan ke PC ini sendiri: %q", got)
	}
	if got := routeTo("bukan alamat"); got != "" {
		t.Errorf("alamat yang salah: %q", got)
	}
}
