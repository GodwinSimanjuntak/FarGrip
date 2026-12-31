package host

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/proto"
	"fargrip/internal/service"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// fakeConsole mengganti pembaca sesi konsol: tes menentukan siapa yang sedang masuk ke Windows. user (boleh nil) memberi
// tokennya. Yang ditanyakan harus sesi yang terakhir dibaca sebagai sesi yang tampil di layar.
func fakeConsole(t *testing.T, user func() windows.Token) (set func(config.ConsoleUser)) {
	t.Helper()
	var now atomic.Pointer[config.ConsoleUser]
	now.Store(&config.ConsoleUser{Err: errors.New("belum disetel")})
	var shown atomic.Uint32
	read := config.ConsoleSession
	testkit.SetVar(t, &config.ConsoleSession, func() uint32 { shown.Store(read()); return shown.Load() })
	testkit.SetVar(t, &config.ConsoleState, func(session uint32) (config.ConsoleUser, windows.Token) {
		if session != shown.Load() {
			return config.ConsoleUser{Err: fmt.Errorf("yang ditanyakan sesi %d, yang tampil %d", session, shown.Load())}, 0
		}
		c := *now.Load()
		if c.SID == "" || user == nil {
			return c, 0
		}
		return c, user()
	})
	return func(c config.ConsoleUser) { now.Store(&c) }
}

// ---------- layanan ----------

// Pengawas layanan menjalankan host SYSTEM di layar login dan di sesi pemiliknya saja. Yang sedang jalan dihentikan begitu orang
// lain masuk, juga di sesi yang sama, dan sebabnya ditulis sekali. Yang menahan host.json, baik pengguna biasa (berkas versi lama)
// maupun program Administrator, tidak menahan pengawasnya, dan tidak mengubah keputusannya.
func TestSuperviseHost(t *testing.T) {
	hostFolder(t)
	if service.UserHostRunning() {
		t.Skip("FarGrip sedang jalan di PC ini, jadi host SYSTEM memang tidak dijalankan")
	}
	testPipe(t, testkit.PipePrefixForTest)
	testkit.SetVar(t, &service.SysHostPause, time.Millisecond)
	var session atomic.Uint32
	testkit.SetVar(t, &config.ConsoleSession, session.Load)
	console := fakeConsole(t, nil)
	type host struct {
		h     windows.Handle
		alive func() bool
	}
	ready, hosts := make(chan host, 10), make(chan host, 10)
	for range cap(ready) {
		p, h := testkit.Sleeper(t, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE)
		watch, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { windows.CloseHandle(watch) })
		ready <- host{h, func() bool { return service.ProcAlive(watch) }}
	}
	testkit.SetVar(t, &service.StartInSession, func(sid uint32, args string) (windows.Handle, error) {
		if args != "host -system" {
			return 0, errors.New("agen tidak diuji di sini")
		}
		if sid != session.Load() {
			t.Errorf("host SYSTEM dijalankan di sesi %d, yang tampil %d", sid, session.Load())
		}
		p := <-ready
		hosts <- p
		return p.h, nil
	})
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	setOwner := func(sid string) {
		t.Helper()
		if err := writeHostJSON(owned(sid, "pw")); err != nil {
			t.Fatal(err)
		}
	}
	const session1, session2 = 1, 2
	session.Store(session1)
	login := config.ConsoleUser{Nobody: true}
	console(login)
	writeOldHost(t, testkit.AsJSON(t, owned(testkit.SidA, "pw"))) // baru saja naik versi
	release := holdQuiet(t, oldHostPath())
	stop, poke, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { service.SuperviseAgent(stop, poke); close(done) }()
	defer func() { <-done }()
	defer close(stop)
	defer func() { release() }() // pengawas yang tertahan juga harus bisa berhenti
	var cur host
	// round menjalankan setidaknya satu putaran pengawas dengan keadaan yang sekarang.
	round := func() {
		for range 2 {
			select {
			case poke <- struct{}{}: // diterima begitu putaran yang sedang jalan selesai
			case <-time.After(20 * time.Second):
				t.Fatal("pengawas menggantung")
			}
		}
	}
	served := func(what string) {
		t.Helper()
		round()
		if cur.alive != nil && cur.alive() {
			t.Fatalf("%s: host SYSTEM yang tadi masih jalan", what)
		}
		for i := 0; len(hosts) == 0; i++ { // ada jeda antara dua kali menjalankannya
			if i == 100 {
				t.Fatalf("%s: host SYSTEM tidak dijalankan", what)
			}
			time.Sleep(10 * time.Millisecond)
			round()
		}
		cur = <-hosts
	}
	kept := func(what string) {
		t.Helper()
		round()
		if !cur.alive() || len(hosts) > 0 {
			t.Fatalf("%s: host SYSTEM dihentikan", what)
		}
	}
	refused := func(what string) {
		t.Helper()
		round()
		for i := 0; cur.alive != nil && cur.alive(); i++ { // di disk yang lambat, host.json yang baru diganti baru terbaca belakangan
			if i == 20 {
				t.Fatalf("%s: host SYSTEM tetap jalan", what)
			}
			round()
		}
		for range 10 { // jauh lebih lama dari jeda itu
			time.Sleep(10 * time.Millisecond)
			round()
		}
		if len(hosts) > 0 {
			t.Fatalf("%s: host SYSTEM dijalankan", what)
		}
	}
	// held menjalankan beberapa putaran selagi host.json ditahan. Pengawas tidak ikut tertahan: ia juga menjaga agen layar kunci.
	held := func(what string) {
		t.Helper()
		start := time.Now()
		for range 3 {
			round()
		}
		if d := time.Since(start); d > 8*time.Second { // Windows Server 2025 mencabut sendiri oplock yang 10 detik tidak dijawab
			t.Errorf("%s: pengawas tertahan %v", what, d)
		}
	}
	held("host.json ditahan sejak layanannya mulai")
	if len(hosts) > 0 {
		t.Fatal("host SYSTEM dijalankan, padahal pemiliknya belum diketahui")
	}
	release()
	served("host.json dilepas")
	if err := config.WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	refused("belum ada identitas")
	if r := syncAs(testkit.SidA, identity("pw")); r != "ok" {
		t.Fatal(r)
	}
	served("layar login")
	console(config.ConsoleUser{SID: testkit.SidA})
	kept("pemilik masuk di sesi itu")
	console(config.ConsoleUser{SID: testkit.SidA, Locked: true})
	kept("pemilik mengunci PC-nya")
	console(config.ConsoleUser{SID: testkit.SidB})
	refused("orang lain masuk di sesi itu")
	console(login)
	served("orang itu keluar")
	release = sync.OnceFunc(testkit.MustHold(t, config.HostJSONPath(), holdAlone))
	held("host.json ditahan lagi")
	kept("host.json ditahan lagi")
	release()
	round() // hasil pembacaan yang tadi tertahan
	console(config.ConsoleUser{Err: errors.New("Access is denied.")})
	refused("tidak terbaca siapa yang masuk")
	console(config.ConsoleUser{SID: testkit.SidA})
	served("pemilik masuk")
	for i := range 3 { // aplikasinya dibuka: port dasbornya ditunggu (openPort), jadi host SYSTEM berhenti tanpa menunggu putaran biasa (2 detik)
		app, err := windows.CreateMutex(nil, false, winapi.Utf16(`Global\FarGripUserApp`))
		if err != nil {
			t.Fatal(err)
		}
		from := time.Now()
		for cur.alive() && time.Since(from) < 5*time.Second {
			time.Sleep(5 * time.Millisecond)
		}
		if took := time.Since(from); took > time.Second {
			t.Errorf("aplikasinya dibuka (%d): host SYSTEM baru berhenti sesudah %v", i, took)
		}
		windows.CloseHandle(app)
		served("aplikasinya ditutup")
	}
	console(config.ConsoleUser{SID: testkit.SidB})
	session.Store(session2)
	refused("sesi orang lain tampil")
	setOwner(testkit.SidB)
	served("pemiliknya diganti menjadi orang itu")
	session.Store(session1)
	served("pemiliknya pindah sesi")
	setOwner("")
	refused("belum ada pemilik")
	console(login)
	served("layar login, belum ada pemilik")

	log.SetOutput(os.Stderr)
	for line, want := range map[string]int{
		"yang sedang masuk ke Windows " + testkit.SidB + ", bukan pemiliknya (" + testkit.SidA + ")": 2,
		"tidak terbaca: Access is denied.": 1,
		"pemiliknya belum tercatat":        1,
		"belum mengirim identitas":         1,
	} {
		if n := strings.Count(out.String(), line); n != want {
			t.Errorf("%q ditulis %d kali, harusnya %d:\n%s", line, n, want, &out)
		}
	}
}

