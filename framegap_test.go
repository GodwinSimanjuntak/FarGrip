package main

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestFrameGap(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		last time.Time
		want time.Duration
	}{
		"frame pertama":            {time.Time{}, 16 * time.Millisecond},
		"biasa":                    {now.Add(-33 * time.Millisecond), 33 * time.Millisecond},
		"capture tertahan 4 detik": {now.Add(-4 * time.Second), 4 * time.Second},
		"jam mundur":               {now.Add(time.Second), 16 * time.Millisecond},
		"sangat lama dibatasi":     {now.Add(-time.Hour), time.Minute},
	} {
		if got := frameGap(c.last, now); got != c.want {
			t.Errorf("%s: %v, harusnya %v", name, got, c.want)
		}
	}
}

type tsWriter struct{ ts []uint32 }

func (w *tsWriter) WriteRTP(h *rtp.Header, _ []byte) (int, error) {
	w.ts = append(w.ts, h.Timestamp)
	return 0, nil
}
func (w *tsWriter) Write([]byte) (int, error) { return 0, nil }

type tsCtx struct {
	webrtc.TrackLocalContext
	w *tsWriter
}

func (c tsCtx) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, PayloadType: 102}}
}
func (c tsCtx) SSRC() webrtc.SSRC                       { return 1 }
func (c tsCtx) WriteStream() webrtc.TrackLocalWriter    { return c.w }
func (c tsCtx) SSRCRetransmission() webrtc.SSRC         { return 0 }
func (c tsCtx) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }
func (c tsCtx) ID() string                              { return "x" }

// Jeda sebelum sebuah frame harus kelihatan di timestamp frame itu sendiri, bukan di frame sesudahnya.
func TestWriteFrameTimestamp(t *testing.T) {
	tr, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "v", "s")
	if err != nil {
		t.Fatal(err)
	}
	w := &tsWriter{}
	if _, err := tr.Bind(tsCtx{w: w}); err != nil {
		t.Fatal(err)
	}
	au := []byte{0, 0, 0, 1, 0x41, 1, 2, 3}
	for _, gap := range []time.Duration{33 * time.Millisecond, time.Second, 33 * time.Millisecond} {
		if err := writeFrame(tr, au, gap); err != nil {
			t.Fatal(err)
		}
	}
	if len(w.ts) != 3 || w.ts[1]-w.ts[0] != 90000 || w.ts[2]-w.ts[1] != 2970 {
		t.Fatalf("timestamp: %v", w.ts)
	}
}
