package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// testPipe memberi tes nama pipa acak sendiri, supaya tidak bersinggungan dengan layanan FarGrip di PC ini. Tesnya dianggap
// jalan di sesi yang tampil di layar, juga lewat Remote Desktop, dan exe layanan belum pernah dibandingkan.
func testPipe(t *testing.T, prefix string) {
	t.Helper()
	setVar(t, &agentPipePath, prefix+randHex(8))
	setVar(t, &oldAgentPipePath, testPipePrefix+"lama-"+randHex(8))
	session := mySession(t)
	setVar(t, &consoleSession, func() uint32 { return session })
	svcExe = exeDiff{}
	trustAgain()
	t.Cleanup(trustAgain)
}

const testPipePrefix = `\\.\pipe\fargrip-uji-`

// trustAgain melupakan server lain yang baru saja terlihat, dan agen yang tadinya macet.
func trustAgain() {
	agentGate.mu.Lock()
	agentGate.until = time.Time{}
	agentGate.mu.Unlock()
	agentDeskNext.Store(0)
	agentIn.mu.Lock()
	agentIn.stuck = false
	agentIn.mu.Unlock()
}

// setVar mengganti satu variabel paket selama tes ini.
func setVar[T any](t *testing.T, v *T, x T) {
	t.Helper()
	old := *v
	*v = x
	t.Cleanup(func() { *v = old })
}

func mySession(t *testing.T) uint32 {
	t.Helper()
	var s uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// testInstance = instance pertama pipa agen, dibuat seperti agen membuatnya. Tanpa pemilik SYSTEM: itu hanya bisa
// dipasang proses SYSTEM.
func testInstance(t *testing.T) windows.Handle {
	t.Helper()
	p, err := agentPipeMaker(agentPipePath, agentPipeDACL, mySession(t))(true)
	if err != nil {
		t.Fatal(err)
	}
	return p.(agentPipe).h
}

// selfDACL = izin pipa agen, ditambah hak penuh untuk pengguna yang menjalankan tes ini: agen menambah instance di namanya
// sendiri, dan di PC pengembang tesnya jalan tanpa hak Administrator.
func selfDACL(t *testing.T) string {
	t.Helper()
	sid, err := processSID(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	return agentPipeDACL + "(A;;GA;;;" + sid + ")"
}

// within menggagalkan tes bila fn tidak selesai dalam 10 detik: yang diuji di sini kalau salah justru menggantung.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: menggantung", what)
	}
}

func denied(err error) bool { return errors.Is(err, windows.ERROR_ACCESS_DENIED) }

// Pengguna biasa bisa memakai pipa agen (buka, tulis, baca), tapi tidak bisa ikut melayani namanya.
func TestAgentPipeUserRights(t *testing.T) {
	testPipe(t, testPipePrefix)
	srv := testInstance(t)
	defer windows.CloseHandle(srv)
	asPlainUser(t, func() {
		for _, first := range []bool{false, true} {
			h, err := newPipe(agentPipePath, "D:(A;;GA;;;WD)", first, windows.PIPE_UNLIMITED_INSTANCES)
			if err == nil {
				windows.CloseHandle(h)
			}
			if !denied(err) {
				t.Errorf("pengguna biasa menambah instance (pertama=%v): %v", first, err)
			}
		}
		h, err := openAgentPipe(agentBusyWait)
		if err != nil {
			t.Fatalf("pengguna biasa tidak bisa membuka pipa agen: %v", err)
		}
		f := os.NewFile(uintptr(h), "klien")
		defer f.Close()
		if _, err := f.Write([]byte("tanya")); err != nil {
			t.Fatalf("tulis: %v", err)
		}
		buf := make([]byte, 16)
		var n uint32
		if err := windows.ReadFile(srv, buf, &n, nil); err != nil || string(buf[:n]) != "tanya" {
			t.Fatalf("yang sampai ke agen: %q %v", buf[:n], err)
		}
		if err := windows.WriteFile(srv, []byte("jawab"), &n, nil); err != nil {
			t.Fatal(err)
		}
		if k, err := f.Read(buf); err != nil || string(buf[:k]) != "jawab" {
			t.Fatalf("jawaban agen: %q %v", buf[:k], err)
		}
	})
}

// Nama yang sudah dipegang program lain: agen menyerah, tidak ikut melayani pipa milik program itu.
func TestAgentPipeTaken(t *testing.T) {
	testPipe(t, testPipePrefix)
	other, err := newPipe(agentPipePath, "D:(A;;GA;;;WD)", false, windows.PIPE_UNLIMITED_INSTANCES)
	if err != nil {
		t.Fatal(err)
	}
	within(t, "agen melayani pipa milik program lain", func() {
		tries := 1
		err := serveAgentPipe(agentPipeMaker(agentPipePath, agentPipeDACL, mySession(t)), func(time.Duration) { tries++ })
		if !denied(err) || tries != pipeTries {
			t.Errorf("sesudah %d percobaan: %v", tries, err)
		}
	})
	windows.CloseHandle(other)
	windows.CloseHandle(testInstance(t)) // namanya sudah bebas
}

