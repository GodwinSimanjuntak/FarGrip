package app

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"fargrip/internal/host"
	"fargrip/internal/input"
	"fargrip/internal/lend"
	"fargrip/internal/media"
	"fargrip/internal/network"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"github.com/pion/logging"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/webrtc/v4"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/lend/camsetup_windows_test.go

// testCamSetup melewati tes yang memasang kamera virtual sungguhan di mesin ini, kecuali diminta (CI): butuh build tag kameraembed dan izin
// Administrator, dan hanya di mesin tanpa OBS Studio.
func testCamSetup(t *testing.T) lend.WinCam {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_PASANG_KAMERA") == "" {
		t.Skip("memasang kamera virtual di mesin ini: hanya dengan FARGRIP_UJI_PASANG_KAMERA=1")
	}
	if !lend.HasCamFiles() || !winapi.IsElevated() {
		t.Fatal("butuh -tags kameraembed dan izin Administrator")
	}
	w := lend.NewWinCam()
	for _, d := range lend.CamDLLs {
		if r := w.Reg(d.Bits); r.Path != "" && !w.Ours(r.Path) {
			t.Skipf("kamera virtual program lain terpasang di sini: %s", r.Path)
		}
	}
	t.Cleanup(lend.RemoveCamera)
	return w
}

// from internal/host/fsrecv_windows_test.go

// fakeFileRecv = penerima kanal file tanpa WebRTC: jawaban ditampung untuk diperiksa.
type fakeFileRecv struct {
	*host.FileRecv
	mu  sync.Mutex
	out []map[string]any
}

func newFakeFileRecv() *fakeFileRecv {
	f := &fakeFileRecv{FileRecv: &host.FileRecv{H: &host.Host{}, In: input.NewInput(nil, nil)}}
	f.ReplyFn = func(b []byte) {
		var m map[string]any
		json.Unmarshal(b, &m)
		f.mu.Lock()
		f.out = append(f.out, m)
		f.mu.Unlock()
	}
	return f
}

func (f *fakeFileRecv) msg(v map[string]any) {
	b, _ := json.Marshal(v)
	f.Handle(webrtc.DataChannelMessage{IsString: true, Data: b})
}

func (f *fakeFileRecv) data(s string) { f.Handle(webrtc.DataChannelMessage{Data: []byte(s)}) }

// during menjalankan fn dan mengembalikan semua jawaban yang keluar selama itu.
func (f *fakeFileRecv) during(fn func()) []map[string]any {
	f.mu.Lock()
	n := len(f.out)
	f.mu.Unlock()
	fn()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.out[n:]...)
}

// ask mengirim pesan-pesan itu (teks = isi file) dan mengembalikan semua jawabannya. Untuk pesan yang dijawab seketika.
func (f *fakeFileRecv) ask(msgs ...any) []map[string]any {
	return f.during(func() {
		for _, m := range msgs {
			if s, ok := m.(string); ok {
				f.data(s)
			} else {
				f.msg(m.(map[string]any))
			}
		}
	})
}

// wait = jawaban bertipe t untuk id (semua halamannya, sampai last), paling lama 5 detik.
func (f *fakeFileRecv) wait(t *testing.T, typ, id string) []map[string]any {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		var got []map[string]any
		done := false
		for _, m := range f.out {
			if m["t"] == typ && m["id"] == id {
				got = append(got, m)
				if m["err"] != nil || m["last"] == true || typ == "mkdir" {
					done = true
				}
			}
		}
		f.mu.Unlock()
		if done {
			return got
		}
	}
	t.Fatalf("tidak ada jawaban %s %s", typ, id)
	return nil
}

// from internal/host/sessend_windows_test.go

// endMedia = encoder dengan sekian penonton, yang dianggap sudah jalan dengan pengaturannya: tidak ada ffmpeg yang dijalankan.
func endMedia(users int) *media.Media {
	m := &media.Media{Chosen: network.VideoSettings{FPS: 60, BitrateKbps: 5000}, Users: users}
	eff := m.EffLocked()
	m.Run = eff
	return m
}

