package main

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// testCopy = salinan exe tes ini di folder sementaranya sendiri, untuk proses yang bisa hidup lebih lama dari tesnya
// atau menukar exe-nya sendiri. Foldernya dihapus sesudah prosesnya berakhir.
func testCopy(t *testing.T, name string) (dir, exe string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-uji")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(200 * time.Millisecond)
		}
	})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(dir, name)
	copyTo(t, self, exe)
	return dir, exe
}

// copyTo menyalin isi berkas saja. copyFile menjaga salinannya sampai proses ini berakhir.
func copyTo(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err == nil {
		err = os.WriteFile(dst, b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// sleeper = proses Windows biasa yang hidup sampai dihentikan (paling lama semenit), beserta handle-nya dengan hak rights.
func sleeper(t *testing.T, rights uint32) (*exec.Cmd, windows.Handle) {
	t.Helper()
	p := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "ping.exe"), "-n", "60", "127.0.0.1")
	if err := p.Start(); err != nil {
		t.Skipf("ping.exe tidak bisa dijalankan: %v", err)
	}
	h, err := windows.OpenProcess(rights, false, uint32(p.Process.Pid))
	t.Cleanup(func() {
		p.Process.Kill()
		p.Wait()
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, h
}

// slowProc = proses yang lambat berakhir: h tidak berhak menghentikannya, dan ia baru berakhir 0,7 detik sesudah end.
// alive melihatnya lewat handle lain.
func slowProc(t *testing.T) (h windows.Handle, end func(), alive func() bool) {
	t.Helper()
	p, h := sleeper(t, windows.SYNCHRONIZE)
	watch, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(watch) })
	return h, func() { time.AfterFunc(700*time.Millisecond, func() { p.Process.Kill() }) }, func() bool { return procAlive(watch) }
}

// Agen yang dihentikan sudah sungguh berakhir saat penggantinya dijalankan, juga bila berakhirnya makan waktu.
func TestEndProcess(t *testing.T) {
	p, h := sleeper(t, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE)
	watch, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(watch)
	endProcess(h, "proses uji")
	if procAlive(watch) {
		t.Error("prosesnya tidak dihentikan")
	}
	h, end, alive := slowProc(t)
	end()
	t0 := time.Now()
	endProcess(h, "proses uji yang lambat")
	if d := time.Since(t0); alive() || d > 4*time.Second {
		t.Errorf("ditunggu %v, sesudahnya masih hidup = %v (harusnya sampai prosesnya berakhir, 0,7 detik)", d, alive())
	}
}

// Pengawas layanan: agen yang gagal dicoba lagi dengan jeda, sesi yang berganti langsung mendapat agennya, dan agen maupun
// host SYSTEM yang dihentikan sudah sungguh berakhir sebelum pengawas melanjutkan. Nama pipa lama dipegang sejak agen
// pertama belum ada sampai sesinya sudah berganti-ganti.
//
// Mula-mula nama lama itu dilayani program lain, dan satu exe di folder layanan ditahan: agennya tetap dijalankan, dan keduanya
// diambil begitu bebas. Sesudah itu tidak ada exe di sana yang bisa ditahan program lain, sampai layanannya berhenti.
func TestSuperviseAgent(t *testing.T) {
	testPipe(t, testPipePrefix)
	t.Setenv("ProgramFiles", t.TempDir()) // tanpa host.json: host SYSTEM tidak ikut dijalankan
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exes := []string{filepath.Join(installDir(), "FarGrip.exe"), filepath.Join(installDir(), "ffmpeg.exe")}
	for _, p := range exes {
		if err := os.WriteFile(p, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	other, err := newPipe(oldAgentPipePath, "D:(A;;GA;;;WD)", true, 1)
	if err != nil {
		t.Fatal(err)
	}
	free := mustHold(t, exes[1], holdAlone)
	var session atomic.Uint32
	setVar(t, &consoleSession, session.Load)
	type proc struct {
		h   windows.Handle
		err error
	}
	asked, answer := make(chan uint32), make(chan proc)
	setVar(t, &startInSession, func(sid uint32, args string) (windows.Handle, error) {
		if want := fmt.Sprintf("agent -session %d", sid); args != want {
			t.Errorf("yang dijalankan %q, harusnya %q", args, want)
		}
		asked <- sid
		p := <-answer
		return p.h, p.err
	})
	stop, poke, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	none := func() proc { return proc{err: errors.New("agen uji tidak bisa dijalankan")} }
	// rounds menjalankan n putaran pengawas. Hasilnya sesi mana saja yang dimintakan agen; give menjawab permintaannya.
	rounds := func(n int, give func() proc) (sids []uint32) {
		t.Helper()
		for n > 0 {
			select {
			case poke <- struct{}{}: // diterima begitu putaran yang sedang jalan selesai
				n--
			case sid := <-asked:
				if sid != session.Load() { // diminta sebelum sesinya berganti
					answer <- none()
					continue
				}
				sids = append(sids, sid)
				answer <- give()
			case <-time.After(20 * time.Second):
				t.Fatal("pengawas menggantung")
			}
		}
		return sids
	}

	session.Store(1)
	t0 := time.Now()
	go func() { superviseAgent(stop, poke); close(done) }()
	if got := rounds(6, none); !slices.Equal(got, []uint32{1}) && time.Since(t0) < paceMin {
		t.Errorf("agen yang gagal dicoba di tiap putaran: %v", got)
	}
	windows.CloseHandle(other)
	free()
	rounds(2, none)
	for _, p := range exes {
		if release, err := holdAlone(p); err == nil {
			release()
			t.Errorf("%s bisa ditahan program lain", filepath.Base(p))
		}
	}
	if isElevated() { // izinnya hanya untuk SYSTEM dan Administrators
		waitOldHeld(t)
	}
	session.Store(2)
	agent, end, alive := slowProc(t)
	if got := rounds(2, func() proc { return proc{h: agent} }); !slices.Equal(got, []uint32{2}) {
		t.Errorf("sesi 2 tampil: %v", got)
	}
	if got := rounds(3, none); got != nil {
		t.Errorf("agennya masih hidup, tapi dijalankan lagi: %v", got)
	}
	session.Store(3)
	end()
	host, endHost, hostAlive := slowProc(t)
	if got := rounds(2, func() proc {
		if alive() {
			t.Error("agen baru dijalankan padahal yang lama belum berakhir")
		}
		sysHostProc = host // pengawas menghentikannya di putaran ini juga: tidak ada yang mengizinkannya
		endHost()
		_, h := sleeper(t, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE)
		return proc{h: h}
	}); !slices.Equal(got, []uint32{3}) {
		t.Errorf("sesi 3 tampil: %v", got)
	}
	if hostAlive() {
		t.Error("pengawas melanjutkan padahal host SYSTEM yang dihentikan belum berakhir")
	}
	if isElevated() {
		oldNameClosed(t, "sesudah sesinya berganti")
	}
	close(stop)
	for running := true; running; {
		select {
		case <-asked: // putaran yang masih sempat jalan
			answer <- none()
		case <-done:
			running = false
		}
	}
	killAgents()
	for _, p := range exes { // sesudah layanannya berhenti tidak dijaga lagi
		mustHold(t, p, holdAlone)()
	}
}

// holdAlone membuka p tanpa berbagi, seperti program lain yang ingin menahannya.
func holdAlone(p string) (release func(), err error) {
	h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}

// mustHold menahan p dengan cara hold. Diulang sebentar: antivirus biasa memeriksa berkas yang baru dibuat atau dijalankan.
func mustHold(t *testing.T, p string, hold func(string) (func(), error)) (release func()) {
	t.Helper()
	for i := 0; ; i++ {
		release, err := hold(p)
		if err == nil {
			return release
		}
		if i == 100 {
			t.Fatalf("%s tidak bisa ditahan: %v", filepath.Base(p), err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Exe yang dijaga tidak bisa ditahan pengguna yang boleh membacanya, dengan cara apa pun. Yang sah tetap bisa:
// dijalankan, diperiksa agen, dan diganti namanya saat update.
func TestSuperviseKeepExe(t *testing.T) {
	_, exe := testCopy(t, "FarGrip.exe")
	h := keepExe(exe)
	if h == 0 {
		t.Fatal("exe-nya tidak bisa dijaga")
	}
	if release, err := holdAlone(exe); err == nil {
		release()
		t.Error("bisa dibuka tanpa berbagi")
	}
	if release, err := lockContent(exe); err == nil {
		release()
		t.Error("isinya bisa dikunci")
	}
	if f, err := os.OpenFile(exe, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Error("bisa ditulisi, jadi yang menggantinya di tempat merusaknya di tengah jalan")
	}
	if why := clientExeRefused(exe); why != "" {
		t.Errorf("agen tidak bisa memeriksanya: %s", why)
	}
	if out, err := exec.Command(exe, "-test.run=^$").CombinedOutput(); err != nil {
		t.Errorf("tidak bisa dijalankan: %v %s", err, out)
	}
	for _, shared := range []bool{false, true} {
		release, asked := askOplock(t, exe, shared)
		release()
		if errors.Is(asked, windows.ERROR_IO_PENDING) {
			t.Errorf("bisa ditahan dengan oplock (jenis bersama = %v)", shared)
		}
	}
	old := exe + ".old"
	eventually(t, "tidak bisa diganti namanya", func() bool { return os.Rename(exe, old) == nil }) // diulang: lihat mustHold
	windows.CloseHandle(h)
	// sesudah dilepas keduanya bisa lagi, jadi yang di atas sungguh ditolak karena exe-nya dijaga
	mustHold(t, old, holdAlone)()
	mustHold(t, old, lockContent)()
}

// Dengan BD_UJI_DIAM exe tes ini diam saja, apa pun argumennya: tiruan proses di folder layanan untuk TestSuperviseLeftovers.
func init() {
	if os.Getenv("BD_UJI_DIAM") != "" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

// Agen dan host SYSTEM yang ditinggalkan layanan versi lama sudah berakhir sebelum layanan yang baru menjalankan miliknya, walau exe
// lamanya sudah berganti nama. Proses lain di folder itu, dan yang sama dari folder lain, tidak disentuh.
func TestSuperviseLeftovers(t *testing.T) {
	dir, _ := testCopy(t, "FarGrip.exe")
	dir, err := filepath.EvalSymlinks(dir) // tanpa nama pendek (RUNNER~1): sesudah exe-nya berganti nama, Windows bisa menyebut foldernya dengan nama panjang
	if err != nil {
		t.Fatal(err)
	}
	exe, ff := filepath.Join(dir, "FarGrip.exe"), filepath.Join(dir, "ffmpeg.exe")
	copyTo(t, exe, ff)
	_, elsewhere := testCopy(t, "FarGrip.exe")
	type proc struct {
		name string
		h    windows.Handle
		ends bool
	}
	var procs []proc
	start := func(ends bool, exe string, args ...string) {
		t.Helper()
		c := exec.Command(exe, args...)
		c.Env = append(os.Environ(), "BD_UJI_DIAM=1")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(c.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { windows.CloseHandle(h) })
		procs = append(procs, proc{filepath.Base(exe) + " " + strings.Join(args, " "), h, ends})
	}
	start(true, exe, "agent", "-session", "2")
	start(true, exe, "host", "-system")
	start(false, exe, "-minimized")
	start(false, elsewhere, "agent", "-session", "2")
	old := filepath.Join(dir, "FarGrip.old-1.exe")
	eventually(t, "exe versi lama tidak bisa diganti namanya", func() bool { return os.Rename(exe, old) == nil }) // diulang: lihat mustHold
	copyTo(t, elsewhere, exe)
	start(false, exe, "service", "restart")
	start(false, ff, "-i", "agent")
	out, err := exec.Command(exe, "-test.run=^TestSuperviseLeftoversProcess$", "-test.v", "layanan").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, p := range procs {
		if procAlive(p.h) == p.ends {
			t.Errorf("%s: masih jalan = %v\n%s", p.name, p.ends, out)
		}
	}
}

// TestSuperviseLeftoversProcess = "layanan" yang baru mulai milik TestSuperviseLeftovers, dijalankan dari folder itu.
func TestSuperviseLeftoversProcess(t *testing.T) {
	if flag.Arg(0) != "layanan" {
		t.Skip("dijalankan TestSuperviseLeftovers")
	}
	endLeftovers()
}

// Proses anak layanan ikut berhenti begitu layanannya berakhir, dan tidak sebelum itu.
func TestWatchParent(t *testing.T) {
	const see = windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION
	_, child := sleeper(t, see)
	defer windows.CloseHandle(child)
	time.Sleep(50 * time.Millisecond)
	parent, ph := sleeper(t, see) // lebih muda dari anaknya, seperti bila jam PC dimundurkan selagi layanan jalan
	watch := func(child windows.Handle) chan bool {
		t.Helper()
		gone := make(chan bool, 1)
		if err := watchParent(uint32(parent.Process.Pid), child, func() { gone <- true }); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	select {
	case <-watch(windows.CurrentProcess()): // exe tes ini tidak satu folder dengan "induk" itu
	case <-time.After(5 * time.Second):
		t.Error("program lain yang memakai ulang nomor induk dianggap induknya")
	}
	gone := watch(child)
	select {
	case <-gone:
		t.Fatal("induk yang masih hidup dianggap berakhir")
	case <-time.After(500 * time.Millisecond):
	}
	parent.Process.Kill()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("induk berakhir, tapi anaknya tidak diberi tahu")
	}
	parent.Wait()
	windows.CloseHandle(ph)
	for i := 0; i < 50; i++ { // nomornya baru hilang sesudah semua handle ke proses itu ditutup, termasuk milik pengawas tadi
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(parent.Process.Pid))
		if err != nil {
			break
		}
		windows.CloseHandle(h)
		time.Sleep(100 * time.Millisecond)
	}
	select {
	case <-watch(child): // sudah tidak ada sejak awal
	case <-time.After(5 * time.Second):
		t.Error("induk yang sudah tidak ada ditunggu terus")
	}
}

// fakeService menjalankan salinan exe tes ini sebagai "layanan" dengan satu proses anak; role = peran anaknya di
// TestServiceDeathProcess, beserta argumennya.
func fakeService(t *testing.T, role ...string) (service *exec.Cmd, child windows.Handle) {
	t.Helper()
	if !isElevated() {
		t.Skip("agen dan host SYSTEM hanya jalan dengan hak Administrator atau SYSTEM")
	}
	dir, exe := testCopy(t, "layanan.exe")
	data := filepath.Join(dir, "data") // terpisah dari ProgramFiles, seperti di PC sungguhan
	t.Setenv("ProgramFiles", dir)
	t.Setenv("ProgramData", data)
	os.MkdirAll(installDir(), 0o755)
	os.MkdirAll(data, 0o755)
	if err := writeHostJSON(syncedConfig{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Unattended: true, Owner: "S-1-5-21-1-2-3-1001"}); err != nil {
		t.Fatal(err)
	}
	service = exec.Command(exe, append([]string{"-test.run=^TestServiceDeathProcess$", "layanan"}, role...)...)
	out, err := service.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Process.Kill(); service.Wait() })
	line, _ := bufio.NewReader(out).ReadString('\n')
	pid, err := strconv.ParseUint(strings.TrimSpace(line), 10, 32)
	if err != nil {
		t.Fatalf("nomor proses %s: %q", role[0], line)
	}
	child, err = windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(child) })
	return service, child
}

// exitCode menunggu proses h berakhir sendiri; kodenya bukan yang diharapkan = log-nya ikut ditampilkan.
func exitCode(t *testing.T, h windows.Handle, want uint32) {
	t.Helper()
	if ev, _ := windows.WaitForSingleObject(h, 20000); ev != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(h, 1)
		t.Fatal("prosesnya tetap jalan")
	}
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil || code != want {
		logs, _ := filepath.Glob(filepath.Join(dataDirAll(), "*.log"))
		for _, p := range logs {
			t.Logf("%s:\n%s", filepath.Base(p), readText(t, p))
		}
		t.Errorf("berakhir dengan kode %d, harusnya %d (%v)", code, want, err)
	}
}

// Layanan mati mendadak: agen dan host SYSTEM ikut berhenti (kode 0: karena itu, bukan karena gagal), jadi nama pipanya
// bebas untuk agen dari layanan berikutnya.
func TestServiceDeath(t *testing.T) {
	for _, role := range []string{"agen", "host"} {
		t.Run(role, func(t *testing.T) {
			service, child := fakeService(t, role)
			service.Process.Kill()
			exitCode(t, child, 0)
		})
	}
}

// Agen yang tidak bisa melayani pipanya tidak diam saja: ia berakhir, lalu layanannya menjalankan agen baru.
func TestAgentPipeStuck(t *testing.T) {
	testPipe(t, testPipePrefix)
	h, err := newPipe(agentPipePath, "D:(A;;GA;;;WD)", true, 1) // namanya dipegang program lain
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	_, child := fakeService(t, "agen", agentPipePath)
	exitCode(t, child, 1)
}

// TestServiceDeathProcess = proses milik fakeService: "layanan" menjalankan anaknya lalu diam sampai dibunuh. "agen" dan
// "host" baru mulai sesudah layanannya mati (masukan yang diwarisinya putus), kecuali agen yang diberi nama pipa.
func TestServiceDeathProcess(t *testing.T) {
	if flag.NArg() == 0 {
		t.Skip("dijalankan TestServiceDeath")
	}
	os.Setenv("ProgramFiles", exeDir())
	os.Setenv("ProgramData", filepath.Join(exeDir(), "data"))
	switch flag.Arg(0) {
	case "layanan":
		child := exec.Command(os.Args[0], append([]string{"-test.run=^TestServiceDeathProcess$"}, flag.Args()[1:]...)...)
		if _, err := child.StdinPipe(); err != nil {
			t.Fatal(err)
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		fmt.Println(child.Process.Pid)
		time.Sleep(time.Minute)
	case "agen":
		if agentPipePath = flag.Arg(1); agentPipePath == "" {
			io.Copy(io.Discard, os.Stdin)
			agentPipePath = testPipePrefix + randHex(8)
		}
		runAgent([]string{"-session", "1"})
	case "host":
		io.Copy(io.Discard, os.Stdin)
		runHost([]string{"-system", "-listen", "127.0.0.1:0"})
	}
	os.Exit(3)
}

// Keadaan layanan terbaca seperti yang dipakai restartService (di sini layanan Windows yang selalu jalan).
func TestRestartServiceState(t *testing.T) {
	m, err := mgr.Connect()
	if err != nil {
		t.Skipf("perlu hak Administrator: %v", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService("EventLog")
	if err != nil {
		t.Skipf("layanan EventLog tidak bisa dibuka: %v", err)
	}
	defer s.Close()
	if st, pid, err := (scmUnit{s}).query(); err != nil || st != unitRunning || pid == 0 {
		t.Errorf("keadaan %d, proses %d, %v", st, pid, err)
	}
}

// Layanan versi lain: exe-nya di Program Files beda (dihitung ulang begitu berkasnya berubah), atau sudah sama tapi belum
// dipakai layanannya. Agennya lalu dianggap tidak bisa dipakai walau menjawab, dan dasbor, pengontrol, maupun panel Update
// menyebutnya. Agen yang melayani sesi Windows lain sama tidak berguna, tapi sebabnya lain: memperbarui layanan tidak menolong.
func TestServiceStale(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testPipe(t, testPipePrefix)
	setVar(t, &svcName, "EventLog") // layanan Windows yang selalu jalan
	if inst, run := svcState(); !inst || !run {
		t.Skipf("layanan EventLog tidak terbaca: terpasang=%v, jalan=%v", inst, run)
	}
	rel := signedRelease(t, "99.0.0", strings.Repeat("a", 64), "https://contoh.invalid/FarGrip.exe")
	refused := map[string]string{"stale": "beda versi. Mulai ulang FarGrip", "other-session": "bukan lewat Remote Desktop", "agent-down": "layanan itu tidak menjawab", "ok": "layanan FarGrip tidak bisa dihubungi"}
	check := func(what string, stale bool, lock string) {
		t.Helper()
		w := httptest.NewRecorder()
		(&Host{}).serveService(w, httptest.NewRequest("GET", "/api/local/service", nil))
		var dash struct{ Stale bool }
		if err := json.Unmarshal(w.Body.Bytes(), &dash); err != nil || dash.Stale != stale {
			t.Errorf("%s: dasbor mendapat %s (%v)", what, w.Body, err)
		}
		if got := lockScreenState(); got != lock || agentUsable() != (lock == "ok") {
			t.Errorf("%s: layar kunci %q, harusnya %q; agen bisa dipakai = %v", what, got, lock, agentUsable())
		}
		elev := lock // jendela Administrator; ditanyakan bila agennya tidak menerima input dari sini, juga yang tampak siap
		if lock == "ok" {
			elev = "agent-down"
		}
		if got := elevSvc(); got != elev {
			t.Errorf("%s: jendela Administrator %q, harusnya %q", what, got, elev)
		}
		if lock == "stale" || lock == "other-session" { // yang pasti menolak tidak dicoba: inputnya hilang
			trustAgain() // tanpa jeda dari percobaan sebelumnya
			if agentInputDesktop([]byte(`["nop"]`)) || agentGate.blocked(time.Now()) != nil {
				t.Errorf("%s: input desktop biasa tetap dikirim ke agen itu", what)
			}
		}
		// Permintaan update tetap ditanyakan ke agennya (updateRefused). Agen uji ini bukan SYSTEM, jadi aplikasi memutusnya dan
		// menandainya (agentGate), tanpa mendapat jawaban seperti dari agen yang menolak aplikasi ini.
		up := agentUp()
		if err := updateViaService(rel, func(int) {}); err == nil || !strings.Contains(err.Error(), refused[lock]) || up == (agentGate.blocked(time.Now()) == nil) {
			t.Errorf("%s: panel Update menulis %v, harusnya %q; agennya ditanya = %v", what, err, refused[lock], agentGate.blocked(time.Now()) != nil)
		}
		trustAgain()
	}
	check("agen tidak menjawab", false, "agent-down")
	exe := fakeServiceExe(t)
	check("layanan versi lain dengan nama pipa lain", true, "stale")
	eventually(t, "exe layanan tiruan tidak bisa dihapus", func() bool { return os.Remove(exe) == nil }) // bisa sedang dipindai program lain
	go serveAgentPipe(agentPipeMaker(agentPipePath, selfDACL(t), mySession(t)), time.Sleep)              // sampai proses tes ini berakhir
	waitAgent(t)
	check("tanpa exe layanan", false, "ok")
	fakeServiceExe(t)
	for i := 0; i < 2; i++ {
		check("exe layanan beda", true, "stale")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyTo(t, self, exe)
	check("exe layanan sama", false, "ok")
	here := consoleSession()
	consoleSession = func() uint32 { return here + 1 }
	check("yang tampil di layar sesi Windows lain", false, "other-session")
	consoleSession = func() uint32 { return here }
	updOutcome.serviceLate(version)
	defer updOutcome.serviceReset()
	check("exe layanan sama tapi belum dipakai", true, "stale")
	setVar(t, &systemMode, true) // host SYSTEM: agennya selalu dari layanan yang sama
	if !agentUsable() || lockScreenState() != "ok" {
		t.Error("host SYSTEM menganggap agennya sendiri versi lain")
	}
}

// fakeServiceExe menaruh exe layanan versi lain di Program Files tiruan.
func fakeServiceExe(t *testing.T) string {
	t.Helper()
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(installDir(), "FarGrip.exe")
	if err := os.WriteFile(exe, []byte("versi lama"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// bareSession = sesi layar tanpa kanal: yang diuji hanya apakah kabarnya sempat disusun.
func bareSession() *Session {
	return &Session{h: &Host{cfg: &Config{}}, media: &Media{}, input: NewInput(&Media{}, nil)}
}

// Pengguna lain yang menahan exe layanan dengan oplock tidak menahan aplikasi ini: kabar awal sesi, pemantau layar aman, maupun
// dasbor. Selama belum terbaca layanannya tidak dianggap versi lain, dan begitu dilepas bedanya ketahuan.
func TestServiceStaleHeld(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testPipe(t, testPipePrefix)
	setVar(t, &svcName, "EventLog") // layanan Windows yang selalu jalan
	defer windows.CloseHandle(testInstance(t))
	release := holdOplock(t, fakeServiceExe(t), false)
	whileHeld(t, release, func() {
		(&Host{}).serveService(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/local/service", nil))
		bareSession().sendInfo()
		if got := lockScreenState(); got != "ok" || !agentUsable() {
			t.Errorf("exe layanan belum terbaca: layar kunci %q, agen bisa dipakai = %v", got, agentUsable())
		}
	})
	release()
	checkServiceExe()
	if got := lockScreenState(); got != "stale" {
		t.Errorf("sesudah dilepas: %q", got)
	}
}

// Exe layanan yang tidak kunjung terbuka, dan agen yang sibuk, tidak menahan kabar awal sesi maupun loop pesan hub: selagi satu
// permintaan "Kunci layar" menunggu agennya, permintaan sambung yang datang sesudahnya sudah dijawab.
func TestServiceStaleStuck(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testPipe(t, testPipePrefix)
	setVar(t, &svcName, "EventLog")
	fakeServiceExe(t)
	opening, free, checked := make(chan bool, 1), make(chan bool), make(chan bool)
	setVar(t, &openExe, func(string) (windows.Handle, error) {
		opening <- true
		<-free
		return 0, errHeld
	})
	go func() { checkServiceExe(); close(checked) }()
	defer func() { close(free); <-checked }()
	<-opening
	busyAgent(t)
	within(t, "kabar awal sesi", bareSession().sendInfo)

	hub := NewHub(nil)
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	conf := authConf{ID: testHostID, Password: "rahasia1"}
	h := &Host{cfg: &Config{ID: conf.ID, Password: conf.Password, Key: strings.Repeat("k", 32)}, sessions: map[string]*Session{}, asking: map[string]bool{}}
	h.gate = newAuthGate(func() authConf { return conf }, func(ws sender, m Msg, ke []byte) { h.afterAuth(ws.(*wsConn), m, ke) })
	go h.runHubOnce(base+"/ws/host", false)
	for i := 0; ; i++ {
		hub.mu.Lock()
		on := hub.hosts[testHostID] != nil
		hub.mu.Unlock()
		if on {
			break
		}
		if i == 100 {
			t.Fatal("host uji tidak terdaftar di hub")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// ask = pengontrol yang lolos verifikasi, lalu menunggu jawaban pertama PC itu; proved = konfirmasinya sudah dikirim
	ask := func(action string, proved chan<- bool) string {
		c, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
		if err != nil {
			return err.Error()
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(20 * time.Second))
		pc := newPakeClient(testHostID, "pw", action, "UJI", pakeW("pw", testHostID, conf.Password), nil)
		c.WriteJSON(Msg{T: "connect", ID: testHostID, V: 2, Mode: "pw", Name: "UJI", Action: action, Pake: hex.EncodeToString(pc.pA)})
		for {
			var m Msg
			if err := c.ReadJSON(&m); err != nil {
				return err.Error()
			}
			if m.T != "pake" {
				return m.T + " " + m.Reason
			}
			k, _ := pc.finish(m.Pake, m.Conf)
			c.WriteJSON(Msg{T: "pake-ok", Conf: hex.EncodeToString(k.cA)})
			proved <- true
		}
	}
	lock, proved := make(chan string, 1), make(chan bool, 2)
	go func() { lock <- ask("lock", proved) }()
	select {
	case <-proved:
	case got := <-lock:
		t.Fatalf("Kunci layar: %s", got)
	}
	if got := ask("", proved); got != "reject no-video" {
		t.Errorf("sambungan biasa: %s", got)
	}
	select {
	case got := <-lock:
		t.Errorf("sambungan biasa baru dijawab sesudah Kunci layar (%s)", got)
	default:
		if got := <-lock; got != "reject no-lockscreen" {
			t.Errorf("Kunci layar: %s", got)
		}
	}
}
