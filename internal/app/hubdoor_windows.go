package app

// Soket ke hub dan jalan kabel untuk jendela sesi yang jaringannya berganti, lewat jembatan WebView2 (internal/host/hubdoor.go menjelaskan
// kenapa bukan lewat Chromium). Halamannya mengirim hub (buka, dengan daftar alamat hub-nya), hubSend, hubClose, dan way; jawabannya
// bdHub(id, "open" | "message" | "close" | "way", isi). id dibuat halamannya, acak: halaman yang dimuat ulang tidak menerima sisa yang lama.

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/host"
	"fargrip/internal/proto"
)

const (
	maxDoors   = 8       // per jendela. Halamannya memakai satu, sesekali dua
	maxAsk     = 1 << 16 // byte
	routeEvery = 150 * time.Millisecond
)

// hubDoor = satu soket, sejak diminta sampai ditutup.
type hubDoor struct {
	stop context.CancelFunc
	out  chan json.RawMessage
}

// watchRoute mengabari jendela-jendela sesi begitu jalan PC ini ke internet berganti: bdMoved. Halamannya sendiri baru tahu bila koneksinya ke hub
// putus, atau sesudah gambarnya diam, dan VPN yang menutup jalan lama sering tidak memutus apa pun.
func (a *App) watchRoute() {
	defer common.Guard("jalan ke internet")
	way, watched := "", false
	for ; ; time.Sleep(routeEvery) {
		var open []*Win
		a.winsMu.Lock()
		for _, w := range a.wins {
			if w.session {
				open = append(open, w)
			}
		}
		a.winsMu.Unlock()
		if len(open) == 0 {
			watched = false
			time.Sleep(time.Second)
			continue
		}
		now := host.RouteNow()
		if now == way && watched {
			continue
		}
		if watched {
			go func() {
				defer common.Guard("jalan kabel")
				a.wayMoved()
			}()
			for _, w := range open {
				a.evalIn(w, "window.bdMoved&&bdMoved()")
			}
		}
		way, watched = now, true
	}
}

func (w *Win) onDoor(cmd, id, text string, args json.RawMessage) {
	if !w.session || id == "" || len(args) > maxAsk {
		return
	}
	switch cmd {
	case "hub":
		var bases []string
		if json.Unmarshal(args, &bases) == nil {
			w.openDoor(id, bases)
		}
	case "hubSend":
		w.doorMu.Lock()
		d := w.doors[id]
		w.doorMu.Unlock()
		if d == nil || !json.Valid([]byte(text)) {
			return
		}
		select {
		case d.out <- json.RawMessage(text):
		default: // tidak pernah sebanyak itu: soketnya macet
			d.stop()
		}
	case "hubClose":
		w.doorMu.Lock()
		d := w.doors[id]
		w.doorMu.Unlock()
		if d != nil {
			d.stop()
		}
	case "way":
		go func() {
			defer common.Guard("jalan kabel")
			b, _ := json.Marshal(w.a.askWay(args))
			w.tellDoor(id, "way", string(b))
		}()
	}
}

func (w *Win) tellDoor(id, what, data string) {
	i, _ := json.Marshal(id)
	d, _ := json.Marshal(data)
	w.a.evalIn(w, "window.bdHub&&bdHub("+string(i)+",'"+what+"',"+string(d)+")")
}

func (w *Win) openDoor(id string, bases []string) {
	ctx, stop := context.WithCancel(context.Background())
	d := &hubDoor{stop, make(chan json.RawMessage, 256)}
	w.doorMu.Lock()
	full := len(w.doors) >= maxDoors || w.doors[id] != nil
	if !full {
		if w.doors == nil {
			w.doors = map[string]*hubDoor{}
		}
		w.doors[id] = d
	}
	w.doorMu.Unlock()
	if full {
		stop()
		w.tellDoor(id, "close", "")
		return
	}
	gone := w.gone
	go func() { // ditutup bersama jendelanya
		select {
		case <-gone:
			stop()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer common.Guard("pintu ke hub")
		defer func() {
			stop()
			w.doorMu.Lock()
			delete(w.doors, id)
			w.doorMu.Unlock()
			w.tellDoor(id, "close", "")
		}()
		c, base, err := w.a.r.Host.OpenDoor(ctx, bases)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("pintu ke hub untuk jendela sesi tidak terbuka: %v", err)
			}
			return
		}
		ws := proto.NewWS(c)
		defer ws.Close()
		w.tellDoor(id, "open", base)
		go func() {
			defer common.Guard("pintu ke hub")
			defer ws.Close()
			for {
				select {
				case <-ctx.Done():
					return
				case m := <-d.out:
					if ws.Send(m) != nil {
						return
					}
				}
			}
		}()
		for {
			_, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			w.tellDoor(id, "message", string(b))
		}
	}()
}
