package hub

import (
	"bytes"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

// DEP-01: celah di Go dan golang.org/x/net yang bisa dipicu pihak luar tanpa login. Perbaikannya ada di go.mod, jadi tes
// ini gagal bila versinya turun lagi. Celah yang baru diumumkan ditangkap job "celah" di .github/workflows/ci.yml.

// brokenMDNS = paket mDNS 30 byte berisi satu rekaman (tipe 64 = SVCB, 65 = HTTPS) yang mengaku lebih panjang dari
// paketnya. Yang SVCB juga dikirim di UJI-MANUAL.md.
func brokenMDNS(typ byte) []byte {
	return []byte{
		0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, // kepala: jawaban berisi 1 rekaman
		0, 0, typ, 0, 1, 0, 0, 0, 0, // nama ".", tipe, kelas IN, TTL 0
		0xEA, 0x67, // panjang isi: mengaku 60007 byte
		0, 0, 0, // prioritas 0, tujuan "."
		0, 1, 0xEA, 0x60, // parameter 1: mengaku 60000 byte
	}
}

// Selama ada sesi, pustaka WebRTC di host mendengarkan mDNS (224.0.0.251:5353) dan mengurai setiap paket dari jaringan
// lokal dengan Message.Unpack tanpa recover: panic di sana mematikan seluruh proses host. Sebelum x/net 0.56.0, satu
// paket brokenMDNS sudah cukup (GO-2026-5942).
func TestMDNSBrokenRecordRejected(t *testing.T) {
	for name, typ := range map[string]byte{"SVCB": 64, "HTTPS": 65} {
		t.Run(name, func(t *testing.T) {
			buf := make([]byte, 1472) // seperti buffer terima pustakanya: lebih besar dari paket, lebih kecil dari pengakuannya
			n := copy(buf, brokenMDNS(typ))
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("satu paket mDNS mematikan host: %v", r)
				}
			}()
			var m dnsmessage.Message
			if err := m.Unpack(buf[:n]); err == nil {
				t.Error("rekaman rusak diterima")
			}
		})
	}
}

// Paket yang sama ke soket multicast sungguhan yang dibuka pustakanya. Proses yang tetap hidup belum membuktikan apa pun:
// kalau paketnya tidak sampai, versi lama pun selamat. Karena itu tes ini baru lulus bila pustakanya mencatat bahwa paket
// itu ditolak, dan dilewati bila catatan itu tidak pernah muncul. Dengan x/net lama, panic-nya di goroutine pustaka dan
// mematikan seluruh proses tes, persis seperti host.
func TestMDNSSocketRejectsBrokenPacket(t *testing.T) {
	var lg syncLog
	var se webrtc.SettingEngine
	se.LoggerFactory = &logging.DefaultLoggerFactory{Writer: &lg, DefaultLogLevel: logging.LogLevelWarn}
	// Loopback ditambahkan ke kartu lain, bukan satu-satunya: MTU-nya di Windows tak terbatas (-1 di Go), dan pustakanya
	// menolak mendengarkan bila tidak ada kartu dengan MTU biasa.
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4}) // di mesin tanpa IPv6 pustakanya mematikan mDNS
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.CreateDataChannel("uji", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pc.CreateOffer(nil); err != nil { // membuka soket mDNS-nya
		t.Fatal(err)
	}

	// hanya lewat kartu loopback: paketnya tidak keluar dari mesin ini, dan firewall atau VPN tidak berpengaruh
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = errors.New("tidak ada kartu loopback")
	ifs, _ := net.Interfaces()
	for i := range ifs {
		if ifs[i].Flags&net.FlagLoopback != 0 {
			err = ipv4.NewPacketConn(c).SetMulticastInterface(&ifs[i])
			break
		}
	}
	for end := time.Now().Add(5 * time.Second); err == nil && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(lg.String(), "SVCB record") {
			return
		}
		_, err = c.WriteTo(brokenMDNS(64), &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353})
	}
	t.Skipf("paketnya tidak sampai ke pustaka di mesin ini, jadi tidak ada yang terbukti (galat kirim: %v). Catatan pustakanya:\n%s", err, &lg)
}

// syncLog = penampung catatan yang ditulis dari goroutine lain.
type syncLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Satu pesan WebSocket sebesar batas hub (1 MB) dari klien yang belum membuktikan apa pun tidak boleh memakan jutaan
// alokasi. Di Go 1.27.0 sampai 1.27.4, encoding/json membuat galat lengkap untuk setiap nilai yang salah tipe lalu
// membuangnya (GO-2026-7038): 2 juta alokasi, ±120 MB, untuk pesan ini. Dengan Go 1.27.5 tidak sampai seribu.
func TestHubBadJSONStaysCheap(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	c := testkit.HubDial(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/host") // jalan pengontrol menolak pesan di atas clientMsgMax tanpa mengurainya
	msg := []byte(`{"t":"register","macs":[1` + strings.Repeat(",1", 500_000) + `]}`)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := c.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, _, err := c.ReadMessage(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("hub harus menutup koneksi yang pesannya tidak bisa diurai: %v", err)
	}
	runtime.ReadMemStats(&after)
	if n := after.Mallocs - before.Mallocs; n > 100_000 {
		t.Errorf("satu pesan %d byte memakan %d alokasi (%d MB)", len(msg), n, (after.TotalAlloc-before.TotalAlloc)>>20)
	}
}