// Pipa sungguhan: selama klien datang dan pergi, diterima maupun ditolak, namanya tidak pernah bisa diambil.
func TestAgentPipeNameHeld(t *testing.T) {
	for _, c := range []struct {
		name    string
		session uint32
		served  bool
	}{{"diterima", mySession(t), true}, {"ditolak", mySession(t) + 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			testPipe(t, testPipePrefix)
			first := make(chan error, 1)
			maker := agentPipeMaker(agentPipePath, selfDACL(t), c.session)
			go func() { // jalan sampai proses tes ini berakhir
				first <- serveAgentPipe(func(f bool) (pipeInstance, error) {
					p, err := maker(f)
					if f && err == nil {
						first <- nil
					}
					return p, err
				}, time.Sleep)
			}()
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			var stop atomic.Bool
			stolen := make(chan bool)
			go func() {
				for !stop.Load() {
					if p, err := maker(true); err == nil {
						windows.CloseHandle(p.(agentPipe).h)
						stolen <- true
						return
					}
				}
				stolen <- false
			}()
			for i := 0; i < 50; i++ {
				within(t, "klien", func() {
					h, err := openAgentPipe(agentBusyWait)
					if err != nil {
						t.Errorf("klien %d: %v", i, err)
						return
					}
					f := os.NewFile(uintptr(h), "klien")
					defer f.Close()
					if i%5 == 0 { // langsung pergi lagi
						return
					}
					f.Write([]byte(`{"role":"version"}` + "\n"))
					got, _ := bufio.NewReader(f).ReadString('\n')
					if want := map[bool]string{true: version + "\n"}[c.served]; got != want {
						t.Errorf("klien %d mendapat %q, harusnya %q", i, got, want)
					}
				})
			}
			stop.Store(true)
			if <-stolen {
				t.Error("nama pipa sempat lowong dan bisa diambil program lain")
			}
		})
	}
}

// Klien yang sudah pergi sebelum agen sempat menunggunya bukan kegagalan: instance yang sama menunggu klien berikutnya.
func TestAgentPipeClientGone(t *testing.T) {
	testPipe(t, testPipePrefix)
	p, err := agentPipeMaker(agentPipePath, agentPipeDACL, mySession(t))(true)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(p.(agentPipe).h)
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(h)
	came := make(chan error, 1)
	go func() { came <- p.wait() }()
	h, err = openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatalf("klien berikutnya: %v", err)
	}
	defer windows.CloseHandle(h)
	within(t, "menunggu klien berikutnya", func() {
		if err := <-came; err != nil {
			t.Errorf("menunggu klien berikutnya: %v", err)
		}
	})
}

// fakeAgent = program biasa milik pengguna ini yang melayani nama pipa agen: apa pun yang diterimanya dicatat, lalu
// dijawab "berhasil".
type fakeAgent struct {
	clients atomic.Int32 // sambungan yang datang
	bytes   int          // yang dikirim klien-klien itu; dibaca sesudah servernya berhenti
	stop    atomic.Bool
	done    chan struct{}
}

func startFakeAgent(t *testing.T) *fakeAgent {
	t.Helper()
	h, err := newPipe(agentPipePath, "D:(A;;GA;;;WD)", true, 1)
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeAgent{done: make(chan struct{})}
	go func() {
		defer close(a.done)
		defer windows.CloseHandle(h)
		for {
			err := windows.ConnectNamedPipe(h, nil)
			if a.stop.Load() {
				return
			}
			if err != nil && err != windows.ERROR_PIPE_CONNECTED && err != windows.ERROR_NO_DATA {
				t.Errorf("server palsu: %v", err)
				return
			}
			a.clients.Add(1)
			buf := make([]byte, 4096)
			var n uint32
			windows.ReadFile(h, buf, &n, nil)
			a.bytes += int(n)
			if n > 0 {
				windows.WriteFile(h, []byte("{\"ok\":true}\n"), &n, nil)
				windows.FlushFileBuffers(h)
			}
			windows.DisconnectNamedPipe(h)
		}
	}()
	return a
}

// finish menghentikan server palsu itu, lalu memastikan tepat want klien datang tanpa mengirim apa pun. Klien bisa sudah
// pergi lagi sebelum servernya sempat menghitungnya, jadi hitungannya ditunggu dulu.
func (a *fakeAgent) finish(t *testing.T, want int32) {
	t.Helper()
	for i := 0; i < 1000 && a.clients.Load() < want; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	a.stop.Store(true)
	for i := 0; ; i++ {
		if h, err := openAgentPipe(agentBusyWait); err == nil { // membangunkan yang sedang menunggu klien
			windows.CloseHandle(h)
		}
		select {
		case <-a.done:
			if n := a.clients.Load(); n != want || a.bytes != 0 {
				t.Errorf("server palsu: %d sambungan (harusnya %d) dan %d byte (harusnya 0)", n, want, a.bytes)
			}
			return
		case <-time.After(100 * time.Millisecond):
			if i == 100 {
				t.Fatal("server palsu tidak berhenti")
			}
		}
	}
}

// Program lain yang melayani nama pipa agen tidak menerima satu byte pun, dari pemakai pipa yang mana pun, dan sesudah
// terlihat agennya dianggap tidak menjawab.
func TestAgentPipeImpostor(t *testing.T) {
	if sid, err := processSID(windows.GetCurrentProcessId()); err != nil || sid == sidSystem {
		t.Skipf("tes ini harus jalan sebagai pengguna biasa atau Administrator, bukan SYSTEM: %s %v", sid, err)
	}
	testPipe(t, testPipePrefix)
	rel := signedRelease(t, "99.0.0", strings.Repeat("a", 64), "https://contoh.invalid/FarGrip.exe")
	fake := startFakeAgent(t)
	roles := []struct {
		name string
		ok   func() bool // pemakai ini menganggap agennya menjawab
	}{
		{"sinkron", func() bool {
			sent, err := syncToService(&Config{ID: "111222333", Password: "rahasia", Key: strings.Repeat("k", 32)})
			return sent || err == nil
		}},
		{"input", func() bool { return agentSendInput([]byte(`["k","KeyA",1]`), agentBusyWait) == nil }},
		{"input desktop biasa", func() bool { return agentInputDesktop([]byte(`["k","KeyA",1]`)) }},
		{"cek jalur input", agentDeskReady},
		{"video", func() bool {
			f, err := agentVideoSource(VideoSettings{FPS: 30, BitrateKbps: 1000}, "x264", 0)
			if err == nil {
				f.Close()
			}
			return err == nil
		}},
		{"update", func() bool { return updateViaService(rel, func(int) {}) == nil }},
		{"versi", func() bool { _, err := agentVersion(); return err == nil }},
	}
	for _, r := range roles {
		trustAgain()
		within(t, r.name, func() {
			if !agentUp() {
				t.Errorf("%s: server palsunya tidak terlihat, jadi tidak ada yang diuji", r.name)
			}
			if r.ok() {
				t.Errorf("%s: server palsu diterima sebagai agen", r.name)
			}
			if agentUp() {
				t.Errorf("%s: sesudah ditolak, server palsu masih dianggap agen", r.name)
			}
		})
		agentIn.mu.Lock()
		if agentIn.f != nil {
			agentIn.f.Close()
			agentIn.f = nil
		}
		agentIn.mu.Unlock()
	}
	// sesudah terlihat sekali, pipanya tidak dibuka lagi oleh percobaan berikutnya
	trustAgain()
	for i := 0; i < 5; i++ {
		if f, err := agentDial(agentBusyWait); err == nil {
			f.Close()
			t.Error("server palsu diterima sebagai agen")
		}
	}
	fake.finish(t, int32(len(roles))+1)
}

