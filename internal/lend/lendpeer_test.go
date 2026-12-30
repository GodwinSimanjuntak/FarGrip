package lend

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/testkit"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// lendCaller = pengontrol tiruan dari pion, dengan penawaran dan media seperti halamannya (web/mickam.js).
type lendCaller struct {
	pc   *webrtc.PeerConnection
	dc   *webrtc.DataChannel
	rtp  *webrtc.TrackLocalStaticRTP
	keys atomic.Int32 // keyframe yang diminta PC itu
	open chan struct{}
	gone chan struct{} // kanal suaranya ditutup dari sana
	to   func([]byte)  // pesan ke PC itu lewat kanal ctrl; jawabannya datang ke heard
	id   string
	off  chan string

	mu    sync.Mutex
	order []string
	early []webrtc.ICECandidateInit
}

// callLender = lendCaller yang langsung berhadapan dengan l.
func callLender(t *testing.T, l *Lender, id string, drop *testkit.Lossy) *lendCaller {
	t.Helper()
	c := newLendCaller(t, id, drop)
	peer := &LendPeer{
		Who:  func() string { return "pion" },
		View: func() bool { return false },
		Send: c.heard,
		Dial: func(offer string, w LendWires, answer func(string)) (LendLink, error) {
			return NewLendRTC(webrtc.Configuration{}, nil, "uji", offer, w, answer)
		},
	}
	c.to = func(b []byte) { l.Message(peer, b) }
	return c
}

func newLendCaller(t *testing.T, id string, drop *testkit.Lossy) *lendCaller {
	t.Helper()
	m, ir := &webrtc.MediaEngine{}, &interceptor.Registry{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	ir.Add(drop) // yang pertama: paling dekat ke jaringan, juga untuk kiriman ulang
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	c := &lendCaller{pc: pc, id: id, open: make(chan struct{}), gone: make(chan struct{}), off: make(chan string, 9)}
	no, zero := false, uint16(0)
	if c.dc, err = pc.CreateDataChannel(LendVoiceLabel, &webrtc.DataChannelInit{Ordered: &no, MaxRetransmits: &zero}); err != nil {
		t.Fatal(err)
	}
	c.dc.OnOpen(func() { close(c.open) })
	c.dc.OnClose(func() { close(c.gone) })
	c.rtp, _ = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8}, "kamera", "kamera")
	tx, err := pc.AddTransceiverFromTrack(c.rtp, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			list, _, err := tx.Sender().ReadRTCP()
			if err != nil {
				return
			}
			for _, p := range list {
				if _, ok := p.(*rtcp.PictureLossIndication); ok {
					c.keys.Add(1)
				}
			}
		}
	}()
	pc.OnICECandidate(func(i *webrtc.ICECandidate) {
		if i != nil {
			b, _ := json.Marshal(i.ToJSON())
			c.say(map[string]any{"a": "ice", "c": string(b)})
		}
	})
	return c
}

func (c *lendCaller) say(m map[string]any) {
	m["t"], m["id"] = "mickam", c.id
	b, _ := json.Marshal(m)
	c.to(b)
}

func (c *lendCaller) call(t *testing.T, mic, cam bool) {
	t.Helper()
	offer, err := c.pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	c.say(map[string]any{"a": "on", "mic": mic, "cam": cam, "sdp": offer.SDP})
	if err := c.pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
}

// heard = satu pesan dari PC itu.
func (c *lendCaller) heard(m map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := fmt.Sprint(m["a"])
	c.order = append(c.order, a)
	switch a {
	case "answer":
		c.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m["sdp"].(string)})
		for _, i := range c.early {
			c.pc.AddICECandidate(i)
		}
	case "ice":
		var i webrtc.ICECandidateInit
		json.Unmarshal([]byte(m["c"].(string)), &i)
		if c.pc.RemoteDescription() == nil {
			c.early = append(c.early, i)
			return
		}
		c.pc.AddICECandidate(i)
	case "off":
		c.off <- fmt.Sprint(m["why"])
	}
}

func (c *lendCaller) wait(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case why := <-c.off:
		t.Fatalf("%s: PC itu menjawab off %s", what, why)
	case <-time.After(20 * time.Second):
		t.Fatalf("menunggu: %s (pc %s)", what, c.pc.ConnectionState())
	}
}

// stream mengirim yang dikirim halamannya sampai quit ditutup: 50 potongan suara (nada 440 Hz) dan 30 gambar per detik.
func (c *lendCaller) stream(clip [][]byte, quit chan struct{}, wg *sync.WaitGroup) {
	wg.Go(func() {
		for i, start := 0, time.Now(); ; i++ {
			select {
			case <-quit:
				return
			case <-time.After(time.Until(start.Add(time.Duration(i) * 20 * time.Millisecond))):
			}
			c.dc.Send(voicePacket(uint16(i), i*VoicePkt, tone(440)))
		}
	})
	wg.Go(func() {
		s := testkit.Vp8Send{}
		for i := 0; ; i++ {
			if i == len(clip) || i > 0 && c.keys.Swap(0) > 0 {
				i = 0 // keyframe-nya gambar pertama
			}
			for _, p := range s.Packets(clip[i]) {
				c.rtp.WriteRTP(p)
			}
			select {
			case <-quit:
				return
			case <-time.After(time.Second / 30):
			}
		}
	})
}

