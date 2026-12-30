//go:build windows

package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/media"
	"fargrip/internal/network"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/transfer"

	"github.com/gorilla/websocket"
	"github.com/pion/logging"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/webrtc/v4"
)

// endLimit = paling lama dari pencabutan sampai semua koneksi sesinya tertutup di tes ini. Biasanya jauh di bawah sedetik;
// disk di tes-tes ini macet terus, jadi yang menunggunya tetap ketahuan.
const endLimit = 5 * time.Second

// hungFile = file tujuan di disk yang tidak menjawab: Write baru kembali sesudah free ditutup.
type hungFile struct {
	in, free chan struct{}
	ended    atomic.Int32 // berapa kali dihapus + ditutup
}

func newHungFile(t *testing.T) *hungFile {
	f := &hungFile{in: make(chan struct{}), free: make(chan struct{})}
	t.Cleanup(f.answer)
	return f
}

func (f *hungFile) Write(b []byte) (int, error) { close(f.in); <-f.free; return len(b), nil }
func (f *hungFile) MarkWeb()                    {}
func (f *hungFile) Remove() error               { f.ended.Add(1); return nil }
func (f *hungFile) Close() error                { f.ended.Add(1); return nil }

// answer: disk-nya menjawab lagi.
func (f *hungFile) answer() {
	select {
	case <-f.free:
	default:
		close(f.free)
	}
}

// endMedia = encoder dengan sekian penonton, yang dianggap sudah jalan dengan pengaturannya: tidak ada ffmpeg yang dijalankan.
func endMedia(users int) *media.Media {
	m := &media.Media{Chosen: network.VideoSettings{FPS: 60, BitrateKbps: 5000}, Users: users}
	eff := m.EffLocked()
	m.Run = eff
	return m
}

// endSess = sesi layar yang terbuka di h dan dihitung sebagai penonton m, dengan satu tombol yang sedang ditahan.
func endSess(t *testing.T, h *Host, m *media.Media, sid string, cred proto.SessCred) *Session {
	t.Helper()
	pc, err := h.Api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	s := &Session{H: h, Sig: h.HubWS.Load(), Sid: sid, Pc: pc, Cred: cred, Media: m, View: Viewer{On: true}, Input: input.NewInput(nil, nil)}
	s.Input.Keys["ShiftLeft"] = true
	s.File = &FileRecv{H: h, In: s.Input, ReplyFn: func([]byte) {}}
	h.Mu.Lock()
	h.Sessions[sid] = s
	h.Mu.Unlock()
	return s
}

// stuckOn membuat penerima file s menulis ke disk yang tidak menjawab.
func stuckOn(t *testing.T, s *Session) *hungFile {
	f := newHungFile(t)
	s.File.cur = &transfer.Incoming{F: f, Path: "macet.bin", Size: 100}
	go s.File.Handle(webrtc.DataChannelMessage{Data: []byte("isi")})
	testkit.Soon(t, f.in, "file ujinya tidak ditulis")
	return f
}

