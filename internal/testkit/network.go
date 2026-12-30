package testkit

import (
	"net/netip"
	"testing"

	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

func Pfx(s string) netip.Prefix { return netip.MustParsePrefix(s) }

type NoNICs struct{ transport.Net }

func (NoNICs) Interfaces() ([]*transport.Interface, error) { return nil, nil }

// NoNet = tanpa kartu jaringan: tidak ada yang disambungkan, dan tesnya tidak bergantung pada mesinnya.
func NoNet() (se webrtc.SettingEngine) {
	se.SetNet(NoNICs{})
	se.SetICEMulticastDNSMode(1) // ice.MulticastDNSModeDisabled
	return se
}

// EvilCandidate memberi pc kandidat pengontrol yang ditolak pustakanya dengan mengutip teksnya.
func EvilCandidate(t *testing.T, pc *webrtc.PeerConnection) {
	t.Helper()
	other, err := webrtc.NewAPI(webrtc.WithSettingEngine(NoNet())).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	if _, err := other.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := other.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: "candidate:1 1 udp 1 192.0.2.1 5000 typ host ufrag x\x1b[2K\u009bpalsu"})
}

// IcePacket = pesan ICE; signed = dengan MESSAGE-INTEGRITY, seperti dari browser dan FarGrip. Yang tidak: jawaban server STUN umum.
func IcePacket(signed bool) []byte {
	p := []byte{0, 1, 0, 0, 0x21, 0x12, 0xA4, 0x42, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	p = append(p, 0x80, 0x22, 0, 3, 'u', 'j', 'i', 0) // SOFTWARE, panjangnya bukan kelipatan 4
	if signed {
		p = append(append(p, 0, 8, 0, 20), make([]byte, 20)...)
	}
	p[3] = byte(len(p) - 20)
	return p
}