// lendCard = kabel tiruan yang mengambil suaranya seperti kartu suara: 10 ms tiap 10 ms.
func lendCard(hear func([]int16)) func(AudioEnd, bool, func([]int16), func(error)) (func(), error) {
	return func(_ AudioEnd, _ bool, pull func([]int16), _ func(error)) (func(), error) {
		quit, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			b := make([]int16, 10*VoiceMs)
			for n, start := 1, time.Now(); ; n++ {
				select {
				case <-quit:
					return
				case <-time.After(time.Until(start.Add(time.Duration(n) * 10 * time.Millisecond))):
				}
				pull(b)
				hear(b)
			}
		}()
		return func() { close(quit); <-done }, nil
	}
}

// Suara dan gambar lewat sambungan WebRTC sungguhan, dengan 5% paket gambar hilang, sampai ke kabel dan kamera tiruan. Sesudah sambungan
// itu diganti yang baru, yang lama ditutup dari sini dan suaranya tetap jalan.
func TestLendRTC(t *testing.T) {
	ff := testkit.FFmpegForTest(t)
	var mu sync.Mutex
	var heard []int16
	cam := &camSpy{}
	l := NewLender(LendGear{
		Ends:    func() ([]AudioEnd, error) { return []AudioEnd{endReal, endCable, endMic}, nil },
		Play:    lendCard(func(s []int16) { mu.Lock(); heard = append(heard, s...); mu.Unlock() }),
		Apart:   func() bool { return true },
		Heard:   func() bool { return false },
		Quiet:   func(string, string) string { return "" },
		CamHere: func() bool { return true },
		CamBusy: func() bool { return false },
		CamHint: func() error { return nil },
		CamOpen: func() (CamSink, error) { return cam, nil },
		Decode: func(sink CamSink, ask func(), failed func(error)) LendDecoder {
			return NewCamDec(ff, sink, nil, ask, failed)
		},
	})
	defer l.Stop(5 * time.Second)
	clip := testkit.Vp8Clip(t, ff, 640, 360, 90, "red", "blue")
	quit := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(quit)
	run := func(c *lendCaller) { c.stream(clip, quit, &wg) }

	drop := &testkit.Lossy{Every: 20}
	a := callLender(t, l, testkit.LendA, drop)
	a.call(t, true, true)
	a.wait(t, "kanal suaranya terbuka", a.open)
	a.mu.Lock()
	if a.order[0] != "answer" {
		t.Errorf("urutan pesannya: %v", a.order)
	}
	a.mu.Unlock()
	run(a)
	waitPicture(t, "gambar kamera", func() bool {
		return testkit.NearYUV(cam.yuv(200, 360), testkit.YuvRed) && testkit.NearYUV(cam.yuv(1000, 360), testkit.YuvBlue)
	})
	n := cam.count()
	time.Sleep(3 * time.Second)
	if got := cam.count() - n; got < 60 || drop.Lost.Load() < 3 {
		t.Errorf("%d gambar dalam 3 detik, dengan %d paket hilang", got, drop.Lost.Load())
	}
	sound := func(what string) {
		t.Helper()
		mu.Lock()
		out := append([]int16(nil), heard[max(0, len(heard)-2*VoiceRate):]...)
		mu.Unlock()
		if _, gaps := clicks(out, 440); gaps != 0 || math.Abs(pitch(out)-440) > 4 {
			t.Errorf("%s: %d celah, nada %.1f Hz, %+v", what, gaps, pitch(out), l.Voice.Stat)
		}
	}
	sound("suara")

	b := callLender(t, l, testkit.LendB, &testkit.Lossy{})
	b.call(t, true, true)
	b.wait(t, "sambungan kedua terbuka", b.open)
	a.wait(t, "sambungan pertama ditutup dari PC itu", a.gone)
	run(b)
	n = cam.count()
	waitPicture(t, "gambar dari sambungan kedua", func() bool { return cam.count() > n+10 })
	time.Sleep(3 * time.Second)
	sound("suara dari sambungan kedua")
	if cam.shut != 0 {
		t.Error("kameranya dilepas di antara dua sambungan")
	}

	b.pc.Close() // halamannya ditutup tanpa pamit
	waitPicture(t, "sambungan yang hilang ketahuan", func() bool { cam.mu.Lock(); defer cam.mu.Unlock(); return cam.blank >= 2 })
}

// Penawaran yang rusak dijawab, tidak meninggalkan sambungan.
func TestLendRTCBadOffer(t *testing.T) {
	for _, sdp := range []string{"bukan sdp", "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"} {
		c, err := NewLendRTC(webrtc.Configuration{}, nil, "uji", sdp, LendWires{ice: func(string) {}, down: func(string) { t.Error("down dipanggil") }},
			func(string) { t.Error("dijawab") })
		if err == nil || c != nil {
			t.Errorf("%q: %v", sdp, err)
		}
	}
}