// wantEnded: semua sesi di list keluar dari daftar, tombolnya dilepas, dan koneksinya tertutup dalam limit sejak start.
func wantEnded(t *testing.T, h *Host, list []*Session, start time.Time, limit time.Duration) {
	t.Helper()
	for {
		var left []string
		for _, s := range list {
			if st := s.Pc.ConnectionState(); sessionOf(h, s.Sid) != nil || !s.gone.Load() || st != webrtc.PeerConnectionStateClosed {
				left = append(left, fmt.Sprintf("%s (%s)", s.Sid, st))
			}
		}
		if len(left) == 0 {
			break
		}
		if time.Since(start) > limit {
			t.Fatalf("masih tersambung setelah %v: %s", limit, strings.Join(left, ", "))
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("%d sesi berakhir dalam %v", len(list), time.Since(start).Round(time.Millisecond))
	for _, s := range list {
		s.Input.Mu.Lock()
		if len(s.Input.Keys) != 0 {
			t.Errorf("%s: tombolnya tetap ditahan", s.Sid)
		}
		s.Input.Mu.Unlock()
	}
}

// wantDumped: file di disk yang macet baru dibuang sesudah disk-nya menjawab, sekali saja; aplikasi yang keluar menunggunya.
func wantDumped(t *testing.T, h *Host, f *hungFile) {
	t.Helper()
	quit := testkit.Background(func() { h.AbortFiles(time.Minute) })
	select {
	case <-quit:
		t.Error("aplikasi keluar tanpa menunggu file sesi yang sudah ditutup")
	case <-time.After(50 * time.Millisecond):
	}
	f.answer()
	testkit.Soon(t, quit, "file yang macet tidak dibuang")
	testkit.WaitFor(t, "sisa sesi yang macet selesai", func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return len(h.discarding) == 0 })
	if n := f.ended.Load(); n != 2 {
		t.Errorf("file yang macet dihapus dan ditutup %d kali", n)
	}
}

// Akses akun dicabut selagi disk salah satu sesinya macet: semua sesi akun langsung berakhir, sesi lewat password PC tetap
// jalan, dan loop pesan hub tetap melayani. Dulu sesi yang macet itu dan yang sesudahnya tetap memegang kendali.
func TestRevokeWithStuckDisk(t *testing.T) {
	for _, mode := range []string{"app", "host"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			srv, hub, _ := revokeHub(t)
			auth, key := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
			newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
			mine, _ := hub.Accts.Register(testkit.AcctMail, auth)
			tok, _, _ := hub.Accts.Login(testkit.AcctMail, auth)
			h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
				AcctEmail: testkit.AcctMail, AcctToken: tok, AcctKey: key}, mode)
			saveConfig(h.Cfg)
			runHubLoopFor(t, h)
			testkit.WaitFor(t, "terdaftar di hub", func() bool { return hub.Accts.Owns(testkit.AcctMail, testkit.HostIDForTest) && h.HubWS.Load() != nil })

			m := endMedia(7)
			var acct []*Session
			for i := range 6 {
				acct = append(acct, endSess(t, h, m, fmt.Sprint("sesi-akun-", i), proto.NewSessCred("acct", key)))
			}
			endSess(t, h, m, "sesi-password", proto.NewSessCred("pw", ""))
			f := stuckOn(t, acct[0])

			start := time.Now()
			if c, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth}); c != 200 {
				t.Fatalf("ganti password: %d %v", c, out)
			}
			wantEnded(t, h, acct, start, endLimit)
			if h.SessionCount() != 1 || sessionOf(h, "sesi-password") == nil {
				t.Errorf("%d sesi tersisa, seharusnya hanya sesi lewat password PC", h.SessionCount())
			}
			testkit.WaitFor(t, "loop pesan hub menjawab", func() bool { return goClient(t, testkit.WsBase(srv.URL), "pw", "rahasia1") == "ok" })
			acct[0].Close("sekali lagi", true)
			m.Mu.Lock()
			if m.Users != 1 {
				t.Errorf("penonton encoder: %d, seharusnya 1", m.Users)
			}
			m.Mu.Unlock()
			wantDumped(t, h, f)
		})
	}
}

// "Putuskan semua sesi" dari perangkat lain dilayani di loop pesan hub: selesai dan dijawab walau disk satu sesi macet.
func TestKickAllWithStuckDisk(t *testing.T) {
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	srv, _, _ := revokeHub(t)
	c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")
	h.HubWS.Store(proto.NewWS(c))
	m := endMedia(3)
	var list []*Session
	for i := range 3 {
		list = append(list, endSess(t, h, m, fmt.Sprint("sesi-", i), proto.NewSessCred("pw", "")))
	}
	f := stuckOn(t, list[1])
	start := time.Now()
	testkit.Soon(t, testkit.Background(func() {
		h.afterAuth(h.HubWS.Load(), proto.Msg{T: "connect", SID: "putuskan", Action: "kick"}, make([]byte, 32))
	}),
		"loop pesan hub tertahan")
	wantEnded(t, h, list, start, endLimit)
	wantDumped(t, h, f)
}

// Pencabutan akses akun dan "putuskan semua sesi" menutup sesinya bersamaan juga selagi hub tidak membaca: kabar lewat hub
// yang tertahan di satu sesi tidak menahan sesi lain, dan pemanggilnya meneruskan pekerjaannya setelah closeWait.
func TestCloseTogetherWithStuckHub(t *testing.T) {
	for name, end := range map[string]func(h *Host, asker *proto.WsConn){
		"akses akun dicabut": func(h *Host, _ *proto.WsConn) { h.acctRevoked("token", h.effHub(), "") },
		"putuskan semua": func(h *Host, asker *proto.WsConn) {
			h.afterAuth(asker, proto.Msg{T: "connect", SID: "putuskan", Action: "kick"}, make([]byte, 32))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			srv, _, _ := revokeHub(t)
			h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, AcctEmail: testkit.AcctMail, AcctToken: "token", AcctKey: "kunci"}, "app")
			hub := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client"))
			h.HubWS.Store(hub)
			asker := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")) // permintaannya datang lewat hub lain, mis. hub lokal
			m := endMedia(6)
			var list []*Session
			for i := range 6 {
				list = append(list, endSess(t, h, m, fmt.Sprint("sesi-", i), proto.NewSessCred("acct", "kunci")))
			}
			hub.Mu.Lock() // hub-nya macet: tidak ada kabar yang bisa keluar
			start := time.Now()
			back := testkit.Background(func() { end(h, asker) })
			defer func() { hub.Mu.Unlock(); testkit.Soon(t, back, "pemanggilnya tidak pernah selesai") }()
			wantEnded(t, h, list, start, time.Second)
			select {
			case <-back:
			case <-time.After(time.Until(start.Add(closeWait + time.Second))):
				t.Errorf("pemanggilnya masih tertahan hub yang macet setelah %v", closeWait+time.Second)
			}
		})
	}
}

