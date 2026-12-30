package media

// Audio tahan paket hilang. Di internet (seluler, Wi-Fi padat) 5–10% paket bisa hilang; tiap paket Opus yang hilang
// terdengar sebagai patahan ±20 ms. Bila penonton mendukung RED (RFC 2198; Chrome / Edge), tiap paket membawa frame
// sekarang plus salinan dua frame sebelumnya, jadi satu-dua paket berturut-turut yang hilang dipulihkan dari paket
// berikutnya tanpa terdengar (cara yang sama dipakai Google Meet). Penonton tanpa RED menerima Opus biasa. Paket audio
// juga boleh diminta ulang (NACK).

import (
	"crypto/rand"
	"encoding/binary"
	"strconv"
	"strings"
	"sync"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	mimeRED     = "audio/red"
	opusPT      = 111
	redPT       = 63
	redDepth    = 2   // frame sebelumnya yang ikut di tiap paket RED
	opusFrameTS = 960 // 20 ms pada 48 kHz
	redBlockMax = 1023
)

// RegisterAudioCodecs mendaftarkan Opus dan RED (pembungkus Opus), keduanya dengan NACK.
func RegisterAudioCodecs(m *webrtc.MediaEngine) error {
	fb := []webrtc.RTCPFeedback{{Type: "nack"}}
	for _, c := range []webrtc.RTPCodecParameters{
		{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: "minptime=10;useinbandfec=1;stereo=1;sprop-stereo=1", RTCPFeedback: fb}, PayloadType: opusPT},
		{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: mimeRED, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: strconv.Itoa(opusPT) + "/" + strconv.Itoa(opusPT), RTCPFeedback: fb}, PayloadType: redPT},
	} {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeAudio); err != nil {
			return err
		}
	}
	return nil
}

// redTrack = track audio yang mengirim Opus biasa atau RED, dipilih per penonton saat Bind.
type redTrack struct {
	id, stream string

	mu    sync.Mutex
	binds map[string]*redBind
	seq   uint16
	ts    uint32
	hist  [][]byte // frame sebelumnya, paling baru di akhir (maks redDepth)
}

type redBind struct {
	ssrc  uint32
	w     webrtc.TrackLocalWriter
	pt    uint8 // payload type yang dikirim ke penonton ini
	inner uint8 // payload type Opus di dalam RED; 0 = Opus biasa
}

func newRedTrack(id, stream string) *redTrack {
	var b [6]byte
	rand.Read(b[:])
	return &redTrack{id: id, stream: stream, binds: map[string]*redBind{},
		seq: binary.BigEndian.Uint16(b[0:]), ts: binary.BigEndian.Uint32(b[2:])}
}

func (t *redTrack) ID() string                { return t.id }
func (t *redTrack) RID() string               { return "" }
func (t *redTrack) StreamID() string          { return t.stream }
func (t *redTrack) Kind() webrtc.RTPCodecType { return webrtc.RTPCodecTypeAudio }

func (t *redTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	opus, red, ok := pickAudioCodec(ctx.CodecParameters())
	if !ok {
		return webrtc.RTPCodecParameters{}, webrtc.ErrUnsupportedCodec
	}
	b := &redBind{ssrc: uint32(ctx.SSRC()), w: ctx.WriteStream(), pt: uint8(opus.PayloadType)}
	chosen := opus
	if red != nil {
		b.pt, b.inner, chosen = uint8(red.PayloadType), uint8(opus.PayloadType), *red
	}
	t.mu.Lock()
	t.binds[ctx.ID()] = b
	t.mu.Unlock()
	return chosen, nil
}

func (t *redTrack) Unbind(ctx webrtc.TrackLocalContext) error {
	t.mu.Lock()
	delete(t.binds, ctx.ID())
	t.mu.Unlock()
	return nil
}

// pickAudioCodec = Opus yang disepakati, dan RED bila disepakati dan membungkus Opus itu (fmtp "111/111").
func pickAudioCodec(cs []webrtc.RTPCodecParameters) (opus webrtc.RTPCodecParameters, red *webrtc.RTPCodecParameters, ok bool) {
	for _, c := range cs {
		if strings.EqualFold(c.MimeType, webrtc.MimeTypeOpus) {
			opus, ok = c, true
			break
		}
	}
	if !ok {
		return
	}
	want := strconv.Itoa(int(opus.PayloadType))
	for _, c := range cs {
		if !strings.EqualFold(c.MimeType, mimeRED) {
			continue
		}
		good := true
		for _, p := range strings.Split(strings.TrimSpace(c.SDPFmtpLine), "/") {
			good = good && p == want
		}
		if good {
			c := c
			red = &c
			break
		}
	}
	return
}

// WriteOpus mengirim satu frame Opus 20 ms ke semua penonton.
func (t *redTrack) WriteOpus(frame []byte) {
	frame = append([]byte(nil), frame...)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	t.ts += opusFrameTS
	wrapped := map[uint8][]byte{}
	for _, b := range t.binds {
		payload := frame
		if b.inner != 0 {
			if wrapped[b.inner] == nil {
				wrapped[b.inner] = redPayload(b.inner, frame, t.hist)
			}
			payload = wrapped[b.inner]
		}
		h := rtp.Header{Version: 2, PayloadType: b.pt, SequenceNumber: t.seq, Timestamp: t.ts, SSRC: b.ssrc}
		b.w.WriteRTP(&h, payload)
	}
	t.hist = append(t.hist, frame)
	if len(t.hist) > redDepth {
		t.hist = t.hist[len(t.hist)-redDepth:]
	}
}

// Reset melupakan frame sebelumnya: aliran audio dimulai ulang, jadi frame lama bukan lagi tepat sebelum frame
// berikutnya (salinannya akan diputar di waktu yang salah).
func (t *redTrack) Reset() {
	t.mu.Lock()
	t.hist = nil
	t.mu.Unlock()
}

// redPayload = isi paket RED (RFC 2198): header blok cadangan (paling lama dulu, 4 byte: F=1 | PT, selisih timestamp
// 14 bit, panjang 10 bit), header blok utama (1 byte: F=0 | PT), lalu data dengan urutan yang sama. prev paling baru
// di akhir; blok yang lebih dari 1023 byte dilewati.
func redPayload(pt uint8, cur []byte, prev [][]byte) []byte {
	type block struct {
		off  uint32
		data []byte
	}
	var blocks []block
	size := 1 + len(cur)
	for i, p := range prev {
		if len(p) == 0 || len(p) > redBlockMax {
			continue
		}
		blocks = append(blocks, block{uint32(len(prev)-i) * opusFrameTS, p})
		size += 4 + len(p)
	}
	out := make([]byte, 0, size)
	for _, b := range blocks {
		n := len(b.data)
		out = append(out, 0x80|pt&0x7f, byte(b.off>>6), byte(b.off<<2)|byte(n>>8), byte(n))
	}
	out = append(out, pt&0x7f)
	for _, b := range blocks {
		out = append(out, b.data...)
	}
	return append(out, cur...)
}