// Host SYSTEM dijalankan di sesi yang penggunanya diperiksa, juga bila sesi yang tampil berganti di tengah putaran.
func TestSuperviseSession(t *testing.T) {
	hostFolder(t)
	if service.UserHostRunning() {
		t.Skip("FarGrip sedang jalan di PC ini, jadi host SYSTEM memang tidak dijalankan")
	}
	testPipe(t, testkit.PipePrefixForTest)
	testkit.SetVar(t, &service.SysHostPause, time.Millisecond)
	if err := writeHostJSON(owned(testkit.SidA, "pw")); err != nil {
		t.Fatal(err)
	}
	var shown, asked atomic.Uint32
	testkit.SetVar(t, &config.ConsoleSession, func() uint32 { return shown.Add(1) }) // setiap kali ditanya sudah sesi lain
	testkit.SetVar(t, &config.ConsoleState, func(session uint32) (config.ConsoleUser, windows.Token) {
		asked.Store(session)
		return config.ConsoleUser{SID: testkit.SidA}, 0
	})
	started := make(chan [2]uint32, 100) // sesi yang terakhir diperiksa, dan sesi tempat host SYSTEM-nya dijalankan
	testkit.SetVar(t, &service.StartInSession, func(sid uint32, args string) (windows.Handle, error) {
		if args == "host -system" {
			started <- [2]uint32{asked.Load(), sid}
		}
		return 0, errors.New("proses uji tidak bisa dijalankan")
	})
	stop, poke, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { service.SuperviseAgent(stop, poke); close(done) }()
	defer func() { <-done }()
	defer close(stop)
	select {
	case got := <-started:
		if got[0] != got[1] {
			t.Errorf("yang diperiksa sesi %d, host SYSTEM dijalankan di sesi %d", got[0], got[1])
		}
	case <-time.After(20 * time.Second):
		t.Error("host SYSTEM tidak dijalankan")
	}
}

