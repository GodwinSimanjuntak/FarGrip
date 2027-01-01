package proto

import (
	"sync"
	"sync/atomic"
	"time"

	"fargrip/internal/common"

	"github.com/gorilla/websocket"
)

type WsConn struct {
	C     *websocket.Conn
	Mu    sync.Mutex
	Gone  atomic.Bool  // sudah ditutup di sini
	pongs atomic.Int64 // jawaban ping yang sudah datang (hubwatch.go)
}

func NewWS(c *websocket.Conn) *WsConn {
	w := &WsConn{C: c}
	c.SetReadLimit(1 << 20)
	c.SetReadDeadline(time.Now().Add(75 * time.Second))
	c.SetPongHandler(func(string) error {
		w.pongs.Add(1)
		return c.SetReadDeadline(time.Now().Add(75 * time.Second))
	})
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for range t.C {
			w.Mu.Lock()
			err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
			w.Mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return w
}

func (w *WsConn) Send(m any) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.C.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return w.C.WriteJSON(m)
}

func (w *WsConn) Close() { w.Gone.Store(true); w.C.Close() }

var (
	HubAsk   = 20 * time.Second       // VPN bisa pindah lokasi tanpa mengganti alamat PC ini, jadi jalannya tampak sama
	HubReply = 2 * time.Second        // hub yang hidup menjawab ping dalam waktu ini ...
	HubSlow  = 10 * time.Second       // ... tetapi yang ditanya tanpa alasan khusus boleh lambat: koneksinya bisa sedang penuh oleh gambar
	HubLook  = 500 * time.Millisecond // seberapa sering jalannya dilihat
	HubBusy  = 5                      // selama ada sesi yang jalan: sekian kali lebih sering, dan jawabannya ditunggu sependek HubSoon
	HubSoon  = 700 * time.Millisecond
)

// answers: hub menjawab ping dalam d. Yang ditutup di sini tidak dihitung mati.
func (w *WsConn) answers(d time.Duration) bool {
	n, end := w.pongs.Load(), time.Now().Add(d)
	w.Mu.Lock()
	err := w.C.WriteControl(websocket.PingMessage, nil, end)
	w.Mu.Unlock()
	for err == nil && time.Now().Before(end) {
		if w.pongs.Load() != n || w.Gone.Load() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return w.Gone.Load()
}

// Watch menjaga koneksi w sampai ditutup. route = jalannya sekarang; busy = ada sesi yang gambarnya berhenti sampai PC ini terdaftar lagi;
// doubt = ada alasan lain untuk ragu; dead dipanggil sekali bila koneksinya ternyata mati.
func (w *WsConn) Watch(route func() string, busy func() bool, doubt <-chan struct{}, dead func()) {
	defer common.Guard("koneksi hub")
	t := time.NewTicker(HubLook / time.Duration(HubBusy))
	defer t.Stop()
	way, asked := route(), time.Now()
	for n := 1; !w.Gone.Load(); n++ {
		wait, hot := HubReply, busy != nil && busy()
		if hot {
			wait = min(wait, HubSoon)
		}
		select {
		case <-doubt:
		case <-t.C:
			if !hot && n%HubBusy != 0 {
				continue
			}
			if now := route(); now != way {
				way = now
			} else if wait = HubSlow; time.Since(asked) < HubAsk {
				continue
			}
		}
		if asked = time.Now(); !w.answers(wait) {
			dead()
			return
		}
	}
}
