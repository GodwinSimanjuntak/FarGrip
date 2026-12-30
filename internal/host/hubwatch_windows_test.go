package host

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/media"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/webrtc/v4"
)

// Jaringan pengontrol atau PC ini berganti di tengah sesi: paket pengontrolnya tidak sampai lagi, sementara gambarnya bisa masih datang di
// sana. PC ini mengabarkannya lewat sesi itu, dan memastikan koneksinya ke hub masih hidup, karena pengontrolnya akan menyambung ulang
// lewat sana. Di sini koneksi hub-nya ikut mati tanpa kabar: PC ini mendaftar lagi dalam beberapa detik, dulu sesudah 75 detik.
func TestSessionNotHeard(t *testing.T) {
	var regs atomic.Int32
	msgs := make(chan proto.Msg, 256)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			if m.T == "register" {
				regs.Add(1)
				c.WriteJSON(proto.Msg{T: "registered", ID: testkit.HostIDForTest})
			} else {
				msgs <- m
			}
		}
	}))
	t.Cleanup(hub.Close)
	line := newCable(t, strings.TrimPrefix(hub.URL, "http://"))
	testkit.StayDir(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: testkit.PwOnce, Key: strings.Repeat("k", 32), Hub: line.url()})
	h := cfgHost(t, "app")
	h.hubDoubt = make(chan struct{}, 1)
	far, wan := farNet(t, h)
	var cut atomic.Bool
	wan.AddChunkFilter(func(c vnet.Chunk) bool {
		return !cut.Load() || !strings.HasPrefix(c.SourceAddr().String(), "10.0.0.2:")
	})
	runHubLoopFor(t, h)
	testkit.WaitFor(t, "terdaftar di hub", func() bool { return regs.Load() == 1 && h.HubWS.Load() != nil })

	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "uji")
	if err != nil {
		t.Fatal(err)
	}
	m := &media.Media{EncoderName: "libx264", Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Video: track, Chosen: media.StartVideo(), Fails: 9}
	if err := h.newSession(h.HubWS.Load(), m, nil, "sesi-uji", "UJI", "", nil, false, nil, proto.NewSessCred("pw", "")); err != nil {
		t.Fatal(err)
	}
	s := sessionOf(h, "sesi-uji")
	t.Cleanup(func() { s.Close("tes selesai", false) })
	peer, err := far.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	deaf := make(chan bool, 16)
	var wall atomic.Bool
	peer.OnDataChannel(func(d *webrtc.DataChannel) {
		d.OnMessage(func(msg webrtc.DataChannelMessage) {
			var v struct {
				T    string
				On   bool
				I, N int
			}
			if json.Unmarshal(msg.Data, &v); v.T == "deaf" {
				deaf <- v.On
			} else if v.T == "wall" && v.I == v.N-1 {
				wall.Store(true)
			}
		})
	})
	peer.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			b, _ := json.Marshal(c.ToJSON())
			s.addICE(b)
		}
	})
	go func() {
		for m := range msgs {
			switch m.T {
			case "offer":
				peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: m.SDP})
				a, err := peer.CreateAnswer(nil)
				if err == nil {
					err = peer.SetLocalDescription(a)
				}
				if err != nil {
					t.Error(err)
				}
				s.setAnswer(a.SDP, "")
			case "ice":
				var c webrtc.ICECandidateInit
				json.Unmarshal(m.Candidate, &c)
				peer.AddICECandidate(c)
			}
		}
	}()
	testkit.WaitFor(t, "sesinya tersambung", func() bool { return s.Up.Once.Load() && s.Ctrl.ReadyState() == webrtc.DataChannelStateOpen })
	if len(hostWallThumb()) > 0 { // gambar latar yang belum selesai terkirim menahan pesan berikutnya selama jawabannya tidak datang
		testkit.WaitFor(t, "gambar latarnya terkirim", wall.Load)
	}
	time.Sleep(time.Second)
	for len(deaf) > 0 { // saat tersambung: terdengar
		if <-deaf {
			t.Error("dikabarkan tidak terdengar padahal baru tersambung")
		}
	}

	start := time.Now()
	cut.Store(true)
	line.cut()
	select {
	case on := <-deaf:
		if after := time.Since(start); !on || after > 6*time.Second {
			t.Errorf("kabar %v sesudah %v", on, after)
		}
	case <-time.After(10 * time.Second):
		t.Error("pengontrolnya tidak dikabari bahwa ia tidak terdengar")
	}
	testkit.WaitFor(t, "mendaftar lagi ke hub", func() bool { return regs.Load() == 2 })
	if after := time.Since(start); after > 10*time.Second {
		t.Errorf("baru mendaftar lagi sesudah %v", after)
	}
	cut.Store(false)
	select {
	case on := <-deaf:
		if on {
			t.Error("jalurnya sudah kembali, tetapi dikabarkan masih tidak terdengar")
		}
	case <-time.After(10 * time.Second):
		t.Error("tidak dikabari bahwa ia terdengar lagi")
	}
}
