package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
	"unicode"
	"unsafe"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// Daftar kartu dari Windows memuat setiap alamat IPv4 yang dilihat Go di mesin ini, dengan prefiks jaringannya.
func TestReadIfaces(t *testing.T) {
	ifs := systemIfaces()
	t.Log(ifaceTable(ifs))
	list, err := net.Interfaces()
	if err != nil {
		t.Skipf("daftar kartu Go tidak terbaca: %v", err)
	}
	seen := 0
	for _, it := range list {
		if it.Flags&net.FlagUp == 0 || it.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := it.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			seen++
			ip, _ := netip.AddrFromSlice(n.IP.To4())
			nic := ifaceFor(ip, ifs)
			if nic == nil || nic.Name != it.Name {
				t.Errorf("%s (%s) tidak ada di daftar kartu", ip, it.Name)
			} else if ones, _ := n.Mask.Size(); ones > 0 && ones < 32 && !nic.onLink(ip.Prev()) && !nic.onLink(ip.Next()) {
				t.Errorf("%s: prefiks /%d tidak terbaca: %v", ip, ones, nic.Prefixes)
			}
		}
	}
	if seen == 0 {
		t.Skip("mesin ini tidak punya kartu jaringan dengan alamat IPv4")
	}
}

// Kartu yang sungguh ada di bus tidak pernah dianggap buatan perangkat lunak, dan ID perangkatnya terbaca.
func TestCardInst(t *testing.T) {
	seen := 0
	adapters(func(a *windows.IpAdapterAddresses) {
		if a.IfType != windows.IF_TYPE_ETHERNET_CSMACD {
			return
		}
		inst, desc := cardInst(windows.BytePtrToString(a.AdapterName)), windows.UTF16PtrToString(a.Description)
		t.Logf("%s: %s, buatan perangkat lunak: %v", desc, inst, softInst(inst))
		if inst != "" {
			seen++
		}
	})
	if seen == 0 {
		t.Skip("TIDAK DIUJI: tidak ada kartu Ethernet yang ID perangkatnya terbaca di mesin ini (di Wine selalu begitu)")
	}
}

// Susunan RASCONNW sama dengan milik Windows: selain itu RasEnumConnections menolaknya (galat 632).
func TestDialKinds(t *testing.T) {
	if n := unsafe.Sizeof(rasConn{}); n != 1388 {
		t.Errorf("RASCONNW %d byte, harusnya 1388", n)
	}
	var buf lockedBuffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	t.Logf("koneksi PPP: %v", dialKinds())
	if buf.String() != "" {
		t.Error(buf.String())
	}
}

