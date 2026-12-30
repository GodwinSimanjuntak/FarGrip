package main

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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// fakeConsole mengganti pembaca sesi konsol: tes menentukan siapa yang sedang masuk ke Windows. user (boleh nil) memberi
// tokennya. Yang ditanyakan harus sesi yang terakhir dibaca sebagai sesi yang tampil di layar.
func fakeConsole(t *testing.T, user func() windows.Token) (set func(consoleUser)) {
	t.Helper()
	var now atomic.Pointer[consoleUser]
	now.Store(&consoleUser{Err: errors.New("belum disetel")})
	var shown atomic.Uint32
	read := consoleSession
	setVar(t, &consoleSession, func() uint32 { shown.Store(read()); return shown.Load() })
	setVar(t, &consoleState, func(session uint32) (consoleUser, windows.Token) {
		if session != shown.Load() {
			return consoleUser{Err: fmt.Errorf("yang ditanyakan sesi %d, yang tampil %d", session, shown.Load())}, 0
		}
		c := *now.Load()
		if c.SID == "" || user == nil {
			return c, 0
		}
		return c, user()
	})
	return func(c consoleUser) { now.Store(&c) }
}

// ---------- layanan ----------

// Pengawas layanan menjalankan host SYSTEM di layar login dan di sesi pemiliknya saja. Yang sedang jalan dihentikan begitu orang
// lain masuk, juga di sesi yang sama, dan sebabnya ditulis sekali. Yang menahan host.json, baik pengguna biasa (berkas versi lama)
// maupun program Administrator, tidak menahan pengawasnya, dan tidak mengubah keputusannya.
func TestSuperviseHost(t *testing.T) {
	hostFolder(t)
	if userHostRunning() {
		t.Skip("FarGrip sedang jalan di PC ini, jadi host SYSTEM memang tidak dijalankan")
	}
	testPipe(t, testPipePrefix)
	setVar(t, &sysHostPause, time.Millisecond)
	var session atomic.Uint32
	setVar(t, &consoleSession, session.Load)
	console := fakeConsole(t, nil)
	type host struct {
		h     windows.Handle
		alive func() bool
	}
	ready, hosts := make(chan host, 10), make(chan host, 10)
	for range cap(ready) {
		p, h := sleeper(t, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE)
		watch, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { windows.CloseHandle(watch) })
		ready <- host{h, func() bool { return procAlive(watch) }}
	}
	setVar(t, &startInSession, func(sid uint32, args string) (windows.Handle, error) {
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
	login := consoleUser{Nobody: true}
	console(login)
	writeOldHost(t, asJSON(t, owned(sidA, "pw"))) // baru saja naik versi
	release := holdQuiet(t, oldHostPath())
	stop, poke, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { superviseAgent(stop, poke); close(done) }()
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
	if err := writeHostOwner(sidA); err != nil {
		t.Fatal(err)
	}
	refused("belum ada identitas")
	if r := syncAs(sidA, identity("pw")); r != "ok" {
		t.Fatal(r)
	}
	served("layar login")
	console(consoleUser{SID: sidA})
	kept("pemilik masuk di sesi itu")
	console(consoleUser{SID: sidA, Locked: true})
	kept("pemilik mengunci PC-nya")
	console(consoleUser{SID: sidB})
	refused("orang lain masuk di sesi itu")
	console(login)
	served("orang itu keluar")
	release = sync.OnceFunc(mustHold(t, hostJSONPath(), holdAlone))
	held("host.json ditahan lagi")
	kept("host.json ditahan lagi")
	release()
	round() // hasil pembacaan yang tadi tertahan
	console(consoleUser{Err: errors.New("Access is denied.")})
	refused("tidak terbaca siapa yang masuk")
	console(consoleUser{SID: sidA})
	served("pemilik masuk")
	console(consoleUser{SID: sidB})
	session.Store(session2)
	refused("sesi orang lain tampil")
	setOwner(sidB)
	served("pemiliknya diganti menjadi orang itu")
	session.Store(session1)
	served("pemiliknya pindah sesi")
	setOwner("")
	refused("belum ada pemilik")
	console(login)
	served("layar login, belum ada pemilik")

	log.SetOutput(os.Stderr)
	for line, want := range map[string]int{
		"yang sedang masuk ke Windows " + sidB + ", bukan pemiliknya (" + sidA + ")": 2,
		"tidak terbaca: Access is denied.":                                           1,
		"pemiliknya belum tercatat":                                                  1,
		"belum mengirim identitas":                                                   1,
	} {
		if n := strings.Count(out.String(), line); n != want {
			t.Errorf("%q ditulis %d kali, harusnya %d:\n%s", line, n, want, &out)
		}
	}
}

// Host SYSTEM dijalankan di sesi yang penggunanya diperiksa, juga bila sesi yang tampil berganti di tengah putaran.
func TestSuperviseSession(t *testing.T) {
	hostFolder(t)
	if userHostRunning() {
		t.Skip("FarGrip sedang jalan di PC ini, jadi host SYSTEM memang tidak dijalankan")
	}
	testPipe(t, testPipePrefix)
	setVar(t, &sysHostPause, time.Millisecond)
	if err := writeHostJSON(owned(sidA, "pw")); err != nil {
		t.Fatal(err)
	}
	var shown, asked atomic.Uint32
	setVar(t, &consoleSession, func() uint32 { return shown.Add(1) }) // setiap kali ditanya sudah sesi lain
	setVar(t, &consoleState, func(session uint32) (consoleUser, windows.Token) {
		asked.Store(session)
		return consoleUser{SID: sidA}, 0
	})
	started := make(chan [2]uint32, 100) // sesi yang terakhir diperiksa, dan sesi tempat host SYSTEM-nya dijalankan
	setVar(t, &startInSession, func(sid uint32, args string) (windows.Handle, error) {
		if args == "host -system" {
			started <- [2]uint32{asked.Load(), sid}
		}
		return 0, errors.New("proses uji tidak bisa dijalankan")
	})
	stop, poke, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { superviseAgent(stop, poke); close(done) }()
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

// Layanan meminta kabar sesi berganti dan langsung memeriksa lagi: begitu orang lain masuk, layarnya tidak menunggu putaran
// berikutnya untuk ditutup dari pengontrol.
func TestServiceSessionChange(t *testing.T) {
	testPipe(t, testPipePrefix)
	t.Setenv("ProgramFiles", t.TempDir()) // tanpa host.json: host SYSTEM tidak ikut dijalankan
	setVar(t, &sasHKLM, testSAS(t))
	var session atomic.Uint32
	setVar(t, &consoleSession, session.Load)
	asked := make(chan uint32, 100)
	setVar(t, &startInSession, func(sid uint32, _ string) (windows.Handle, error) {
		asked <- sid
		return 0, errors.New("agen uji tidak bisa dijalankan")
	})
	served := func(want uint32) {
		t.Helper()
		for end := time.After(20 * time.Second); ; {
			select {
			case sid := <-asked:
				if sid == want {
					return
				}
			case <-end:
				t.Fatalf("agen untuk sesi %d tidak dijalankan", want)
			}
		}
	}
	session.Store(1)
	changes, status, done := make(chan svc.ChangeRequest), make(chan svc.Status, 10), make(chan bool)
	go func() { (&svcHandler{}).Execute(nil, changes, status); close(done) }()
	for st := range status {
		if st.State != svc.Running {
			continue
		}
		if st.Accepts&svc.AcceptSessionChange == 0 {
			t.Error("layanan tidak meminta kabar sesi berganti")
		}
		break
	}
	served(1)
	start := time.Now()
	for sid := uint32(2); sid < 12; sid++ {
		session.Store(sid)
		changes <- svc.ChangeRequest{Cmd: svc.SessionChange}
		served(sid)
	}
	if d := time.Since(start); d > 10*time.Second { // tanpa kabar itu tiap pergantian menunggu putaran berikutnya, 2 detik
		t.Errorf("sepuluh pergantian sesi baru dilayani dalam %v", d)
	}
	changes <- svc.ChangeRequest{Cmd: svc.Stop}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("layanan tidak berhenti")
	}
}

// ---------- host SYSTEM ----------

// wsPair = sambungan host ke hub untuk tes: yang dikirim host lewat ws dibaca next.
func wsPair(t *testing.T) (ws *wsConn, next func() Msg) {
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
	ws = newWS(<-got)
	t.Cleanup(ws.close)
	return ws, func() (m Msg) {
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
	setVar(t, &systemMode, true)
	lent := lentTokens{from: ownToken(t)}
	console := fakeConsole(t, lent.lend(t))
	ws, next := wsPair(t)
	h := &Host{cfg: &Config{Verify: "ask", AcctKey: simKey, WakeKeys: wolKey}, owner: sidA, sessions: map[string]*Session{}, asking: map[string]bool{}}
	key := []byte("kunci sesi")
	other, unread := consoleUser{SID: sidB}, consoleUser{Err: errors.New("Access is denied.")}
	owner, locked, nobody := consoleUser{SID: sidA}, consoleUser{SID: sidA, Locked: true}, consoleUser{Nobody: true}
	const power = "uji-daya" // bukan aksi daya sungguhan: yang lolos pemeriksaan dijalankan di PC ini
	for _, c := range []struct {
		what    string
		console consoleUser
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
		{"kunci bangun, orang lain masuk", other, wakeKeyAction, key, "reject other-user"},
		{"kunci bangun, tidak terbaca", unread, wakeKeyAction, key, "reject internal"},
		{"kunci bangun, layar login", nobody, wakeKeyAction, key, "done " + wakeKeyAction},
		{"kunci bangun, pemilik mengunci PC-nya", locked, wakeKeyAction, key, "done " + wakeKeyAction},
		{"minta izin tanpa password, orang lain masuk", other, "", nil, "reject need-approval"},
		{"minta izin tanpa password, layar login", nobody, "", nil, "reject need-approval"},
	} {
		console(c.console)
		h.afterAuth(ws, Msg{SID: "uji1234567", Action: c.action, Mode: "acct", cred: newSessCred("acct", simKey)}, c.ke)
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
	fakeConsole(t, nil)(consoleUser{SID: sidB})
	ws, next := wsPair(t)
	h := &Host{cfg: &Config{}, sessions: map[string]*Session{}, asking: map[string]bool{}}
	h.afterAuth(ws, Msg{SID: "uji1234567", Action: "kick"}, []byte("kunci sesi"))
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
		h := &Host{cfg: &Config{}, sessions: map[string]*Session{}, asking: map[string]bool{}}
		started, answered := make(chan string, 1), make(chan bool)
		h.approver = func(string, string) string {
			if lost {
				ws.close()
			}
			defer close(answered)
			return "allow"
		}
		h.askThen(ws, Msg{SID: "uji1234567", Mode: "ask", From: "tamu"}, "sesi", func(ans string) { started <- ans })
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

// systemHost menjalankan host SYSTEM sungguhan sebagai proses sendiri, dengan host.json di installDir tes ini. Yang sedang masuk ke
// Windows ditentukan console. kick meminta semua sesi diputus lewat hub-nya dan verifikasi password, lalu memberi jawabannya
// ("offline" = belum jalan). logs = yang ditulisnya sejauh ini. args = argumen tambahan untuk TestSystemHostProcess.
func systemHost(t *testing.T, user string, args ...string) (console func(sid string), kick, logs func() string) {
	t.Helper()
	root := filepath.Dir(installDir())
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
		return readText(t, out.Name()) + string(b)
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
		pc := newPakeClient(testHostID, "pw", "kick", "UJI", pakeW("pw", testHostID, "pw-uji"), nil)
		conn.WriteJSON(Msg{T: "connect", ID: testHostID, V: 2, Mode: "pw", Name: "UJI", Action: "kick", Pake: hex.EncodeToString(pc.pA)})
		for {
			var m Msg
			if err := conn.ReadJSON(&m); err != nil {
				return err.Error()
			}
			switch m.T {
			case "pake":
				keys, ok := pc.finish(m.Pake, m.Conf)
				if !ok {
					return "password salah"
				}
				conn.WriteJSON(Msg{T: "pake-ok", Conf: hex.EncodeToString(keys.cA)})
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
func hostIdentityFor(owner string) syncedConfig {
	s := owned(owner, "pw-uji")
	s.ID = testHostID
	return s
}

// Pemilik di host.json sampai ke pemeriksaan itu di host SYSTEM yang sungguh jalan, lewat hub dan verifikasi password. Host itu tidak
// menyimpan apa pun: host.json tetap milik sinkron, dan isinya tidak disalin ke pengaturan akun SYSTEM.
func TestSystemHostServes(t *testing.T) {
	hostFolder(t)
	if err := writeHostJSON(hostIdentityFor(sidA)); err != nil {
		t.Fatal(err)
	}
	stored := hostFile(t)
	console, kick, _ := systemHost(t, sidB)
	if got := hostOnline(kick); got != "other-user" {
		t.Errorf("orang lain sedang masuk: %q", got)
	}
	console(sidA)
	if got := kick(); got != "kick" {
		t.Errorf("pemiliknya sedang masuk: %q", got)
	}
	if p := filepath.Join(filepath.Dir(installDir()), "roaming"); exists(p) {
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
		writeOldHost(t, asJSON(t, hostIdentityFor(sidA)))
		pester(t, oldHostPath(), 4*time.Second)
		_, kick, _ := systemHost(t, sidA)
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
		if err := writeHostJSON(hostIdentityFor(sidA)); err != nil {
			t.Fatal(err)
		}
		other := t.TempDir()
		if err := os.MkdirAll(filepath.Join(other, "FarGrip", hostJSON), 0o755); err != nil { // folder tidak bisa dibaca sebagai berkas
			t.Fatal(err)
		}
		_, kick, logs := systemHost(t, sidA, other)
		for i := 0; !strings.Contains(logs(), errHostUnread.Error()); i++ {
			if i == 200 {
				t.Fatal("host tidak menyebut kenapa ia belum jalan")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(installDir()), "terbaca"), nil, 0o644); err != nil {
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
			for !exists(filepath.Join(root, "terbaca")) {
				time.Sleep(20 * time.Millisecond)
			}
			os.Setenv("ProgramFiles", root)
		}()
	}
	os.Setenv("ProgramData", filepath.Join(root, "data"))
	os.MkdirAll(filepath.Join(root, "data"), 0o755)
	os.Setenv("AppData", filepath.Join(root, "roaming"))
	agentPipePath = testPipePrefix + randHex(8)
	consoleState = func(uint32) (c consoleUser, _ windows.Token) {
		b, err := os.ReadFile(filepath.Join(root, "masuk.json"))
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		c.Err = err
		return c, 0
	}
	runHost([]string{"-system", "-listen", flag.Arg(1)})
}

// ---------- Terminal di host SYSTEM ----------

// copyToken = salinan tok untuk menjalankan proses, seperti yang diberikan WTSQueryUserToken.
func copyToken(t *testing.T, tok windows.Token) (dup windows.Token) {
	t.Helper()
	if err := windows.DuplicateTokenEx(tok, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification, windows.TokenPrimary, &dup); err != nil {
		t.Error(err)
	}
	return dup
}

// ownToken = token proses tes ini, dengan semua haknya.
func ownToken(t *testing.T) (tok windows.Token) {
	t.Helper()
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &tok); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tok.Close() })
	return tok
}

// lentTokens = token yang diberikan fakeConsole; semuanya harus ditutup lagi oleh yang memintanya.
type lentTokens struct {
	from windows.Token
	out  []windows.Token
}

func (l *lentTokens) lend(t *testing.T) func() windows.Token {
	return func() windows.Token {
		l.out = append(l.out, copyToken(t, l.from))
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
	setVar(t, &systemMode, true)
	lent := lentTokens{from: ownToken(t)}
	ws, next := wsPair(t)
	api, err := newAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	// alamat ICE yang salah: yang lolos pemeriksaan pun berhenti sebelum sesinya jadi
	h := &Host{cfg: &Config{}, api: api, ice: []webrtc.ICEServer{{URLs: []string{"bukan alamat"}}}, owner: sidA, sessions: map[string]*Session{}}
	for _, c := range []struct {
		what    string
		console consoleUser
		user    func() windows.Token
		want    string // "" = lolos
	}{
		{"belum ada yang masuk", consoleUser{Nobody: true}, nil, "no-user"},
		{"orang lain masuk", consoleUser{SID: sidB}, lent.lend(t), "other-user"},
		{"pemilik, terkunci", consoleUser{SID: sidA, Locked: true}, lent.lend(t), "locked"},
		{"tidak terbaca", consoleUser{Err: errors.New("Access is denied.")}, nil, "internal"},
		{"pemilik, tanpa token", consoleUser{SID: sidA}, nil, "internal"},
		{"pemilik", consoleUser{SID: sidA}, lent.lend(t), ""},
	} {
		fakeConsole(t, c.user)(c.console)
		err := h.newTermSession(ws, "uji1234567", "UJI", nil, nil, sessCred{})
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
	if len(h.sessions) > 0 {
		t.Error("sesinya tetap dibuat")
	}
}

// Shell baru jalan sesudah jendelanya tersambung, jadi yang sedang masuk diperiksa sekali lagi. Yang ditolak saat itu mendapat
// kalimatnya di jendela terminal; yang boleh mendapat shell dengan token pengguna yang diperiksa itu, bukan token host.
func TestTermSystemShell(t *testing.T) {
	setVar(t, &systemMode, true)
	plain := plainToken(t) // bisa dibedakan dari token proses tes ini, yang di CI Administrator
	defer plain.Close()
	me, err := tokenSID(plain)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sdAttrs(t, "D:(A;;GA;;;"+me+")(A;;GA;;;SY)").SecurityDescriptor.DACL()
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
	api, err := newAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := wsPair(t)
	for _, c := range []struct {
		what    string
		console consoleUser // saat shell-nya akan dijalankan
		want    string      // kalimat penolakannya; "" = shell jalan
	}{
		{"dikunci sebelum shell jalan", consoleUser{SID: sidA, Locked: true}, termDenied[denyLocked]},
		{"orang lain masuk sebelum shell jalan", consoleUser{SID: sidB}, termDenied[denyOther]},
		{"pemiliknya keluar sebelum shell jalan", consoleUser{Nobody: true}, termDenied[denyNoUser]},
		{"tidak terbaca saat shell akan jalan", consoleUser{Err: errors.New("Access is denied.")}, termDenied[denyUnread]},
		{"tetap pemiliknya", consoleUser{SID: sidA}, ""},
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
			h := &Host{cfg: &Config{}, owner: sidA, sessions: map[string]*Session{}}
			s := &Session{h: h, sig: ws, sid: "uji1234567", pc: pc, input: NewInput(nil, nil), sendFn: func(v any) { told <- v.(map[string]any) }}
			s.term = &termSess{s: s, dc: dc, low: make(chan struct{}, 1)}
			h.sessions[s.sid] = s
			defer s.Close("tes selesai", false)
			console(c.console)
			if !s.term.start(100, 30) {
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
				for end := time.Now().Add(20 * time.Second); h.sessionCount() > 0; time.Sleep(20 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("sesinya tidak ditutup")
					}
				}
				if s.term.proc != nil {
					t.Error("shell tetap dijalankan")
				}
				return
			}
			if s.term.proc == nil {
				t.Fatalf("shell tidak dijalankan: %v", <-told)
			}
			var tok windows.Token
			if err := windows.OpenProcessToken(s.term.proc.proc, windows.TOKEN_QUERY, &tok); err != nil {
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

// Jawaban Windows tentang siapa yang masuk. Hanya ERROR_NO_TOKEN yang berarti layar login; galat lain, juga token yang tidak bisa
// dibaca, berarti tidak terbaca, dan token itu ditutup.
func TestConsoleToken(t *testing.T) {
	self := ownToken(t)
	me, err := tokenSID(self)
	if err != nil {
		t.Fatal(err)
	}
	var blind windows.Token // tanpa hak membaca isinya
	if err := windows.DuplicateTokenEx(self, windows.TOKEN_DUPLICATE, nil, windows.SecurityIdentification, windows.TokenPrimary, &blind); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what   string
		tok    windows.Token
		err    error
		nobody bool
		sid    string // "" = bukan pengguna yang dikenali
	}{
		{"layar login", 0, windows.ERROR_NO_TOKEN, true, ""},
		{"bukan SYSTEM", 0, windows.ERROR_PRIVILEGE_NOT_HELD, false, ""},
		{"sesinya tidak ada", 0, windows.ERROR_FILE_NOT_FOUND, false, ""},
		{"ada penggunanya", copyToken(t, self), nil, false, me},
		{"tokennya tidak terbaca", blind, nil, false, ""},
	} {
		setVar(t, &queryUserToken, func(_ uint32, tok *windows.Token) error { *tok = c.tok; return c.err })
		got := consoleOf(1)
		if got.Nobody != c.nobody || got.SID != c.sid || (got.Err != nil) != (!c.nobody && c.sid == "") {
			t.Errorf("%s: %+v", c.what, got)
		}
		if c.tok != 0 && c.tok.Close() == nil {
			t.Errorf("%s: tokennya tidak ditutup", c.what)
		}
	}
	// selagi sesinya berganti tidak ada sesi yang bisa ditanyakan, apa pun jawaban Windows untuk nomor itu
	setVar(t, &queryUserToken, func(uint32, *windows.Token) error { return windows.ERROR_NO_TOKEN })
	if got := consoleOf(noSession); got.Nobody || got.Err == nil {
		t.Errorf("tidak ada sesi di layar: %+v", got)
	}
}

// Tanpa hak SYSTEM, siapa yang masuk tidak bisa dibaca. Itu harus terlihat sebagai tidak terbaca, bukan sebagai layar login.
func TestConsoleStateUnread(t *testing.T) {
	if sid, _ := processSID(windows.GetCurrentProcessId()); sid == sidSystem {
		t.Skip("tes ini tidak untuk proses SYSTEM")
	}
	for what, session := range map[string]uint32{"sesi tes ini": mySession(t), "sesi yang sedang berganti": noSession} {
		if c := consoleOf(session); c.Err == nil || c.deny(sidA) == "" {
			t.Errorf("%s: %+v", what, c)
		}
	}
}

// Terkunci atau tidaknya sesi terbaca benar; sesi yang tidak dikenal dianggap terkunci.
func TestConsoleLocked(t *testing.T) {
	session, desk := mySession(t), inputDeskName()
	if session != consoleSession() || desk == "" {
		t.Skipf("tes ini tidak jalan di sesi yang tampil di layar (sesi %d, layar %d, desktop %q)", session, consoleSession(), desk)
	}
	if got, want := sessionLocked(session), desk != "Default"; got != want {
		t.Errorf("sesi ini terkunci = %v, padahal desktop-nya %q", got, desk)
	}
	if !sessionLocked(0xFFFFFF00) {
		t.Error("sesi yang tidak ada dianggap tidak terkunci")
	}
}

// runAsSystem menjalankan tes name dari salinan exe tes ini sebagai SYSTEM lewat Penjadwal Tugas. Hasilnya folder exe itu.
func runAsSystem(t *testing.T, name string, args ...string) (dir string) {
	t.Helper()
	if !isElevated() {
		t.Skip("perlu hak Administrator untuk menjalankan proses SYSTEM")
	}
	dir, exe := testCopy(t, "system.exe")
	task := "FarGrip uji " + randHex(4)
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

// systemResult menunggu hasil proses SYSTEM milik runAsSystem di folder dir.
func systemResult(t *testing.T, dir string, v any) {
	t.Helper()
	for range 150 {
		if b, err := os.ReadFile(filepath.Join(dir, "hasil.json")); err == nil {
			if err := json.Unmarshal(b, v); err != nil {
				t.Fatalf("%v: %s", err, b)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Skip("Penjadwal Tugas tidak menjalankan tugasnya dalam 30 detik")
}

// reportSystem (proses SYSTEM) menyerahkan v ke systemResult.
func reportSystem(t *testing.T, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	tmp := filepath.Join(exeDir(), "hasil.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(exeDir(), "hasil.json")); err != nil {
		t.Fatal(err)
	}
}

type stateSeen struct {
	SID, Err       string
	Nobody, Locked bool
}

func seen(c consoleUser) stateSeen {
	s := stateSeen{SID: c.SID, Nobody: c.Nobody, Locked: c.Locked}
	if c.Err != nil {
		s.Err = c.Err.Error()
	}
	return s
}

type systemSaw struct {
	Sessions []stateSeen  // untuk tiap sesi yang ditanyakan
	Zero     bool         // sesi layanan dianggap terkunci: Windows menjawab "tidak diketahui"
	Installs installFacts // "service install" yang dijalankan proses itu, seperti oleh alat penyebar aplikasi
}

// Keadaan sesi seperti yang dibaca layanan sungguhan, yaitu proses SYSTEM di sesi 0: pengguna di layar dikenali, dan sesi tanpa
// pengguna terlihat kosong. Pemasangan dari sana tidak menebak pemiliknya.
func TestConsoleStateSystem(t *testing.T) {
	const gone = 0xFFFFFF00
	dir := runAsSystem(t, "TestConsoleStateSystemProcess", fmt.Sprint(mySession(t)), "0", fmt.Sprint(uint32(gone)))
	var saw systemSaw
	systemResult(t, dir, &saw)
	got := saw.Sessions
	me, err := processSID(windows.GetCurrentProcessId())
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", saw, err)
	}
	if !saw.Zero {
		t.Error("sesi yang keadaannya tidak diketahui dianggap tidak terkunci")
	}
	if f := saw.Installs; f.Someone || f.Runner.SID != sidSystem || f.owner() != "" {
		t.Errorf("dipasang alat penyebar aplikasi: %+v, pemiliknya %q; harusnya tidak ada", f, f.owner())
	}
	if desk := inputDeskName(); mySession(t) != consoleSession() || desk == "" {
		t.Logf("tes ini tidak jalan di sesi yang tampil di layar, jadi penggunanya tidak dibandingkan: %+v", got[0])
	} else if want := (stateSeen{SID: me, Locked: desk != "Default"}); got[0] != want {
		t.Errorf("sesi di layar terbaca %+v, harusnya %+v", got[0], want)
	}
	if got[1] != (stateSeen{Nobody: true}) {
		t.Errorf("sesi tanpa pengguna terbaca %+v", got[1])
	}
	t.Logf("sesi yang tidak ada terbaca %+v", got[2])
}

// TestConsoleStateSystemProcess = proses SYSTEM milik TestConsoleStateSystem; nomor sesinya ada di argumen.
func TestConsoleStateSystemProcess(t *testing.T) {
	if flag.NArg() != 3 {
		t.Skip("dijalankan TestConsoleStateSystem sebagai SYSTEM")
	}
	saw := systemSaw{Zero: sessionLocked(0), Installs: whoInstalls()}
	for _, arg := range flag.Args() {
		var session uint32
		fmt.Sscan(arg, &session)
		saw.Sessions = append(saw.Sessions, seen(consoleOf(session)))
	}
	reportSystem(t, saw)
}

type loginSaw struct {
	States []stateSeen // semua yang terlihat di sesi lain yang tampil di layar
	Tools  []string    // keluaran alat Windows yang dijalankan
}

// Layar login sungguhan: sesi tes ini dilepas dari layar seperti "Switch user", jadi Windows menampilkan layar login di sesi lain.
// Layanan harus melihatnya sebagai belum ada yang masuk, karena hanya di situ PC yang baru menyala bisa diremote.
func TestConsoleLoginScreen(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("melepas Windows ini dari layarnya sebentar")
	}
	mine, back := mySession(t), func() bool { return mySession(t) == consoleSession() && inputDeskName() == "Default" }
	if !back() {
		t.Skip("tes ini tidak jalan di sesi yang tampil di layar")
	}
	for _, tool := range []string{"tsdiscon.exe", "tscon.exe"} {
		if !fileExists(filepath.Join(os.Getenv("SystemRoot"), "System32", tool)) {
			t.Skipf("%s tidak ada di Windows ini", tool)
		}
	}
	var got loginSaw
	systemResult(t, runAsSystem(t, "TestConsoleLoginScreenProcess", fmt.Sprint(mine)), &got)
	t.Logf("terlihat %+v", got)
	if !slices.Contains(got.States, stateSeen{Nobody: true}) {
		t.Error("layar login tidak pernah terlihat sebagai belum ada yang masuk")
	}
	for i := 0; !back(); i++ { // tes sesudah ini memerlukan desktopnya
		if i == 100 {
			t.Fatal("sesi ini tidak tampil lagi di layar")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestConsoleLoginScreenProcess = proses SYSTEM milik TestConsoleLoginScreen; nomor sesi yang dilepas ada di argumen.
func TestConsoleLoginScreenProcess(t *testing.T) {
	if flag.NArg() != 1 {
		t.Skip("dijalankan TestConsoleLoginScreen sebagai SYSTEM")
	}
	var mine uint32
	fmt.Sscan(flag.Arg(0), &mine)
	var saw loginSaw
	tool := func(name string, args ...string) {
		out, err := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", name), args...).CombinedOutput()
		saw.Tools = append(saw.Tools, fmt.Sprintf("%s %v: %v %s", name, args, err, out))
	}
	tool("tsdiscon.exe", fmt.Sprint(mine))
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		switch s := consoleSession(); s {
		case noSession: // sedang berganti
		case mine: // runner CI memasukkan penggunanya lagi sendiri, setengah detik sesudah dilepas
			if len(saw.States) > 0 {
				end = time.Now()
			}
		default:
			if c := seen(consoleOf(s)); !slices.Contains(saw.States, c) {
				saw.States = append(saw.States, c)
			}
		}
	}
	tool("tscon.exe", fmt.Sprint(mine), "/dest:console") // gagal bila sudah kembali sendiri
	reportSystem(t, saw)
}

// ---------- pemilik ----------

// Isi flag -owner: SID atau nama akun pengguna. Grup, akun layanan, dan yang tidak ada ditolak.
func TestOwnerLookup(t *testing.T) {
	me, err := processSID(windows.GetCurrentProcessId())
	if err != nil || !userSID(me) {
		t.Skipf("tes ini harus jalan sebagai akun pengguna biasa: %s %v", me, err)
	}
	for _, s := range []string{me, strings.ToLower(me), runnerAccount().Name} {
		if got, err := lookupOwner(s); got != me || err != nil {
			t.Errorf("%q: %q, %v; harusnya %q", s, got, err, me)
		}
	}
	group := me[:strings.LastIndex(me, "-")] + "-513" // grup utama semua akun di PC atau domain ini: hanya jenisnya yang membedakan SID-nya
	for _, s := range []string{sidAdmins, sidSystem, "S-1-1-0", "S-1-5-21-1-2-3-1001", "S-1-", "SYSTEM", accountName(sidAdmins), group, accountName(group),
		`fargrip-uji\tidak-ada`} {
		if got, err := lookupOwner(s); err == nil || got != "" || !strings.Contains(err.Error(), "-owner") {
			t.Errorf("%q diterima sebagai %q, %v", s, got, err)
		}
	}
	for _, sid := range []string{sidAdmins, group} { // sesi yang namanya sama dengan nama grup
		if got := findUser(accountName(sid)); got != "" {
			t.Errorf("grup %s dianggap pengguna %s", accountName(sid), got)
		}
	}
}

// Argumen yang salah tulis menggagalkan perintahnya: tanpa itu pemiliknya dipilihkan, atau menjadi akun lain yang namanya
// kebetulan sama dengan kata pertamanya.
func TestOwnerFlag(t *testing.T) {
	setVar(t, &instOwner, "")
	setVar(t, &instTok, "")
	if ff, err := serviceFlags([]string{"-token", "abc", "-ffmpeg", `C:\Program Files\ffmpeg.exe`}); err != nil || ff != `C:\Program Files\ffmpeg.exe` || instTok != "abc" || instOwner != "" {
		t.Errorf("argumen dari aplikasi: %q %q %q %v", ff, instTok, instOwner, err)
	}
	if _, err := serviceFlags([]string{"-token", "abc", "-ffmpeg", ""}); err != nil { // aplikasi yang belum punya ffmpeg
		t.Errorf("argumen dari aplikasi tanpa ffmpeg: %v", err)
	}
	if _, err := serviceFlags([]string{"-owner", `PC\Budi Santoso`}); err != nil || instOwner != `PC\Budi Santoso` {
		t.Errorf("-owner: %q %v", instOwner, err)
	}
	for _, args := range [][]string{{"-owner", `PC\Budi`, "Santoso"}, {"-ownr", "budi"}, {"owner", "budi"}, {"-owner"}, {"-owner", ""}, {"-owner="}} {
		if _, err := serviceFlags(args); !errors.Is(err, errUsage) {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// Skrip yang salah tulis mendapat kode keluar 2, dan tidak ada yang dipasang. Pemasangan yang gagal: kode 1, yang dibaca installer.
func TestOwnerFlagExit(t *testing.T) {
	root := t.TempDir()
	for _, c := range []struct {
		args []string
		code int
		said string
	}{
		{[]string{"-owner", ""}, 2, "Gagal: " + errUsage.Error()},
		{[]string{"-owner", `PC\Budi`, "Santoso"}, 2, "Gagal: " + errUsage.Error()},
		{[]string{"-ownr", `PC\Budi`}, 2, "Gagal: " + errUsage.Error()},
		{[]string{"-owner", sidAdmins}, 1, "Gagal: "},
	} {
		p := exec.Command(os.Args[0], append([]string{"-test.run=^TestOwnerFlagProcess$", "--", root, "install"}, c.args...)...)
		out, err := p.CombinedOutput()
		if p.ProcessState == nil || p.ProcessState.ExitCode() != c.code || !strings.Contains(string(out), c.said) {
			t.Errorf("%q: %v, harusnya kode %d: %s", c.args, err, c.code, out)
		}
	}
}

// Sebabnya juga ada di service.log dan di hasil pemasangan: exe rilis tidak bisa menulis ke Command Prompt.
func TestOwnerFlagReported(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	setVar(t, &instOwner, "")
	setVar(t, &instTok, "")
	if err := installService([]string{"-token", "penanda", "-owner", ""}); !errors.Is(err, errUsage) {
		t.Fatal(err)
	}
	if s := readText(t, filepath.Join(dir, "service.log")); !strings.Contains(s, "gagal: "+errUsage.Error()) {
		t.Errorf("service.log: %q", s)
	}
	if s := readInstallFile("install-result.txt", "penanda"); !strings.HasPrefix(s, "gagal: "+errUsage.Error()) {
		t.Errorf("hasil pemasangan: %q", s)
	}
}

// TestOwnerFlagProcess = "FarGrip.exe service ..." milik TestOwnerFlagExit: argumen pertama foldernya, sisanya untuk runService.
func TestOwnerFlagProcess(t *testing.T) {
	if flag.NArg() < 2 {
		t.Skip("dijalankan TestOwnerFlagExit")
	}
	root := flag.Arg(0)
	os.Setenv("ProgramData", filepath.Join(root, "data"))
	os.Setenv("LocalAppData", filepath.Join(root, "lokal"))
	os.Setenv("ProgramFiles", os.Args[0]) // berkas, bukan folder: pemasangan yang terlanjur jalan berhenti sebelum ada yang disalin
	os.MkdirAll(os.Getenv("ProgramData"), 0o755)
	svcName = "fargrip-uji-" + randHex(4)
	runService(flag.Args()[1:])
	os.Exit(0)
}

// Pemilik yang tidak sah menggagalkan pemasangan sebelum apa pun disentuh, juga layanan lama.
func TestOwnerRefusedEarly(t *testing.T) {
	fakeProgramData(t)
	file := filepath.Join(t.TempDir(), "bukan-folder")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramFiles", file) // pemasangan yang terlanjur jalan berhenti di sini, sebelum ada yang disalin
	setVar(t, &svcName, "fargrip-uji-"+randHex(4))
	setVar(t, &instOwner, "")
	if err := installService([]string{"-owner", sidAdmins}); err == nil || !strings.Contains(err.Error(), "-owner") {
		t.Errorf("pemasangan dengan pemilik berupa grup: %v", err)
	}
}

// "service install" mencatat pengguna sesi Windows tempat ia dijalankan. Pemilik yang sudah tercatat dipertahankan beserta
// identitasnya, kecuali Administrator menyebut yang lain, dan berkas yang tidak bisa dibaca tidak ditimpa.
func TestOwnerRecord(t *testing.T) {
	hostFolder(t)
	me, err := processSID(windows.GetCurrentProcessId())
	if err != nil || !userSID(me) {
		t.Skipf("tes ini harus jalan sebagai akun pengguna biasa: %s %v", me, err)
	}
	only := func(sid string) string { return "{\n  \"owner\": \"" + sid + "\"\n}" }
	step := func(what, asked, want string, said ...string) {
		t.Helper()
		var logged strings.Builder
		log.SetOutput(&logged)
		out := printed(t, func() {
			if err := recordOwner(asked); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		})
		log.SetOutput(os.Stderr)
		if !strings.Contains(logged.String(), strings.TrimSpace(out)) { // di pemasangan massal hanya log-nya yang bisa dilihat
			t.Errorf("%s: log-nya %q", what, &logged)
		}
		if got := hostFile(t); got != want {
			t.Errorf("%s: host.json %q, harusnya %q", what, got, want)
		}
		for _, s := range said {
			if !strings.Contains(out, s) {
				t.Errorf("%s: kabarnya %q, harusnya memuat %q", what, out, s)
			}
		}
	}
	step("belum ada host.json", "", only(me), accountName(me))
	if err := os.Remove(hostJSONPath()); err != nil {
		t.Fatal(err)
	}
	real := whoInstalls
	setVar(t, &whoInstalls, func() installFacts { // password Administrator diisi di jendela UAC pengguna lain
		f := real()
		f.Session, f.Someone = account{`PC\tamu`, sidB}, true
		return f
	})
	step("dipasang di sesi pengguna lain", "", only(sidB), sidB)
	setVar(t, &whoInstalls, func() installFacts { return installFacts{Someone: true, Runner: real().Runner} })
	if err := os.Remove(hostJSONPath()); err != nil {
		t.Fatal(err)
	}
	how := ownerCmd(installDir(), `NAMA-PC\nama`)
	step("tidak diketahui siapa pemakainya", "", "", "belum tercatat", how)
	instTok = "penanda"
	printed(t, func() { err = recordOwner("") })
	instTok = ""
	if !errors.Is(err, errOwnerUnknown) || !strings.Contains(err.Error(), how) {
		t.Errorf("diminta dari dasbor, tapi pemiliknya tidak diketahui: %v", err)
	}
	setVar(t, &whoInstalls, real)
	step("dicatat belakangan", me, only(me), accountName(me))
	own := identity("pw")
	own.Owner = me
	if err := writeHostJSON(own); err != nil {
		t.Fatal(err)
	}
	full := hostFile(t)
	step("sudah punya pemilik", "", full, "tidak diubah", accountName(me))
	step("diminta, dan memang pemiliknya", me, full, "tidak diubah", accountName(me))
	step("diganti Administrator", sidB, only(sidB), "diganti", sidB)
	step("pemilik lain dipertahankan", "", only(sidB), "tidak diubah", sidB, how)
	free := blockWrites(t)
	if out := printed(t, func() { err = recordOwner(me) }); err == nil || out != "" || hostFile(t) != only(sidB) {
		t.Errorf("tidak bisa ditulis: %v, kabarnya %q, isinya %q", err, out, hostFile(t))
	}
	free()
	if err := writeHostJSON(identity("pw-lama")); err != nil { // identitasnya milik siapa tidak diketahui
		t.Fatal(err)
	}
	step("identitas tanpa pemilik", "", only(me), accountName(me))
	for _, body := range []string{"{", "", `{"id": "111222333", "owner": "` + sidB} { // pemiliknya tidak diketahui, dan tidak akan terbaca lagi
		if err := os.WriteFile(hostJSONPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		step(fmt.Sprintf("rusak: %q", body), "", only(me), accountName(me))
	}
	impatient(t, mustHold(t, hostJSONPath(), holdAlone), func() { err = recordOwner(sidB) })
	if !errors.Is(err, errHostUnread) || hostFile(t) != only(me) {
		t.Errorf("host.json tidak kunjung dilepas: %v, isinya %q", err, hostFile(t))
	}
}

// Pengguna sesi ini dikenali dari namanya, dan dari desktop-nya bila namanya tidak bisa dicari.
func TestOwnerSession(t *testing.T) {
	me, err := processSID(windows.GetCurrentProcessId())
	if err != nil || !userSID(me) || mySession(t) == 0 {
		t.Skipf("tes ini harus jalan di sesi Windows seorang pengguna: %s %v", me, err)
	}
	a, someone := mySessionUser(findUser)
	if r := runnerAccount(); !someone || a.SID != me || !strings.EqualFold(a.Name, r.Name) || r.SID != me {
		t.Errorf("pengguna sesi ini %+v (%v), yang menjalankan tes %+v; harusnya %s", a, someone, r, me)
	}
	if got := desktopOwners(winProcesses(), 0xFFFFFF00); len(got) > 0 {
		t.Errorf("sesi yang tidak ada: %q", got)
	}
	if !explorerRuns(t) {
		t.Skip("explorer.exe tidak jalan di sesi ini")
	}
	b, someone := mySessionUser(func(string) string { return "" })
	if !someone || b != a {
		t.Errorf("namanya tidak bisa dicari: %+v (%v), harusnya %+v", b, someone, a)
	}
}

// explorerRuns: ada explorer.exe di sesi Windows tes ini.
func explorerRuns(t *testing.T) bool {
	t.Helper()
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	p := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &p); err == nil; err = windows.Process32Next(snap, &p) {
		var session uint32
		if strings.EqualFold(windows.UTF16ToString(p.ExeFile[:]), "explorer.exe") && windows.ProcessIdToSessionId(p.ProcessID, &session) == nil && session == mySession(t) {
			return true
		}
	}
	return false
}

// Dasbor mendapat perintah yang bisa langsung dijalankan Administrator untuk memindahkan layanannya ke pengguna ini, dan nomor proses
// layanannya, supaya pemasangan yang tidak mengubah apa pun tidak disebut berhasil.
func TestOwnerDashboard(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	setVar(t, &svcName, "EventLog") // layanan Windows yang selalu jalan
	w := httptest.NewRecorder()
	(&Host{}).serveService(w, httptest.NewRequest("GET", "/api/local/service", nil))
	var got struct {
		OwnerCmd string
		PID      uint32
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if want := `"` + filepath.Join(installDir(), "FarGrip.exe") + `" service install -owner "` + runnerAccount().Name + `"`; got.OwnerCmd != want {
		t.Errorf("perintahnya %s, harusnya %s", got.OwnerCmd, want)
	}
	if got.PID == 0 || got.PID != svcPID() {
		t.Errorf("nomor proses layanannya %d, harusnya %d", got.PID, svcPID())
	}
}

// ---------- sinkron lewat agen SYSTEM ----------

// Jalur penuh dari aplikasi ke host.json lewat agen yang sungguh SYSTEM. Ketiga penolakan sampai ke dasbor, dan sesudah layanannya
// dipasang ulang (prosesnya berganti) identitasnya langsung dikirim lagi, walau tadi ditolak atau sudah pernah diterima.
func TestAgentSyncSystem(t *testing.T) {
	hostFolder(t)
	testPipe(t, `\\.\pipe\ProtectedPrefix\Administrators\fargrip-uji-`)
	t.Setenv("ProgramFiles", runAsSystem(t, "TestAgentSyncSystemProcess", agentPipePath, fmt.Sprint(mySession(t))))
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; !agentUp(); i++ {
		if i == 150 {
			t.Skip("Penjadwal Tugas tidak menjalankan agen uji dalam 30 detik")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// layanan Windows yang selalu jalan, untuk meniru layanan FarGrip yang prosesnya berganti
	restarted := func(name string) {
		t.Helper()
		old := svcPID()
		setVar(t, &svcName, name)
		if pid := svcPID(); pid == 0 || pid == old {
			t.Skipf("layanan %s tidak punya proses sendiri (%d, sebelumnya %d)", name, pid, old)
		}
	}
	dash := func(what string, why error) { // why = penolakan yang ditampilkan; nil = tidak ada
		t.Helper()
		w := httptest.NewRecorder()
		(&Host{}).serveService(w, httptest.NewRequest("GET", "/api/local/service", nil))
		type flags struct{ NoOwner, OtherOwner, Damaged bool }
		var got flags
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got != (flags{why == errSyncNoOwner, why == errSyncNotOwner, why == errSyncDamaged}) {
			t.Errorf("%s: dasbor mendapat %s (%v)", what, w.Body, err)
		}
	}
	me, err := processSID(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{cfg: &Config{ID: "111222333", Password: "pw-uji", Key: strings.Repeat("k", 32)}}
	var memo syncMemo
	stored := func(what string, want bool) {
		t.Helper()
		if s, err := readHostJSON(); (err == nil && s.ID == "111222333" && s.Owner == me) != want {
			t.Errorf("%s: identitas tersimpan %+v (%v), harusnya %v", what, s, err, want)
		}
	}
	restarted("EventLog")
	h.syncOnce(&memo)
	stored("belum ada pemilik", false)
	dash("belum ada pemilik", errSyncNoOwner)
	if err := writeHostOwner(sidB); err != nil {
		t.Fatal(err)
	}
	h.syncOnce(&memo) // layanan yang sama sudah menjawab: tidak ditanya lagi
	dash("layanan yang sama", errSyncNoOwner)
	restarted("Schedule")
	dash("baru dipasang ulang", nil)
	h.syncOnce(&memo)
	stored("milik orang lain", false)
	dash("milik orang lain", errSyncNotOwner)
	if err := writeHostOwner(me); err != nil {
		t.Fatal(err)
	}
	h.syncOnce(&memo) // layanan ini baru saja menolaknya
	stored("belum dipasang ulang", false)
	restarted("EventLog")
	h.syncOnce(&memo)
	stored("dipasang ulang pemiliknya", true)
	dash("diterima", nil)
	if err := writeHostOwner(me); err != nil { // "service install -owner" membuang identitasnya
		t.Fatal(err)
	}
	h.syncOnce(&memo)
	stored("layanan yang sama", false)
	restarted("Schedule")
	h.syncOnce(&memo)
	stored("dipasang ulang selagi aplikasinya tetap jalan", true)

	if err := os.WriteFile(hostJSONPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.Password = "pw-sesudah-rusak"
	h.syncOnce(&memo)
	stored("host.json rusak", false)
	dash("host.json rusak", errSyncDamaged)
	b, _ := json.Marshal(syncedFrom(h.cfg))
	if memo.due(syncKey(b, svcPID()), time.Now()) {
		t.Error("identitas yang ditolak karena host.json rusak dikirim terus")
	}
	setVar(t, &whoInstalls, func() installFacts { return installFacts{Someone: true, Session: account{SID: me}} })
	printed(t, func() { err = recordOwner("") }) // Pasang ulang
	if err != nil {
		t.Fatal(err)
	}
	restarted("EventLog")
	dash("host.json rusak, dipasang ulang", nil)
	h.syncOnce(&memo)
	stored("host.json rusak, dipasang ulang", true)

	if err := writeHostOwner(sidB); err != nil {
		t.Fatal(err)
	}
	h.cfg.Password = "pw-kedua"
	h.syncOnce(&memo)
	dash("ditolak lagi", errSyncNotOwner)
	if err := writeHostOwner(me); err != nil {
		t.Fatal(err)
	}
	h.cfg.Password = "pw-ketiga"
	time.AfterFunc(6*time.Second, mustHold(t, hostJSONPath(), holdAlone)) // agennya butuh lebih lama untuk menjawab
	h.syncOnce(&memo)
	stored("host.json sedang dipegang program lain", true)
	dash("diterima layanan yang tadi menolak", nil)
	b, _ = json.Marshal(syncedFrom(h.cfg))
	if memo.due(syncKey(b, svcPID()), time.Now()) {
		t.Error("aplikasi tidak menunggu jawaban agen yang tertahan")
	}

	// host tanpa jendela mengirim isi config.json, bukan pengaturannya di memori dari saat ia dimulai
	t.Setenv("APPDATA", t.TempDir())
	file := *h.cfg
	file.Password = "pw-berkas"
	file.save()
	h.headless = true
	h.syncOnce(&memo)
	if s, err := readHostJSON(); err != nil || s.Password != "pw-berkas" {
		t.Errorf("tanpa jendela: identitas tersimpan %+v (%v)", s, err)
	}
	if err := os.WriteFile(configPath(), []byte(`{"id":"1112`), 0o600); err != nil { // sedang ditulis aplikasi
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
	agentPipePath = flag.Arg(0)
	var session uint32
	fmt.Sscan(flag.Arg(1), &session)
	os.Setenv("ProgramFiles", exeDir())
	log.Fatal(serveAgent(session))
}