// Agen yang sah pun bisa memutus klien (mis. dari sesi Windows lain) sebelum servernya sempat diperiksa. Klien itu tidak
// boleh mengirim apa pun, tapi agennya tidak dianggap palsu: percobaan berikutnya langsung boleh.
func TestAgentPipeCutOff(t *testing.T) {
	testPipe(t, testPipePrefix)
	p, err := agentPipeMaker(agentPipePath, agentPipeDACL, mySession(t))(true)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(p.(agentPipe).h)
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	p.reset()
	s := pipeServerOf(h)
	windows.CloseHandle(h)
	if s != (pipeServer{}) {
		t.Skipf("di mesin ini server yang sudah memutus klien masih terbaca: %+v", s)
	}
	if agentGate.check(s, time.Now()) == nil {
		t.Error("server yang tidak terbaca dipercaya")
	}
	came := make(chan error, 1)
	go func() { came <- p.wait() }()
	within(t, "mencari agen", func() {
		if !agentUp() {
			t.Error("agen yang memutus satu klien dianggap tidak menjawab")
		}
		if h, err := openAgentPipe(agentBusyWait); err == nil {
			windows.CloseHandle(h)
			<-came
		}
	})
}

// Pemilik pipa dan proses servernya dibaca sendiri-sendiri: pipa milik SYSTEM yang dilayani program lain tetap ditolak.
// (Kebalikannya, proses SYSTEM dengan pipa milik pihak lain, di TestAgentPipeSystem.)
func TestAgentPipeServerOf(t *testing.T) {
	self, err := processSID(windows.GetCurrentProcessId())
	if err != nil || self == sidSystem {
		t.Skipf("tes ini harus jalan sebagai pengguna biasa atau Administrator, bukan SYSTEM: %s %v", self, err)
	}
	testPipe(t, testPipePrefix)
	enablePrivilege(t, "SeRestorePrivilege") // dengan hak ini Administrator boleh memberi benda baru pemilik siapa pun
	srv, err := newPipe(agentPipePath, "O:SYD:(A;;GA;;;WD)", true, 1)
	if err != nil {
		t.Skipf("perlu hak Administrator untuk membuat pipa milik SYSTEM: %v", err)
	}
	defer windows.CloseHandle(srv)
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	s := pipeServerOf(h)
	windows.CloseHandle(h)
	if s != (pipeServer{Owner: sidSystem, Proc: self}) {
		t.Errorf("server terbaca sebagai %+v, harusnya pemilik SYSTEM dan proses %s", s, self)
	}
	if agentGate.check(s, time.Now()) == nil {
		t.Error("program lain dipercaya karena pipanya milik SYSTEM")
	}
}

// enablePrivilege menyalakan satu hak proses ini selama tes; tanpa hak itu di tokennya, tidak ada yang berubah.
func enablePrivilege(t *testing.T, name string) {
	t.Helper()
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES, &tok); err != nil {
		t.Fatal(err)
	}
	p := windows.Tokenprivileges{PrivilegeCount: 1}
	if err := windows.LookupPrivilegeValue(nil, utf16(name), &p.Privileges[0].Luid); err != nil {
		t.Fatal(err)
	}
	p.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if err := windows.AdjustTokenPrivileges(tok, false, &p, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Privileges[0].Attributes = 0
		windows.AdjustTokenPrivileges(tok, false, &p, 0, nil, nil)
		tok.Close()
	})
}

// Agen hanya melayani exe yang isinya persis sama dengan miliknya. Program lain di sesi yang sama, juga yang bedanya satu
// byte, tidak boleh menyuruh agen SYSTEM.
func TestAgentPipeClientExe(t *testing.T) {
	testPipe(t, testPipePrefix)
	go serveAgentPipe(agentPipeMaker(agentPipePath, selfDACL(t), mySession(t)), time.Sleep) // sampai proses tes ini berakhir
	waitAgent(t)
	for _, c := range []struct {
		name   string
		change func([]byte) []byte
		want   string
	}{
		{"salinan utuh", func(b []byte) []byte { return b }, version + "\n"},
		{"satu byte beda", func(b []byte) []byte { b[len(b)-1] ^= 1; return b }, ""},
		{"satu byte lebih", func(b []byte) []byte { return append(b, 0) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, exe := testCopy(t, "klien.exe")
			b, err := os.ReadFile(exe)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, c.change(b), 0o755); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(exe, "-test.run=^TestAgentPipeClientProcess$", agentPipePath).CombinedOutput()
			if want := fmt.Sprintf("JAWABAN %q", c.want); err != nil || !strings.Contains(string(out), want) {
				t.Errorf("harusnya %s: %v\n%s", want, err, out)
			}
		})
	}
}