// ---------- host SYSTEM ----------

// wsPair = sambungan host ke hub untuk tes: yang dikirim host lewat ws dibaca next.
func wsPair(t *testing.T) (ws *proto.WsConn, next func() proto.Msg) {
	t.Helper()
	got := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
		}
		got <- c
	}))
	t.Cleanup(srv.Close)
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	ws = proto.NewWS(<-got)
	t.Cleanup(ws.Close)
	return ws, func() (m proto.Msg) {
		t.Helper()
		client.SetReadDeadline(time.Now().Add(20 * time.Second))
		if err := client.ReadJSON(&m); err != nil {
			t.Fatalf("host tidak menjawab: %v", err)
		}
		return m
	}
}

// Host SYSTEM memeriksa siapa yang sedang masuk pada tiap permintaan, sebelum layar, terminal, aksi daya, putuskan semua, maupun kunci
// bangun. Yang belum membuktikan apa pun tidak diberi tahu keadaan PC-nya. Token yang diminta untuk itu ditutup lagi: layanan memintanya tiap
// 2 detik.
func TestSystemHostOwner(t *testing.T) {
	testkit.SetVar(t, &config.SystemMode, true)
	lent := lentTokens{from: testkit.OwnToken(t)}
	console := fakeConsole(t, lent.lend(t))
	ws, next := wsPair(t)
	h := &Host{Cfg: &config.Config{Verify: "ask", AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}, owner: testkit.SidA, Sessions: map[string]*Session{}, Asking: map[string]bool{}}
	key := []byte("kunci sesi")
	other, unread := config.ConsoleUser{SID: testkit.SidB}, config.ConsoleUser{Err: errors.New("Access is denied.")}
	owner, locked, nobody := config.ConsoleUser{SID: testkit.SidA}, config.ConsoleUser{SID: testkit.SidA, Locked: true}, config.ConsoleUser{Nobody: true}
	const power = "uji-daya" // bukan aksi daya sungguhan: yang lolos pemeriksaan dijalankan di PC ini
	for _, c := range []struct {
		what    string
		console config.ConsoleUser
		action  string
		ke      []byte
		want    string
	}{
		{"layar, orang lain masuk", other, "", key, "reject other-user"},
		{"terminal, orang lain masuk", other, "term", key, "reject other-user"},
		{"putuskan semua, orang lain masuk", other, "kick", key, "reject other-user"},
		{"aksi daya, orang lain masuk", other, power, key, "reject other-user"},
		{"putuskan semua, tidak terbaca", unread, "kick", key, "reject internal"},
		{"putuskan semua, layar login", nobody, "kick", key, "done kick"},
		{"putuskan semua, pemilik", owner, "kick", key, "done kick"},
		{"putuskan semua, pemilik mengunci PC-nya", locked, "kick", key, "done kick"},
		{"aksi daya, pemilik", owner, power, key, "reject bad-action"},
		{"layar, pemilik", owner, "", key, "reject no-video"}, // lolos pemeriksaan; di sini tidak ada encoder
		{"kunci bangun, orang lain masuk", other, wake.WakeKeyAction, key, "reject other-user"},
		{"kunci bangun, tidak terbaca", unread, wake.WakeKeyAction, key, "reject internal"},
		{"kunci bangun, layar login", nobody, wake.WakeKeyAction, key, "done " + wake.WakeKeyAction},
		{"kunci bangun, pemilik mengunci PC-nya", locked, wake.WakeKeyAction, key, "done " + wake.WakeKeyAction},
		{"daftar aplikasi, orang lain masuk", other, AppsAction, key, "reject other-user"},
		{"daftar aplikasi, layar login", nobody, AppsAction, key, "reject no-user"},
		{"minta izin tanpa password, orang lain masuk", other, "", nil, "reject need-approval"},
		{"minta izin tanpa password, layar login", nobody, "", nil, "reject need-approval"},
	} {
		console(c.console)
		h.afterAuth(ws, proto.Msg{SID: "uji1234567", Action: c.action, Mode: "acct", Cred: proto.NewSessCred("acct", testkit.SimKey)}, c.ke)
		if m := next(); m.T+" "+m.Reason != c.want {
			t.Errorf("%s: %s %s, harusnya %s", c.what, m.T, m.Reason, c.want)
		}
		if c.console.SID != "" && c.ke != nil {
			lent.back(t, c.what)
		}
	}
	if len(lent.out) > 0 {
		t.Error("siapa yang masuk ditanyakan untuk yang belum membuktikan apa pun")
	}
}

// Aplikasi yang jalan sebagai pengguna tidak ikut diperiksa: layar dan shell-nya milik pengguna itu sendiri.
func TestSystemHostOnly(t *testing.T) {
	fakeConsole(t, nil)(config.ConsoleUser{SID: testkit.SidB})
	ws, next := wsPair(t)
	h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Asking: map[string]bool{}}
	h.afterAuth(ws, proto.Msg{SID: "uji1234567", Action: "kick"}, []byte("kunci sesi"))
	if m := next(); m.T != "done" {
		t.Errorf("permintaan ke aplikasi pengguna: %s %s", m.T, m.Reason)
	}
	if user, why := h.shellUser(); user != 0 || why != "" {
		t.Errorf("terminal aplikasi pengguna: token %v, alasan %q", user, why)
	}
}

