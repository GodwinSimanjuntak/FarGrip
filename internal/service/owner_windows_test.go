package service

import (
	"encoding/json"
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

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// Layanan meminta kabar sesi berganti dan langsung memeriksa lagi: begitu orang lain masuk, layarnya tidak menunggu putaran
// berikutnya untuk ditutup dari pengontrol.
func TestServiceSessionChange(t *testing.T) {
	testPipe(t, testkit.PipePrefixForTest)
	t.Setenv("ProgramFiles", t.TempDir()) // tanpa host.json: host SYSTEM tidak ikut dijalankan
	testkit.SetVar(t, &config.SasHKLM, testSAS(t))
	var session atomic.Uint32
	testkit.SetVar(t, &config.ConsoleSession, session.Load)
	asked := make(chan uint32, 100)
	testkit.SetVar(t, &StartInSession, func(sid uint32, _ string) (windows.Handle, error) {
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

// Terkunci atau tidaknya sesi terbaca benar; sesi yang tidak dikenal dianggap terkunci.
func TestConsoleLocked(t *testing.T) {
	session, desk := testkit.MySession(t), inputDeskName()
	if session != config.ConsoleSession() || desk == "" {
		t.Skipf("tes ini tidak jalan di sesi yang tampil di layar (sesi %d, layar %d, desktop %q)", session, config.ConsoleSession(), desk)
	}
	if got, want := config.SessionLocked(session), desk != "Default"; got != want {
		t.Errorf("sesi ini terkunci = %v, padahal desktop-nya %q", got, desk)
	}
	if !config.SessionLocked(0xFFFFFF00) {
		t.Error("sesi yang tidak ada dianggap tidak terkunci")
	}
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
	tmp := filepath.Join(winapi.ExeDir(), "hasil.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(winapi.ExeDir(), "hasil.json")); err != nil {
		t.Fatal(err)
	}
}

type stateSeen struct {
	SID, Err       string
	Nobody, Locked bool
}

func seen(c config.ConsoleUser) stateSeen {
	s := stateSeen{SID: c.SID, Nobody: c.Nobody, Locked: c.Locked}
	if c.Err != nil {
		s.Err = c.Err.Error()
	}
	return s
}

type systemSaw struct {
	Sessions []stateSeen         // untuk tiap sesi yang ditanyakan
	Zero     bool                // sesi layanan dianggap terkunci: Windows menjawab "tidak diketahui"
	Installs config.InstallFacts // "service install" yang dijalankan proses itu, seperti oleh alat penyebar aplikasi
}

// Keadaan sesi seperti yang dibaca layanan sungguhan, yaitu proses SYSTEM di sesi 0: pengguna di layar dikenali, dan sesi tanpa
// pengguna terlihat kosong. Pemasangan dari sana tidak menebak pemiliknya.
func TestConsoleStateSystem(t *testing.T) {
	const gone = 0xFFFFFF00
	dir := runAsSystem(t, "TestConsoleStateSystemProcess", fmt.Sprint(testkit.MySession(t)), "0", fmt.Sprint(uint32(gone)))
	var saw systemSaw
	systemResult(t, dir, &saw)
	got := saw.Sessions
	me, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", saw, err)
	}
	if !saw.Zero {
		t.Error("sesi yang keadaannya tidak diketahui dianggap tidak terkunci")
	}
	if f := saw.Installs; f.Someone || f.Runner.SID != winapi.SidSystem || f.Owner() != "" {
		t.Errorf("dipasang alat penyebar aplikasi: %+v, pemiliknya %q; harusnya tidak ada", f, f.Owner())
	}
	if desk := inputDeskName(); testkit.MySession(t) != config.ConsoleSession() || desk == "" {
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
	saw := systemSaw{Zero: config.SessionLocked(0), Installs: config.WhoInstalls()}
	for _, arg := range flag.Args() {
		var session uint32
		fmt.Sscan(arg, &session)
		saw.Sessions = append(saw.Sessions, seen(config.ConsoleOf(session)))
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
	mine, back := testkit.MySession(t), func() bool { return testkit.MySession(t) == config.ConsoleSession() && inputDeskName() == "Default" }
	if !back() {
		t.Skip("tes ini tidak jalan di sesi yang tampil di layar")
	}
	for _, tool := range []string{"tsdiscon.exe", "tscon.exe"} {
		if !common.FileExists(filepath.Join(os.Getenv("SystemRoot"), "System32", tool)) {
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
		switch s := config.ConsoleSession(); s {
		case config.NoSession: // sedang berganti
		case mine: // runner CI memasukkan penggunanya lagi sendiri, setengah detik sesudah dilepas
			if len(saw.States) > 0 {
				end = time.Now()
			}
		default:
			if c := seen(config.ConsoleOf(s)); !slices.Contains(saw.States, c) {
				saw.States = append(saw.States, c)
			}
		}
	}
	tool("tscon.exe", fmt.Sprint(mine), "/dest:console") // gagal bila sudah kembali sendiri
	reportSystem(t, saw)
}

// Argumen yang salah tulis menggagalkan perintahnya: tanpa itu pemiliknya dipilihkan, atau menjadi akun lain yang namanya
// kebetulan sama dengan kata pertamanya.
func TestOwnerFlag(t *testing.T) {
	testkit.SetVar(t, &config.InstOwner, "")
	testkit.SetVar(t, &config.InstTok, "")
	if ff, err := serviceFlags([]string{"-token", "abc", "-ffmpeg", `C:\Program Files\ffmpeg.exe`}); err != nil || ff != `C:\Program Files\ffmpeg.exe` || config.InstTok != "abc" || config.InstOwner != "" {
		t.Errorf("argumen dari aplikasi: %q %q %q %v", ff, config.InstTok, config.InstOwner, err)
	}
	if _, err := serviceFlags([]string{"-token", "abc", "-ffmpeg", ""}); err != nil { // aplikasi yang belum punya ffmpeg
		t.Errorf("argumen dari aplikasi tanpa ffmpeg: %v", err)
	}
	if _, err := serviceFlags([]string{"-owner", `PC\Budi Santoso`}); err != nil || config.InstOwner != `PC\Budi Santoso` {
		t.Errorf("-owner: %q %v", config.InstOwner, err)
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
		{[]string{"-owner", winapi.SidAdmins}, 1, "Gagal: "},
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
	testkit.SetVar(t, &config.InstOwner, "")
	testkit.SetVar(t, &config.InstTok, "")
	if err := installService([]string{"-token", "penanda", "-owner", ""}); !errors.Is(err, errUsage) {
		t.Fatal(err)
	}
	if s := testkit.ReadText(t, filepath.Join(dir, "service.log")); !strings.Contains(s, "gagal: "+errUsage.Error()) {
		t.Errorf("service.log: %q", s)
	}
	if s := config.ReadInstallFile("install-result.txt", "penanda"); !strings.HasPrefix(s, "gagal: "+errUsage.Error()) {
		t.Errorf("hasil pemasangan: %q", s)
	}
}

// TestOwnerFlagProcess = "FarGrip.exe service ..." milik TestOwnerFlagExit: argumen pertama foldernya, sisanya untuk RunService.
func TestOwnerFlagProcess(t *testing.T) {
	if flag.NArg() < 2 {
		t.Skip("dijalankan TestOwnerFlagExit")
	}
	root := flag.Arg(0)
	os.Setenv("ProgramData", filepath.Join(root, "data"))
	os.Setenv("LocalAppData", filepath.Join(root, "lokal"))
	os.Setenv("ProgramFiles", os.Args[0]) // berkas, bukan folder: pemasangan yang terlanjur jalan berhenti sebelum ada yang disalin
	os.MkdirAll(os.Getenv("ProgramData"), 0o755)
	config.SvcName = "fargrip-uji-" + common.RandHex(4)
	RunService(flag.Args()[1:])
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
	testkit.SetVar(t, &config.SvcName, "fargrip-uji-"+common.RandHex(4))
	testkit.SetVar(t, &config.InstOwner, "")
	if err := installService([]string{"-owner", winapi.SidAdmins}); err == nil || !strings.Contains(err.Error(), "-owner") {
		t.Errorf("pemasangan dengan pemilik berupa grup: %v", err)
	}
}
