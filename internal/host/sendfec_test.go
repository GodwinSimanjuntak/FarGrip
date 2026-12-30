package host

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/network"
	"fargrip/internal/testkit"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// spareBridge melayani skenario paket cadangan di tests/ui/mickam-go.js: gambar VP8 dari 8 paket, dan 8% paketnya hilang acak, juga cadangannya.
// Tidak ada kiriman ulang, jadi hanya cadangannya yang bisa menolong, dan satu gambar yang tidak tertolong menghentikan semua sesudahnya.
//
//	/cadangan   GET = tawaran SDP-nya. POST {"type", "sdp", "loss"} = jawaban browsernya; dijawab sesudah semuanya dikirim
func spareBridge(t *testing.T, mux *http.ServeMux, ffmpeg string) {
	var pc *webrtc.PeerConnection
	var out *webrtc.TrackLocalStaticRTP
	var ssrc, dropped atomic.Uint32
	t.Cleanup(func() {
		if pc != nil {
			pc.Close()
		}
	})
	mux.HandleFunc("/cadangan", func(w http.ResponseWriter, r *http.Request) {
		fail := func(err error) bool {
			if err != nil {
				http.Error(w, err.Error(), 500)
			}
			return err != nil
		}
		if r.Method == http.MethodGet {
			m := &webrtc.MediaEngine{}
			vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
			if fail(m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: vp8, PayloadType: 96}, webrtc.RTPCodecTypeVideo)) || fail(network.RegisterVideoFEC(m)) {
				return
			}
			ir := &interceptor.Registry{}
			rng := rand.New(rand.NewSource(1)) // dengan benih ini tiap gambar bisa tertolong oleh cadangannya sendiri
			ir.Add(dropper{func(h *rtp.Header) bool {
				if rng.Float64() >= 0.08 || h.SSRC == ssrc.Load() && h.SequenceNumber < 8 { // gambar pertamanya utuh
					return false
				}
				if h.SSRC == ssrc.Load() {
					dropped.Add(1)
				}
				return true
			}})
			ir.Add(network.FecFactory{})
			var err error
			if pc, err = webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir)).NewPeerConnection(webrtc.Configuration{}); fail(err) {
				return
			}
			if out, err = webrtc.NewTrackLocalStaticRTP(vp8, "gambar", "uji"); fail(err) {
				return
			}
			s, err := pc.AddTrack(out)
			if fail(err) {
				return
			}
			ssrc.Store(uint32(s.GetParameters().Encodings[0].SSRC))
			offer, err := pc.CreateOffer(nil)
			ready := webrtc.GatheringCompletePromise(pc)
			if fail(err) || fail(pc.SetLocalDescription(offer)) {
				return
			}
			<-ready
			common.WriteJSON(w, pc.LocalDescription())
			return
		}
		var in struct {
			webrtc.SessionDescription
			Loss float64 `json:"loss"`
		}
		up := make(chan struct{}, 8)
		pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
			if s == webrtc.PeerConnectionStateConnected {
				up <- struct{}{}
			}
		})
		if fail(json.NewDecoder(r.Body).Decode(&in)) || fail(pc.SetRemoteDescription(in.SessionDescription)) {
			return
		}
		select {
		case <-up:
		case <-time.After(15 * time.Second):
			fail(fmt.Errorf("browsernya tidak tersambung"))
			return
		}
		network.FecOf(ssrc.Load()).Set(in.Loss, 1e6)
		clip := testkit.Vp8Clip(t, ffmpeg, 320, 180, 150, "red", "blue")
		time.Sleep(200 * time.Millisecond)
		seq := uint16(0)
		for i, pic := range clip {
			part := (len(pic) + 7) / 8
			for k := range 8 {
				head := byte(0)
				if k == 0 {
					head = 0x10 // awal gambar
				}
				body := pic[min(k*part, len(pic)):min((k+1)*part, len(pic))]
				out.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(i+1) * 3000, Marker: k == 7}, Payload: append([]byte{head}, body...)})
				seq++
			}
			time.Sleep(12 * time.Millisecond)
		}
		common.WriteJSON(w, map[string]any{"pictures": len(clip), "dropped": dropped.Load()})
	})
}

// dropper membuang paket yang dipilih drop, tepat sebelum jaringannya.
type dropper struct{ drop func(*rtp.Header) bool }

func (d dropper) NewInterceptor(string) (interceptor.Interceptor, error) { return &dropOut{d: d}, nil }

type dropOut struct {
	interceptor.NoOp
	d dropper
}

func (x *dropOut) BindLocalStream(_ *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
		if x.d.drop(h) {
			return len(p), nil
		}
		return w.Write(h, p, a)
	})
}
