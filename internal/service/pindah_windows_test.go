package service

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/migrate"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// host.json dan catatan Ctrl+Alt+Del disalin sekali; yang sudah ada di tempat baru tidak ditimpa.
func TestCopyOldInstall(t *testing.T) {
	fakeProgramData(t)
	pf := t.TempDir()
	t.Setenv("ProgramFiles", pf)
	old := config.ProgramDir(common.OldAppName)
	mkdirSD(t, old, "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)")
	const id = `{"id":"123456789","owner":"S-1-5-21-1-2-3-1001"}`
	// versi sampai 21 Desember menaruhnya langsung di folder program. Berkasnya tetap di sana: bila pemasangan ini gagal, layanan
	// lama itu masih mencarinya, dan tidak mengenal subfolder yang baru.
	flat := filepath.Join(old, config.HostJSON)
	if err := os.WriteFile(flat, []byte(id), 0o644); err != nil {
		t.Fatal(err)
	}
	if wrote, err := migrate.CopyHostJSON(old, true); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if b, err := config.ReadHostFile(nil); err != nil || string(b) != id {
		t.Fatalf("host.json versi 21 Desember: %q %v", b, err)
	}
	if b, err := os.ReadFile(flat); err != nil || string(b) != id || common.PathExists(filepath.Join(old, config.HostDirName)) {
		t.Fatalf("host.json layanan lama dipindahkan dari tempatnya: %q %v", b, err)
	}
	os.Remove(flat)
	if err := os.RemoveAll(filepath.Join(config.InstallDir(), config.HostDirName)); err != nil {
		t.Fatal(err)
	}
	if err := config.InHostDir(old, func(dir windows.Handle) error { return config.PutHost(dir, []byte(id), true) }); err != nil {
		t.Fatal(err)
	}
	if wrote, err := migrate.CopyHostJSON(old, false); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if b, err := config.ReadHostFile(nil); err != nil || string(b) != id {
		t.Fatalf("host.json: %q %v", b, err)
	}
	if err := config.WriteHostOwner("S-1-5-21-9-9-9-1001"); err != nil {
		t.Fatal(err)
	}
	if wrote, err := migrate.CopyHostJSON(old, false); err != nil || wrote {
		t.Fatal(wrote, err)
	}
	if b, _ := config.ReadHostFile(nil); !strings.Contains(string(b), "9-9-9") {
		t.Errorf("host.json yang baru tertimpa: %s", b)
	}
	// FarGripHelper belum terdaftar: salinan dari percobaan yang gagal ditimpa, dan dihapus bila yang ini juga gagal
	if migrate.ServiceExists(common.SvcOf(common.AppName)) || migrate.ServiceExists(common.SvcOf(common.OldAppName)) {
		t.Skip("layanannya terpasang di PC ini")
	}
	for _, p := range migrate.OldInstall() {
		if p.Undo != nil && p.What != "folder log dan nilai semula kartu jaringan" {
			if err := p.Copy(); err != nil {
				t.Fatal(err)
			}
			if b, err := config.ReadHostFile(nil); err != nil || string(b) != id {
				t.Errorf("salinan basi menang atas host.json layanan lama: %q %v", b, err)
			}
			if err := p.Undo(); err != nil || common.PathExists(oldHostPath()) {
				t.Errorf("salinannya tertinggal: %v", err)
			}
		}
	}
	if _, err := migrate.CopyHostJSON(filepath.Join(pf, "tidak ada"), false); err != nil {
		t.Errorf("tanpa pemasangan lama: %v", err)
	}

	base := `Software\fargrip-uji-` + common.RandHex(6)
	from := config.SasReg{Root: registry.CURRENT_USER, PolicyKey: base + `\Policies`, OrigKey: base + `\` + common.OldAppName + `\` + common.SvcOf(common.OldAppName)}
	to := config.SasReg{Root: registry.CURRENT_USER, PolicyKey: base + `\Policies`, OrigKey: base + `\` + common.AppName + `\` + common.SvcOf(common.AppName)}
	t.Cleanup(func() { from.ClearOrig(); to.ClearOrig(); registry.DeleteKey(registry.CURRENT_USER, base) })
	if err := migrate.CopySAS(from, to); err != nil {
		t.Fatal(err)
	}
	if v, _ := to.Orig(); v != "" {
		t.Errorf("catatan yang tidak ada menjadi %q", v)
	}
	from.SetOrig("none")
	if err := migrate.CopySAS(from, to); err != nil {
		t.Fatal(err)
	}
	from.SetOrig("1")
	migrate.CopySAS(from, to)
	if v, err := to.Orig(); v != "none" || err != nil {
		t.Errorf("catatan Ctrl+Alt+Del: %q %v", v, err)
	}
}

// Nilai semula kartu jaringan disalin sebelum folder lamanya dihapus; folder yang izinnya bukan milik layanan tidak dibaca, dan
// satu-satunya salinan di dalamnya tidak dihapus.
func TestCopyOldData(t *testing.T) {
	pd := fakeProgramData(t)
	if err := openSvcLog("service.log"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(pd, common.OldAppName)
	mkdirSD(t, dir, config.SvcDirSDDL)
	if err := os.WriteFile(filepath.Join(dir, wake.WakeOldFile), []byte(`{"at":5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := config.SvcData.Replace(wake.WakeOldFile, `{"at":4}`); err != nil {
		t.Fatal(err)
	}
	if wrote, err := migrate.CopyOldData(false); err != nil || wrote {
		t.Fatal(wrote, err)
	}
	if b, _ := config.SvcData.Read(wake.WakeOldFile, 100); string(b) != `{"at":4}` {
		t.Errorf("tertimpa: %q", b)
	}
	if wrote, err := migrate.CopyOldData(true); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if b, err := config.SvcData.Read(wake.WakeOldFile, 100); string(b) != `{"at":5}` {
		t.Errorf("nilai semula kartu jaringan: %q %v", b, err)
	}
	if err := config.DropDataDir(common.OldAppName, wake.WakeOldFile); err != nil || common.PathExists(dir) {
		t.Errorf("folder lama tidak dihapus: %v", err)
	}
	mkdirSD(t, dir, "D:(A;OICI;FA;;;WD)")
	os.WriteFile(filepath.Join(dir, wake.WakeOldFile), []byte(`{"at":9}`), 0o644)
	_, err := migrate.CopyOldData(true)
	if err := errors.Join(err, config.DropDataDir(common.OldAppName, wake.WakeOldFile)); err != nil || !common.PathExists(filepath.Join(dir, wake.WakeOldFile)) {
		t.Errorf("folder yang tidak dipercaya: %v", err)
	}
	if b, _ := config.SvcData.Read(wake.WakeOldFile, 100); string(b) != `{"at":5}` {
		t.Errorf("isinya terbaca: %q", b)
	}
}

// Kedua nama dipegang selama aplikasi jalan, jadi layanan versi lama juga tahu bahwa pengguna memakai ID itu.
func TestOldUserMark(t *testing.T) {
	if UserHostRunning() {
		t.Skip("FarGrip atau BebasDesk sedang jalan di PC ini")
	}
	h, err := windows.CreateMutex(nil, false, winapi.Utf16(migrate.OldUserAppMutex))
	if err != nil {
		t.Fatal(err)
	}
	if !UserHostRunning() {
		t.Error("BebasDesk versi lama yang sedang jalan tidak terlihat layanan ini")
	}
	windows.CloseHandle(h)
	if migrate.ServiceExists("fargrip-uji-tidak-ada") {
		t.Error("layanan yang tidak ada dianggap ada")
	}
}

// Proses lama yang dijalankan TestOldStillRuns: hidup sampai stdin-nya ditutup.
func TestOldProcess(t *testing.T) {
	if os.Getenv("BD_UJI_PROSES_LAMA") == "" {
		t.Skip("hanya dijalankan TestOldStillRuns")
	}
	migrate.HoldMutex(migrate.OldUserAppMutex)
	os.Stdout.WriteString("siap\n")
	io.Copy(io.Discard, os.Stdin)
}

// BebasDesk tanpa jendela tidak memegang mutex aplikasinya, dan nama exe-nya bisa apa saja yang diawali nama itu.
func TestOldStillRuns(t *testing.T) {
	if migrate.OldStillRuns() || UserHostRunning() {
		t.Skip("BebasDesk atau FarGrip sedang jalan di PC ini")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"BebasDesk-portable (1).exe": true, "BebasDesk-Setup-1.0.exe": false, "lain.exe": false} {
		exe := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(exe, body, 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command(exe, "-test.run=^TestOldProcess$")
		c.Env = append(os.Environ(), "BD_UJI_PROSES_LAMA=1")
		in, _ := c.StdinPipe()
		out, _ := c.StdoutPipe()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		io.ReadFull(out, make([]byte, 4))
		if got := migrate.OldStillRuns(); got != want {
			t.Errorf("%s: masih jalan = %v", name, got)
		}
		in.Close()
		c.Wait()
		for range 50 { // berkasnya bisa masih dipegang sebentar
			os.Remove(exe)
			if left, _ := os.ReadDir(filepath.Dir(exe)); len(left) == 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if migrate.OldStillRuns() {
		t.Error("masih dianggap jalan sesudah berhenti")
	}
}