// TestAgentPipeClientProcess = klien pipa agen dari proses lain; nama pipanya ada di argumen. Dengan argumen "tunggu" pipanya
// baru dibuka sesudah ada baris masukan.
func TestAgentPipeClientProcess(t *testing.T) {
	if flag.NArg() == 0 {
		t.Skip("dijalankan TestAgentPipeClientExe dan TestAgentPipeExeHeld")
	}
	agentPipePath = flag.Arg(0)
	if flag.Arg(1) == "tunggu" {
		fmt.Println("siap")
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), "klien")
	defer f.Close()
	f.Write([]byte(`{"role":"version"}` + "\n"))
	line, err := bufio.NewReader(f).ReadString('\n')
	fmt.Printf("JAWABAN %q %v\n", line, err)
}

// lockContent mengunci seluruh isi berkas p, seperti program lain yang hanya boleh membacanya.
func lockContent(p string) (release func(), err error) {
	h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, shareAll, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, math.MaxUint32, math.MaxUint32, new(windows.Overlapped)); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

// wantRefused memastikan agen menolak klien dengan exe p karena why ("" = diterima).
func wantRefused(t *testing.T, what, p, why string) {
	t.Helper()
	if got := clientExeRefused(p); why == "" && got != "" || !strings.Contains(got, why) {
		t.Errorf("%s: %q, harusnya %q", what, got, why)
	}
}

const (
	refusedOther  = "bukan FarGrip versi yang sama"
	refusedUnread = "tidak bisa diperiksa"
)

// Exe klien yang tidak bisa dibaca ditolak saat itu juga, dengan sebabnya sendiri: belum tentu versinya lain.
func TestAgentPipeExeUnread(t *testing.T) {
	dir, exe := testCopy(t, "klien.exe")
	wantRefused(t, "salinan utuh", exe, "")
	// Tautan sebagai pengganti berkas yang isinya dari penyedia lain (OneDrive, deduplikasi): yang dibaca harus isinya, bukan
	// titik reparse-nya sendiri.
	link := filepath.Join(dir, "tautan.exe")
	if err := os.Symlink(exe, link); err != nil || !exists(link) {
		t.Logf("tautan tidak bisa dibuat di sini, jadi tidak diuji: %v", err)
	} else if got := clientExeRefused(link); strings.Contains(got, refusedOther) {
		t.Errorf("salinan utuh lewat tautan: %q", got)
	}
	wantRefused(t, "tidak ada", exe+".lain", refusedUnread)
	release := mustHold(t, exe, holdAlone)
	wantRefused(t, "dibuka program lain tanpa berbagi", exe, refusedUnread)
	release()

	defer selfExe.Store(selfExe.Swap(nil)) // seolah agennya baru mulai, selagi exe-nya sendiri ditahan
	open := openExe
	setVar(t, &openExe, func(string) (windows.Handle, error) { return 0, errHeld })
	wantRefused(t, "exe agen ditahan", exe, "exe agen sendiri")
	openExe = open
	wantRefused(t, "sesudah exe agen dilepas", exe, "")
}

// Exe klien yang ditahan program yang melepasnya begitu diminta (mis. antivirus) tetap diterima. Diulang: di mesin yang sibuk
// pelepasannya bisa sekali-sekali terlambat.
func TestAgentPipeExeReleased(t *testing.T) {
	_, exe := testCopy(t, "klien.exe")
	why := ""
	for range 10 {
		release := holdOplock(t, exe, false)
		letGo(release, exeHold/5)
		if why = clientExeRefused(exe); why == "" {
			return
		}
		release()
	}
	t.Errorf("tetap ditolak: %s", why)
}

// Exe klien yang ukurannya beda ditolak tanpa dibaca, sebesar apa pun. Di sini isinya dikunci program lain, jadi kalau dibaca
// sebabnya jadi yang lain.
func TestAgentPipeExeSize(t *testing.T) {
	_, exe := testCopy(t, "klien.exe")
	release := mustHold(t, exe, lockContent)
	wantRefused(t, "isinya dikunci program lain", exe, refusedUnread)
	release()
	f, err := os.OpenFile(exe, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte{0})
	f.Close()
	defer mustHold(t, exe, lockContent)()
	wantRefused(t, "satu byte lebih", exe, refusedOther)
}

// Program yang exe-nya ditahan dengan oplock lalu membuka pipa agen hanya merugikan dirinya sendiri: ia ditolak, dan agennya
// tetap menjawab yang lain.
func TestAgentPipeExeHeld(t *testing.T) {
	testPipe(t, testPipePrefix)
	go serveAgentPipe(agentPipeMaker(agentPipePath, selfDACL(t), mySession(t)), time.Sleep) // sampai proses tes ini berakhir
	waitAgent(t)
	client := func(exe string, args ...string) *exec.Cmd {
		return exec.Command(exe, append([]string{"-test.run=^TestAgentPipeClientProcess$", agentPipePath}, args...)...)
	}
	_, good := testCopy(t, "klien.exe")
	_, exe := testCopy(t, "penahan.exe")
	c := client(exe, "tunggu")
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	lines := bufio.NewReader(out)
	if s, err := lines.ReadString('\n'); err != nil {
		t.Fatalf("klien uji: %q %v", s, err)
	}
	release := holdOplock(t, exe, false) // sesudah prosesnya jalan, seperti program yang menahan exe-nya sendiri
	io.WriteString(in, "\n")
	whileHeld(t, release, func() {
		if s, err := lines.ReadString('\n'); err != nil || !strings.HasPrefix(s, `JAWABAN ""`) {
			t.Errorf("klien yang exe-nya ditahan: %q %v", s, err)
		}
		if !agentUp() {
			t.Error("agen tidak menjawab selama exe satu klien ditahan")
		}
		if out, err := client(good).CombinedOutput(); err != nil || !strings.Contains(string(out), fmt.Sprintf("JAWABAN %q", version+"\n")) {
			t.Errorf("klien lain selama itu: %v\n%s", err, out)
		}
	})
}

// waitAgent menunggu agen uji di agentPipePath mulai melayani.
func waitAgent(t *testing.T) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if agentUp() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("agen uji tidak melayani pipanya")
}

