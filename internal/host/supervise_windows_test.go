package host

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/hub"
	"fargrip/internal/input"
	"fargrip/internal/install"
	"fargrip/internal/media"
	"fargrip/internal/proto"
	"fargrip/internal/service"
	"fargrip/internal/testkit"
	"fargrip/internal/update"
	"fargrip/internal/winapi"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/windows"
)

// fakeService menjalankan salinan exe tes ini sebagai "layanan" dengan satu proses anak; role = peran anaknya di
// TestServiceDeathProcess, beserta argumennya.
func fakeService(t *testing.T, role ...string) (service *exec.Cmd, child windows.Handle) {
	t.Helper()
	if !winapi.IsElevated() {
		t.Skip("agen dan host SYSTEM hanya jalan dengan hak Administrator atau SYSTEM")
	}
	dir, exe := testkit.CopyForTest(t, "layanan.exe")
	data := filepath.Join(dir, "data") // terpisah dari ProgramFiles, seperti di PC sungguhan
	t.Setenv("ProgramFiles", dir)
	t.Setenv("ProgramData", data)
	os.MkdirAll(config.InstallDir(), 0o755)
	os.MkdirAll(data, 0o755)
	if err := writeHostJSON(config.SyncedConfig{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Unattended: true, Owner: "S-1-5-21-1-2-3-1001"}); err != nil {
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
		logs, _ := filepath.Glob(filepath.Join(config.DataDirAll(), "*.log"))
		for _, p := range logs {
			t.Logf("%s:\n%s", filepath.Base(p), testkit.ReadText(t, p))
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
	testPipe(t, testkit.PipePrefixForTest)
	h, err := service.NewPipe(agent.AgentPipePath, "D:(A;;GA;;;WD)", true, 1) // namanya dipegang program lain
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	_, child := fakeService(t, "agen", agent.AgentPipePath)
	exitCode(t, child, 1)
}

// TestServiceDeathProcess = proses milik fakeService: "layanan" menjalankan anaknya lalu diam sampai dibunuh. "agen" dan
// "host" baru mulai sesudah layanannya mati (masukan yang diwarisinya putus), kecuali agen yang diberi nama pipa.
func TestServiceDeathProcess(t *testing.T) {
	if flag.NArg() == 0 {
		t.Skip("dijalankan TestServiceDeath")
	}
	os.Setenv("ProgramFiles", winapi.ExeDir())
	os.Setenv("ProgramData", filepath.Join(winapi.ExeDir(), "data"))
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
		if agent.AgentPipePath = flag.Arg(1); agent.AgentPipePath == "" {
			io.Copy(io.Discard, os.Stdin)
			agent.AgentPipePath = testkit.PipePrefixForTest + common.RandHex(8)
		}
		service.RunAgent([]string{"-session", "1"})
	case "host":
		io.Copy(io.Discard, os.Stdin)
		RunHost([]string{"-system", "-listen", "127.0.0.1:0"})
	}
	os.Exit(3)
}

// Layanan versi lain: exe-nya di Program Files beda (dihitung ulang begitu berkasnya berubah), atau sudah sama tapi belum
// dipakai layanannya. Agennya lalu dianggap tidak bisa dipakai walau menjawab, dan dasbor, pengontrol, maupun panel Update
// menyebutnya. Agen yang melayani sesi Windows lain sama tidak berguna, tapi sebabnya lain: memperbarui layanan tidak menolong.
func TestServiceStale(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testPipe(t, testkit.PipePrefixForTest)
	testkit.SetVar(t, &config.SvcName, "EventLog") // layanan Windows yang selalu jalan
	if inst, run := config.SvcState(); !inst || !run {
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
		if got := agent.LockScreenState(); got != lock || agent.AgentUsable() != (lock == "ok") {
			t.Errorf("%s: layar kunci %q, harusnya %q; agen bisa dipakai = %v", what, got, lock, agent.AgentUsable())
		}
		elev := lock // jendela Administrator; ditanyakan bila agennya tidak menerima input dari sini, juga yang tampak siap
		if lock == "ok" {
			elev = "agent-down"
		}
		if got := agent.ElevSvc(); got != elev {
			t.Errorf("%s: jendela Administrator %q, harusnya %q", what, got, elev)
		}
		if lock == "stale" || lock == "other-session" { // yang pasti menolak tidak dicoba: inputnya hilang
			trustAgain() // tanpa jeda dari percobaan sebelumnya
			if agent.AgentInputDesktop([]byte(`["nop"]`)) || agent.AgentGate.Blocked(time.Now()) != nil {
				t.Errorf("%s: input desktop biasa tetap dikirim ke agen itu", what)
			}
		}
		// Permintaan update tetap ditanyakan ke agennya (updateRefused). Agen uji ini bukan SYSTEM, jadi aplikasi memutusnya dan
		// menandainya (AgentGate), tanpa mendapat jawaban seperti dari agen yang menolak aplikasi ini.
		up := agent.AgentUp()
		if err := update.UpdateViaService(rel, func(int) {}); err == nil || !strings.Contains(err.Error(), refused[lock]) || up == (agent.AgentGate.Blocked(time.Now()) == nil) {
			t.Errorf("%s: panel Update menulis %v, harusnya %q; agennya ditanya = %v", what, err, refused[lock], agent.AgentGate.Blocked(time.Now()) != nil)
		}
		trustAgain()
	}
	check("agen tidak menjawab", false, "agent-down")
	exe := fakeServiceExe(t)
	check("layanan versi lain dengan nama pipa lain", true, "stale")
	testkit.Eventually(t, "exe layanan tiruan tidak bisa dihapus", func() bool { return os.Remove(exe) == nil })        // bisa sedang dipindai program lain
	go agent.ServeAgentPipe(service.AgentPipeMaker(agent.AgentPipePath, selfDACL(t), testkit.MySession(t)), time.Sleep) // sampai proses tes ini berakhir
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
	testkit.CopyTo(t, self, exe)
	check("exe layanan sama", false, "ok")
	here := config.ConsoleSession()
	config.ConsoleSession = func() uint32 { return here + 1 }
	check("yang tampil di layar sesi Windows lain", false, "other-session")
	config.ConsoleSession = func() uint32 { return here }
	install.UpdOutcome.ServiceLate(common.Version)
	defer install.UpdOutcome.ServiceReset()
	check("exe layanan sama tapi belum dipakai", true, "stale")
	testkit.SetVar(t, &config.SystemMode, true) // host SYSTEM: agennya selalu dari layanan yang sama
	if !agent.AgentUsable() || agent.LockScreenState() != "ok" {
		t.Error("host SYSTEM menganggap agennya sendiri versi lain")
	}
}

// fakeServiceExe menaruh exe layanan versi lain di Program Files tiruan.
func fakeServiceExe(t *testing.T) string {
	t.Helper()
	if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(config.InstallDir(), "FarGrip.exe")
	if err := os.WriteFile(exe, []byte("versi lama"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// bareSession = sesi layar tanpa kanal: yang diuji hanya apakah kabarnya sempat disusun.
func bareSession() *Session {
	return &Session{H: &Host{Cfg: &config.Config{}}, Media: &media.Media{}, Input: input.NewInput(&media.Media{}, nil)}
}

// Pengguna lain yang menahan exe layanan dengan oplock tidak menahan aplikasi ini: kabar awal sesi, pemantau layar aman, maupun
// dasbor. Selama belum terbaca layanannya tidak dianggap versi lain, dan begitu dilepas bedanya ketahuan.
func TestServiceStaleHeld(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testPipe(t, testkit.PipePrefixForTest)
	testkit.SetVar(t, &config.SvcName, "EventLog") // layanan Windows yang selalu jalan
	defer windows.CloseHandle(testInstance(t))
	release := holdOplock(t, fakeServiceExe(t), false)
	testkit.WhileHeld(t, release, func() {
		(&Host{}).serveService(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/local/service", nil))
		bareSession().sendInfo()
		if got := agent.LockScreenState(); got != "ok" || !agent.AgentUsable() {
			t.Errorf("exe layanan belum terbaca: layar kunci %q, agen bisa dipakai = %v", got, agent.AgentUsable())
		}
	})
	release()
	install.CheckServiceExe()
	if got := agent.LockScreenState(); got != "stale" {
		t.Errorf("sesudah dilepas: %q", got)
	}
}

// Exe layanan yang tidak kunjung terbuka, dan agen yang sibuk, tidak menahan kabar awal sesi maupun loop pesan hub: selagi satu
// permintaan "Kunci layar" menunggu agennya, permintaan sambung yang datang sesudahnya sudah dijawab.
func TestServiceStaleStuck(t *testing.T) {
	t.Setenv("ProgramFiles", t.TempDir())
	testPipe(t, testkit.PipePrefixForTest)
	testkit.SetVar(t, &config.SvcName, "EventLog")
	fakeServiceExe(t)
	opening, free, checked := make(chan bool, 1), make(chan bool), make(chan bool)
	testkit.SetVar(t, &install.OpenExe, func(string) (windows.Handle, error) {
		opening <- true
		<-free
		return 0, config.ErrHeld
	})
	go func() { install.CheckServiceExe(); close(checked) }()
	defer func() { close(free); <-checked }()
	<-opening
	busyAgent(t)
	testkit.Within(t, "kabar awal sesi", bareSession().sendInfo)

	hub := hub.NewHub(nil)
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	conf := access.AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"}
	h := &Host{Cfg: &config.Config{ID: conf.ID, Password: conf.Password, Key: strings.Repeat("k", 32)}, Sessions: map[string]*Session{}, Asking: map[string]bool{}}
	h.Gate = access.NewAuthGate(func() access.AuthConf { return conf }, func(ws access.Sender, m proto.Msg, ke []byte) { h.afterAuth(ws.(*proto.WsConn), m, ke) })
	go h.runHubOnce(base+"/ws/host", false, false)
	for i := 0; ; i++ {
		hub.Mu.Lock()
		on := hub.Hosts[testkit.HostIDForTest] != nil
		hub.Mu.Unlock()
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
		pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", action, "UJI", proto.PakeW("pw", testkit.HostIDForTest, conf.Password), nil)
		c.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: "pw", Name: "UJI", Action: action, Pake: hex.EncodeToString(pc.PA)})
		for {
			var m proto.Msg
			if err := c.ReadJSON(&m); err != nil {
				return err.Error()
			}
			if m.T != "pake" {
				return m.T + " " + m.Reason
			}
			k, _ := pc.Finish(m.Pake, m.Conf)
			c.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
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
