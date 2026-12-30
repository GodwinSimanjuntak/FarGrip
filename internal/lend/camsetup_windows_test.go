package lend

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// testCamSetup melewati tes yang memasang kamera virtual sungguhan di mesin ini, kecuali diminta (CI): butuh build tag kameraembed dan izin
// Administrator, dan hanya di mesin tanpa OBS Studio.
func testCamSetup(t *testing.T) WinCam {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_PASANG_KAMERA") == "" {
		t.Skip("memasang kamera virtual di mesin ini: hanya dengan FARGRIP_UJI_PASANG_KAMERA=1")
	}
	if !HasCamFiles() || !winapi.IsElevated() {
		t.Fatal("butuh -tags kameraembed dan izin Administrator")
	}
	w := NewWinCam()
	for _, d := range CamDLLs {
		if r := w.Reg(d.Bits); r.Path != "" && !w.Ours(r.Path) {
			t.Skipf("kamera virtual program lain terpasang di sini: %s", r.Path)
		}
	}
	t.Cleanup(RemoveCamera)
	return w
}

// Kamera virtual dari dalam exe: terpasang untuk kedua jenis program, diganti walau sedang dipakai, dan terlepas tanpa menyentuh milik
// OBS Studio.
func TestCameraSetup(t *testing.T) {
	w := testCamSetup(t)
	installed := func(what string, b64, b32 bool) {
		t.Helper()
		if a, b := CamInstalled(); a != b64 || b != b32 {
			t.Fatalf("%s: terpasang untuk 64-bit %v, 32-bit %v", what, a, b)
		}
	}
	RemoveCamera()
	installed("sebelum dipasang", false, false)
	if code := SetupCamera([]string{"-token", "abc"}); code != 0 {
		t.Fatalf("setup kamera: kode %d", code)
	}
	installed("sesudah dipasang", true, true)
	dll := filepath.Join(w.dir, CamDLLs[0].name)
	for _, n := range append([]string{CamDLLs[0].name, CamDLLs[1].name}, camExtras...) {
		if !w.fresh(n) {
			t.Errorf("%s tidak ada di folder kamera", n)
		}
	}
	was, _ := os.Stat(dll)
	if code := SetupCamera(nil); code != 0 {
		t.Errorf("dipasang lagi: kode %d", code)
	}
	if now, err := os.Stat(dll); err != nil || !now.ModTime().Equal(was.ModTime()) {
		t.Errorf("yang sudah terpasang ditulis ulang: %v", err)
	}

	// versi lama yang sedang dimuat program rapat (di sini: proses ini)
	b, err := os.ReadFile(dll)
	if err != nil {
		t.Fatal(err)
	}
	old := append(bytes.Clone(b), 0)
	if err := os.WriteFile(dll, old, 0o644); err != nil {
		t.Fatal(err)
	}
	busy, err := windows.LoadDLL(dll)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Release()
	if os.WriteFile(dll, b, 0o644) == nil {
		t.Fatal("DLL yang sedang dimuat bisa ditimpa: tes ini tidak membuktikan apa-apa")
	}
	if have, err := SetupCam(w); err != nil || len(have) != 2 || !w.fresh(CamDLLs[0].name) {
		t.Fatalf("mengganti DLL yang sedang dipakai: %v %v", have, err)
	}
	installed("sesudah diganti", true, true)
	if err := undoCam(w); err != nil {
		t.Errorf("melepas selagi dipakai: %v", err)
	}
	installed("sesudah dilepas", false, false)
	if left, _ := os.ReadDir(w.dir); len(left) > 1 || len(left) == 1 && !strings.Contains(left[0].Name(), ".lama-") {
		t.Errorf("yang tertinggal di folder kamera: %v", left)
	}

	// OBS Studio yang dipasang sesudah punya kita: folder lain, pengenal yang sama
	if have, err := SetupCam(w); err != nil || len(have) != 2 {
		t.Fatalf("dipasang lagi sesudah dilepas: %v %v", have, err)
	}
	obs := WinCam{dir: filepath.Join(t.TempDir(), "obs")}
	for _, n := range []string{CamDLLs[0].name, CamDLLs[1].name} {
		if err := obs.put(n); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range CamDLLs {
		if err := obs.run(d, false); err != nil {
			t.Fatal(err)
		}
		defer obs.run(d, true)
	}
	if have, err := SetupCam(w); err != nil || len(have) != 2 || w.Ours(w.Reg(64).Path) || w.Ours(w.Reg(32).Path) {
		t.Errorf("milik OBS Studio diganti: %v %v %s", have, err, w.Reg(64).Path)
	}
	RemoveCamera()
	installed("melepas punya kita selagi milik OBS Studio terpasang", true, true)
	if left, _ := os.ReadDir(w.dir); len(left) > 1 || len(left) == 1 && !strings.Contains(left[0].Name(), ".lama-") {
		t.Errorf("yang tertinggal di folder kamera: %v", left)
	}
}

func TestSetupCameraArgs(t *testing.T) {
	if code := SetupCamera([]string{"-salah"}); code != 2 {
		t.Errorf("pilihan yang tidak dikenal: kode %d", code)
	}
	if code := SetupCamera([]string{"undo"}); code != 2 {
		t.Errorf("argumen yang tidak dikenal: kode %d", code)
	}
}

// Pertanyaan izin Administrator hanya langsung tampil bila jendela peminta ada di depan, sedangkan FarGrip di PC yang diremote biasanya
// di tray. Sesudahnya program yang tadi di depan kembali.
func TestInFront(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("hanya di CI: merebut layar dari program yang sedang dipakai")
	}
	front := func() (hwnd uintptr, pid uint32) {
		hwnd, _, _ = winapi.ProcGetForeground.Call()
		windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
		return hwnd, pid
	}
	other := exec.Command("notepad.exe")
	if err := other.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { other.Process.Kill(); other.Wait() }()
	was, pid := front()
	for end := time.Now().Add(10 * time.Second); pid != uint32(other.Process.Pid); was, pid = front() {
		if time.Now().After(end) {
			t.Skipf("Notepad tidak pernah ada di depan di mesin ini: jendela %#x, proses %d", was, pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	inFront(func(h uintptr) {
		if now, pid := front(); h == 0 || now != h || pid != uint32(os.Getpid()) {
			t.Errorf("yang ada di depan jendela %#x (proses %d), bukan jendela kita %#x", now, pid, h)
		}
	})
	testkit.WaitFor(t, "Notepad ada di depan lagi", func() bool { now, _ := front(); return now == was })
}
