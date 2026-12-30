package migrate

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/diag"
	"fargrip/internal/install"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Data pengguna sungguhan di folder uji: pindah sebelum dibaca, dan folder yang sedang dipakai program lain dipakai di tempatnya.
func TestMoveUserDataWindows(t *testing.T) {
	if k, err := registry.OpenKey(registry.CURRENT_USER, winapi.RunKeyPath, registry.QUERY_VALUE); err == nil {
		_, _, err := k.GetStringValue(common.OldAppName)
		k.Close()
		if err == nil {
			t.Skip("BebasDesk jalan otomatis di PC ini; tes ini akan menggantinya")
		}
	}
	if OldStillRuns() {
		t.Skip("BebasDesk sedang jalan di PC ini")
	}
	testkit.SetVar(t, &common.RoamDir, common.RoamDir)
	testkit.SetVar(t, &common.LocalDir, common.LocalDir)
	testkit.SetVar(t, &diag.DiagQ, diag.DiagQ)
	roam, local := t.TempDir(), t.TempDir()
	t.Setenv("AppData", roam)
	t.Setenv("LocalAppData", local)
	testkit.Tree(t, filepath.Join(roam, common.OldAppName), oldRoam(testkit.HostIDForTest))
	testkit.Tree(t, filepath.Join(local, common.OldAppName), oldLocal)
	MoveUserData(func(string) { t.Error("menunggu BebasDesk yang tidak jalan") })
	if common.RoamDir != common.AppName || common.LocalDir != common.AppName || !maps.Equal(listing(filepath.Join(roam, common.AppName)), oldRoam(testkit.HostIDForTest)) ||
		!maps.Equal(listing(filepath.Join(local, common.AppName)), oldLocal) || common.PathExists(filepath.Join(roam, common.OldAppName)) {
		t.Fatalf("%s %s %q", common.RoamDir, common.LocalDir, moveNotes)
	}
	if config.ConfigPath() != filepath.Join(roam, common.AppName, "config.json") || !strings.HasPrefix(diag.DiagQ.Path, filepath.Join(local, common.AppName)) {
		t.Errorf("%s, %s", config.ConfigPath(), diag.DiagQ.Path)
	}

	// folder yang isinya sedang dibuka tidak bisa diganti namanya
	hold := func(p string) windows.Handle {
		h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	probe := t.TempDir()
	testkit.Tree(t, probe, map[string]string{"a/x": ""})
	h := hold(filepath.Join(probe, "a", "x"))
	err := os.Rename(filepath.Join(probe, "a"), filepath.Join(probe, "b"))
	windows.CloseHandle(h)
	if err == nil {
		t.Skip("sistem ini (Wine) mengganti nama folder yang isinya sedang dibuka")
	}
	u := newUserMove(t)
	from, _ := u.pair(u.roam)
	testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
	os.MkdirAll(u.local, 0o755)
	h = hold(filepath.Join(from, "config.json"))
	if r, _, notes := u.run(); r != common.OldAppName || len(notes) != 1 {
		t.Errorf("config.json ditahan: memakai %s, %q", r, notes)
	}
	windows.CloseHandle(h)
	if r, _, notes := u.run(); r != common.AppName || common.PathExists(from) {
		t.Errorf("sesudah dilepas: memakai %s, %q", r, notes)
	}
}

// Nilai Run pindah nama beserta keadaannya di Task Manager; yang bukan milik pemasangan itu dibiarkan.
func TestRenameRunValue(t *testing.T) {
	prefix := `Software\fargrip-uji-` + common.RandHex(4) + `\`
	t.Cleanup(func() {
		for p := strings.TrimSuffix(prefix, `\`) + `\` + runApprovedPath; len(p) > len(prefix)-1; p = filepath.Dir(p) {
			registry.DeleteKey(registry.CURRENT_USER, p)
		}
		for p := strings.TrimSuffix(prefix, `\`) + `\` + winapi.RunKeyPath; len(p) >= len(prefix)-1; p = filepath.Dir(p) {
			registry.DeleteKey(registry.CURRENT_USER, p)
		}
	})
	if err := renameRunValue(registry.CURRENT_USER, prefix, nil); err != nil {
		t.Fatalf("tanpa kunci Run: %v", err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, prefix+winapi.RunKeyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	a, _, err := registry.CreateKey(registry.CURRENT_USER, prefix+runApprovedPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	k.SetStringValue(common.OldAppName, `"C:\x\BebasDesk.exe" -minimized`)
	a.SetBinaryValue(common.OldAppName, []byte{3, 0, 0, 0})
	if err := renameRunValue(registry.CURRENT_USER, prefix, func(string) (string, bool) { return "", false }); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := k.GetStringValue(common.OldAppName); v == "" {
		t.Error("nilai milik program lain ikut diganti")
	}
	if err := renameRunValue(registry.CURRENT_USER, prefix, func(string) (string, bool) { return "baru", true }); err != nil {
		t.Fatal(err)
	}
	v, _, _ := k.GetStringValue(common.AppName)
	b, _, _ := a.GetBinaryValue(common.AppName)
	if _, _, err := k.GetStringValue(common.OldAppName); v != "baru" || len(b) != 4 || b[0] != 3 || !errors.Is(err, registry.ErrNotExist) {
		t.Errorf("%q %v %v", v, b, err)
	}
	// installer sudah mengganti nilainya: keadaan "dimatikan" di Task Manager tetap ikut
	a.DeleteValue(common.AppName)
	a.SetBinaryValue(common.OldAppName, []byte{3, 0, 0, 7})
	if err := renameRunValue(registry.CURRENT_USER, prefix, nil); err != nil {
		t.Fatal(err)
	}
	b, _, _ = a.GetBinaryValue(common.AppName)
	if _, _, err := a.GetBinaryValue(common.OldAppName); len(b) != 4 || b[3] != 7 || !errors.Is(err, registry.ErrNotExist) {
		t.Errorf("keadaan di Task Manager: %v %v", b, err)
	}
	k.SetStringValue(common.OldAppName, "lama")
	renameRunValue(registry.CURRENT_USER, prefix, func(string) (string, bool) { return "lain", true })
	if v, _, _ := k.GetStringValue(common.AppName); v != "baru" {
		t.Errorf("yang sudah ada tertimpa: %q", v)
	}
}

// Layanan lama yang diperbarui FarGrip tetap punya nama tampilan sendiri, dan folder data dari BebasDesk portable saja sudah berarti
// ada yang harus dipindah.
func TestOldPlace(t *testing.T) {
	testkit.SetVar(t, &config.InstName, config.InstName)
	testkit.SetVar(t, &config.SvcName, config.SvcName)
	testkit.SetVar(t, &config.SvcDisp, config.SvcDisp)
	testkit.SetVar(t, &install.FwRule, install.FwRule)
	testkit.SetVar(t, &common.UninstallKey, common.UninstallKey)
	testkit.SetVar(t, &config.SasHKLM, config.SasHKLM)
	testkit.SetVar(t, &install.FwHKLM, install.FwHKLM)
	mine := config.SvcDisp
	t.Setenv("ProgramFiles", t.TempDir())
	pd := t.TempDir()
	t.Setenv("ProgramData", pd)
	if !ServiceExists(common.SvcOf(common.OldAppName)) {
		if OldInstall() != nil {
			t.Error("PC tanpa BebasDesk dianggap punya pemasangan lama")
		}
		os.Mkdir(filepath.Join(pd, common.OldAppName), 0o755)
		if OldInstall() == nil {
			t.Error("nilai semula kartu jaringan dari BebasDesk portable tidak dipindah")
		}
	}
	usePlace(common.OldAppName)
	if config.SvcDisp == mine || config.SvcName != "BebasDeskHelper" || !strings.HasSuffix(config.InstalledExe(), `\BebasDesk\BebasDesk.exe`) || OldInstall() != nil {
		t.Errorf("%s, %s, %s", config.SvcDisp, config.SvcName, config.InstalledExe())
	}
}

// Dimulai Windows tanpa %LOCALAPPDATA% atau %APPDATA%: foldernya ditanyakan ke Windows, dan identitas lamanya tetap ditemukan.
func TestMoveWithoutEnv(t *testing.T) {
	if OldStillRuns() {
		t.Skip("BebasDesk sedang jalan di PC ini")
	}
	roam, local := t.TempDir(), t.TempDir()
	testkit.SetVar(t, &knownFolder, func(id *windows.KNOWNFOLDERID) (string, error) {
		if id == windows.FOLDERID_LocalAppData {
			return local, nil
		}
		return roam, nil
	})
	testkit.SetVar(t, &common.RoamDir, common.RoamDir)
	testkit.SetVar(t, &common.LocalDir, common.LocalDir)
	testkit.SetVar(t, &diag.DiagQ, diag.DiagQ)
	testkit.SetVar(t, &moveNotes, nil)
	for _, gone := range []string{"LocalAppData", "AppData"} {
		t.Setenv("AppData", roam)
		t.Setenv("LocalAppData", local)
		t.Setenv(gone, "")
		os.RemoveAll(filepath.Join(roam, common.AppName))
		testkit.Tree(t, filepath.Join(roam, common.OldAppName), oldRoam(testkit.HostIDForTest))
		MoveUserData(func(string) { t.Error("menunggu BebasDesk yang tidak jalan") })
		if id, _ := identityIn(filepath.Dir(config.ConfigPath())); id != testkit.HostIDForTest {
			t.Errorf("tanpa %%%s%%: ID baru akan dibuat di %s", gone, config.ConfigPath())
		}
		if !strings.HasPrefix(config.AppDataDir(), local) {
			t.Errorf("tanpa %%%s%%: data di %s", gone, config.AppDataDir())
		}
	}
}
