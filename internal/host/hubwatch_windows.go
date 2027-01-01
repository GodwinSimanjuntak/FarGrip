package host

import (
	"context"
	"log"
	"net"
	"time"

	"fargrip/internal/desktop"
	"fargrip/internal/proto"

	"github.com/gorilla/websocket"
)

// dialHub membuka koneksi ke hub. Jalan yang berganti di tengahnya membatalkannya: percobaan itu masih lewat jalan yang lama, dan baru
// menyerah sesudah 10 detik. hurry = ada sesi yang gambarnya berhenti selama ini: beberapa percobaan bertumpuk (hubTries).
func (h *Host) dialHub(u string, route func() string, hurry bool) (*websocket.Conn, error) {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	look, tries := proto.HubLook, hubTries[:1]
	if hurry {
		look, tries = hubAgain, hubTries
	}
	go func() {
		for way := route(); ctx.Err() == nil; time.Sleep(look) {
			if route() != way {
				stop()
			}
		}
	}()
	return race(ctx, tries, func(ctx context.Context, n int) (*websocket.Conn, error) {
		d := &websocket.Dialer{Proxy: desktop.ProxyFor, NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return h.hubAddrs.dial(ctx, network, addr, hurry && n%2 == 0) // bergantian: server hub-nya bisa juga baru pindah alamat
		}}
		c, _, err := d.DialContext(ctx, u, nil)
		return c, err
	}, func(c *websocket.Conn) { c.Close() })
}

// OpenDoor: soket pengontrol ke hub untuk jendela sesi di PC ini (hubdoor.go).
func (h *Host) OpenDoor(ctx context.Context, bases []string) (*websocket.Conn, string, error) {
	return openDoor(ctx, &h.hubAddrs, desktop.ProxyFor, bases)
}

// hurry: koneksi ke hub putus sejak lost, dan gambar sebuah sesi berhenti sampai PC ini terdaftar lagi.
func (h *Host) hurry(lost time.Time) bool { return time.Since(lost) < hubLost && h.SessionCount() > 0 }

// hubDead: koneksi ws ke hub publik ternyata mati.
func (h *Host) hubDead(ws *proto.WsConn) {
	if h.HubWS.Load() == ws {
		log.Printf("hub tidak menjawab lagi lewat koneksi yang lama, mungkin jaringan PC ini berganti: mendaftar lagi")
		h.hubReconnect()
	}
}

// doubtHub: jalur sebuah sesi terputus. Koneksi ke hub mungkin ikut mati, dan pengontrolnya akan menyambung ulang lewat sana.
func (h *Host) doubtHub() {
	select {
	case h.hubDoubt <- struct{}{}:
	default:
	}
}
