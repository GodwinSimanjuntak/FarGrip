package main

import (
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Data pengguna sungguhan di folder uji: pindah sebelum dibaca, dan folder yang sedang dipakai program lain dipakai di tempatnya.
func TestMoveUserDataWindows(t *testing.T) {
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE); err == nil {
		_, _, err := k.GetStringValue(oldAppName)
		k.Close()
		if err == nil {
			t.Skip("BebasDesk jalan otomatis di PC ini; tes ini akan menggantinya")
		}
	}
	if oldStillRuns() {
		t.Skip("BebasDesk sedang jalan di PC ini")
	}
	setVar(t, &roamDir, roamDir)
	setVar(t, &localDir, localDir)
	setVar(t, &diagQ, diagQ)
	roam, local := t.TempDir(), t.TempDir()
	t.Setenv("AppData", roam)
	t.Setenv("LocalAppData", local)
	tree(t, filepath.Join(roam, oldAppName), oldRoam(testHostID))
	tree(t, filepath.Join(local, oldAppName), oldLocal)
	moveUserData(func(string) { t.Error("menunggu BebasDesk yang tidak jalan") })
	if roamDir != appName || localDir != appName || !maps.Equal(listing(filepath.Join(roam, appName)), oldRoam(testHostID)) ||
		!maps.Equal(listing(filepath.Join(local, appName)), oldLocal) || pathExists(filepath.Join(roam, oldAppName)) {
		t.Fatalf("%s %s %q", roamDir, localDir, moveNotes)
	}
	if configPath() != filepath.Join(roam, appName, "config.json") || !strings.HasPrefix(diagQ.path, filepath.Join(local, appName)) {
		t.Errorf("%s, %s", configPath(), diagQ.path)
	}

	// folder yang isinya sedang dibuka tidak bisa diganti namanya
	hold := func(p string) windows.Handle {
		h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	probe := t.TempDir()
	tree(t, probe, map[string]string{"a/x": ""})
	h := hold(filepath.Join(probe, "a", "x"))
	err := os.Rename(filepath.Join(probe, "a"), filepath.Join(probe, "b"))
	windows.CloseHandle(h)
	if err == nil {
		t.Skip("sistem ini (Wine) mengganti nama folder yang isinya sedang dibuka")
	}
	u := newUserMove(t)
	from, _ := u.pair(u.roam)
	tree(t, from, oldRoam(testHostID))
	os.MkdirAll(u.local, 0o755)
	h = hold(filepath.Join(from, "config.json"))
	if r, _, notes := u.run(); r != oldAppName || len(notes) != 1 {
		t.Errorf("config.json ditahan: memakai %s, %q", r, notes)
	}
	windows.CloseHandle(h)
	if r, _, notes := u.run(); r != appName || pathExists(from) {
		t.Errorf("sesudah dilepas: memakai %s, %q", r, notes)
	}
}

// Nilai Run pindah nama beserta keadaannya di Task Manager; yang bukan milik pemasangan itu dibiarkan.
func TestRenameRunValue(t *testing.T) {
	prefix := `Software\fargrip-uji-` + randHex(4) + `\`
	t.Cleanup(func() {
		for p := strings.TrimSuffix(prefix, `\`) + `\` + runApprovedPath; len(p) > len(prefix)-1; p = filepath.Dir(p) {
			registry.DeleteKey(registry.CURRENT_USER, p)
		}
		for p := strings.TrimSuffix(prefix, `\`) + `\` + runKeyPath; len(p) >= len(prefix)-1; p = filepath.Dir(p) {
			registry.DeleteKey(registry.CURRENT_USER, p)
		}
	})
	if err := renameRunValue(registry.CURRENT_USER, prefix, nil); err != nil {
		t.Fatalf("tanpa kunci Run: %v", err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, prefix+runKeyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	a, _, err := registry.CreateKey(registry.CURRENT_USER, prefix+runApprovedPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	k.SetStringValue(oldAppName, `"C:\x\BebasDesk.exe" -minimized`)
	a.SetBinaryValue(oldAppName, []byte{3, 0, 0, 0})
	if err := renameRunValue(registry.CURRENT_USER, prefix, func(string) (string, bool) { return "", false }); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := k.GetStringValue(oldAppName); v == "" {
		t.Error("nilai milik program lain ikut diganti")
	}
	if err := renameRunValue(registry.CURRENT_USER, prefix, func(string) (string, bool) { return "baru", true }); err != nil {
		t.Fatal(err)
	}
	v, _, _ := k.GetStringValue(appName)
	b, _, _ := a.GetBinaryValue(appName)
	if _, _, err := k.GetStringValue(oldAppName); v != "baru" || len(b) != 4 || b[0] != 3 || !errors.Is(err, registry.ErrNotExist) {
		t.Errorf("%q %v %v", v, b, err)
	}
	// installer sudah mengganti nilainya: keadaan "dimatikan" di Task Manager tetap ikut
	a.DeleteValue(appName)
	a.SetBinaryValue(oldAppName, []byte{3, 0, 0, 7})
	if err := renameRunValue(registry.CURRENT_USER, prefix, nil); err != nil {
		t.Fatal(err)
	}
	b, _, _ = a.GetBinaryValue(appName)
	if _, _, err := a.GetBinaryValue(oldAppName); len(b) != 4 || b[3] != 7 || !errors.Is(err, registry.ErrNotExist) {
		t.Errorf("keadaan di Task Manager: %v %v", b, err)
	}
	k.SetStringValue(oldAppName, "lama")
	renameRunValue(registry.CURRENT_USER, prefix, func(string) (string, bool) { return "lain", true })
	if v, _, _ := k.GetStringValue(appName); v != "baru" {
		t.Errorf("yang sudah ada tertimpa: %q", v)
	}
}

// host.json dan catatan Ctrl+Alt+Del disalin sekali; yang sudah ada di tempat baru tidak ditimpa.
func TestCopyOldInstall(t *testing.T) {
	fakeProgramData(t)
	pf := t.TempDir()
	t.Setenv("ProgramFiles", pf)
	old := programDir(oldAppName)
	mkdirSD(t, old, "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)")
	const id = `{"id":"123456789","owner":"S-1-5-21-1-2-3-1001"}`
	// versi sampai 21 Desember menaruhnya langsung di folder program. Berkasnya tetap di sana: bila pemasangan ini gagal, layanan
	// lama itu masih mencarinya, dan tidak mengenal subfolder yang baru.
	flat := filepath.Join(old, hostJSON)
	if err := os.WriteFile(flat, []byte(id), 0o644); err != nil {
		t.Fatal(err)
	}
	if wrote, err := copyHostJSON(old, true); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if b, err := readHostFile(nil); err != nil || string(b) != id {
		t.Fatalf("host.json versi 21 Desember: %q %v", b, err)
	}
	if b, err := os.ReadFile(flat); err != nil || string(b) != id || pathExists(filepath.Join(old, hostDirName)) {
		t.Fatalf("host.json layanan lama dipindahkan dari tempatnya: %q %v", b, err)
	}
	os.Remove(flat)
	if err := os.RemoveAll(filepath.Join(installDir(), hostDirName)); err != nil {
		t.Fatal(err)
	}
	if err := inHostDir(old, func(dir windows.Handle) error { return putHost(dir, []byte(id), true) }); err != nil {
		t.Fatal(err)
	}
	if wrote, err := copyHostJSON(old, false); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if b, err := readHostFile(nil); err != nil || string(b) != id {
		t.Fatalf("host.json: %q %v", b, err)
	}
	if err := writeHostOwner("S-1-5-21-9-9-9-1001"); err != nil {
		t.Fatal(err)
	}
	if wrote, err := copyHostJSON(old, false); err != nil || wrote {
		t.Fatal(wrote, err)
	}
	if b, _ := readHostFile(nil); !strings.Contains(string(b), "9-9-9") {
		t.Errorf("host.json yang baru tertimpa: %s", b)
	}
	// FarGripHelper belum terdaftar: salinan dari percobaan yang gagal ditimpa, dan dihapus bila yang ini juga gagal
	if serviceExists(svcOf(appName)) || serviceExists(svcOf(oldAppName)) {
		t.Skip("layanannya terpasang di PC ini")
	}
	for _, p := range oldInstall() {
		if p.undo != nil && p.what != "folder log dan nilai semula kartu jaringan" {
			if err := p.copy(); err != nil {
				t.Fatal(err)
			}
			if b, err := readHostFile(nil); err != nil || string(b) != id {
				t.Errorf("salinan basi menang atas host.json layanan lama: %q %v", b, err)
			}
			if err := p.undo(); err != nil || pathExists(oldHostPath()) {
				t.Errorf("salinannya tertinggal: %v", err)
			}
		}
	}
	if _, err := copyHostJSON(filepath.Join(pf, "tidak ada"), false); err != nil {
		t.Errorf("tanpa pemasangan lama: %v", err)
	}

	base := `Software\fargrip-uji-` + randHex(6)
	from := sasReg{registry.CURRENT_USER, base + `\Policies`, base + `\` + oldAppName + `\` + svcOf(oldAppName)}
	to := sasReg{registry.CURRENT_USER, base + `\Policies`, base + `\` + appName + `\` + svcOf(appName)}
	t.Cleanup(func() { from.clearOrig(); to.clearOrig(); registry.DeleteKey(registry.CURRENT_USER, base) })
	if err := copySAS(from, to); err != nil {
		t.Fatal(err)
	}
	if v, _ := to.orig(); v != "" {
		t.Errorf("catatan yang tidak ada menjadi %q", v)
	}
	from.setOrig("none")
	if err := copySAS(from, to); err != nil {
		t.Fatal(err)
	}
	from.setOrig("1")
	copySAS(from, to)
	if v, err := to.orig(); v != "none" || err != nil {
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
	dir := filepath.Join(pd, oldAppName)
	mkdirSD(t, dir, svcDirSDDL)
	if err := os.WriteFile(filepath.Join(dir, wakeOldFile), []byte(`{"at":5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svcData.replace(wakeOldFile, `{"at":4}`); err != nil {
		t.Fatal(err)
	}
	if wrote, err := copyOldData(false); err != nil || wrote {
		t.Fatal(wrote, err)
	}
	if b, _ := svcData.read(wakeOldFile, 100); string(b) != `{"at":4}` {
		t.Errorf("tertimpa: %q", b)
	}
	if wrote, err := copyOldData(true); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if b, err := svcData.read(wakeOldFile, 100); string(b) != `{"at":5}` {
		t.Errorf("nilai semula kartu jaringan: %q %v", b, err)
	}
	if err := dropDataDir(oldAppName, wakeOldFile); err != nil || pathExists(dir) {
		t.Errorf("folder lama tidak dihapus: %v", err)
	}
	mkdirSD(t, dir, "D:(A;OICI;FA;;;WD)")
	os.WriteFile(filepath.Join(dir, wakeOldFile), []byte(`{"at":9}`), 0o644)
	_, err := copyOldData(true)
	if err := errors.Join(err, dropDataDir(oldAppName, wakeOldFile)); err != nil || !pathExists(filepath.Join(dir, wakeOldFile)) {
		t.Errorf("folder yang tidak dipercaya: %v", err)
	}
	if b, _ := svcData.read(wakeOldFile, 100); string(b) != `{"at":5}` {
		t.Errorf("isinya terbaca: %q", b)
	}
}

// Layanan lama yang diperbarui FarGrip tetap punya nama tampilan sendiri, dan folder data dari BebasDesk portable saja sudah berarti
// ada yang harus dipindah.
func TestOldPlace(t *testing.T) {
	setVar(t, &instName, instName)
	setVar(t, &svcName, svcName)
	setVar(t, &svcDisp, svcDisp)
	setVar(t, &fwRule, fwRule)
	setVar(t, &uninstallKey, uninstallKey)
	setVar(t, &sasHKLM, sasHKLM)
	setVar(t, &fwHKLM, fwHKLM)
	mine := svcDisp
	t.Setenv("ProgramFiles", t.TempDir())
	pd := t.TempDir()
	t.Setenv("ProgramData", pd)
	if !serviceExists(svcOf(oldAppName)) {
		if oldInstall() != nil {
			t.Error("PC tanpa BebasDesk dianggap punya pemasangan lama")
		}
		os.Mkdir(filepath.Join(pd, oldAppName), 0o755)
		if oldInstall() == nil {
			t.Error("nilai semula kartu jaringan dari BebasDesk portable tidak dipindah")
		}
	}
	usePlace(oldAppName)
	if svcDisp == mine || svcName != "BebasDeskHelper" || !strings.HasSuffix(installedExe(), `\BebasDesk\BebasDesk.exe`) || oldInstall() != nil {
		t.Errorf("%s, %s, %s", svcDisp, svcName, installedExe())
	}
}

// Dimulai Windows tanpa %LOCALAPPDATA% atau %APPDATA%: foldernya ditanyakan ke Windows, dan identitas lamanya tetap ditemukan.
func TestMoveWithoutEnv(t *testing.T) {
	if oldStillRuns() {
		t.Skip("BebasDesk sedang jalan di PC ini")
	}
	roam, local := t.TempDir(), t.TempDir()
	setVar(t, &knownFolder, func(id *windows.KNOWNFOLDERID) (string, error) {
		if id == windows.FOLDERID_LocalAppData {
			return local, nil
		}
		return roam, nil
	})
	setVar(t, &roamDir, roamDir)
	setVar(t, &localDir, localDir)
	setVar(t, &diagQ, diagQ)
	setVar(t, &moveNotes, nil)
	for _, gone := range []string{"LocalAppData", "AppData"} {
		t.Setenv("AppData", roam)
		t.Setenv("LocalAppData", local)
		t.Setenv(gone, "")
		os.RemoveAll(filepath.Join(roam, appName))
		tree(t, filepath.Join(roam, oldAppName), oldRoam(testHostID))
		moveUserData(func(string) { t.Error("menunggu BebasDesk yang tidak jalan") })
		if id, _ := identityIn(filepath.Dir(configPath())); id != testHostID {
			t.Errorf("tanpa %%%s%%: ID baru akan dibuat di %s", gone, configPath())
		}
		if !strings.HasPrefix(appDataDir(), local) {
			t.Errorf("tanpa %%%s%%: data di %s", gone, appDataDir())
		}
	}
}

// Kedua nama dipegang selama aplikasi jalan, jadi layanan versi lama juga tahu bahwa pengguna memakai ID itu.
func TestOldUserMark(t *testing.T) {
	if userHostRunning() {
		t.Skip("FarGrip atau BebasDesk sedang jalan di PC ini")
	}
	h, err := windows.CreateMutex(nil, false, utf16(oldUserAppMutex))
	if err != nil {
		t.Fatal(err)
	}
	if !userHostRunning() {
		t.Error("BebasDesk versi lama yang sedang jalan tidak terlihat layanan ini")
	}
	windows.CloseHandle(h)
	if serviceExists("fargrip-uji-tidak-ada") {
		t.Error("layanan yang tidak ada dianggap ada")
	}
}

// Proses lama yang dijalankan TestOldStillRuns: hidup sampai stdin-nya ditutup.
func TestOldProcess(t *testing.T) {
	if os.Getenv("BD_UJI_PROSES_LAMA") == "" {
		t.Skip("hanya dijalankan TestOldStillRuns")
	}
	holdMutex(oldUserAppMutex)
	os.Stdout.WriteString("siap\n")
	io.Copy(io.Discard, os.Stdin)
}

// BebasDesk tanpa jendela tidak memegang mutex aplikasinya, dan nama exe-nya bisa apa saja yang diawali nama itu.
func TestOldStillRuns(t *testing.T) {
	if oldStillRuns() || userHostRunning() {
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
		if got := oldStillRuns(); got != want {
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
	if oldStillRuns() {
		t.Error("masih dianggap jalan sesudah berhenti")
	}
}
