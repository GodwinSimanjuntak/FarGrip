package common

import (
	"testing"
	"time"

	"fargrip/internal/testkit"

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
		if got := FrameGap(c.last, now); got != c.want {
			t.Errorf("%s: %v, harusnya %v", name, got, c.want)
		}
	}
}

// Jeda sebelum sebuah frame harus kelihatan di timestamp frame itu sendiri, bukan di frame sesudahnya.
func TestWriteFrameTimestamp(t *testing.T) {
	tr, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "v", "s")
	if err != nil {
		t.Fatal(err)
	}
	w := &testkit.TsWriter{}
	if _, err := tr.Bind(testkit.TsCtx{W: w}); err != nil {
		t.Fatal(err)
	}
	au := []byte{0, 0, 0, 1, 0x41, 1, 2, 3}
	for _, gap := range []time.Duration{33 * time.Millisecond, time.Second, 33 * time.Millisecond} {
		if err := WriteFrame(tr, au, gap); err != nil {
			t.Fatal(err)
		}
	}
	if len(w.Ts) != 3 || w.Ts[1]-w.Ts[0] != 90000 || w.Ts[2]-w.Ts[1] != 2970 {
		t.Fatalf("timestamp: %v", w.Ts)
	}
}
