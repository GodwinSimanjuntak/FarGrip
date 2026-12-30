package host

import (
	"context"
	"log"
	"time"

	"fargrip/internal/desktop"
	"fargrip/internal/proto"

	"github.com/gorilla/websocket"
)

// dialHub membuka koneksi ke hub. Jalan yang berganti di tengahnya membatalkannya: percobaan itu masih lewat jalan yang lama, dan baru
// menyerah sesudah 10 detik.
func dialHub(u string, route func() string) (*websocket.Conn, error) {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	go func() {
		for way := route(); ctx.Err() == nil; time.Sleep(proto.HubLook) {
			if route() != way {
				stop()
			}
		}
	}()
	c, _, err := (&websocket.Dialer{Proxy: desktop.ProxyFor}).DialContext(ctx, u, nil)
	return c, err
}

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