// Hub yang lepas selagi dialog persetujuan terbuka: "Izinkan" tidak membuka sesi yang tidak akan pernah tersambung.
func TestApprovalAfterHubLost(t *testing.T) {
	for _, lost := range []bool{true, false} {
		ws, _ := wsPair(t)
		h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Asking: map[string]bool{}}
		started, answered := make(chan string, 1), make(chan bool)
		h.Approver = func(string, string) string {
			if lost {
				ws.Close()
			}
			defer close(answered)
			return "allow"
		}
		h.askThen(ws, proto.Msg{SID: "uji1234567", Mode: "ask", From: "tamu"}, "sesi", func(ans string) { started <- ans })
		<-answered
		select {
		case <-started:
			if lost {
				t.Error("sesi dibuka di koneksi hub yang sudah ditutup")
			}
		case <-time.After(500 * time.Millisecond):
			if !lost {
				t.Error("persetujuan tidak membuka sesi")
			}
		}
	}
}

// systemHost menjalankan host SYSTEM sungguhan sebagai proses sendiri, dengan host.json di InstallDir tes ini. Yang sedang masuk ke
// Windows ditentukan console. kick meminta semua sesi diputus lewat hub-nya dan verifikasi password, lalu memberi jawabannya
// ("offline" = belum jalan). logs = yang ditulisnya sejauh ini. args = argumen tambahan untuk TestSystemHostProcess.
func systemHost(t *testing.T, user string, args ...string) (console func(sid string), kick, logs func() string) {
	t.Helper()
	root := filepath.Dir(config.InstallDir())
	console = func(sid string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "masuk.json"), []byte(`{"SID": "`+sid+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	console(user)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	c := exec.Command(os.Args[0], append([]string{"-test.run=^TestSystemHostProcess$", root, addr}, args...)...)
	out, err := os.Create(filepath.Join(t.TempDir(), "keluaran.txt"))
	if err != nil {
		t.Fatal(err)
	}
	c.Stdout, c.Stderr = out, out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	logs = func() string { // tanpa folder log yang aman, log-nya ada di stderr
		b, _ := os.ReadFile(filepath.Join(root, "data", "FarGrip", "host.log"))
		return testkit.ReadText(t, out.Name()) + string(b)
	}
	t.Cleanup(func() {
		c.Process.Kill()
		c.Wait()
		out.Close()
		if t.Failed() {
			t.Logf("host:\n%s", logs())
		}
	})
	kick = func() string {
		conn, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/ws/client", nil)
		if err != nil {
			return "offline"
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "kick", "UJI", proto.PakeW("pw", testkit.HostIDForTest, "pw-uji"), nil)
		conn.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: "pw", Name: "UJI", Action: "kick", Pake: hex.EncodeToString(pc.PA)})
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return err.Error()
			}
			switch m.T {
			case "pake":
				keys, ok := pc.Finish(m.Pake, m.Conf)
				if !ok {
					return "password salah"
				}
				conn.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(keys.CA)})
			default:
				return m.Reason
			}
		}
	}
	return console, kick, logs
}

// hostOnline menunggu host itu mulai menjawab, paling lama setengah menit.
func hostOnline(kick func() string) (got string) { return hostOnlineIn(kick, 30*time.Second) }

// hostOnlineIn = hostOnline dengan batas tunggu sendiri.
func hostOnlineIn(kick func() string, wait time.Duration) (got string) {
	for end := time.Now().Add(wait); ; time.Sleep(time.Second) {
		if got = kick(); got != "offline" || time.Now().After(end) {
			return got
		}
	}
}

// hostIdentityFor = identitas yang dipakai systemHost, milik pengguna Windows owner.
func hostIdentityFor(owner string) config.SyncedConfig {
	s := owned(owner, "pw-uji")
	s.ID = testkit.HostIDForTest
	return s
}

// Pemilik di host.json sampai ke pemeriksaan itu di host SYSTEM yang sungguh jalan, lewat hub dan verifikasi password. Host itu tidak
// menyimpan apa pun: host.json tetap milik sinkron, dan isinya tidak disalin ke pengaturan akun SYSTEM.
func TestSystemHostServes(t *testing.T) {
	hostFolder(t)
	if err := writeHostJSON(hostIdentityFor(testkit.SidA)); err != nil {
		t.Fatal(err)
	}
	stored := hostFile(t)
	console, kick, _ := systemHost(t, testkit.SidB)
	if got := hostOnline(kick); got != "other-user" {
		t.Errorf("orang lain sedang masuk: %q", got)
	}
	console(testkit.SidA)
	if got := kick(); got != "kick" {
		t.Errorf("pemiliknya sedang masuk: %q", got)
	}
	if p := filepath.Join(filepath.Dir(config.InstallDir()), "roaming"); testkit.Exists(p) {
		t.Errorf("pengaturannya disimpan di %s", p)
	}
	if got := hostFile(t); got != stored {
		t.Errorf("host.json diganti menjadi %s", got)
	}
}

