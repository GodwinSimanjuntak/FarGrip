package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/webrtc/v4"
)

// Jaringan pengontrol atau PC ini berganti di tengah sesi: paket pengontrolnya tidak sampai lagi, sementara gambarnya bisa masih datang di
// sana. PC ini mengabarkannya lewat sesi itu, dan memastikan koneksinya ke hub masih hidup, karena pengontrolnya akan menyambung ulang
// lewat sana. Di sini koneksi hub-nya ikut mati tanpa kabar: PC ini mendaftar lagi dalam beberapa detik, dulu sesudah 75 detik.
func TestSessionNotHeard(t *testing.T) {
	var regs atomic.Int32
	msgs := make(chan Msg, 256)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			if m.T == "register" {
				regs.Add(1)
				c.WriteJSON(Msg{T: "registered", ID: testHostID})
			} else {
				msgs <- m
			}
		}
	}))
	t.Cleanup(hub.Close)
	line := newCable(t, strings.TrimPrefix(hub.URL, "http://"))
	stayDir(t)
	(&Config{ID: testHostID, Password: pwOnce, Key: strings.Repeat("k", 32), Hub: line.url()}).save()
	h := cfgHost(t, "app")
	h.hubDoubt = make(chan struct{}, 1)
	far, wan := farNet(t, h)
	var cut atomic.Bool
	wan.AddChunkFilter(func(c vnet.Chunk) bool {
		return !cut.Load() || !strings.HasPrefix(c.SourceAddr().String(), "10.0.0.2:")
	})
	runHubLoopFor(t, h)
	waitFor(t, "terdaftar di hub", func() bool { return regs.Load() == 1 && h.hubWS.Load() != nil })

	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "uji")
	if err != nil {
		t.Fatal(err)
	}
	m := &Media{encoder: "libx264", ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Video: track, settings: startVideo(), fails: 9}
	if err := h.newSession(h.hubWS.Load(), m, nil, "sesi-uji", "UJI", "", nil, false, nil, newSessCred("pw", "")); err != nil {
		t.Fatal(err)
	}
	s := h.session("sesi-uji")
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
	waitFor(t, "sesinya tersambung", func() bool { return s.up.once.Load() && s.ctrl.ReadyState() == webrtc.DataChannelStateOpen })
	if len(hostWallThumb()) > 0 { // gambar latar yang belum selesai terkirim menahan pesan berikutnya selama jawabannya tidak datang
		waitFor(t, "gambar latarnya terkirim", wall.Load)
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
	waitFor(t, "mendaftar lagi ke hub", func() bool { return regs.Load() == 2 })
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
