package service

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// slowProc = proses yang lambat berakhir: h tidak berhak menghentikannya, dan ia baru berakhir 0,7 detik sesudah end.
// alive melihatnya lewat handle lain.
func slowProc(t *testing.T) (h windows.Handle, end func(), alive func() bool) {
	t.Helper()
	p, h := testkit.Sleeper(t, windows.SYNCHRONIZE)
	watch, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(watch) })
	return h, func() { time.AfterFunc(700*time.Millisecond, func() { p.Process.Kill() }) }, func() bool { return ProcAlive(watch) }
}

// Agen yang dihentikan sudah sungguh berakhir saat penggantinya dijalankan, juga bila berakhirnya makan waktu.
func TestEndProcess(t *testing.T) {
	p, h := testkit.Sleeper(t, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE)
	watch, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(watch)
	install.EndProcess(h, "proses uji")
	if ProcAlive(watch) {
		t.Error("prosesnya tidak dihentikan")
	}
	h, end, alive := slowProc(t)
	end()
	t0 := time.Now()
	install.EndProcess(h, "proses uji yang lambat")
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
	testPipe(t, testkit.PipePrefixForTest)
	t.Setenv("ProgramFiles", t.TempDir()) // tanpa host.json: host SYSTEM tidak ikut dijalankan
	if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exes := []string{filepath.Join(config.InstallDir(), "FarGrip.exe"), filepath.Join(config.InstallDir(), "ffmpeg.exe")}
	for _, p := range exes {
		if err := os.WriteFile(p, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	other, err := NewPipe(agent.OldAgentPipePath, "D:(A;;GA;;;WD)", true, 1)
	if err != nil {
		t.Fatal(err)
	}
	free := testkit.MustHold(t, exes[1], holdAlone)
	var session atomic.Uint32
	testkit.SetVar(t, &config.ConsoleSession, session.Load)
	type proc struct {
		h   windows.Handle
		err error
	}
	asked, answer := make(chan uint32), make(chan proc)
	testkit.SetVar(t, &StartInSession, func(sid uint32, args string) (windows.Handle, error) {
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
	go func() { SuperviseAgent(stop, poke); close(done) }()
	if got := rounds(6, none); !slices.Equal(got, []uint32{1}) && time.Since(t0) < install.PaceMin {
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
	if winapi.IsElevated() { // izinnya hanya untuk SYSTEM dan Administrators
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
		_, h := testkit.Sleeper(t, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE)
		return proc{h: h}
	}); !slices.Equal(got, []uint32{3}) {
		t.Errorf("sesi 3 tampil: %v", got)
	}
	if hostAlive() {
		t.Error("pengawas melanjutkan padahal host SYSTEM yang dihentikan belum berakhir")
	}
	if winapi.IsElevated() {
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
		testkit.MustHold(t, p, holdAlone)()
	}
}

// Exe yang dijaga tidak bisa ditahan pengguna yang boleh membacanya, dengan cara apa pun. Yang sah tetap bisa:
// dijalankan, diperiksa agen, dan diganti namanya saat update.
func TestSuperviseKeepExe(t *testing.T) {
	_, exe := testkit.CopyForTest(t, "FarGrip.exe")
	h := install.KeepExe(exe)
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
	testkit.Eventually(t, "tidak bisa diganti namanya", func() bool { return os.Rename(exe, old) == nil }) // diulang: lihat MustHold
	windows.CloseHandle(h)
	// sesudah dilepas keduanya bisa lagi, jadi yang di atas sungguh ditolak karena exe-nya dijaga
	testkit.MustHold(t, old, holdAlone)()
	testkit.MustHold(t, old, lockContent)()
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
	dir, _ := testkit.CopyForTest(t, "FarGrip.exe")
	dir, err := filepath.EvalSymlinks(dir) // tanpa nama pendek (RUNNER~1): sesudah exe-nya berganti nama, Windows bisa menyebut foldernya dengan nama panjang
	if err != nil {
		t.Fatal(err)
	}
	exe, ff := filepath.Join(dir, "FarGrip.exe"), filepath.Join(dir, "ffmpeg.exe")
	testkit.CopyTo(t, exe, ff)
	_, elsewhere := testkit.CopyForTest(t, "FarGrip.exe")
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
	testkit.Eventually(t, "exe versi lama tidak bisa diganti namanya", func() bool { return os.Rename(exe, old) == nil }) // diulang: lihat MustHold
	testkit.CopyTo(t, elsewhere, exe)
	start(false, exe, "service", "restart")
	start(false, ff, "-i", "agent")
	out, err := exec.Command(exe, "-test.run=^TestSuperviseLeftoversProcess$", "-test.v", "layanan").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, p := range procs {
		if ProcAlive(p.h) == p.ends {
			t.Errorf("%s: masih jalan = %v\n%s", p.name, p.ends, out)
		}
	}
}

// TestSuperviseLeftoversProcess = "layanan" yang baru mulai milik TestSuperviseLeftovers, dijalankan dari folder itu.
func TestSuperviseLeftoversProcess(t *testing.T) {
	if flag.Arg(0) != "layanan" {
		t.Skip("dijalankan TestSuperviseLeftovers")
	}
	install.EndLeftovers()
}
