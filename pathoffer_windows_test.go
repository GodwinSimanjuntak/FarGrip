package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

// Kandidat PC ini menunggu offer, bukan soket hub: soketnya dikunci sampai pion selesai mengumpulkan kandidat, lalu pesan
// pertamanya harus offer. Tanpa penahan, pion berhenti di kandidat pertama karena menunggu soket itu. Alamat mesin uji
// dianggap kartu kabel, supaya kandidatnya tidak ditahan penahan VPN.
func TestSessionOfferFirst(t *testing.T) {
	var own []netip.Prefix
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			ip, _ := netip.AddrFromSlice(n.IP.To4())
			own = append(own, netip.PrefixFrom(ip, 32))
		}
	}
	if len(own) == 0 {
		t.Skip("mesin ini tidak punya alamat IPv4 selain loopback")
	}
	readIfaces = func() []netIface { return []netIface{newNetIface("Ethernet", "Kartu uji", 6, own...)} }
	freshIfaces()
	t.Cleanup(func() { readIfaces = systemIfaces; freshIfaces() })

	msgs := make(chan Msg, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var m Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			msgs <- m
		}
	}))
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	api, err := newAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{cfg: &Config{}, api: api, sessions: map[string]*Session{}}
	pc, gate, err := h.sessionPC(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s := &Session{h: h, sig: &wsConn{c: conn}, sid: "uji-urutan", pc: pc, gate: gate}
	defer func() { s.mu.Lock(); s.closed = true; s.mu.Unlock() }() // batas 30 detik di sendOffer masih berjalan setelah tes selesai
	if s.ctrl, err = pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}

	gathered := webrtc.GatheringCompletePromise(pc)
	s.sig.mu.Lock()
	sent := make(chan error, 1)
	go func() { sent <- s.sendOffer() }()
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Error("kandidat menunggu soket hub, bukan offer")
	}
	s.sig.mu.Unlock()
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"offer", "ice"} {
		select {
		case m := <-msgs:
			if m.T != want {
				t.Fatalf("pesan ke-%d %q, harusnya %q", i+1, m.T, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("pesan ke-%d (%s) tidak datang", i+1, want)
		}
	}
}