// endSess = sesi layar yang terbuka di h dan dihitung sebagai penonton m, dengan satu tombol yang sedang ditahan.
func endSess(t *testing.T, h *host.Host, m *media.Media, sid string, cred proto.SessCred) *host.Session {
	t.Helper()
	pc, err := h.Api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	s := &host.Session{H: h, Sig: h.HubWS.Load(), Sid: sid, Pc: pc, Cred: cred, Media: m, View: host.Viewer{On: true}, Input: input.NewInput(nil, nil)}
	s.Input.Keys["ShiftLeft"] = true
	s.File = &host.FileRecv{H: h, In: s.Input, ReplyFn: func([]byte) {}}
	h.Mu.Lock()
	h.Sessions[sid] = s
	h.Mu.Unlock()
	return s
}

// farAPI memindahkan h ke jaringan tiruan, dan mengembalikan pembuat koneksi untuk pengontrolnya di sana: tidak bergantung pada adapter
// dan firewall mesin ini.
func farAPI(t *testing.T, h *host.Host) *webrtc.API {
	t.Helper()
	far, _ := farNet(t, h)
	return far
}

// farNet: seperti farAPI, beserta jaringannya. PC ini 10.0.0.1, pengontrolnya 10.0.0.2.
func farNet(t *testing.T, h *host.Host) (*webrtc.API, *vnet.Router) {
	t.Helper()
	wan, err := vnet.NewRouter(&vnet.RouterConfig{CIDR: "10.0.0.0/24", LoggerFactory: logging.NewDefaultLoggerFactory()})
	if err != nil {
		t.Fatal(err)
	}
	apiAt := func(ip string) *webrtc.API {
		n, err := vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{ip}})
		if err == nil {
			err = wan.AddNet(n)
		}
		se := webrtc.SettingEngine{}
		se.SetNet(n)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		api, e := host.NewAPI(se)
		if err = errors.Join(err, e); err != nil {
			t.Fatal(err)
		}
		return api
	}
	h.Api = apiAt("10.0.0.1")
	far := apiAt("10.0.0.2")
	if err := wan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wan.Stop() })
	return far, wan
}

// dialFar menyambungkan s dengan pengontrol dari far lewat kanal ctrl dan kanal lain yang sudah dibuat. bye = sebab yang dikabarkan ke
// pengontrol itu.
func dialFar(t *testing.T, s *host.Session, far *webrtc.API) (bye chan string) {
	t.Helper()
	ctrl, err := s.Pc.CreateDataChannel("ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Ctrl = ctrl
	peer, err := far.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	bye = make(chan string, 4)
	peer.OnDataChannel(func(d *webrtc.DataChannel) {
		if d.Label() == "file" {
			d.OnOpen(func() { d.Send([]byte("isi")) })
			return
		}
		d.OnMessage(func(msg webrtc.DataChannelMessage) {
			var m struct{ T, Reason string }
			if json.Unmarshal(msg.Data, &m); m.T == "bye" {
				bye <- m.Reason
			}
		})
	})
	link := func(from, to *webrtc.PeerConnection, make func() (webrtc.SessionDescription, error)) {
		t.Helper()
		ready := webrtc.GatheringCompletePromise(from)
		sd, err := make()
		if err == nil {
			err = from.SetLocalDescription(sd)
		}
		if err != nil {
			t.Fatal(err)
		}
		<-ready
		if err := to.SetRemoteDescription(*from.LocalDescription()); err != nil {
			t.Fatal(err)
		}
	}
	link(s.Pc, peer, func() (webrtc.SessionDescription, error) { return s.Pc.CreateOffer(nil) })
	link(peer, s.Pc, func() (webrtc.SessionDescription, error) { return peer.CreateAnswer(nil) })
	testkit.WaitFor(t, "kanal ctrl terbuka", func() bool { return ctrl.ReadyState() == webrtc.DataChannelStateOpen })
	return bye
}

// from internal/lend/virtcam_windows_test.go

// testOBSCam menyiapkan kamera virtual OBS yang asli di PC ini, dan memasangnya dulu bila belum ada.
func testOBSCam(t *testing.T) {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_KAMERA_OBS") == "" {
		t.Skip("mengisi kamera virtual PC ini: hanya dengan FARGRIP_UJI_KAMERA_OBS=1")
	}
	if b64, _ := lend.CamInstalled(); !b64 {
		if have, err := lend.SetupCam(testCamSetup(t)); err != nil {
			t.Fatalf("kamera virtual tidak terpasang: %v %v", have, err)
		}
	}
	if err := lend.CamPrepare(); err != nil {
		t.Fatal(err)
	}
}