// Jumlah sesi yang terakhir sampai di hub adalah jumlah yang sekarang, juga bila beberapa sesi berakhir bersamaan: kabar
// yang tertahan dihitung lagi saat gilirannya dikirim. Dulu dasbor di PC lain bisa tetap menulis "sedang mengendalikan".
func TestStatusLastCountIsCurrent(t *testing.T) {
	counts := make(chan int, 2)
	srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for range 2 {
			var m proto.Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			counts <- m.Count
		}
	})
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	ws := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)))
	h.HubWS.Store(ws)
	endSess(t, h, endMedia(1), "sesi-terakhir", proto.NewSessCred("pw", ""))
	ws.Mu.Lock()
	for range 2 {
		go h.reportStatus()
	}
	time.Sleep(100 * time.Millisecond) // keduanya sudah menunggu giliran
	h.Mu.Lock()
	clear(h.Sessions)
	h.Mu.Unlock()
	ws.Mu.Unlock()
	last := -1
	for range 2 {
		select {
		case last = <-counts:
		case <-time.After(10 * time.Second):
			t.Fatal("kabarnya tidak sampai ke hub")
		}
	}
	if last != 0 {
		t.Errorf("hub terakhir diberi tahu %d sesi, padahal tidak ada lagi", last)
	}
}

// farAPI memindahkan h ke jaringan tiruan, dan mengembalikan pembuat koneksi untuk pengontrolnya di sana: tidak bergantung pada adapter
// dan firewall mesin ini.
func farAPI(t *testing.T, h *Host) *webrtc.API {
	t.Helper()
	far, _ := farNet(t, h)
	return far
}

// farNet: seperti farAPI, beserta jaringannya. PC ini 10.0.0.1, pengontrolnya 10.0.0.2.
func farNet(t *testing.T, h *Host) (*webrtc.API, *vnet.Router) {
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
		api, e := NewAPI(se)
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
func dialFar(t *testing.T, s *Session, far *webrtc.API) (bye chan string) {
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

// Pengontrol sungguhan yang mengirim file ke disk yang tidak menjawab tidak menunda pemutusannya sendiri, dan hub yang berhenti
// membaca juga tidak: ia langsung dikabari lewat jalur langsung, lalu koneksinya ditutup.
func TestStuckUploadDoesNotDelayBye(t *testing.T) {
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	far := farAPI(t, h)
	s := endSess(t, h, endMedia(1), "sesi-macet", proto.NewSessCred("pw", ""))
	dc, err := s.Pc.CreateDataChannel("file", nil)
	if err != nil {
		t.Fatal(err)
	}
	f := newHungFile(t)
	s.File.dc, s.File.cur = dc, &transfer.Incoming{F: f, Path: "macet.bin", Size: 100}
	dc.OnMessage(func(msg webrtc.DataChannelMessage) { s.File.Handle(msg) })
	bye := dialFar(t, s, far)
	testkit.Soon(t, f.in, "file ujinya tidak sampai lewat koneksinya")

	srv, _, _ := revokeHub(t)
	s.Sig = proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client"))
	s.Sig.Mu.Lock() // hub-nya juga macet: alasannya hanya bisa sampai lewat jalur langsung
	start := time.Now()
	closing := testkit.Background(func() { s.Close("uji", true) })
	select {
	case r := <-bye:
		if r != "uji" {
			t.Errorf("kabarnya: %q", r)
		}
	case <-time.After(endLimit):
		t.Error("pengontrolnya tidak dikabari")
	}
	wantEnded(t, h, []*Session{s}, start, 2*time.Second) // byeFlush, ditambah kelonggaran untuk mesin yang sibuk
	s.Sig.Mu.Unlock()
	testkit.Soon(t, closing, "Close menunggu disk")
	wantDumped(t, h, f)
}