// Pipa agen tidak bisa dibuka lewat jaringan, dan tidak diwariskan ke proses anak agen: ffmpeg yang hidup lebih lama dari
// agennya akan menahan nama itu.
func TestAgentPipeLocal(t *testing.T) {
	testPipe(t, testPipePrefix)
	p, err := agentPipeMaker(agentPipePath, "D:(A;;GA;;;WD)", mySession(t))(true)
	if err != nil {
		t.Fatal(err)
	}
	h := p.(agentPipe).h
	defer windows.CloseHandle(h)
	var flags uint32
	if r, _, err := agK32.NewProc("GetHandleInformation").Call(uintptr(h), uintptr(unsafe.Pointer(&flags))); r == 0 || flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Errorf("handle pipa diwariskan ke proses anak: 0x%x %v", flags, err)
	}
	remote := func(name string) error {
		got := make(chan error, 1)
		go func() {
			c, err := windows.CreateFile(utf16(`\\localhost\pipe\`+strings.TrimPrefix(name, `\\.\pipe\`)), windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
			if err == nil {
				windows.CloseHandle(c)
			}
			got <- err
		}()
		select {
		case err := <-got:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("tidak ada jawaban dalam 10 detik")
		}
	}
	// pembanding: pipa yang sama persis tapi boleh dari jaringan
	sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	open, err := windows.CreateNamedPipe(utf16(agentPipePath+"-jaringan"), windows.PIPE_ACCESS_DUPLEX, 0, 1, 4096, 4096, 0, sa)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(open)
	if err := remote(agentPipePath + "-jaringan"); err != nil {
		t.Skipf("pipa di mesin ini tidak bisa dibuka lewat jaringan, jadi penolakannya tidak bisa diuji: %v", err)
	}
	if err := remote(agentPipePath); err == nil {
		t.Error("pipa agen bisa dibuka lewat jaringan")
	}
}

// oldAgentUp = cara aplikasi versi lama memeriksa apakah agennya jalan.
func oldAgentUp() bool {
	r, _, _ := procWaitPipe.Call(uintptr(unsafe.Pointer(utf16(oldAgentPipePath))), 50)
	return r != 0
}

// oldNameClosed memastikan nama pipa lama tidak berguna bagi siapa pun: aplikasi versi lama tidak menemukan agen di sana,
// jadi tidak mengirim apa pun, dan program lain tidak bisa melayaninya.
func oldNameClosed(t *testing.T, who string) {
	t.Helper()
	if oldAgentUp() {
		t.Errorf("%s: aplikasi versi lama mengira agennya menjawab", who)
	}
	if f, err := os.OpenFile(oldAgentPipePath, os.O_RDWR, 0); err == nil {
		f.Close()
		t.Errorf("%s: aplikasi versi lama bisa menyambung", who)
	}
	for _, first := range []bool{false, true} {
		if h, err := newPipe(oldAgentPipePath, "D:(A;;GA;;;WD)", first, windows.PIPE_UNLIMITED_INSTANCES); err == nil {
			windows.CloseHandle(h)
			t.Errorf("%s: program lain bisa melayani nama pipa lama (pertama=%v)", who, first)
		}
	}
}

// waitOldHeld menunggu nama pipa lama dipegang di latar: ada, tapi sibuk.
func waitOldHeld(t *testing.T) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if _, _, err := procWaitPipe.Call(uintptr(unsafe.Pointer(utf16(oldAgentPipePath))), 50); err == windows.ERROR_SEM_TIMEOUT {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("nama pipa lama tidak dipegang")
}

// Nama pipa lama dipegang tanpa dilayani, juga terhadap yang izinnya boleh membuka pipa itu.
func TestAgentPipeOldName(t *testing.T) {
	testPipe(t, testPipePrefix)
	sid, err := processSID(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	h, err := newPipe(oldAgentPipePath, "D:(A;;GA;;;WD)", true, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !oldAgentUp() {
		t.Error("server biasa di nama itu tidak terlihat aplikasi versi lama, jadi tidak ada yang diuji")
	}
	windows.CloseHandle(h)
	if err := occupyPipe(oldAgentPipePath, "D:P(A;;GA;;;"+sid+")"); err != nil {
		t.Fatal(err)
	}
	oldNameClosed(t, "pengguna yang sama")
	if err := occupyPipe(oldAgentPipePath, "D:P(A;;GA;;;"+sid+")"); err == nil {
		t.Error("nama yang sudah dipegang dianggap berhasil dipegang lagi")
	}
	if !isElevated() {
		return
	}
	oldAgentPipePath += "-layanan" // dengan izin yang dipakai layanan
	if err := occupyPipe(oldAgentPipePath, oldAgentPipeDACL); err != nil {
		t.Fatal(err)
	}
	asPlainUser(t, func() { oldNameClosed(t, "pengguna biasa") })
}

// Nama lama yang sudah dilayani program lain: layanan tidak ikut masuk ke pipa itu lalu mengira sudah memegangnya.
func TestAgentPipeOldNameTaken(t *testing.T) {
	testPipe(t, testPipePrefix)
	h, err := newPipe(oldAgentPipePath, "D:(A;;GA;;;WD)", true, windows.PIPE_UNLIMITED_INSTANCES)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := occupyPipe(oldAgentPipePath, "D:P(A;;GA;;;WD)"); !denied(err) {
		t.Errorf("nama yang dilayani program lain: %v", err)
	}
}

// Server yang menerima data dari aplikasi hanya boleh melihat siapa pengirimnya, tidak bertindak sebagai dia.
func TestAgentPipeIdentification(t *testing.T) {
	testPipe(t, testPipePrefix)
	srv := testInstance(t)
	defer windows.CloseHandle(srv)
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), "klien")
	defer f.Close()
	if _, err := f.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	var n uint32
	if err := windows.ReadFile(srv, buf, &n, nil); err != nil { // sebelum ada yang dibaca, server tidak bisa menyamar
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, err := windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient").Call(uintptr(srv)); r == 0 {
		t.Fatalf("ImpersonateNamedPipeClient: %v", err)
	}
	var tok windows.Token
	err = windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &tok)
	if e := windows.RevertToSelf(); err != nil || e != nil {
		t.Fatal(err, e)
	}
	defer tok.Close()
	var level uint32
	if err := windows.GetTokenInformation(tok, windows.TokenImpersonationLevel, (*byte)(unsafe.Pointer(&level)), 4, &n); err != nil {
		t.Fatal(err)
	}
	if level != windows.SecurityIdentification {
		t.Errorf("tingkat impersonasi yang diterima server %d, harusnya %d (hanya melihat)", level, windows.SecurityIdentification)
	}
}

// Handle pipa di sisi aplikasi: menulis selagi baca menunggu, tenggat baca, dan Close yang membatalkan baca.
func TestAgentPipeOverlapped(t *testing.T) {
	testPipe(t, testPipePrefix)
	srv := testInstance(t)
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), "klien")
	t.Cleanup(func() { f.Close() })
	t.Cleanup(func() { windows.CloseHandle(srv) }) // lebih dulu dari f: melepas baca yang masih tertahan
	read := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		n, err := f.Read(buf)
		read <- fmt.Sprintf("%q %v", buf[:n], err)
	}()
	time.Sleep(200 * time.Millisecond)
	within(t, "menulis selagi baca menunggu", func() { f.Write([]byte("tanya")) })
	buf := make([]byte, 16)
	var n uint32
	if err := windows.ReadFile(srv, buf, &n, nil); err != nil || string(buf[:n]) != "tanya" {
		t.Fatalf("yang sampai ke agen: %q %v", buf[:n], err)
	}
	windows.WriteFile(srv, []byte("jawab"), &n, nil)
	within(t, "baca", func() {
		if got := <-read; got != `"jawab" <nil>` {
			t.Errorf("jawaban agen: %s", got)
		}
	})
	if err := f.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatalf("tenggat baca: %v", err)
	}
	within(t, "tenggat baca", func() {
		if _, err := f.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("agen diam: %v", err)
		}
	})
	f.SetReadDeadline(time.Time{})
	go func() {
		_, err := f.Read(buf)
		read <- fmt.Sprint(err)
	}()
	time.Sleep(200 * time.Millisecond)
	within(t, "Close selagi baca menunggu", func() { f.Close(); <-read })
}

// Selagi agen memeriksa satu klien, belum ada instance yang menunggu: klien berikutnya menunggu sebentar, dan agennya
// tetap terhitung menjawab. Yang tidak selesai-selesai memeriksa tidak.
func TestAgentPipeBusy(t *testing.T) {
	testPipe(t, testPipePrefix)
	if agentUp() {
		t.Error("nama pipanya belum ada, tapi agen dianggap menjawab")
	}
	maker := agentPipeMaker(agentPipePath, selfDACL(t), mySession(t))
	first, err := maker(true)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(first.(agentPipe).h)
	if !agentUp() {
		t.Error("agen yang menunggu klien dianggap tidak menjawab")
	}
	next := make(chan windows.Handle, 1)
	later := func() { // instance berikutnya, begitu agen selesai memeriksa
		time.Sleep(150 * time.Millisecond)
		if p, err := maker(false); err == nil {
			next <- p.(agentPipe).h
		} else {
			t.Errorf("instance berikutnya: %v", err)
			next <- 0
		}
	}
	c1, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(c1)
	go later()
	if !agentUp() {
		t.Error("agen yang sedang memeriksa klien lain dianggap tidak menjawab")
	}
	defer windows.CloseHandle(<-next)
	c2, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(c2)
	go later()
	c3, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatalf("klien selagi agen memeriksa klien lain: %v", err)
	}
	defer windows.CloseHandle(c3)
	defer windows.CloseHandle(<-next)
	t0 := time.Now()
	if _, err := openAgentPipe(agentBusyWait); err != windows.ERROR_PIPE_BUSY {
		t.Errorf("klien berikutnya tanpa instance: %v", err)
	}
	if d := time.Since(t0); d < agentBusyWait/2 || d > 5*time.Second {
		t.Errorf("klien berikutnya menyerah sesudah %v", d)
	}
	t0 = time.Now()
	if agentUp() {
		t.Error("agen yang macet memeriksa klien dianggap menjawab")
	}
	if d := time.Since(t0); d > agentUpWait+3*time.Second {
		t.Errorf("agen yang macet ditunggu %v", d)
	}
}

// busyAgent = agen yang tidak selesai-selesai memeriksa satu klien: pipanya ada, tapi tidak ada instance yang menunggu.
func busyAgent(t *testing.T) (srv windows.Handle) {
	t.Helper()
	srv = testInstance(t)
	c, err := openAgentPipe(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(c); windows.CloseHandle(srv) })
	return srv
}

// Agen yang sibuk tidak membuat input dari jauh tersendat: input desktop biasa tidak pernah menunggunya, dan di layar aman hanya
// satu pesan yang menunggu. Kalau tiap pesan menunggu, sisanya baru sampai sesudah layarnya sudah lain. Yang memeriksa apakah
// inputnya bisa lewat agen menunggunya, supaya layanannya tidak dikira versi lain.
func TestAgentPipeBusyInput(t *testing.T) {
	testPipe(t, testPipePrefix)
	busyAgent(t)
	const n = 20
	took := func(times int, send func() bool) time.Duration {
		t0 := time.Now()
		for range times {
			if send() {
				t.Error("pesan dianggap sampai ke agen yang sibuk")
			}
		}
		return time.Since(t0)
	}
	if d := took(n, func() bool {
		agentIn.stuck = false // seolah agennya baru saja sibuk
		return agentInputDesktop([]byte(`["M",1,1]`))
	}); d > n*agentBusyWait/2 {
		t.Errorf("desktop biasa: %d pesan selesai dalam %v", n, d)
	}
	if agentDeskNext.Load() != 0 {
		t.Error("desktop biasa: agen yang sibuk sebentar tidak dicoba lagi pada pesan berikutnya")
	}
	if d := took(n, func() bool { return agentSendInput([]byte(`["k","KeyA",1]`), agentBusyWait) == nil }); d < agentBusyWait/2 || d > n*agentBusyWait/2 {
		t.Errorf("layar aman: %d pesan selesai dalam %v, harusnya hanya satu yang menunggu", n, d)
	}
	if d := took(1, func() bool {
		f, err := agentVideoSource(VideoSettings{}, "", 0)
		if err == nil {
			f.Close()
		}
		return err == nil
	}); d < agentBusyWait/2 {
		t.Errorf("gambar layar kunci: agen yang sibuk hanya ditunggu %v", d)
	}
	if d := took(1, agentDeskReady); d < agentUpWait/2 {
		t.Errorf("jendela Administrator: agen yang sibuk hanya ditunggu %v", d)
	}
}

// Tanpa agen (layanan belum dipasang, atau tidak jalan) pipanya tidak dicari lagi untuk tiap gerakan mouse, hanya sesudah jedanya.
func TestAgentPipeDeskPause(t *testing.T) {
	testPipe(t, testPipePrefix)
	msg := []byte(`["M",1,1]`)
	if agentInputDesktop(msg) {
		t.Fatal("input dianggap sampai, padahal agennya tidak ada")
	}
	defer windows.CloseHandle(testInstance(t)) // server yang bukan SYSTEM: begitu dibuka, ia ditandai (agentGate)
	if agentInputDesktop(msg); agentGate.blocked(time.Now()) != nil {
		t.Error("pesan berikutnya langsung membuka pipanya lagi")
	}
	agentDeskNext.Store(0)
	if agentInputDesktop(msg); agentGate.blocked(time.Now()) == nil {
		t.Error("sesudah jedanya habis agennya tidak dicoba lagi")
	}
}

// Agen yang macet sesudah pipa inputnya terbuka tidak menahan pengirimnya, dan sesi tetap bisa ditutup. Pipanya ikut ditutup:
// begitu agennya jalan lagi, ia melepas semua tombol yang ditekan lewat pipa itu.
func TestAgentPipeStuckInput(t *testing.T) {
	for name, send := range map[string]func(){
		"mengirim":     func() { agentSendInput([]byte(`["k","KeyA",1]`), agentBusyWait) },
		"menutup sesi": func() { agentRelease([][]byte{keyMsg("KeyA", false)}) },
	} {
		t.Run(name, func(t *testing.T) {
			testPipe(t, testPipePrefix)
			srv := testInstance(t)
			defer windows.CloseHandle(srv) // melepas penulis yang masih tertahan
			h, err := openAgentPipe(0)
			if err != nil {
				t.Fatal(err)
			}
			f := os.NewFile(uintptr(h), "agentpipe")
			for _, chunk := range []int{4096, 1} { // sampai tidak muat satu byte pun
				for err = nil; err == nil; {
					f.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
					_, err = f.Write(make([]byte, chunk))
				}
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("mengisi pipa: %v", err)
				}
			}
			f.SetWriteDeadline(time.Time{})
			agentIn.f = f // seolah dibuka selagi agennya sehat
			within(t, name, send)
			if agentIn.f != nil {
				t.Error("pipa ke agen yang macet masih dipakai")
			}
		})
	}
}

// Jalur penuh dengan agen yang sungguh jalan sebagai SYSTEM di awalan terlindung: aplikasi biasa bisa membuktikan
// servernya SYSTEM, dan tidak mendapat hak lain atas agen itu.
func TestAgentPipeSystem(t *testing.T) {
	if !isElevated() {
		t.Skip("perlu hak Administrator untuk menjalankan agen uji sebagai SYSTEM")
	}
	testPipe(t, `\\.\pipe\ProtectedPrefix\Administrators\fargrip-uji-`)
	startSystemAgent(t)
	closeInput := func() {
		agentIn.mu.Lock()
		if agentIn.f != nil {
			agentIn.f.Close()
			agentIn.f = nil
		}
		agentIn.mu.Unlock()
	}
	use := func(who string) {
		if v, err := agentVersion(); err != nil || v != version {
			t.Errorf("%s: versi agen %q, %v", who, v, err)
		}
		agentIn.stuck = true // seolah tadinya macet: begitu siap, langsung dipakai lagi
		if err := agentSendInput([]byte(`["nop"]`), agentBusyWait); err != nil || agentIn.stuck {
			t.Errorf("%s: input ke agen: %v, masih dianggap macet = %v", who, err, agentIn.stuck)
		}
		closeInput()
		if !agentDeskReady() { // agennya bisa masih memeriksa klien yang baru saja pergi itu
			t.Errorf("%s: input desktop biasa tidak bisa lewat agen", who)
		}
		closeInput()
	}
	use("Administrator")
	h, err := openAgentPipe(agentBusyWait)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if s := pipeServerOf(h); s != (pipeServer{Owner: sidSystem, Proc: sidSystem}) {
		t.Errorf("server terbaca sebagai %+v", s)
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(h, &pid); err != nil {
		t.Fatal(err)
	}
	asPlainUser(t, func() {
		use("pengguna biasa")
		for _, first := range []bool{false, true} {
			h, err := newPipe(agentPipePath, "D:(A;;GA;;;WD)", first, windows.PIPE_UNLIMITED_INSTANCES)
			if err == nil {
				windows.CloseHandle(h)
			}
			if !denied(err) {
				t.Errorf("pengguna biasa ikut melayani nama agen (pertama=%v): %v", first, err)
			}
		}
		for _, right := range []uint32{windows.PROCESS_TERMINATE, windows.PROCESS_VM_READ, windows.PROCESS_DUP_HANDLE, windows.WRITE_DAC} {
			if p, err := windows.OpenProcess(right, false, pid); err == nil {
				windows.CloseHandle(p)
				t.Errorf("pengguna biasa mendapat hak 0x%x atas proses agen", right)
			}
		}
		if h, err := newPipe(agentPipePath+"-bebas", "D:(A;;GA;;;WD)", true, 1); err == nil {
			windows.CloseHandle(h)
			t.Error("pengguna biasa mendahului nama pipa di awalan terlindung")
		}
	})

	// layanan dianggap memakai exe ini hanya bila agennya menjawab dengan versi yang sama
	setVar(t, &svcName, "EventLog") // layanan Windows yang selalu ada
	if ok, counts := serviceAccepts(); !ok || !counts {
		t.Errorf("agen dengan exe dan versi yang sama: diterima=%v, berarti=%v", ok, counts)
	}
	setVar(t, &version, version+"-lain")
	if ok, counts := serviceAccepts(); ok || !counts {
		t.Errorf("agen versi lain: diterima=%v, berarti=%v", ok, counts)
	}

	base := agentPipePath
	// agen yang melayani sesi Windows lain memutus klien secepatnya, kadang sebelum servernya terbaca
	agentPipePath = base + systemOther
	waitAgent(t)
	const dials = 2000
	unread := 0
	for i := 0; i < dials; i++ {
		if f, err := agentDial(agentBusyWait); err == nil {
			f.Close()
		} else if unread++; agentGate.blocked(time.Now()) != nil {
			t.Fatalf("agen yang sah dianggap palsu pada sambungan ke-%d: %v", i, err)
		}
	}
	t.Logf("%d dari %d sambungan putus sebelum servernya terbaca", unread, dials)
	if !agentUp() {
		t.Error("agen yang melayani sesi lain dianggap tidak menjawab")
	}

	agentPipePath = base + systemAdmins
	waitAgent(t)
	if h, err := openAgentPipe(agentBusyWait); err != nil {
		t.Error(err)
	} else {
		if s := pipeServerOf(h); s != (pipeServer{Owner: sidAdmins, Proc: sidSystem}) || agentGate.check(s, time.Now()) == nil {
			t.Errorf("pipa milik Administrators di proses SYSTEM: terbaca sebagai %+v, atau dipercaya", s)
		}
		windows.CloseHandle(h)
	}

	agentPipePath = base + systemSilent
	trustAgain()
	waitAgent(t)
	within(t, "agen yang tidak menjawab", func() {
		if v, err := agentVersion(); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("agen yang tidak menjawab: %q %v", v, err)
		}
	})
}

// Pipa lain di proses SYSTEM yang sama dengan agen uji, masing-masing menyimpang satu hal darinya.
const (
	systemOther  = "-sesi-lain"      // melayani sesi Windows lain, jadi semua klien tes ini ditolak
	systemAdmins = "-administrators" // tanpa O:SY: pemiliknya mengikuti token layanan
	systemSilent = "-diam"           // menerima klien, tapi tidak pernah menjawab
)

// startSystemAgent menjalankan agen uji sebagai SYSTEM lewat Penjadwal Tugas. Exe-nya salinan exe tes ini: isinya sama,
// jadi agen itu menerima tes ini sebagai klien, dan exe tesnya sendiri tidak terkunci.
func startSystemAgent(t *testing.T) {
	t.Helper()
	dir, exe := testCopy(t, "agen.exe")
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
	if err := tasks("/create", "/f", "/tn", task, "/sc", "once", "/st", "00:00", "/ru", "SYSTEM",
		"/tr", fmt.Sprintf(`"%s" -test.run=^TestAgentPipeSystemServer$ %s %d`, exe, agentPipePath, mySession(t))); err != nil {
		t.Skipf("tugas SYSTEM tidak bisa dibuat: %v", err)
	}
	if err := tasks("/run", "/tn", task); err != nil {
		t.Skipf("tugas SYSTEM tidak bisa dijalankan: %v", err)
	}
	for i := 0; i < 150; i++ {
		if agentUp() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	b, err := os.ReadFile(filepath.Join(dir, "agen.log"))
	if err != nil {
		t.Skipf("Penjadwal Tugas tidak menjalankan tugasnya dalam 30 detik: %v", err)
	}
	t.Fatalf("agen SYSTEM tidak melayani pipanya: %s", b)
}

// TestAgentPipeSystemServer = agen uji milik TestAgentPipeSystem; nama pipa dan nomor sesinya ada di argumen.
func TestAgentPipeSystemServer(t *testing.T) {
	if flag.NArg() != 2 {
		t.Skip("dijalankan TestAgentPipeSystem sebagai SYSTEM")
	}
	time.AfterFunc(time.Minute, func() { os.Exit(1) }) // tes yang memakainya sudah tidak ada
	f, err := os.Create(filepath.Join(exeDir(), "agen.log"))
	if err != nil {
		t.Fatal(err)
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr))
	n, err := strconv.ParseUint(flag.Arg(1), 10, 32)
	if err != nil {
		log.Fatal(err)
	}
	session := uint32(n)
	// token layanan yang sungguhan memberi benda barunya pemilik Administrators; token Penjadwal Tugas SYSTEM
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		log.Fatal(err)
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_DEFAULT, &tok); err != nil {
		log.Fatal(err)
	}
	if err := windows.SetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(&admins)), uint32(unsafe.Sizeof(admins))); err != nil {
		log.Fatalf("pemilik bawaan: %v", err)
	}
	tok.Close()
	agentPipePath = flag.Arg(0)
	for suffix, sddl := range map[string]string{systemAdmins: agentPipeDACL, systemSilent: "O:SY" + agentPipeDACL} {
		if _, err := newPipe(agentPipePath+suffix, sddl, true, 1); err != nil {
			log.Fatalf("pipa %s: %v", suffix, err)
		}
	}
	go serveAgentPipe(agentPipeMaker(agentPipePath+systemOther, "O:SY"+agentPipeDACL, session+1), time.Sleep)
	log.Fatal(serveAgent(session))
}
