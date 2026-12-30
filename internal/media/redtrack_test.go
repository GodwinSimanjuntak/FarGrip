package media

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

type redBlockT struct {
	pt   uint8
	off  uint32
	data []byte
}

// parseRED mengurai payload RED (RFC 2198) seperti penerima: blok cadangan lalu blok utama (off 0).
func parseRED(p []byte) ([]redBlockT, error) {
	var hdr []redBlockT
	var lens []int
	i := 0
	for {
		if i >= len(p) {
			return nil, errors.New("header terpotong")
		}
		if p[i]&0x80 == 0 {
			hdr = append(hdr, redBlockT{pt: p[i] & 0x7f})
			i++
			break
		}
		if i+4 > len(p) {
			return nil, errors.New("header cadangan terpotong")
		}
		hdr = append(hdr, redBlockT{pt: p[i] & 0x7f, off: uint32(p[i+1])<<6 | uint32(p[i+2])>>2})
		lens = append(lens, int(p[i+2]&3)<<8|int(p[i+3]))
		i += 4
	}
	for k := range lens {
		if i+lens[k] > len(p) {
			return nil, errors.New("data cadangan terpotong")
		}
		hdr[k].data = p[i : i+lens[k]]
		i += lens[k]
	}
	hdr[len(hdr)-1].data = p[i:]
	return hdr, nil
}

func TestRedPayload(t *testing.T) {
	f := func(c byte, n int) []byte { return bytes.Repeat([]byte{c}, n) }
	got, err := parseRED(redPayload(111, f('c', 300), [][]byte{f('a', 280), f('b', 290)}))
	if err != nil {
		t.Fatal(err)
	}
	want := []redBlockT{{111, 1920, f('a', 280)}, {111, 960, f('b', 290)}, {111, 0, f('c', 300)}}
	if len(got) != len(want) {
		t.Fatalf("%d blok, harusnya %d", len(got), len(want))
	}
	for i := range want {
		if got[i].pt != want[i].pt || got[i].off != want[i].off || !bytes.Equal(got[i].data, want[i].data) {
			t.Fatalf("blok %d: pt %d off %d len %d, harusnya pt %d off %d len %d", i, got[i].pt, got[i].off, len(got[i].data),
				want[i].pt, want[i].off, len(want[i].data))
		}
	}
	// tanpa frame sebelumnya: hanya blok utama; blok > 1023 byte dilewati (panjangnya tidak muat 10 bit)
	if p := redPayload(111, f('c', 5), nil); !bytes.Equal(p, append([]byte{111}, f('c', 5)...)) {
		t.Fatalf("tanpa cadangan: %v", p)
	}
	got, _ = parseRED(redPayload(111, f('c', 10), [][]byte{f('a', 1500), f('b', 20)}))
	if len(got) != 2 || got[0].off != 960 || len(got[0].data) != 20 || len(got[1].data) != 10 {
		t.Fatalf("blok besar harus dilewati: %+v", got)
	}
}

func TestPickAudioCodec(t *testing.T) {
	opus := webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: "audio/opus", ClockRate: 48000, Channels: 2}, PayloadType: 111}
	red := func(fmtp string) webrtc.RTPCodecParameters {
		return webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: "audio/red", ClockRate: 48000, Channels: 2, SDPFmtpLine: fmtp}, PayloadType: 63}
	}
	for name, c := range map[string]struct {
		in      []webrtc.RTPCodecParameters
		red, ok bool
	}{
		"opus + red":             {[]webrtc.RTPCodecParameters{opus, red("111/111")}, true, true},
		"red dulu":               {[]webrtc.RTPCodecParameters{red("111/111"), opus}, true, true},
		"opus saja":              {[]webrtc.RTPCodecParameters{opus}, false, true},
		"red bungkus codec lain": {[]webrtc.RTPCodecParameters{opus, red("109/109")}, false, true},
		"red saja":               {[]webrtc.RTPCodecParameters{red("111/111")}, false, false},
	} {
		o, r, ok := pickAudioCodec(c.in)
		if ok != c.ok || (r != nil) != c.red || (ok && o.PayloadType != 111) {
			t.Errorf("%s: ok=%v red=%v pt=%d", name, ok, r != nil, o.PayloadType)
		}
	}
}