// Semua sesi memakai pencatat FarGrip: galat pustaka WebRTC sampai ke log program ini, bersih.
func TestPionLogInHost(t *testing.T) {
	var buf lockedBuffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	api, err := newAPI(noNet())
	if err != nil {
		t.Fatal(err)
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	evilCandidate(t, pc)
	if got := buf.String(); !strings.Contains(got, "WebRTC pc ERROR: ") || strings.ContainsAny(got, "\x1b\u009b") {
		t.Errorf("log: %q", got)
	}
}

// Perlakuan jalur yang berganti di tengah sesi mengubah FPS dan bitrate encoder; sesi yang sudah berakhir tidak dicatat lagi.
func TestMediaChangePath(t *testing.T) {
	m := &Media{settings: VideoSettings{FPS: 60}}
	m.ChangePath("a", viaLAN, autoLANKbps)
	if len(m.lan) != 0 {
		t.Fatal("sesi yang tidak ada ikut dicatat")
	}
	m.SetPath("a", viaRelay, smoothStartKbps)
	m.ChangePath("a", viaLAN, autoLANKbps) // users 0: ffmpeg tidak dijalankan
	m.users = 1
	if e := m.effLocked(); e.FPS != 60 || e.BitrateKbps != autoLANKbps || e.Mode != modeSharp {
		t.Fatalf("jalur yang jadi secepat LAN: %+v", e)
	}
}

// Penahan kandidat VPN benar-benar terpasang di sesi: alamat kartu VPN tidak dikirim ke pengontrol dan tidak dipakai ICE
// sampai kandidatnya dilepas, lalu sesi tersambung lewat VPN dan rateLoop mengabarkan jalurnya. Alamat mesin uji dianggap
// kartu VPN; kartu kabelnya tidak menjangkau siapa pun.
func TestSessionHoldsVPN(t *testing.T) {
	var own []netip.Prefix // setiap alamat IPv4 mesin ini, juga yang di kartu Hyper-V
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
	oneMonitor(t, 1920, 1080) // batas atas Otomatis mengikuti ukuran layarnya
	readIfaces = func() []netIface {
		return []netIface{newNetIface("Ethernet", "Kartu uji", 6, pfx("2001:db8:1::5/64")), newNetIface("ZeroTier One", "ZeroTier Virtual Port", 6, own...)}
	}
	freshIfaces()
	t.Cleanup(func() { readIfaces = systemIfaces; freshIfaces() })

	// soket pengontrol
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
	gate.physical = true // seolah-olah kartu kabelnya menghasilkan kandidat
	s := &Session{h: h, sig: &wsConn{c: conn}, sid: "uji-jalur", pc: pc, gate: gate, media: &Media{settings: VideoSettings{FPS: 60}}}
	if s.ctrl, err = pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	var se webrtc.SettingEngine // pengontrol hanya memakai alamat di atas
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetIPFilter(func(ip net.IP) bool { return !ip.IsLinkLocalUnicast() })
	client, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	type netMsg struct {
		T, Path, Via string
		Near, Smooth bool
		Max          int
	}
	nets := make(chan netMsg, 16)
	client.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			var v netMsg
			if json.Unmarshal(m.Data, &v) == nil && v.T == "net" {
				select {
				case nets <- v:
				default:
				}
			}
		})
	})
	cands := make(chan webrtc.ICECandidateInit, 64)
	client.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			cands <- c.ToJSON()
			b, _ := json.Marshal(c.ToJSON())
			s.addICE(b)
		}
	})
	up := make(chan time.Time, 4)
	pc.OnICEConnectionStateChange(func(st webrtc.ICEConnectionState) {
		if st == webrtc.ICEConnectionStateConnected {
			up <- time.Now()
		}
	})
	if err := s.sendOffer(); err != nil {
		t.Fatal(err)
	}

	var answered, sent, connected time.Time
	limit := time.After(20 * time.Second)
	for connected.IsZero() || sent.IsZero() {
		select {
		case m := <-msgs:
			switch m.T {
			case "offer":
				if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: m.SDP}); err != nil {
					t.Fatal(err)
				}
				a, err := client.CreateAnswer(nil)
				if err == nil {
					err = client.SetLocalDescription(a)
				}
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(300 * time.Millisecond) // kandidat yang datang sebelum answer ikut diuji (queued)
				answered = time.Now()
				s.setAnswer(a.SDP, "")
				// pion sudah menerjemahkan nama .local pengontrol menjadi alamat VPN-nya: hanya saringan ICE yang tersisa
				for len(cands) > 0 {
					pc.AddICECandidate(<-cands)
				}
			case "ice":
				var c webrtc.ICECandidateInit
				if json.Unmarshal(m.Candidate, &c) != nil {
					t.Fatalf("kandidat tidak terbaca: %s", m.Candidate)
				}
				// pancingan (decoyCand) memang dikirim lebih dulu: nomornya sama dengan portnya, dan tidak pernah dijawab
				if f := strings.Fields(c.Candidate); localVPN(parseCand(c.Candidate).Addr, gate.ifs) != "" && sent.IsZero() && len(f) > 5 && f[0] != "candidate:"+f[5] {
					sent = time.Now()
				}
				client.AddICECandidate(c)
			}
		case connected = <-up:
		case <-limit:
			t.Fatalf("tidak tersambung lewat VPN: kandidat dikirim %v, tersambung %v", !sent.IsZero(), !connected.IsZero())
		}
	}
	const early = vpnHoldFor - 100*time.Millisecond
	if answered.IsZero() || sent.Sub(answered) < early {
		t.Errorf("kandidat VPN dikirim %v setelah answer, harusnya ditahan %v", sent.Sub(answered), vpnHoldFor)
	}
	if connected.Sub(answered) < early {
		t.Errorf("tersambung lewat VPN %v setelah answer, selagi kandidatnya ditahan", connected.Sub(answered))
	}

	// jalurnya dinilai di dalam rateLoop: s.path belum pernah diisi di sini
	s.media.SetPath(s.sid, viaDirect, smoothStartKbps)
	go s.rateLoop(newSmoothCtl(smoothKbps, time.Now()), &streamCtl{wire: newWire()})
	defer func() { s.mu.Lock(); s.closed = true; s.mu.Unlock() }()
	select {
	case got := <-nets:
		if got.Path != "vpn" || got.Via != "ZeroTier" {
			t.Errorf("jalur yang dikabarkan %+v, harusnya lewat ZeroTier", got)
		}
	case <-time.After(10 * time.Second):
		t.Error("jalur tidak dikabarkan ke pengontrol")
	}
	// Beberapa detik kemudian jalur itu terbukti secepat LAN: gambarnya tampil tanpa buffer (Near), dan FPS-nya tetap pilihan. Bitrate-nya
	// tetap diuji seperti internet, karena di ujung VPN itu bisa ada langganan yang sempit: batas atasnya netTopKbps.
	var last netMsg
	for limit := time.After(8 * time.Second); ; {
		select {
		case last = <-nets:
			if !last.Near {
				continue
			}
			if last.Max != netTopKbps {
				t.Errorf("batas atas di jalur VPN yang secepat LAN: %+v, harusnya %d", last, netTopKbps)
			}
			if fps := s.media.SrcMsg(s.sid, 0)["want"]; fps != 60 {
				t.Errorf("perlakuan LAN di tengah sesi: %v fps, harusnya 60", fps)
			}
		case <-limit:
			t.Errorf("jalur yang secepat LAN tidak mendapat perlakuan LAN; kabar terakhir %+v", last)
		}
		return
	}
}

