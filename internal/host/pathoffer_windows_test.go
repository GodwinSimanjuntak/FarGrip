package host

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/network"
	"fargrip/internal/proto"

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
	network.ReadIfaces = func() []network.NetIface {
		return []network.NetIface{network.NewNetIface("Ethernet", "Kartu uji", 6, own...)}
	}
	network.FreshIfaces()
	t.Cleanup(func() { network.ReadIfaces = network.SystemIfaces; network.FreshIfaces() })

	msgs := make(chan proto.Msg, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var m proto.Msg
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
	api, err := NewAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{Cfg: &config.Config{}, Api: api, Sessions: map[string]*Session{}}
	pc, gate, err := h.sessionPC(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s := &Session{H: h, Sig: &proto.WsConn{C: conn}, Sid: "uji-urutan", Pc: pc, gate: gate}
	defer func() { s.mu.Lock(); s.closed = true; s.mu.Unlock() }() // batas 30 detik di sendOffer masih berjalan setelah tes selesai
	if s.Ctrl, err = pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}

	gathered := webrtc.GatheringCompletePromise(pc)
	s.Sig.Mu.Lock()
	sent := make(chan error, 1)
	go func() { sent <- s.sendOffer() }()
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Error("kandidat menunggu soket hub, bukan offer")
	}
	s.Sig.Mu.Unlock()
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