// Dua koneksi WebRTC sungguhan di proses ini: penerima yang mendukung RED menerima tiap frame beserta salinan frame
// sebelumnya; penerima tanpa RED menerima Opus biasa.
func TestRedTrackPeer(t *testing.T) {
	for _, withRED := range []bool{true, false} {
		t.Run(fmt.Sprintf("red=%v", withRED), func(t *testing.T) {
			got := redPeerPackets(t, withRED)
			if withRED {
				if got[0].PayloadType != redPT {
					t.Fatalf("payload type %d, harusnya RED %d", got[0].PayloadType, redPT)
				}
				// paket ke-k membawa frame k, k-1, k-2 (frame = byte berisi nomornya)
				for _, p := range got[3:] {
					blocks, err := parseRED(p.Payload)
					if err != nil {
						t.Fatal(err)
					}
					if len(blocks) != 3 || blocks[0].off != 1920 || blocks[1].off != 960 || blocks[2].off != 0 {
						t.Fatalf("blok RED: %+v", blocks)
					}
					cur := blocks[2].data[0]
					if blocks[1].data[0] != cur-1 || blocks[0].data[0] != cur-2 {
						t.Fatalf("salinan bukan frame sebelumnya: %d %d %d", blocks[0].data[0], blocks[1].data[0], cur)
					}
				}
				return
			}
			if got[0].PayloadType != opusPT || len(got[3].Payload) != 40 {
				t.Fatalf("tanpa RED: pt %d, isi %d byte", got[0].PayloadType, len(got[3].Payload))
			}
		})
	}
}

// redPeerPackets menyambungkan "host" (redTrack) ke "penonton" (dengan / tanpa RED) dan mengembalikan paket audio
// yang diterima penonton.
func redPeerPackets(t *testing.T, viewerRED bool) []*rtpPacketT {
	t.Helper()
	hostAPI := newTestAPI(t, RegisterAudioCodecs)
	viewAPI := newTestAPI(t, func(m *webrtc.MediaEngine) error {
		if viewerRED {
			return RegisterAudioCodecs(m)
		}
		return m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus,
			ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"}, PayloadType: 111}, webrtc.RTPCodecTypeAudio)
	})
	host, err := hostAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	view, err := viewAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	track := newRedTrack("audio", "uji-audio")
	if _, err := host.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	pkts := make(chan *rtpPacketT, 64)
	view.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			select {
			case pkts <- &rtpPacketT{PayloadType: p.PayloadType, Payload: append([]byte(nil), p.Payload...)}:
			default:
			}
		}
	})
	signalPair(t, host, view)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for k := 1; ; k++ {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				track.WriteOpus(bytes.Repeat([]byte{byte(k)}, 40))
			}
		}
	}()
	var got []*rtpPacketT
	for deadline := time.After(60 * time.Second); len(got) < 8; {
		select {
		case p := <-pkts:
			got = append(got, p)
		case <-deadline:
			t.Fatalf("penonton hanya menerima %d paket audio", len(got))
		}
	}
	return got
}

type rtpPacketT struct {
	PayloadType uint8
	Payload     []byte
}

func newTestAPI(t *testing.T, codecs func(*webrtc.MediaEngine) error) *webrtc.API {
	t.Helper()
	m := &webrtc.MediaEngine{}
	if err := codecs(m); err != nil {
		t.Fatal(err)
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		t.Fatal(err)
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir))
}

// signalPair menukar offer / answer (dengan semua kandidat ICE) lalu menunggu kedua sisi tersambung.
func signalPair(t *testing.T, offerer, answerer *webrtc.PeerConnection) {
	t.Helper()
	connected := make(chan struct{}, 2)
	for _, pc := range []*webrtc.PeerConnection{offerer, answerer} {
		pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
			if s == webrtc.PeerConnectionStateConnected {
				connected <- struct{}{}
			}
		})
	}
	offer, err := offerer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	g := webrtc.GatheringCompletePromise(offerer)
	if err := offerer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-g
	if err := answerer.SetRemoteDescription(*offerer.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	answer, err := answerer.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	g = webrtc.GatheringCompletePromise(answerer)
	if err := answerer.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	<-g
	if err := offerer.SetRemoteDescription(*answerer.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-connected:
		case <-time.After(60 * time.Second): // di bawah -race ICE lokal bisa lebih dari 10 detik
			t.Fatal("koneksi uji tidak tersambung")
		}
	}
}
