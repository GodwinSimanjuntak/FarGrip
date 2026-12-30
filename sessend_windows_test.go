//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
func (f *hungFile) markWeb()                    {}
func (f *hungFile) remove() error               { f.ended.Add(1); return nil }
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
func endMedia(users int) *Media {
	m := &Media{settings: VideoSettings{FPS: 60, BitrateKbps: 5000}, users: users}
	eff := m.effLocked()
	m.run = eff
	return m
}

// endSess = sesi layar yang terbuka di h dan dihitung sebagai penonton m, dengan satu tombol yang sedang ditahan.
func endSess(t *testing.T, h *Host, m *Media, sid string, cred sessCred) *Session {
	t.Helper()
	pc, err := h.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	s := &Session{h: h, sig: h.hubWS.Load(), sid: sid, pc: pc, cred: cred, media: m, view: viewer{on: true}, input: NewInput(nil, nil)}
	s.input.keys["ShiftLeft"] = true
	s.file = &fileRecv{h: h, in: s.input, replyFn: func([]byte) {}}
	h.mu.Lock()
	h.sessions[sid] = s
	h.mu.Unlock()
	return s
}

// stuckOn membuat penerima file s menulis ke disk yang tidak menjawab.
func stuckOn(t *testing.T, s *Session) *hungFile {
	f := newHungFile(t)
	s.file.cur = &incoming{f: f, path: "macet.bin", size: 100}
	go s.file.handle(webrtc.DataChannelMessage{Data: []byte("isi")})
	soon(t, f.in, "file ujinya tidak ditulis")
	return f
}

// wantEnded: semua sesi di list keluar dari daftar, tombolnya dilepas, dan koneksinya tertutup dalam limit sejak start.
func wantEnded(t *testing.T, h *Host, list []*Session, start time.Time, limit time.Duration) {
	t.Helper()
	for {
		var left []string
		for _, s := range list {
			if st := s.pc.ConnectionState(); h.session(s.sid) != nil || !s.gone.Load() || st != webrtc.PeerConnectionStateClosed {
				left = append(left, fmt.Sprintf("%s (%s)", s.sid, st))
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
		s.input.mu.Lock()
		if len(s.input.keys) != 0 {
			t.Errorf("%s: tombolnya tetap ditahan", s.sid)
		}
		s.input.mu.Unlock()
	}
}

// wantDumped: file di disk yang macet baru dibuang sesudah disk-nya menjawab, sekali saja; aplikasi yang keluar menunggunya.
func wantDumped(t *testing.T, h *Host, f *hungFile) {
	t.Helper()
	quit := background(func() { h.abortFiles(time.Minute) })
	select {
	case <-quit:
		t.Error("aplikasi keluar tanpa menunggu file sesi yang sudah ditutup")
	case <-time.After(50 * time.Millisecond):
	}
	f.answer()
	soon(t, quit, "file yang macet tidak dibuang")
	waitFor(t, "sisa sesi yang macet selesai", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.discarding) == 0 })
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
			auth, key := acctSecrets(acctMail, acctPwOld)
			newAuth, _ := acctSecrets(acctMail, acctPwNew)
			mine, _ := hub.accts.register(acctMail, auth)
			tok, _, _ := hub.accts.login(acctMail, auth)
			h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
				AcctEmail: acctMail, AcctToken: tok, AcctKey: key}, mode)
			h.cfg.save()
			runHubLoopFor(t, h)
			waitFor(t, "terdaftar di hub", func() bool { return hub.accts.owns(acctMail, testHostID) && h.hubWS.Load() != nil })

			m := endMedia(7)
			var acct []*Session
			for i := range 6 {
				acct = append(acct, endSess(t, h, m, fmt.Sprint("sesi-akun-", i), newSessCred("acct", key)))
			}
			endSess(t, h, m, "sesi-password", newSessCred("pw", ""))
			f := stuckOn(t, acct[0])

			start := time.Now()
			if c, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth}); c != 200 {
				t.Fatalf("ganti password: %d %v", c, out)
			}
			wantEnded(t, h, acct, start, endLimit)
			if h.sessionCount() != 1 || h.session("sesi-password") == nil {
				t.Errorf("%d sesi tersisa, seharusnya hanya sesi lewat password PC", h.sessionCount())
			}
			waitFor(t, "loop pesan hub menjawab", func() bool { return goClient(t, wsBase(srv.URL), "pw", "rahasia1") == "ok" })
			acct[0].Close("sekali lagi", true)
			m.mu.Lock()
			if m.users != 1 {
				t.Errorf("penonton encoder: %d, seharusnya 1", m.users)
			}
			m.mu.Unlock()
			wantDumped(t, h, f)
		})
	}
}

