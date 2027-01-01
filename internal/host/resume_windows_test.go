package host

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/media"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

// resumeRig = PC ini dengan satu sesi yang jalan, hub tiruan, dan pengontrol sungguhan di jaringan buatan. Semua pesan lewat hub.
type resumeRig struct {
	h     *Host
	s     *Session
	peer  *webrtc.PeerConnection
	offer chan proto.Msg
	mu    sync.Mutex
	hub   *websocket.Conn
	sid   string // nomor sambungan yang sekarang dijawab pengontrolnya
	ke    []byte
	got   []string // pesan yang sampai di kanal ctrl pengontrolnya
	ctrl  *webrtc.DataChannel
}

func newResumeRig(t *testing.T) *resumeRig {
	t.Helper()
	r := &resumeRig{offer: make(chan proto.Msg, 8), sid: "sesi-uji", ke: []byte("ke-uji")}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, q, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var m proto.Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			switch m.T {
			case "register":
				r.mu.Lock()
				r.hub = c
				r.mu.Unlock()
				r.say(proto.Msg{T: "registered", ID: testkit.HostIDForTest})
			case "offer":
				r.offer <- m
			case "ice":
				var c webrtc.ICECandidateInit
				json.Unmarshal(m.Candidate, &c)
				r.peer.AddICECandidate(c)
			}
		}
	}))
	t.Cleanup(hub.Close)
	testkit.StayDir(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: testkit.PwOnce, Key: strings.Repeat("k", 32), Hub: hub.URL})
	r.h = cfgHost(t, "app")
	far, _ := farNet(t, r.h)
	runHubLoopFor(t, r.h)
	testkit.WaitFor(t, "terdaftar di hub", func() bool { return r.h.HubWS.Load() != nil })

	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "uji")
	if err != nil {
		t.Fatal(err)
	}
	if r.peer, err = far.NewPeerConnection(webrtc.Configuration{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.peer.Close() })
	r.peer.OnDataChannel(func(d *webrtc.DataChannel) {
		if d.Label() != "ctrl" {
			return
		}
		r.mu.Lock()
		r.ctrl = d
		r.mu.Unlock()
		d.OnMessage(func(m webrtc.DataChannelMessage) {
			r.mu.Lock()
			r.got = append(r.got, string(m.Data))
			r.mu.Unlock()
		})
	})
	r.peer.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			b, _ := json.Marshal(c.ToJSON())
			r.mu.Lock()
			sid := r.sid
			r.mu.Unlock()
			r.say(proto.Msg{T: "ice", SID: sid, Candidate: b})
		}
	})
	m := &media.Media{EncoderName: "libx264", Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Video: track, Chosen: media.StartVideo(), Fails: 9}
	if err := r.h.newSession(r.h.HubWS.Load(), m, nil, "sesi-uji", "UJI", "", r.ke, false, nil, proto.NewSessCred("pw", "")); err != nil {
		t.Fatal(err)
	}
	r.s = sessionOf(r.h, "sesi-uji")
	t.Cleanup(func() { r.s.Close("tes selesai", false) })
	return r
}

// say mengirim m dari hub ke PC ini.
func (r *resumeRig) say(m proto.Msg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hub.WriteJSON(m)
}

var sdpLine = func(name, sdp string) string { return regexp.MustCompile(`(?m)^a=` + name + `:.+$`).FindString(sdp) }

// answer menjawab offer berikutnya, yang harus datang untuk sambungan r.sid dengan bukti kunci r.ke.
func (r *resumeRig) answer(t *testing.T) (offer string) {
	t.Helper()
	var m proto.Msg
	select {
	case m = <-r.offer:
	case <-time.After(10 * time.Second):
		t.Fatal("tidak ada offer")
	}
	if m.SID != r.sid || !proto.SdpMACOK(r.ke, "offer", m.SDP, m.Mac) {
		t.Fatalf("offer untuk sambungan %q, harusnya %q; buktinya cocok: %v", m.SID, r.sid, proto.SdpMACOK(r.ke, "offer", m.SDP, m.Mac))
	}
	if err := r.peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: m.SDP}); err != nil {
		t.Fatal(err)
	}
	a, err := r.peer.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	r.say(proto.Msg{T: "answer", SID: r.sid, SDP: a.SDP, Mac: proto.SdpMAC(r.ke, "answer", a.SDP)})
	if err := r.peer.SetLocalDescription(a); err != nil {
		t.Fatal(err)
	}
	return m.SDP
}

// ask = pengontrolnya mengetuk lagi, lolos verifikasi, dan meminta sesinya diteruskan.
func (r *resumeRig) ask(n int) {
	r.mu.Lock()
	r.sid, r.ke = fmt.Sprintf("sambungan-%d", n), []byte(fmt.Sprintf("ke-%d", n))
	r.mu.Unlock()
	cred := proto.NewSessCred("pw", "")
	cred.Back = "sesi-uji"
	r.h.afterAuth(r.h.HubWS.Load(), proto.Msg{T: "connect", SID: r.sid, Mode: "pw", Cred: cred, Resume: true}, r.ke)
}

