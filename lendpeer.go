package main

// Sambungan WebRTC untuk mikrofon dan kamera pengontrol: terpisah dari sambungan gambar layar, ditawarkan pengontrol, dan medianya hanya
// menuju ke sini. API-nya sendiri: hanya VP8 dan umpan balik yang dibutuhkan penerima, jadi sambungan gambar layar tidak ikut berubah.

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	lendVoiceLabel  = "mic"
	lendConnectWait = 30 * time.Second // tidak tersambung selama ini = gagal
)

// lendAPI: NACK tiap 30 ms, bukan 100 ms bawaan pion: paket yang hilang harus kembali sebelum vp8LostWait. Umpan balik jalurnya
// transport-cc; REMB tidak ada, karena Chromium mengabaikannya bila transport-cc disepakati.
func lendAPI(se webrtc.SettingEngine) (*webrtc.API, error) {
	se.LoggerFactory = pionLogs()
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

// lendWires = yang dipanggil sambungan ini, dari goroutine mana pun. Sesudah close kembali tidak ada lagi yang dipanggil kecuali ice dan
// down yang sedang berjalan.
type lendWires struct {
	voice func(msg []byte)
	video func(*rtp.Packet)
	ice   func(cand string)
	down  func(why string) // tidak tersambung, atau putus; paling banyak sekali
}

// lendRTC = satu sambungan.
type lendRTC struct {
	pc   *webrtc.PeerConnection
	gate *vpnGate
	w    lendWires
	mu   sync.Mutex
	ssrc uint32
	shut bool
	once sync.Once // down
	slow *time.Timer
}

// newLendRTC menjawab offer. answer dipanggil dengan jawabannya sebelum kandidat pertama dikirim lewat w.ice.
func newLendRTC(conf webrtc.Configuration, ifs []netIface, tag, offer string, w lendWires, answer func(sdp string)) (*lendRTC, error) {
	c := &lendRTC{w: w}
	first := &offerFirst{send: func(i webrtc.ICECandidateInit) {
		b, _ := json.Marshal(i)
		w.ice(string(b))
	}}
	c.gate = newVPNGate(tag, ifs, conf.ICETransportPolicy != webrtc.ICETransportPolicyRelay, first.cand,
		func(i webrtc.ICECandidateInit) { c.pc.AddICECandidate(i) },
		func() bool { return c.closed() || c.onCable(ifs) })
	se, _ := c.gate.settings()
	api, err := lendAPI(se)
	if err != nil {
		return nil, err
	}
	if c.pc, err = api.NewPeerConnection(conf); err != nil {
		return nil, err
	}
	fail := func(err error) (*lendRTC, error) {
		c.close()
		return nil, err
	}
	c.slow = time.AfterFunc(lendConnectWait, func() {
		if c.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			c.lost("tidak tersambung")
		}
	})
	c.pc.OnICECandidate(func(i *webrtc.ICECandidate) {
		if i == nil {
			c.gate.localDone()
			return
		}
		c.gate.localCand(i.Typ.String(), cardAddr(i), i.ToJSON())
	})
	c.pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateConnected:
			c.slow.Stop()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			c.lost("koneksi " + st.String())
		}
	})
	c.pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != lendVoiceLabel {
			return
		}
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			defer guard("suara pengontrol")
			if !m.IsString && !c.closed() {
				w.voice(m.Data)
			}
		})
	})
	c.pc.OnTrack(func(t *webrtc.TrackRemote, r *webrtc.RTPReceiver) { c.track(t, r) })
	if err := c.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return fail(err)
	}
	a, err := c.pc.CreateAnswer(nil)
	if err == nil {
		err = c.pc.SetLocalDescription(a)
	}
	if err != nil {
		return fail(err)
	}
	answer(a.SDP)
	first.offerSent()
	c.gate.answered()
	return c, nil
}

// onCable: sudah tersambung, dan tidak lewat kartu VPN PC ini (sama dengan sesi layar, bindGate).
func (c *lendRTC) onCable(ifs []netIface) bool {
	if st := c.pc.ICEConnectionState(); st != webrtc.ICEConnectionStateConnected && st != webrtc.ICEConnectionStateCompleted {
		return false
	}
	pair, err := c.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	return err != nil || pair == nil || localVPN(cardAddr(pair.Local), ifs) == ""
}

func (c *lendRTC) track(t *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
	defer guard("kamera pengontrol")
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

// askKey meminta gambar utuh ke pengontrol.
func (c *lendRTC) askKey() {
	c.mu.Lock()
	ssrc := c.ssrc
	c.mu.Unlock()
	if ssrc != 0 {
		c.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}})
	}
}

var errLendICE = errors.New("kandidat tidak terbaca")

// addICE menerima satu kandidat pengontrol: JSON dari RTCIceCandidate.
func (c *lendRTC) addICE(s string) error {
	var i webrtc.ICECandidateInit
	if json.Unmarshal([]byte(s), &i) != nil {
		return errLendICE
	}
	if i.Candidate != "" { // kosong = tanda selesai
		c.gate.remoteCand(i)
	}
	return nil
}

func (c *lendRTC) lost(why string) {
	if !c.closed() {
		c.once.Do(func() { c.w.down(why) })
	}
}

func (c *lendRTC) closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shut
}

// close tidak menunggu lawannya: jaringannya bisa sudah mati.
func (c *lendRTC) close() {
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
	go c.pc.Close()
}