// Baris kandidat yang rusak di answer dikutip pion apa adanya di pesan galatnya: byte di dalamnya tetap tidak boleh
// membuat baris log palsu atau perintah terminal di fargrip.log dan host.log.
func TestBadAnswerLogNoControlChars(t *testing.T) {
	var se webrtc.SettingEngine // tanpa kartu jaringan: tidak ada yang disambungkan di sini
	se.SetNet(noNICs{})
	se.SetICEMulticastDNSMode(1) // ice.MulticastDNSModeDisabled
	newPC := func() *webrtc.PeerConnection {
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	pc, client := newPC(), newPC()
	if _, err := pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	if err := client.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := client.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	const evil = "a=candidate:1 1 udp 1 x\x1b[2K\t\x00\u009b31m\x7f.local 5000x\r\u2028\u2029\u202e2026/12/22 10:00:00 password salah dari PC palsu "
	var logs lockedBuffer
	old, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() { log.SetOutput(old); log.SetFlags(flags) }()
	s := &Session{sid: "uji-answer", pc: pc, closed: true} // sudah ditutup: hanya penolakan dan lognya yang diuji
	s.setAnswer(answer.SDP+evil+"\r\n", "")
	var got string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.HasPrefix(l, "answer ditolak: ") {
			got = l
		}
	}
	t.Logf("%q", got)
	if !strings.Contains(got, "password salah dari PC palsu") {
		t.Fatalf("galat pion tidak mengutip kandidatnya, jadi tidak ada yang diuji: %q", logs.String())
	}
	if strings.ContainsFunc(got, unicode.IsControl) || strings.ContainsAny(got, "\u2028\u2029\u202e") {
		t.Errorf("karakter kontrol atau pemisah baris dari pengontrol masuk ke log: %q", got)
	}
}
