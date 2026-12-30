package main

import (
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

func testPionLog(t *testing.T, env string) (*pionLog, *[]string) {
	for _, k := range []string{"ERROR", "WARN", "INFO", "DEBUG", "TRACE", "DISABLE"} {
		t.Setenv("PION_LOG_"+k, "")
		t.Setenv("PIONS_LOG_"+k, "")
	}
	t.Setenv("PION_LOG_WARN", env)
	lines := &[]string{}
	return newPionLog(func(l string) { *lines = append(*lines, l) }), lines
}

// Catatan pustaka WebRTC: satu baris bersih per galat, dipotong, dan dibatasi jumlahnya. Peringatan hanya bila diminta.
func TestPionLogLines(t *testing.T) {
	p, lines := testPionLog(t, "")
	now := time.Unix(1000, 0)
	p.now = func() time.Time { return now }
	l := p.NewLogger("ice")
	l.Warnf("tidak dicatat")
	l.Errorf("alamat %s ditolak", "x\x1b[2K\r\n2026/12/22 password\u202e")
	if len(*lines) != 1 || (*lines)[0] != "WebRTC ice ERROR: alamat x[2K2026/12/22 password ditolak" {
		t.Fatalf("%q", *lines)
	}
	l.Error(strings.Repeat("é", 5000))
	if n := len([]rune((*lines)[1])); n != pionLineMax+1 {
		t.Errorf("baris sepanjang %d huruf", n)
	}
	for range 500 {
		p.NewLogger("dtls").Error("lagi") // bagian lain, batas yang sama
	}
	if len(*lines) != pionPerMin+1 || !strings.Contains((*lines)[pionPerMin], "dilewati") {
		t.Errorf("%d baris dalam semenit, yang terakhir %q", len(*lines), (*lines)[len(*lines)-1])
	}
	now = now.Add(time.Minute)
	if l.Error("menit berikutnya"); len(*lines) != pionPerMin+2 {
		t.Errorf("menit berikutnya: %d baris", len(*lines))
	}

	p, lines = testPionLog(t, "mdns")
	p.NewLogger("ice").Warn("tidak dicatat")
	for range 50 {
		p.NewLogger("mdns").Warn("dicatat")
	}
	if len(*lines) != 50 || (*lines)[0] != "WebRTC mdns WARN: dicatat" {
		t.Errorf("PION_LOG_WARN=mdns: %d baris", len(*lines))
	}
}

type noNICs struct{ transport.Net }

func (noNICs) Interfaces() ([]*transport.Interface, error) { return nil, nil }

// noNet = tanpa kartu jaringan: tidak ada yang disambungkan, dan tesnya tidak bergantung pada mesinnya.
func noNet() (se webrtc.SettingEngine) {
	se.SetNet(noNICs{})
	se.SetICEMulticastDNSMode(1) // ice.MulticastDNSModeDisabled
	return se
}

// evilCandidate memberi pc kandidat pengontrol yang ditolak pustakanya dengan mengutip teksnya.
func evilCandidate(t *testing.T, pc *webrtc.PeerConnection) {
	t.Helper()
	other, err := webrtc.NewAPI(webrtc.WithSettingEngine(noNet())).NewPeerConnection(webrtc.Configuration{})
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

// Galat pustakanya sendiri, yang dipicu teks pengontrol berisi kode ESC, sampai sebagai satu baris bersih.
func TestPionLogRealError(t *testing.T) {
	p, lines := testPionLog(t, "")
	se := noNet()
	se.LoggerFactory = p
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	evilCandidate(t, pc)
	if len(*lines) != 1 || !strings.HasPrefix((*lines)[0], "WebRTC pc ERROR: ") || !strings.Contains((*lines)[0], "x[2Kpalsu") || strings.ContainsFunc((*lines)[0], unicode.IsControl) {
		t.Errorf("%q", *lines)
	}
}