// "Putuskan semua sesi" dari perangkat lain dilayani di loop pesan hub: selesai dan dijawab walau disk satu sesi macet.
func TestKickAllWithStuckDisk(t *testing.T) {
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	srv, _, _ := revokeHub(t)
	c := hubDial(t, wsBase(srv.URL)+"/ws/client")
	h.hubWS.Store(newWS(c))
	m := endMedia(3)
	var list []*Session
	for i := range 3 {
		list = append(list, endSess(t, h, m, fmt.Sprint("sesi-", i), newSessCred("pw", "")))
	}
	f := stuckOn(t, list[1])
	start := time.Now()
	soon(t, background(func() {
		h.afterAuth(h.hubWS.Load(), Msg{T: "connect", SID: "putuskan", Action: "kick"}, make([]byte, 32))
	}),
		"loop pesan hub tertahan")
	wantEnded(t, h, list, start, endLimit)
	wantDumped(t, h, f)
}

// Pencabutan akses akun dan "putuskan semua sesi" menutup sesinya bersamaan juga selagi hub tidak membaca: kabar lewat hub
// yang tertahan di satu sesi tidak menahan sesi lain, dan pemanggilnya meneruskan pekerjaannya setelah closeWait.
func TestCloseTogetherWithStuckHub(t *testing.T) {
	for name, end := range map[string]func(h *Host, asker *wsConn){
		"akses akun dicabut": func(h *Host, _ *wsConn) { h.acctRevoked("token", h.effHub(), "") },
		"putuskan semua": func(h *Host, asker *wsConn) {
			h.afterAuth(asker, Msg{T: "connect", SID: "putuskan", Action: "kick"}, make([]byte, 32))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			srv, _, _ := revokeHub(t)
			h := revokeWinHost(t, &Config{ID: testHostID, AcctEmail: acctMail, AcctToken: "token", AcctKey: "kunci"}, "app")
			hub := newWS(hubDial(t, wsBase(srv.URL)+"/ws/client"))
			h.hubWS.Store(hub)
			asker := newWS(hubDial(t, wsBase(srv.URL)+"/ws/client")) // permintaannya datang lewat hub lain, mis. hub lokal
			m := endMedia(6)
			var list []*Session
			for i := range 6 {
				list = append(list, endSess(t, h, m, fmt.Sprint("sesi-", i), newSessCred("acct", "kunci")))
			}
			hub.mu.Lock() // hub-nya macet: tidak ada kabar yang bisa keluar
			start := time.Now()
			back := background(func() { end(h, asker) })
			defer func() { hub.mu.Unlock(); soon(t, back, "pemanggilnya tidak pernah selesai") }()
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
	srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for range 2 {
			var m Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			counts <- m.Count
		}
	})
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	ws := newWS(hubDial(t, wsBase(srv.URL)))
	h.hubWS.Store(ws)
	endSess(t, h, endMedia(1), "sesi-terakhir", newSessCred("pw", ""))
	ws.mu.Lock()
	for range 2 {
		go h.reportStatus()
	}
	time.Sleep(100 * time.Millisecond) // keduanya sudah menunggu giliran
	h.mu.Lock()
	clear(h.sessions)
	h.mu.Unlock()
	ws.mu.Unlock()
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
		api, e := newAPI(se)
		if err = errors.Join(err, e); err != nil {
			t.Fatal(err)
		}
		return api
	}
	h.api = apiAt("10.0.0.1")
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
	ctrl, err := s.pc.CreateDataChannel("ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.ctrl = ctrl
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
	link(s.pc, peer, func() (webrtc.SessionDescription, error) { return s.pc.CreateOffer(nil) })
	link(peer, s.pc, func() (webrtc.SessionDescription, error) { return peer.CreateAnswer(nil) })
	waitFor(t, "kanal ctrl terbuka", func() bool { return ctrl.ReadyState() == webrtc.DataChannelStateOpen })
	return bye
}

// Pengontrol sungguhan yang mengirim file ke disk yang tidak menjawab tidak menunda pemutusannya sendiri, dan hub yang berhenti
// membaca juga tidak: ia langsung dikabari lewat jalur langsung, lalu koneksinya ditutup.
func TestStuckUploadDoesNotDelayBye(t *testing.T) {
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	far := farAPI(t, h)
	s := endSess(t, h, endMedia(1), "sesi-macet", newSessCred("pw", ""))
	dc, err := s.pc.CreateDataChannel("file", nil)
	if err != nil {
		t.Fatal(err)
	}
	f := newHungFile(t)
	s.file.dc, s.file.cur = dc, &incoming{f: f, path: "macet.bin", size: 100}
	dc.OnMessage(func(msg webrtc.DataChannelMessage) { s.file.handle(msg) })
	bye := dialFar(t, s, far)
	soon(t, f.in, "file ujinya tidak sampai lewat koneksinya")

	srv, _, _ := revokeHub(t)
	s.sig = newWS(hubDial(t, wsBase(srv.URL)+"/ws/client"))
	s.sig.mu.Lock() // hub-nya juga macet: alasannya hanya bisa sampai lewat jalur langsung
	start := time.Now()
	closing := background(func() { s.Close("uji", true) })
	select {
	case r := <-bye:
		if r != "uji" {
			t.Errorf("kabarnya: %q", r)
		}
	case <-time.After(endLimit):
		t.Error("pengontrolnya tidak dikabari")
	}
	wantEnded(t, h, []*Session{s}, start, 2*time.Second) // byeFlush, ditambah kelonggaran untuk mesin yang sibuk
	s.sig.mu.Unlock()
	soon(t, closing, "Close menunggu disk")
	wantDumped(t, h, f)
}