// Jaringan salah satu ujungnya berganti: pengontrolnya mengetuk lagi, dan yang diganti hanya sambungan hub dan jalurnya. Sesinya, kanalnya, dan
// kunci enkripsinya tetap. Kabar hub tentang sambungan yang lama tidak menyentuhnya, dan pengontrol yang lepas dari hub selagi jalur barunya
// dicari masih boleh mencoba lagi.
func TestSessionResumed(t *testing.T) {
	r := newResumeRig(t)
	first := r.answer(t)
	up := func(what string) {
		t.Helper()
		testkit.WaitFor(t, what, func() bool {
			return r.s.Pc.ConnectionState() == webrtc.PeerConnectionStateConnected && r.s.Up.Once.Load()
		})
	}
	up("sesinya tersambung")
	testkit.WaitFor(t, "kanal ctrl terbuka", func() bool { return r.s.Ctrl.ReadyState() == webrtc.DataChannelStateOpen })
	// sampai = pesan lewat kanal yang sama, dua arah
	works := func(what string) {
		t.Helper()
		r.s.send(map[string]any{"t": "uji", "kata": what})
		testkit.WaitFor(t, "pesan PC ini sampai: "+what, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, g := range r.got {
				if strings.Contains(g, what) {
					return true
				}
			}
			return false
		})
		r.mu.Lock()
		c := r.ctrl
		n := len(r.got)
		r.mu.Unlock()
		c.SendText(`{"t":"jam","c":1}`)
		testkit.WaitFor(t, "pertanyaan pengontrolnya dijawab: "+what, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, g := range r.got[n:] {
				if strings.Contains(g, `"jam"`) {
					return true
				}
			}
			return false
		})
	}
	works("sebelum")

	for n := 1; n <= 2; n++ {
		r.ask(n)
		sdp := r.answer(t)
		if sdpLine("fingerprint", sdp) != sdpLine("fingerprint", first) || sdpLine("ice-ufrag", sdp) == sdpLine("ice-ufrag", first) {
			t.Errorf("pergantian %d: %s, %s; yang pertama %s, %s", n, sdpLine("fingerprint", sdp), sdpLine("ice-ufrag", sdp), sdpLine("fingerprint", first), sdpLine("ice-ufrag", first))
		}
		r.say(proto.Msg{T: "bye", SID: "sesi-uji", Reason: "client-lost"}) // hub baru sekarang tahu sambungan yang lama putus
		r.say(proto.Msg{T: "bye", SID: "sesi-uji"})
		up(fmt.Sprintf("diteruskan, kali ke-%d", n))
		works(fmt.Sprintf("sesudah-%d", n))
		if sessionOf(r.h, "sesi-uji") != r.s || r.h.SessionCount() != 1 || r.s.gone.Load() {
			t.Fatalf("pergantian %d: sesinya bukan yang sama, atau ada %d sesi", n, r.h.SessionCount())
		}
		if sid := r.h.Ends().Proved("cA", proto.BackMAC(r.ke, "cA")); sid != "sesi-uji" {
			t.Errorf("pergantian %d: kunci barunya membuktikan %q", n, sid)
		}
	}

	r.ask(3) // tidak dijawab: jaringan pengontrolnya berganti lagi, dan hub mengabarkan ia lepas
	<-r.offer
	r.say(proto.Msg{T: "bye", SID: r.sid, Reason: "client-lost"})
	time.Sleep(300 * time.Millisecond)
	if r.s.gone.Load() {
		t.Fatal("sesinya ditutup selagi pengontrolnya masih bisa kembali")
	}
	r.ask(4)
	r.answer(t)
	up("diteruskan sesudah percobaan yang tidak dijawab")
	works("terakhir")
	r.say(proto.Msg{T: "bye", SID: r.sid}) // pamit lewat sambungan yang sekarang
	testkit.WaitFor(t, "sesinya selesai", r.s.gone.Load)
}

// Yang tidak bisa diteruskan: buka sesi baru seperti biasa, tanpa mengubah sesi yang ada.
func TestSessionNotResumed(t *testing.T) {
	r := newResumeRig(t)
	ask := func(back, mode string) bool {
		cred := proto.NewSessCred(mode, "")
		cred.Back = back
		return r.h.resume(r.h.HubWS.Load(), proto.Msg{SID: "sambungan-x", Cred: cred}, []byte("ke-x"))
	}
	if ask("sesi-uji", "pw") {
		t.Error("sesi yang belum pernah tersambung diteruskan")
	}
	r.answer(t)
	testkit.WaitFor(t, "sesinya tersambung", r.s.Up.Once.Load)
	if ask("sesi-lain", "pw") {
		t.Error("sesi yang tidak ada diteruskan")
	}
	if ask("sesi-uji", "acct") {
		t.Error("sesi yang dibuka dengan password diteruskan lewat akun")
	}
	if _, sid, ke := r.s.link(); sid != "sesi-uji" || string(ke) != "ke-uji" || r.s.Pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		t.Errorf("penolakannya mengubah sesinya: %q %q %v", sid, ke, r.s.Pc.ConnectionState())
	}
	r.s.Close("tes selesai", false)
	if ask("sesi-uji", "pw") {
		t.Error("sesi yang sudah ditutup diteruskan")
	}
}