// Host SYSTEM yang mulai selagi host.json tidak bisa dibaca tidak menyerah: begitu terbaca ia melayani pemiliknya dengan ID dan
// password yang ada di sana.
func TestSystemHostHeld(t *testing.T) {
	t.Run("versi lama ditahan terus", func(t *testing.T) {
		hostFolder(t)
		writeOldHost(t, testkit.AsJSON(t, hostIdentityFor(testkit.SidA)))
		pester(t, oldHostPath(), 4*time.Second)
		_, kick, _ := systemHost(t, testkit.SidA)
		// Yang diuji: host itu tidak menyerah. Tiap kali host.json dipakai, host menunggu penahan itu melepas berkas lamanya
		// (4 detik), dan host yang baru mulai memakainya beberapa kali. Di runner CI setengah menit pernah tidak cukup.
		start := time.Now()
		if got := hostOnlineIn(kick, 2*time.Minute); got != "kick" {
			t.Errorf("pemiliknya sedang masuk: %q", got)
		}
		t.Logf("host menjawab sesudah %v", time.Since(start).Round(time.Second))
	})
	t.Run("karena sebab lain", func(t *testing.T) {
		hostFolder(t)
		if err := writeHostJSON(hostIdentityFor(testkit.SidA)); err != nil {
			t.Fatal(err)
		}
		other := t.TempDir()
		if err := os.MkdirAll(filepath.Join(other, "FarGrip", config.HostJSON), 0o755); err != nil { // folder tidak bisa dibaca sebagai berkas
			t.Fatal(err)
		}
		_, kick, logs := systemHost(t, testkit.SidA, other)
		for i := 0; !strings.Contains(logs(), config.ErrHostUnread.Error()); i++ {
			if i == 200 {
				t.Fatal("host tidak menyebut kenapa ia belum jalan")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(config.InstallDir()), "terbaca"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if got := hostOnline(kick); got != "kick" {
			t.Errorf("pemiliknya sedang masuk: %q", got)
		}
	})
}

// TestSystemHostProcess = proses milik systemHost; folder dan alamatnya ada di argumen. Argumen ketiga = folder lain yang dipakainya
// sampai berkas "terbaca" ada.
func TestSystemHostProcess(t *testing.T) {
	if flag.NArg() < 2 {
		t.Skip("dijalankan TestSystemHostServes dan TestSystemHostHeld")
	}
	root := flag.Arg(0)
	os.Setenv("ProgramFiles", root)
	if flag.NArg() == 3 {
		os.Setenv("ProgramFiles", flag.Arg(2))
		go func() {
			for !testkit.Exists(filepath.Join(root, "terbaca")) {
				time.Sleep(20 * time.Millisecond)
			}
			os.Setenv("ProgramFiles", root)
		}()
	}
	os.Setenv("ProgramData", filepath.Join(root, "data"))
	os.MkdirAll(filepath.Join(root, "data"), 0o755)
	os.Setenv("AppData", filepath.Join(root, "roaming"))
	agent.AgentPipePath = testkit.PipePrefixForTest + common.RandHex(8)
	config.ConsoleState = func(uint32) (c config.ConsoleUser, _ windows.Token) {
		b, err := os.ReadFile(filepath.Join(root, "masuk.json"))
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		c.Err = err
		return c, 0
	}
	RunHost([]string{"-system", "-listen", flag.Arg(1)})
}

// ---------- Terminal di host SYSTEM ----------

// lentTokens = token yang diberikan fakeConsole; semuanya harus ditutup lagi oleh yang memintanya.
type lentTokens struct {
	from windows.Token
	out  []windows.Token
}

func (l *lentTokens) lend(t *testing.T) func() windows.Token {
	return func() windows.Token {
		l.out = append(l.out, testkit.CopyToken(t, l.from))
		return l.out[len(l.out)-1]
	}
}

// back memastikan ada token yang dipinjam dan semuanya sudah ditutup.
func (l *lentTokens) back(t *testing.T, what string) {
	t.Helper()
	for i, tok := range l.out {
		if _, err := tok.GetTokenUser(); err == nil {
			t.Errorf("%s: token ke-%d dari %d tidak ditutup", what, i+1, len(l.out))
			tok.Close()
		}
	}
	if len(l.out) == 0 {
		t.Errorf("%s: tokennya tidak pernah diminta", what)
	}
	l.out = nil
}

// Terminal di host SYSTEM hanya untuk pemilik yang PC-nya tidak terkunci, dan tidak pernah dibuka sebagai SYSTEM. Token yang
// tidak jadi dipakai ditutup.
func TestTermSystemDenied(t *testing.T) {
	testkit.SetVar(t, &config.SystemMode, true)
	lent := lentTokens{from: testkit.OwnToken(t)}
	ws, next := wsPair(t)
	api, err := NewAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	// alamat ICE yang salah: yang lolos pemeriksaan pun berhenti sebelum sesinya jadi
	h := &Host{Cfg: &config.Config{}, Api: api, ice: []webrtc.ICEServer{{URLs: []string{"bukan alamat"}}}, owner: testkit.SidA, Sessions: map[string]*Session{}}
	for _, c := range []struct {
		what    string
		console config.ConsoleUser
		user    func() windows.Token
		want    string // "" = lolos
	}{
		{"belum ada yang masuk", config.ConsoleUser{Nobody: true}, nil, "no-user"},
		{"orang lain masuk", config.ConsoleUser{SID: testkit.SidB}, lent.lend(t), "other-user"},
		{"pemilik, terkunci", config.ConsoleUser{SID: testkit.SidA, Locked: true}, lent.lend(t), "locked"},
		{"tidak terbaca", config.ConsoleUser{Err: errors.New("Access is denied.")}, nil, "internal"},
		{"pemilik, tanpa token", config.ConsoleUser{SID: testkit.SidA}, nil, "internal"},
		{"pemilik", config.ConsoleUser{SID: testkit.SidA}, lent.lend(t), ""},
	} {
		fakeConsole(t, c.user)(c.console)
		err := h.newTermSession(ws, "uji1234567", "UJI", nil, nil, proto.SessCred{})
		if (err != nil) != (c.want == "") {
			t.Fatalf("%s: %v", c.what, err)
		}
		if c.want != "" {
			if m := next(); m.T != "reject" || m.Reason != c.want {
				t.Errorf("%s: %s %s, harusnya reject %s", c.what, m.T, m.Reason, c.want)
			}
		}
		if c.user != nil {
			lent.back(t, c.what)
		}
	}
	if len(h.Sessions) > 0 {
		t.Error("sesinya tetap dibuat")
	}
}

// Shell baru jalan sesudah jendelanya tersambung, jadi yang sedang masuk diperiksa sekali lagi. Yang ditolak saat itu mendapat
// kalimatnya di jendela terminal; yang boleh mendapat shell dengan token pengguna yang diperiksa itu, bukan token host.
func TestTermSystemShell(t *testing.T) {
	testkit.SetVar(t, &config.SystemMode, true)
	plain := testkit.PlainToken(t) // bisa dibedakan dari token proses tes ini, yang di CI Administrator
	defer plain.Close()
	me, err := winapi.TokenSID(plain)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := testkit.SdAttrs(t, "D:(A;;GA;;;"+me+")(A;;GA;;;SY)").SecurityDescriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	def := struct{ acl *windows.ACL }{dacl} // TOKEN_DEFAULT_DACL; bawaannya milik Administrators, jadi shell-nya tidak bisa memakai bendanya sendiri
	if err := windows.SetTokenInformation(plain, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&def)), uint32(unsafe.Sizeof(def))); err != nil {
		t.Fatal(err)
	}
	if own := tokenDACL(t, windows.GetCurrentProcessToken()); own == tokenDACL(t, plain) {
		t.Fatalf("token pengguna tidak bisa dibedakan dari token proses ini: %s", own)
	}
	lent := lentTokens{from: plain}
	console := fakeConsole(t, lent.lend(t))
	api, err := NewAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := wsPair(t)
	for _, c := range []struct {
		what    string
		console config.ConsoleUser // saat shell-nya akan dijalankan
		want    string             // kalimat penolakannya; "" = shell jalan
	}{
		{"dikunci sebelum shell jalan", config.ConsoleUser{SID: testkit.SidA, Locked: true}, config.TermDenied[config.DenyLocked]},
		{"orang lain masuk sebelum shell jalan", config.ConsoleUser{SID: testkit.SidB}, config.TermDenied[config.DenyOther]},
		{"pemiliknya keluar sebelum shell jalan", config.ConsoleUser{Nobody: true}, config.TermDenied[config.DenyNoUser]},
		{"tidak terbaca saat shell akan jalan", config.ConsoleUser{Err: errors.New("Access is denied.")}, config.TermDenied[config.DenyUnread]},
		{"tetap pemiliknya", config.ConsoleUser{SID: testkit.SidA}, ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			pc, err := api.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			dc, err := pc.CreateDataChannel("term", nil)
			if err != nil {
				t.Fatal(err)
			}
			told := make(chan map[string]any, 10)
			h := &Host{Cfg: &config.Config{}, owner: testkit.SidA, Sessions: map[string]*Session{}}
			s := &Session{H: h, Sig: ws, Sid: "uji1234567", Pc: pc, Input: input.NewInput(nil, nil), sendFn: func(v any) { told <- v.(map[string]any) }}
			s.Term = &TermSess{S: s, dc: dc, low: make(chan struct{}, 1)}
			h.Sessions[s.Sid] = s
			defer s.Close("tes selesai", false)
			console(c.console)
			if !s.Term.start(100, 30) {
				t.Fatal("shell dianggap sudah jalan")
			}
			if c.console.SID != "" {
				lent.back(t, c.what)
			}
			if c.want != "" {
				select {
				case m := <-told:
					if m["t"] != "texit" || m["err"] != c.want {
						t.Errorf("jendela terminal mendapat %v, harusnya %q", m, c.want)
					}
				case <-time.After(20 * time.Second):
					t.Fatal("tidak ada kabar di jendela terminal")
				}
				for end := time.Now().Add(20 * time.Second); h.SessionCount() > 0; time.Sleep(20 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("sesinya tidak ditutup")
					}
				}
				if s.Term.proc != nil {
					t.Error("shell tetap dijalankan")
				}
				return
			}
			if s.Term.proc == nil {
				t.Fatalf("shell tidak dijalankan: %v", <-told)
			}
			var tok windows.Token
			if err := windows.OpenProcessToken(s.Term.proc.proc, windows.TOKEN_QUERY, &tok); err != nil {
				t.Fatal(err)
			}
			defer tok.Close()
			if got, want := tokenDACL(t, tok), tokenDACL(t, plain); got != want {
				t.Errorf("shell jalan dengan token lain, yang izin bawaannya %s, harusnya %s", got, want)
			}
		})
	}
}