// Windows di PC ini dimatikan, dari pengontrol atau dari Start: pengontrol layar dan Terminal langsung diberi tahu, jadi jendelanya
// tertutup tanpa mencoba menyambung ulang. Dimulai ulang, atau penggunanya hanya keluar: tidak ada yang dikabari, karena mereka
// menyambung ulang sendiri begitu PC-nya siap.
func TestShutdownEndsSessions(t *testing.T) {
	const logoff, closeApp = 0x80000000, 1
	ends := func(why uintptr) func(h *Host, s *Session) {
		return func(h *Host, _ *Session) { appClose(h, false, mainWin, wmEndSession, 1, why) }
	}
	for _, c := range []struct {
		name    string
		restart bool
		do      func(h *Host, s *Session)
		told    bool
	}{
		{"Shutdown di jendela sesi", false, func(_ *Host, s *Session) { s.onCtrl([]byte(`{"t":"power","action":"shutdown"}`)) }, true},
		{"Restart di jendela sesi", false, func(_ *Host, s *Session) { s.onCtrl([]byte(`{"t":"power","action":"restart"}`)) }, false},
		{"Start, Shut down", false, ends(0), true},
		{"Start, Restart", true, ends(0), false},
		{"pengguna keluar", false, ends(logoff), false},
		{"pemasang program lain", false, ends(closeApp), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("BD_POWER_DRYRUN", "1")
			setVar(t, &windowsRestarts, func() bool { return c.restart })
			h, _, _ := afterHost(t)
			far := farAPI(t, h)
			r, x := afterOpen(t, h, "sesi-r", ""), afterOpen(t, h, "sesi-t", "")
			x.term, x.view.on = &termSess{s: x}, false
			byes := []chan string{dialFar(t, r, far), dialFar(t, x, far)}
			start := time.Now()
			c.do(h, r)
			for i, bye := range byes {
				select {
				case why := <-bye:
					if !c.told || why != byeOff {
						t.Errorf("pengontrol %d dikabari %q", i, why)
					}
				case <-time.After(map[bool]time.Duration{true: 5 * time.Second, false: 300 * time.Millisecond}[c.told]):
					if c.told {
						t.Errorf("pengontrol %d tidak diberi tahu", i)
					}
				}
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("Windows menunggu %v", d)
			}
			if c.told {
				waitUntil("sesinya selesai", t, func() bool { return h.sessionCount() == 0 })
			} else if n := h.sessionCount(); n != 2 {
				t.Errorf("tersisa %d sesi", n)
			}
		})
	}
	lastOffEvent() // log Windows di mesin ini: apa pun isinya, tidak boleh menggagalkan
}

// Orang di PC ini menutup FarGrip: pengontrol layar dan Terminal sudah tahu sebelum prosesnya berhenti, jadi jendelanya langsung tertutup,
// dan yang menunggu sesi berakhir (password baru, kunci PC) dikerjakan. Dimulai ulang: tidak ada yang dikabari, karena mereka menyambung
// ulang sendiri ke proses yang baru.
func TestQuitTellsControllers(t *testing.T) {
	for name, restart := range map[string]bool{"ditutup": false, "dimulai ulang": true} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			far := farAPI(t, h)
			r, x := afterOpen(t, h, "sesi-r", ""), afterOpen(t, h, "sesi-t", "")
			x.term, x.view.on = &termSess{s: x}, false
			byes := []chan string{dialFar(t, r, far), dialFar(t, x, far)}
			appClose(h, restart, mainWin, wmDestroy, 0) // begitu ini kembali prosesnya berhenti
			for i, bye := range byes {
				select {
				case why := <-bye:
					if restart || why != byeQuit {
						t.Errorf("pengontrol %d dikabari %q", i, why)
					}
				default:
					if !restart {
						t.Errorf("pengontrol %d belum tahu waktu prosesnya berhenti", i)
					}
				}
			}
			if n := h.sessionCount(); (n == 2) != restart || !restart && n != 0 {
				t.Errorf("tersisa %d sesi", n)
			}
			if restart {
				wantAfter(t, h, locks, name, pwOnce, 0)
			} else {
				wantAfter(t, h, locks, name, pwOnce, 1)
			}
		})
	}
}
