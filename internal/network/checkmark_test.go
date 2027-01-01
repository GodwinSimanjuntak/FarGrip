package network

import (
	"encoding/binary"
	"net"
	"slices"
	"strings"
	"testing"

	"fargrip/internal/testkit"

	"github.com/pion/ice/v4"
	"github.com/pion/stun/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

func check(t *testing.T, pwd string, prio uint32) *stun.Message {
	t.Helper()
	m, err := stun.Build(stun.BindingRequest, stun.TransactionID, stun.NewUsername("sana:sini"), ice.UseCandidate(), ice.AttrControlling(42),
		ice.PriorityAttr(prio), stun.NewShortTermIntegrity(pwd), stun.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Pemeriksaan yang prioritasnya diganti tetap sah bagi pengontrolnya, dan isinya yang lain sama.
func TestRemark(t *testing.T) {
	const pwd = "sandi-ice-pengontrol-22"
	was := check(t, pwd, 1862270975)
	raw := slices.Clone(was.Raw)
	now := &stun.Message{Raw: remark(was.Raw, 1100, pwd)}
	if err := now.Decode(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(raw, was.Raw) {
		t.Error("pesan aslinya ikut berubah") // pion masih memakainya
	}
	prio, err := now.Get(stun.AttrPriority)
	if err != nil || binary.BigEndian.Uint32(prio) != 1100 {
		t.Errorf("prioritasnya %v (%v)", prio, err)
	}
	if err := stun.NewShortTermIntegrity(pwd).Check(now); err != nil {
		t.Errorf("tanda tangannya: %v", err)
	}
	if err := stun.Fingerprint.Check(now); err != nil {
		t.Errorf("sidik jarinya: %v", err)
	}
	var user stun.Username
	if user.GetFrom(now) != nil || user.String() != "sana:sini" || now.TransactionID != was.TransactionID || !now.Contains(stun.AttrUseCandidate) || !now.Contains(stun.AttrICEControlling) {
		t.Errorf("isinya yang lain berubah: %v", now)
	}
	find, _ := stun.Build(stun.BindingRequest, stun.TransactionID)
	reply, _ := stun.Build(stun.BindingSuccess, stun.TransactionID, ice.PriorityAttr(1), stun.NewShortTermIntegrity(pwd))
	for name, b := range map[string][]byte{"kosong": nil, "RTP": append([]byte{0x80, 96}, make([]byte, 40)...), "pencarian alamat publik": find.Raw, "jawaban": reply.Raw, "terpotong": raw[:30]} {
		if remark(b, 1100, pwd) != nil {
			t.Errorf("%s ikut diganti", name)
		}
	}
}

// markOut mencatat yang benar-benar terkirim.
type markOut struct {
	transport.UDPConn
	sent [][]byte
}

func (c *markOut) WriteTo(b []byte, _ net.Addr) (int, error) {
	c.sent = append(c.sent, slices.Clone(b))
	return len(b), nil
}

func TestCheckMark(t *testing.T) {
	prioOf := func(c webrtc.ICECandidateInit) string { return strings.Fields(c.Candidate)[3] }
	r := newGateRig(testIfaces(), true)
	r.SessionSettings()
	m := r.mark
	ranks := func(g *VpnGate) string {
		return strings.Join([]string{prioOf(g.mark.rank("host", "", candOf("host", "192.168.1.5"))), prioOf(g.mark.rank("srflx", "", candOf("srflx", "36.86.1.5"))),
			prioOf(g.mark.rank("host", "Tailscale", candOf("host", "100.101.1.2"))), prioOf(g.mark.rank("relay", "", candOf("relay", "203.0.113.5")))}, " ")
	}
	if got := ranks(r.VpnGate); got != "1000 1000 980 950" {
		t.Errorf("jalur pertama: %s", got)
	}
	out := &markOut{}
	sock := marked(marked(out, nil, m, 0), nil, m, markVPN) // soket yang dipakai lagi di jalur baru tidak ditandai dua kali
	if marked(out, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 0), Port: 5353}, m, 0) != out {
		t.Error("soket pencari nama .local ikut dibungkus")
	}
	last := func() (prio uint32) {
		msg := &stun.Message{Raw: out.sent[len(out.sent)-1]}
		if err := msg.Decode(); err != nil {
			t.Fatal(err)
		}
		v, _ := msg.Get(stun.AttrPriority)
		return binary.BigEndian.Uint32(v)
	}
	const pwd = "sandi-ice-pengontrol-22"
	ask := check(t, pwd, 1862270975).Raw
	if sock.WriteTo(ask, nil); last() != 1862270975 {
		t.Error("sebelum sandinya diketahui, pemeriksaannya harus apa adanya")
	}
	r.Answering("v=0\r\na=ice-ufrag:abcd\r\na=ice-pwd:" + pwd + "\r\na=x\r\n")
	if n, err := sock.WriteTo(ask, nil); n != len(ask) || err != nil || last() != 980 {
		t.Errorf("lewat kartu VPN: %d byte, %v, prioritas %d", n, err, last())
	}
	media := append([]byte{0x80, 96}, make([]byte, 60)...)
	if sock.WriteTo(media, nil); !slices.Equal(out.sent[len(out.sent)-1], media) {
		t.Error("gambarnya ikut diubah")
	}
	// jalur baru: semuanya di atas yang sebelumnya, juga yang lewat VPN, dan sandinya menunggu jawaban yang baru
	n := r.Again(testIfaces(), true)
	if got := ranks(n); got != "1100 1100 1080 1050" || n.mark != m || m.pwd.Load() != nil {
		t.Errorf("jalur kedua: %s, sandi %v", got, m.pwd.Load())
	}
	// tanpa tanda (mikrofon dan kamera): hanya kartu VPN yang direndahkan
	var none *checkMark
	none.answer("a=ice-pwd:x")
	if c := candOf("host", "192.168.1.5"); none.rank("host", "", c).Candidate != c.Candidate || prioOf(none.rank("host", "Tailscale", c)) != "100" || marked(out, nil, nil, 0) != out {
		t.Error("tanpa tanda")
	}
	// PC tanpa kartu VPN juga memakai prioritasnya sendiri
	p := newGateRig(testIfaces()[:1], true)
	p.SessionSettings()
	if got := ranks(p.VpnGate); got != "1000 1000 980 950" {
		t.Errorf("PC tanpa VPN: %s", got)
	}
}

// Dua ujung sungguhan: soket sesinya memang yang bertanda, dan sambungannya tetap jadi, juga sesudah jalurnya diperbarui.
func TestCheckMarkSession(t *testing.T) {
	g := NewVPNGate("uji", []NetIface{NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx("127.0.0.1/8"))}, true, nil, nil, func() bool { return false })
	se, _ := g.SessionSettings()
	se.SetIncludeLoopbackCandidate(true)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	var far webrtc.SettingEngine
	far.SetIncludeLoopbackCandidate(true)
	peer, err := webrtc.NewAPI(webrtc.WithSettingEngine(far)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	up := make(chan struct{}, 8)
	peer.OnDataChannel(func(d *webrtc.DataChannel) { d.OnMessage(func(webrtc.DataChannelMessage) { up <- struct{}{} }) })
	ch, err := pc.CreateDataChannel("x", nil)
	if err != nil {
		t.Fatal(err)
	}
	ch.OnOpen(func() { ch.SendText("sampai") })
	seen := make(chan string, 32)
	g.Send = func(c webrtc.ICECandidateInit) { seen <- strings.Fields(c.Candidate)[3]; peer.AddICECandidate(c) }
	g.Add = func(c webrtc.ICECandidateInit) { pc.AddICECandidate(c) }
	peer.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			g.RemoteCand(c.ToJSON())
		}
	})
	if err := StartOffer(pc, g, func(sdp string) {
		if err := peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
			t.Error(err)
			return
		}
		a, err := peer.CreateAnswer(nil)
		if err == nil {
			g.Answering(a.SDP)
			err = pc.SetRemoteDescription(a)
		}
		if err == nil {
			err = peer.SetLocalDescription(a)
		}
		if err != nil {
			t.Error(err)
		}
		g.Answered()
	}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, "datanya sampai", func() bool { return len(up) > 0 })
	if p := <-seen; p != "1000" {
		t.Errorf("kandidatnya ditawarkan dengan prioritas %s", p)
	}
	if g.mark.pwd.Load() == nil {
		t.Error("sandi ICE pengontrol tidak terbaca dari jawabannya")
	}
}