// tokenDACL = izin bawaan token itu untuk benda baru. Ikut tersalin ke proses yang dijalankan dengannya, jadi bisa menjadi tanda.
func tokenDACL(t *testing.T, tok windows.Token) string {
	t.Helper()
	buf := new([512]uint64) // TOKEN_DEFAULT_DACL, menunjuk ke dirinya sendiri
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(buf)), uint32(unsafe.Sizeof(*buf)), &n); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.NewSecurityDescriptor()
	if err != nil {
		t.Fatal(err)
	}
	if err := sd.SetDACL(*(**windows.ACL)(unsafe.Pointer(buf)), true, false); err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

// ---------- yang dibaca dari Windows ----------

// runAsSystem menjalankan tes name dari salinan exe tes ini sebagai SYSTEM lewat Penjadwal Tugas. Hasilnya folder exe itu.
func runAsSystem(t *testing.T, name string, args ...string) (dir string) {
	t.Helper()
	if !winapi.IsElevated() {
		t.Skip("perlu hak Administrator untuk menjalankan proses SYSTEM")
	}
	dir, exe := testkit.CopyForTest(t, "system.exe")
	task := "FarGrip uji " + common.RandHex(4)
	tasks := func(args ...string) error {
		if out, err := exec.Command("schtasks", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks %s: %v %s", args[0], err, out)
		}
		return nil
	}
	t.Cleanup(func() {
		tasks("/end", "/tn", task)
		tasks("/delete", "/f", "/tn", task)
	})
	cmd := fmt.Sprintf(`"%s" -test.run=^%s$ %s`, exe, name, strings.Join(args, " ")) // paling panjang 261 huruf
	if err := tasks("/create", "/f", "/tn", task, "/sc", "once", "/st", "00:00", "/ru", "SYSTEM", "/tr", cmd); err != nil {
		t.Skipf("tugas SYSTEM tidak bisa dibuat: %v", err)
	}
	if err := tasks("/run", "/tn", task); err != nil {
		t.Skipf("tugas SYSTEM tidak bisa dijalankan: %v", err)
	}
	return dir
}

