package main

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// lossy membuang sebagian paket gambar yang pertama kali dikirim; kiriman ulangnya lolos.
type lossy struct {
	interceptor.NoOp
	every int // satu dari sekian; 0 = tidak ada
	seen  sync.Map
	lost  atomic.Int32
}

func (l *lossy) NewInterceptor(string) (interceptor.Interceptor, error) { return l, nil }

func (l *lossy) BindLocalStream(_ *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
		if _, again := l.seen.LoadOrStore(h.SequenceNumber, true); !again && l.every > 0 && int(h.SequenceNumber)%l.every == 0 {
			l.lost.Add(1)
			return len(p), nil
		}
		return w.Write(h, p, a)
	})
}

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
func callLender(t *testing.T, l *lender, id string, drop *lossy) *lendCaller {
	t.Helper()
	c := newLendCaller(t, id, drop)
	peer := &lendPeer{
		who:  func() string { return "pion" },
		view: func() bool { return false },
		send: c.heard,
		dial: func(offer string, w lendWires, answer func(string)) (lendLink, error) {
			return newLendRTC(webrtc.Configuration{}, nil, "uji", offer, w, answer)
		},
	}
	c.to = func(b []byte) { l.message(peer, b) }
	return c
}

func newLendCaller(t *testing.T, id string, drop *lossy) *lendCaller {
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
	if c.dc, err = pc.CreateDataChannel(lendVoiceLabel, &webrtc.DataChannelInit{Ordered: &no, MaxRetransmits: &zero}); err != nil {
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
			c.dc.Send(voicePacket(uint16(i), i*voicePkt, tone(440)))
		}
	})
	wg.Go(func() {
		s := vp8Send{}
		for i := 0; ; i++ {
			if i == len(clip) || i > 0 && c.keys.Swap(0) > 0 {
				i = 0 // keyframe-nya gambar pertama
			}
			for _, p := range s.packets(clip[i]) {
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
func lendCard(hear func([]int16)) func(audioEnd, bool, func([]int16), func(error)) (func(), error) {
	return func(_ audioEnd, _ bool, pull func([]int16), _ func(error)) (func(), error) {
		quit, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			b := make([]int16, 10*voiceMs)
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
	ff := testFFmpeg(t)
	var mu sync.Mutex
	var heard []int16
	cam := &camSpy{}
	l := newLender(lendGear{
		ends:    func() ([]audioEnd, error) { return []audioEnd{endReal, endCable, endMic}, nil },
		play:    lendCard(func(s []int16) { mu.Lock(); heard = append(heard, s...); mu.Unlock() }),
		apart:   func() bool { return true },
		heard:   func() bool { return false },
		quiet:   func(string, string) string { return "" },
		camHere: func() bool { return true },
		camBusy: func() bool { return false },
		camHint: func() error { return nil },
		camOpen: func() (camSink, error) { return cam, nil },
		decode: func(sink camSink, ask func(), failed func(error)) lendDecoder {
			return newCamDec(ff, sink, nil, ask, failed)
		},
	})
	defer l.stop(5 * time.Second)
	clip := vp8Clip(t, ff, 640, 360, 90, "red", "blue")
	quit := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(quit)
	run := func(c *lendCaller) { c.stream(clip, quit, &wg) }

	drop := &lossy{every: 20}
	a := callLender(t, l, lendA, drop)
	a.call(t, true, true)
	a.wait(t, "kanal suaranya terbuka", a.open)
	a.mu.Lock()
	if a.order[0] != "answer" {
		t.Errorf("urutan pesannya: %v", a.order)
	}
	a.mu.Unlock()
	run(a)
	waitPicture(t, "gambar kamera", func() bool { return nearYUV(cam.yuv(200, 360), yuvRed) && nearYUV(cam.yuv(1000, 360), yuvBlue) })
	n := cam.count()
	time.Sleep(3 * time.Second)
	if got := cam.count() - n; got < 60 || drop.lost.Load() < 3 {
		t.Errorf("%d gambar dalam 3 detik, dengan %d paket hilang", got, drop.lost.Load())
	}
	sound := func(what string) {
		t.Helper()
		mu.Lock()
		out := append([]int16(nil), heard[max(0, len(heard)-2*voiceRate):]...)
		mu.Unlock()
		if _, gaps := clicks(out, 440); gaps != 0 || math.Abs(pitch(out)-440) > 4 {
			t.Errorf("%s: %d celah, nada %.1f Hz, %+v", what, gaps, pitch(out), l.voice.stat)
		}
	}
	sound("suara")

	b := callLender(t, l, lendB, &lossy{})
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
		c, err := newLendRTC(webrtc.Configuration{}, nil, "uji", sdp, lendWires{ice: func(string) {}, down: func(string) { t.Error("down dipanggil") }},
			func(string) { t.Error("dijawab") })
		if err == nil || c != nil {
			t.Errorf("%q: %v", sdp, err)
		}
	}
}
