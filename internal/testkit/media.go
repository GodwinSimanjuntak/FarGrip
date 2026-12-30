package testkit

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

func DecodePNG(t *testing.T, p []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(p))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

type TsWriter struct{ Ts []uint32 }

func (w *TsWriter) WriteRTP(h *rtp.Header, _ []byte) (int, error) {
	w.Ts = append(w.Ts, h.Timestamp)
	return 0, nil
}

func (w *TsWriter) Write([]byte) (int, error) { return 0, nil }

type TsCtx struct {
	webrtc.TrackLocalContext
	W *TsWriter
}

func (c TsCtx) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, PayloadType: 102}}
}

func (c TsCtx) SSRC() webrtc.SSRC { return 1 }

func (c TsCtx) WriteStream() webrtc.TrackLocalWriter { return c.W }

func (c TsCtx) SSRCRetransmission() webrtc.SSRC { return 0 }

func (c TsCtx) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }

func (c TsCtx) ID() string { return "x" }

const (
	LendA    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	LendB    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	LendC    = "cccccccccccccccccccccccccccccccc"
	CableMic = "CABLE Output (VB-Audio Virtual Cable)"
)

// FFmpegForTest = ffmpeg di mesin ini, untuk tes yang mendekode sungguhan.
func FFmpegForTest(t *testing.T) string {
	t.Helper()
	p := os.Getenv("FARGRIP_UJI_FFMPEG")
	if p == "" {
		var err error
		if p, err = exec.LookPath("ffmpeg"); err != nil {
			t.Skip("ffmpeg tidak ada di mesin ini")
		}
	}
	return p
}

// Vp8Clip membuat gambar VP8 dengan ffmpeg: n gambar berukuran w x h, kiri berwarna left dan kanan right (nama warna ffmpeg).
func Vp8Clip(t *testing.T, ffmpeg string, w, h, n int, left, right string) [][]byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "klip.ivf")
	src := fmt.Sprintf("color=%s:s=%dx%d:r=30,drawbox=x=iw/2:w=iw/2:h=ih:t=fill:c=%s", left, w, h, right)
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", src, "-frames:v", fmt.Sprint(n),
		"-c:v", "libvpx", "-deadline", "realtime", "-g", "1000", "-b:v", "1M", file).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg ini tidak bisa membuat VP8: %v %s", err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var list [][]byte
	for b = b[32:]; len(b) > 12; {
		size := int(binary.LittleEndian.Uint32(b))
		list = append(list, b[12:12+size])
		b = b[12+size:]
	}
	if len(list) != n {
		t.Fatalf("%d gambar, seharusnya %d", len(list), n)
	}
	return list
}

// Vp8Send mengubah gambar menjadi paket RTP seperti dari browser.
type Vp8Send struct {
	Seq uint16
	Ts  uint32
}

func (s *Vp8Send) Packets(frame []byte) (list []*rtp.Packet) {
	parts := (&codecs.VP8Payloader{}).Payload(400, frame)
	s.Ts += 3000
	for i, p := range parts {
		s.Seq++
		list = append(list, &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: s.Seq, Timestamp: s.Ts, Marker: i == len(parts)-1}, Payload: p})
	}
	return list
}

func NearYUV(a, b [3]int) bool {
	for i := range a {
		if a[i]-b[i] > 6 || b[i]-a[i] > 6 {
			return false
		}
	}
	return true
}

var (
	YuvRed  = [3]int{81, 90, 240}
	YuvBlue = [3]int{41, 240, 110}
)

// Lossy membuang sebagian paket gambar yang pertama kali dikirim; kiriman ulangnya lolos.
type Lossy struct {
	interceptor.NoOp
	Every int // satu dari sekian; 0 = tidak ada
	seen  sync.Map
	Lost  atomic.Int32
}

func (l *Lossy) NewInterceptor(string) (interceptor.Interceptor, error) { return l, nil }

func (l *Lossy) BindLocalStream(_ *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
		if _, again := l.seen.LoadOrStore(h.SequenceNumber, true); !again && l.Every > 0 && int(h.SequenceNumber)%l.Every == 0 {
			l.Lost.Add(1)
			return len(p), nil
		}
		return w.Write(h, p, a)
	})
}