// ---------- pemilik ----------

// Dasbor mendapat perintah yang bisa langsung dijalankan Administrator untuk memindahkan layanannya ke pengguna ini, dan nomor proses
// layanannya, supaya pemasangan yang tidak mengubah apa pun tidak disebut berhasil.
func TestOwnerDashboard(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testkit.SetVar(t, &config.SvcName, "EventLog") // layanan Windows yang selalu jalan
	w := httptest.NewRecorder()
	(&Host{}).serveService(w, httptest.NewRequest("GET", "/api/local/service", nil))
	var got struct {
		OwnerCmd string
		PID      uint32
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if want := `"` + filepath.Join(config.InstallDir(), "FarGrip.exe") + `" service install -owner "` + config.RunnerAccount().Name + `"`; got.OwnerCmd != want {
		t.Errorf("perintahnya %s, harusnya %s", got.OwnerCmd, want)
	}
	if got.PID == 0 || got.PID != config.SvcPID() {
		t.Errorf("nomor proses layanannya %d, harusnya %d", got.PID, config.SvcPID())
	}
}

// ---------- sinkron lewat agen SYSTEM ----------

// Jalur penuh dari aplikasi ke host.json lewat agen yang sungguh SYSTEM. Ketiga penolakan sampai ke dasbor, dan sesudah layanannya
// dipasang ulang (prosesnya berganti) identitasnya langsung dikirim lagi, walau tadi ditolak atau sudah pernah diterima.
func TestAgentSyncSystem(t *testing.T) {
	hostFolder(t)
	testPipe(t, `\\.\pipe\ProtectedPrefix\Administrators\fargrip-uji-`)
	t.Setenv("ProgramFiles", runAsSystem(t, "TestAgentSyncSystemProcess", agent.AgentPipePath, fmt.Sprint(testkit.MySession(t))))
	if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; !agent.AgentUp(); i++ {
		if i == 150 {
			t.Skip("Penjadwal Tugas tidak menjalankan agen uji dalam 30 detik")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// layanan Windows yang selalu jalan, untuk meniru layanan FarGrip yang prosesnya berganti
	restarted := func(name string) {
		t.Helper()
		old := config.SvcPID()
		testkit.SetVar(t, &config.SvcName, name)
		if pid := config.SvcPID(); pid == 0 || pid == old {
			t.Skipf("layanan %s tidak punya proses sendiri (%d, sebelumnya %d)", name, pid, old)
		}
	}
	dash := func(what string, why error) { // why = penolakan yang ditampilkan; nil = tidak ada
		t.Helper()
		w := httptest.NewRecorder()
		(&Host{}).serveService(w, httptest.NewRequest("GET", "/api/local/service", nil))
		type flags struct{ NoOwner, OtherOwner, Damaged bool }
		var got flags
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got != (flags{why == config.ErrSyncNoOwner, why == config.ErrSyncNotOwner, why == config.ErrSyncDamaged}) {
			t.Errorf("%s: dasbor mendapat %s (%v)", what, w.Body, err)
		}
	}
	me, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{Cfg: &config.Config{ID: "111222333", Password: "pw-uji", Key: strings.Repeat("k", 32)}}
	var memo agent.SyncMemo
	stored := func(what string, want bool) {
		t.Helper()
		if s, err := config.ReadHostJSON(); (err == nil && s.ID == "111222333" && s.Owner == me) != want {
			t.Errorf("%s: identitas tersimpan %+v (%v), harusnya %v", what, s, err, want)
		}
	}
	restarted("EventLog")
	h.syncOnce(&memo)
	stored("belum ada pemilik", false)
	dash("belum ada pemilik", config.ErrSyncNoOwner)
	if err := config.WriteHostOwner(testkit.SidB); err != nil {
		t.Fatal(err)
	}
	h.syncOnce(&memo) // layanan yang sama sudah menjawab: tidak ditanya lagi
	dash("layanan yang sama", config.ErrSyncNoOwner)
	restarted("Schedule")
	dash("baru dipasang ulang", nil)
	h.syncOnce(&memo)
	stored("milik orang lain", false)
	dash("milik orang lain", config.ErrSyncNotOwner)
	if err := config.WriteHostOwner(me); err != nil {
		t.Fatal(err)
	}
	h.syncOnce(&memo) // layanan ini baru saja menolaknya
	stored("belum dipasang ulang", false)
	restarted("EventLog")
	h.syncOnce(&memo)
	stored("dipasang ulang pemiliknya", true)
	dash("diterima", nil)
	if err := config.WriteHostOwner(me); err != nil { // "service install -owner" membuang identitasnya
		t.Fatal(err)
	}
	h.syncOnce(&memo)
	stored("layanan yang sama", false)
	restarted("Schedule")
	h.syncOnce(&memo)
	stored("dipasang ulang selagi aplikasinya tetap jalan", true)

	if err := os.WriteFile(config.HostJSONPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.Cfg.Password = "pw-sesudah-rusak"
	h.syncOnce(&memo)
	stored("host.json rusak", false)
	dash("host.json rusak", config.ErrSyncDamaged)
	b, _ := json.Marshal(config.SyncedFrom(h.Cfg))
	if memo.Due(config.SyncKey(b, config.SvcPID()), time.Now()) {
		t.Error("identitas yang ditolak karena host.json rusak dikirim terus")
	}
	testkit.SetVar(t, &config.WhoInstalls, func() config.InstallFacts {
		return config.InstallFacts{Someone: true, Session: config.Account{SID: me}}
	})
	testkit.Printed(t, func() { err = config.RecordOwner("") }) // Pasang ulang
	if err != nil {
		t.Fatal(err)
	}
	restarted("EventLog")
	dash("host.json rusak, dipasang ulang", nil)
	h.syncOnce(&memo)
	stored("host.json rusak, dipasang ulang", true)

	if err := config.WriteHostOwner(testkit.SidB); err != nil {
		t.Fatal(err)
	}
	h.Cfg.Password = "pw-kedua"
	h.syncOnce(&memo)
	dash("ditolak lagi", config.ErrSyncNotOwner)
	if err := config.WriteHostOwner(me); err != nil {
		t.Fatal(err)
	}
	h.Cfg.Password = "pw-ketiga"
	time.AfterFunc(6*time.Second, testkit.MustHold(t, config.HostJSONPath(), holdAlone)) // agennya butuh lebih lama untuk menjawab
	h.syncOnce(&memo)
	stored("host.json sedang dipegang program lain", true)
	dash("diterima layanan yang tadi menolak", nil)
	b, _ = json.Marshal(config.SyncedFrom(h.Cfg))
	if memo.Due(config.SyncKey(b, config.SvcPID()), time.Now()) {
		t.Error("aplikasi tidak menunggu jawaban agen yang tertahan")
	}

	// host tanpa jendela mengirim isi config.json, bukan pengaturannya di memori dari saat ia dimulai
	t.Setenv("APPDATA", t.TempDir())
	file := *h.Cfg
	file.Password = "pw-berkas"
	saveConfig(&file)
	h.Headless = true
	h.syncOnce(&memo)
	if s, err := config.ReadHostJSON(); err != nil || s.Password != "pw-berkas" {
		t.Errorf("tanpa jendela: identitas tersimpan %+v (%v)", s, err)
	}
	if err := os.WriteFile(config.ConfigPath(), []byte(`{"id":"1112`), 0o600); err != nil { // sedang ditulis aplikasi
		t.Fatal(err)
	}
	if out := logOf(func() { h.syncOnce(&memo) }); out != "" {
		t.Errorf("config.json yang belum utuh dikirim: %s", out)
	}
}

// TestAgentSyncSystemProcess = agen SYSTEM milik TestAgentSyncSystem; pipa dan sesinya ada di argumen.
func TestAgentSyncSystemProcess(t *testing.T) {
	if flag.NArg() != 2 {
		t.Skip("dijalankan TestAgentSyncSystem sebagai SYSTEM")
	}
	time.AfterFunc(time.Minute, func() { os.Exit(1) }) // tes yang memakainya sudah tidak ada
	agent.AgentPipePath = flag.Arg(0)
	var session uint32
	fmt.Sscan(flag.Arg(1), &session)
	os.Setenv("ProgramFiles", winapi.ExeDir())
	log.Fatal(service.ServeAgent(session))
}
