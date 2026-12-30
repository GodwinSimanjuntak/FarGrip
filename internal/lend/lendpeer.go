package lend

// Sambungan WebRTC untuk mikrofon dan kamera pengontrol: terpisah dari sambungan gambar layar, ditawarkan pengontrol, dan medianya hanya
// menuju ke sini. API-nya sendiri: hanya VP8 dan umpan balik yang dibutuhkan penerima, jadi sambungan gambar layar tidak ikut berubah.

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/network"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	LendVoiceLabel  = "mic"
	lendConnectWait = 30 * time.Second // tidak tersambung selama ini = gagal
)

// lendAPI: NACK tiap 30 ms, bukan 100 ms bawaan pion: paket yang hilang harus kembali sebelum vp8LostWait. Umpan balik jalurnya
// transport-cc; REMB tidak ada, karena Chromium mengabaikannya bila transport-cc disepakati.
func lendAPI(se webrtc.SettingEngine) (*webrtc.API, error) {
	se.LoggerFactory = common.PionLogs()
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000,
			RTCPFeedback: []webrtc.RTCPFeedback{{Type: "ccm", Parameter: "fir"}}},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	ir := &interceptor.Registry{}
	if err := webrtc.ConfigureNackWithOptions(m, ir, []nack.GeneratorOption{nack.GeneratorInterval(30 * time.Millisecond),
		nack.GeneratorMaxNacksPerPacket(8)}); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureRTCPReports(ir); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureTWCCSender(m, ir); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)), nil
}

// LendWires = yang dipanggil sambungan ini, dari goroutine mana pun. Sesudah close kembali tidak ada lagi yang dipanggil kecuali ice dan
// down yang sedang berjalan.
type LendWires struct {
	voice func(msg []byte)
	video func(*rtp.Packet)
	ice   func(cand string)
	down  func(why string) // tidak tersambung, atau putus; paling banyak sekali
}

// LendRTC = satu sambungan.
type LendRTC struct {
	Pc   *webrtc.PeerConnection
	gate *network.VpnGate
	w    LendWires
	mu   sync.Mutex
	ssrc uint32
	shut bool
	once sync.Once // down
	slow *time.Timer
}

// NewLendRTC menjawab offer. answer dipanggil dengan jawabannya sebelum kandidat pertama dikirim lewat w.ice.
func NewLendRTC(conf webrtc.Configuration, ifs []network.NetIface, tag, offer string, w LendWires, answer func(sdp string)) (*LendRTC, error) {
	c := &LendRTC{w: w}
	first := &network.OfferFirst{Send: func(i webrtc.ICECandidateInit) {
		b, _ := json.Marshal(i)
		w.ice(string(b))
	}}
	c.gate = network.NewVPNGate(tag, ifs, conf.ICETransportPolicy != webrtc.ICETransportPolicyRelay, first.Cand,
		func(i webrtc.ICECandidateInit) { c.Pc.AddICECandidate(i) },
		func() bool { return c.closed() || c.onCable(ifs) })
	se, _ := c.gate.Settings()
	api, err := lendAPI(se)
	if err != nil {
		return nil, err
	}
	if c.Pc, err = api.NewPeerConnection(conf); err != nil {
		return nil, err
	}
	fail := func(err error) (*LendRTC, error) {
		c.Close()
		return nil, err
	}
	c.slow = time.AfterFunc(lendConnectWait, func() {
		if c.Pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			c.lost("tidak tersambung")
		}
	})
	c.Pc.OnICECandidate(func(i *webrtc.ICECandidate) {
		if i == nil {
			c.gate.LocalDone()
			return
		}
		c.gate.LocalCand(i.Typ.String(), network.CardAddr(i), i.ToJSON())
	})
	c.Pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateConnected:
			c.slow.Stop()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			c.lost("koneksi " + st.String())
		}
	})
	c.Pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != LendVoiceLabel {
			return
		}
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			defer common.Guard("suara pengontrol")
			if !m.IsString && !c.closed() {
				w.voice(m.Data)
			}
		})
	})
	c.Pc.OnTrack(func(t *webrtc.TrackRemote, r *webrtc.RTPReceiver) { c.track(t, r) })
	if err := c.Pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return fail(err)
	}
	a, err := c.Pc.CreateAnswer(nil)
	if err == nil {
		err = c.Pc.SetLocalDescription(a)
	}
	if err != nil {
		return fail(err)
	}
	answer(a.SDP)
	first.OfferSent()
	c.gate.Answered()
	return c, nil
}

// onCable: sudah tersambung, dan tidak lewat kartu VPN PC ini (sama dengan sesi layar, bindGate).
func (c *LendRTC) onCable(ifs []network.NetIface) bool {
	if st := c.Pc.ICEConnectionState(); st != webrtc.ICEConnectionStateConnected && st != webrtc.ICEConnectionStateCompleted {
		return false
	}
	pair, err := c.Pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	return err != nil || pair == nil || network.LocalVPN(network.CardAddr(pair.Local), ifs) == ""
}

func (c *LendRTC) track(t *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
	defer common.Guard("kamera pengontrol")
	c.mu.Lock()
	if t.Kind() != webrtc.RTPCodecTypeVideo || c.ssrc != 0 || c.shut {
		c.mu.Unlock()
		return
	}
	c.ssrc = uint32(t.SSRC())
	c.mu.Unlock()
	go func() { // laporan pengirim harus dibaca supaya sampai ke interceptor
		buf := make([]byte, 1500)
		for {
			if _, _, err := r.Read(buf); err != nil {
				return
			}
		}
	}()
	for {
		p, _, err := t.ReadRTP()
		if err != nil {
			return
		}
		if c.closed() {
			return
		}
		c.w.video(p)
	}
}

// AskKey meminta gambar utuh ke pengontrol.
func (c *LendRTC) AskKey() {
	c.mu.Lock()
	ssrc := c.ssrc
	c.mu.Unlock()
	if ssrc != 0 {
		c.Pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}})
	}
}

var errLendICE = errors.New("kandidat tidak terbaca")

// AddICE menerima satu kandidat pengontrol: JSON dari RTCIceCandidate.
func (c *LendRTC) AddICE(s string) error {
	var i webrtc.ICECandidateInit
	if json.Unmarshal([]byte(s), &i) != nil {
		return errLendICE
	}
	if i.Candidate != "" { // kosong = tanda selesai
		c.gate.RemoteCand(i)
	}
	return nil
}

func (c *LendRTC) lost(why string) {
	if !c.closed() {
		c.once.Do(func() { c.w.down(why) })
	}
}

func (c *LendRTC) closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shut
}

// Close tidak menunggu lawannya: jaringannya bisa sudah mati.
func (c *LendRTC) Close() {
	c.mu.Lock()
	was := c.shut
	c.shut = true
	c.mu.Unlock()
	if was {
		return
	}
	if c.slow != nil {
		c.slow.Stop()
	}
	go c.Pc.Close()
}
