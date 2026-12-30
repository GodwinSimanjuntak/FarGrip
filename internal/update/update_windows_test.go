package update

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// holdKeep membuka p untuk dibaca tanpa mengizinkan hapus: selama terbuka, berkas itu tidak bisa dihapus atau diganti namanya.
func holdKeep(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}

// swapFiles = exe lama dan berkas unduhan di folder dir, masing-masing berisi "lama" dan "baru".
func swapFiles(t *testing.T, dir string) (exe, fresh string) {
	t.Helper()
	exe, fresh = filepath.Join(dir, "FarGrip.exe"), filepath.Join(dir, "FarGrip.update.tmp")
	for p, body := range map[string]string{exe: "lama", fresh: "baru"} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return exe, fresh
}

// Pengguna yang boleh membaca folder layanan bisa menahan berkas di dalamnya. Kalau itu menggagalkan pemasangan, exe yang lama
// tetap di tempatnya: tanpa exe itu akses jauh mati sampai FarGrip dipasang ulang di depan PC-nya.
func TestUpdateHeld(t *testing.T) {
	testkit.SetVar(t, &install.SwapHold, time.Second)
	const (
		held   = "sedang dipakai program lain"
		noNew  = "exe baru tidak bisa dipasang: " + held
		noOld  = "exe lama tidak bisa diganti: " + held
		tmp    = "FarGrip.update.tmp"
		target = "FarGrip.exe"
	)
	alone := func(p string) (func(), error) {
		h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		return func() { windows.CloseHandle(h) }, err
	}
	for _, c := range []struct {
		name, file string
		hold       func(string) (func(), error)
		err        string
		left       string // isi folder sesudah pemasangan yang gagal
	}{
		{"berkas unduhan, tanpa mengizinkan hapus", tmp, holdKeep, noNew, target + " " + tmp},
		{"berkas unduhan, isinya dikunci", tmp, lockContent, noNew, target + " " + tmp},
		{"exe lama, tanpa mengizinkan hapus", target, holdKeep, noOld, target},
		{"exe lama, isinya dikunci", target, lockContent, noOld, target},
		{"foldernya, tanpa berbagi", ".", alone, "", ""},
		{"tidak ada, tapi exe-nya sudah hilang", target, func(p string) (func(), error) { return func() {}, os.Remove(p) }, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			exe, fresh := swapFiles(t, dir)
			release := testkit.MustHold(t, filepath.Join(dir, c.file), c.hold)
			kept, err := putExe(exe, fresh, new(atomic.Bool))
			release()
			defer windows.CloseHandle(kept)
			if c.err != "" {
				if left := strings.Join(testkit.NamesIn(t, dir), " "); err == nil || err.Error() != c.err || testkit.ReadText(t, exe) != "lama" || left != c.left {
					t.Errorf("%v; exe-nya berisi %q; isi folder %s", err, testkit.ReadText(t, exe), left)
				}
				return
			}
			if err != nil || testkit.ReadText(t, exe) != "baru" {
				t.Fatalf("%v; exe-nya berisi %q", err, testkit.ReadText(t, exe))
			}
			if free, err := holdAlone(exe); err == nil {
				free()
				t.Error("exe yang baru dipasang langsung bisa ditahan program lain")
			}
		})
	}
}

// Program yang hanya sebentar memegang exe-nya, atau berkas unduhan yang baru selesai ditulis (mis. antivirus), tidak menggagalkan
// update.
func TestUpdateHeldBriefly(t *testing.T) {
	testkit.SetVar(t, &install.SwapHold, 20*time.Second) // di mesin yang sangat sibuk pun belum lewat saat berkasnya dilepas
	const tmp, target = "FarGrip.update.tmp", "FarGrip.exe"
	try := func(exe, _ string) error { return tryOld(exe) }
	put := func(exe, fresh string) error {
		kept, err := putExe(exe, fresh, new(atomic.Bool))
		windows.CloseHandle(kept)
		return err
	}
	for _, c := range []struct {
		name, file string
		hold       func(string) (func(), error)
		do         func(exe, fresh string) error
		want       string // isi exe-nya sesudah itu
	}{
		{"exe lama, sebelum mengunduh", target, holdKeep, try, "lama"},
		{"exe lama", target, holdKeep, put, "baru"},
		{"exe lama, isinya dikunci", target, lockContent, put, "baru"},
		{"berkas unduhan", tmp, holdKeep, put, "baru"},
		{"berkas unduhan, isinya dikunci", tmp, lockContent, put, "baru"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			exe, fresh := swapFiles(t, dir)
			time.AfterFunc(500*time.Millisecond, testkit.MustHold(t, filepath.Join(dir, c.file), c.hold))
			if err := c.do(exe, fresh); err != nil || testkit.ReadText(t, exe) != c.want {
				t.Errorf("%v; exe-nya berisi %q; isi folder %q", err, testkit.ReadText(t, exe), testkit.NamesIn(t, dir))
			}
		})
	}
}

// Program yang mengincar setiap nama sementara juga tidak bisa membuat exe-nya hilang: penukarannya berhasil, atau batal seluruhnya.
func TestUpdateHeldRace(t *testing.T) {
	testkit.SetVar(t, &install.SwapHold, 20*time.Millisecond)
	dir := t.TempDir()
	for i := range 30 {
		exe, fresh := swapFiles(t, dir)
		var stop atomic.Bool
		var wg sync.WaitGroup
		grab := func(names func() []string) {
			wg.Go(func() {
				for !stop.Load() {
					for _, p := range names() {
						release, err := holdKeep(p)
						if err != nil {
							continue
						}
						for !stop.Load() {
							time.Sleep(time.Millisecond)
						}
						release()
						return
					}
				}
			})
		}
		olds := filepath.Join(dir, "FarGrip.old*.exe")
		grab(func() []string { return []string{fresh} })
		grab(func() []string { return []string{strings.ReplaceAll(olds, "*", "")} })
		grab(func() []string { p, _ := filepath.Glob(olds); return p })
		time.Sleep(time.Duration(i%4) * time.Millisecond) // kadang berkas unduhannya belum sempat dipegang
		kept, err := putExe(exe, fresh, new(atomic.Bool))
		stop.Store(true)
		wg.Wait()
		windows.CloseHandle(kept)
		b, rerr := os.ReadFile(exe)
		if want := map[bool]string{true: "baru", false: "lama"}[err == nil]; string(b) != want {
			t.Fatalf("putaran %d: pemasangan %v, exe-nya sesudah itu %q %v, harusnya %q", i, err, b, rerr, want)
		}
		RemoveOldExes(dir)
	}
}

// Exe baru yang sudah ditahan selagi masih ditulisi tidak menghapus exe yang lama. Sisanya dihapus saat mulai berikutnya, dan tidak
// menghalangi pemasangan berikutnya: namanya selalu baru.
func TestUpdateHeldNew(t *testing.T) {
	testkit.SetVar(t, &install.SwapHold, time.Second)
	dir := t.TempDir()
	exe, _ := swapFiles(t, dir)
	RemoveOldExes(dir)
	var held string
	var release func()
	err := InstallExe(exe, func(f *os.File) error {
		f.WriteString("baru")
		held = f.Name()
		release = sync.OnceFunc(testkit.MustHold(t, held, holdKeep))
		return nil
	})
	defer release()
	if want := "exe baru tidak bisa dipasang: " + config.ErrHeld.Error(); err == nil || !strings.HasPrefix(err.Error(), want) || testkit.ReadText(t, exe) != "lama" || !testkit.Exists(held) {
		t.Errorf("%v, harusnya %q; exe-nya berisi %q; isi folder %q", err, want, testkit.ReadText(t, exe), testkit.NamesIn(t, dir))
	}
	next := ""
	if err := InstallExe(exe, func(f *os.File) error { next = f.Name(); return errors.New("batal") }); err == nil || err.Error() != "batal" || next == held {
		t.Errorf("pemasangan berikutnya memakai %s, dan hasilnya %v", next, err)
	}
	testkit.Eventually(t, "berkas yang batal dipasang tidak dihapus", func() bool { return !testkit.Exists(next) })
	release()
	if RemoveOldExes(dir); testkit.Exists(held) || testkit.ReadText(t, exe) != "lama" {
		t.Errorf("sesudah dilepas dan mulai lagi: isi folder %q", testkit.NamesIn(t, dir))
	}
}

// Update kedua sebelum dimulai ulang: exe lama yang pertama masih ada di foldernya, dan tidak menghalangi.
func TestUpdateTwice(t *testing.T) {
	dir := t.TempDir()
	exe, fresh := swapFiles(t, dir)
	for _, body := range []string{"baru", "lebih baru"} {
		if err := os.WriteFile(fresh, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		kept, err := putExe(exe, fresh, new(atomic.Bool))
		defer windows.CloseHandle(kept)
		if err != nil || testkit.ReadText(t, exe) != body {
			t.Fatalf("memasang %q: %v; exe-nya berisi %q; isi folder %q", body, err, testkit.ReadText(t, exe), testkit.NamesIn(t, dir))
		}
		time.Sleep(50 * time.Millisecond) // nama exe lama diambil dari jam, yang di sebagian PC baru maju tiap 16 milidetik
	}
	if names := testkit.NamesIn(t, dir); len(names) != 3 {
		t.Errorf("isi folder %q, harusnya exe-nya dan dua exe lama", names)
	}
}

// Exe lepas di folder jaringan ditukar di foldernya sendiri. Di sana "nama saja" tidak dipakai; artinya bagi Windows hanya dicetak.
func TestUpdateNetwork(t *testing.T) {
	local := t.TempDir()
	exe, _ := swapFiles(t, local)
	dir := `\\localhost\` + strings.Replace(local, ":", "$", 1)
	open := func(p string, want bool) windows.Handle {
		t.Helper()
		h, err := config.OpenFolder(p, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { windows.CloseHandle(h) })
		if got := onLocalDisk(h); got != want {
			t.Errorf("%s ada di disk PC ini = %v", p, got)
		}
		return h
	}
	open(local, true)
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("folder ini tidak bisa dibuka lewat jaringan: %v", err)
	}
	d := open(dir, false)
	kept, err := putExe(filepath.Join(dir, "FarGrip.exe"), filepath.Join(dir, "FarGrip.update.tmp"), new(atomic.Bool))
	windows.CloseHandle(kept)
	names := testkit.NamesIn(t, local)
	if err != nil || testkit.ReadText(t, exe) != "baru" || len(names) != 2 || !strings.HasPrefix(names[1], "FarGrip.old-") {
		t.Errorf("%v; exe-nya berisi %q; isi folder %q", err, testkit.ReadText(t, exe), names)
	}

	h, err := winapi.OpenAt(d, "FarGrip.exe", windows.DELETE, winapi.ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	name := "fargrip-uji-" + common.RandHex(8)
	err = winapi.RenameHandle(h, 0, name, false)
	t.Logf("nama saja lewat jaringan: %v, tetap di foldernya = %v", err, testkit.Exists(filepath.Join(local, name)))
	winapi.DeleteHandle(h) // di mana pun ia sekarang
}

// Windows bisa menunggu program yang memegang oplock pada berkas unduhan atau exe-nya, di sebagian versinya tanpa batas. Pemasangnya
// tetap melapor, exe lamanya tetap di tempatnya selama itu, dan penukaran yang ditinggal membereskan dirinya sendiri begitu dilepas.
// Selagi yang ditinggal masih menunggu, update bisa dicoba lagi: gagal selama exe-nya sendiri ditahan, berhasil bila hanya unduhan
// yang pertama.
func TestUpdateOplock(t *testing.T) {
	for _, c := range []struct {
		name          string
		fresh, shared bool
		left          string // isi folder sesudah dilepas
	}{
		{"berkas unduhan", true, true, "FarGrip.exe FarGrip.old-N.exe"},
		{"exe lama", false, true, "FarGrip.exe"},
		{"berkas unduhan, jenis yang terganggu tiap pembuka", true, false, "FarGrip.exe FarGrip.old-N.exe FarGrip.update.tmp"},
		{"exe lama, jenis yang terganggu tiap pembuka", false, false, "FarGrip.exe"},
	} {
		t.Run(c.name, func(t *testing.T) {
			testkit.SetVar(t, &install.SwapWait, 2*time.Second)
			dir := t.TempDir()
			exe, fresh := swapFiles(t, dir)
			again := filepath.Join(dir, "FarGrip.update-2.tmp")
			if err := os.WriteFile(again, []byte("diulang"), 0o755); err != nil {
				t.Fatal(err)
			}
			target := map[bool]string{true: fresh, false: exe}[c.fresh]
			release := holdOplock(t, target, c.shared)
			testkit.WhileHeld(t, release, func() {
				if err := swapExe(exe, fresh); err == nil || !strings.Contains(err.Error(), config.ErrStuck.Error()) {
					t.Errorf("berkasnya terus ditahan, dan pemasangnya melapor %v", err)
				}
				if !testkit.Exists(exe) {
					t.Error("exe-nya tidak ada di tempatnya selama pemegangnya ditunggu")
				}
				err := install.SwapWithin(time.After(install.SwapWait), func(taken *atomic.Bool) error {
					kept, err := putExe(exe, again, taken)
					windows.CloseHandle(kept)
					return err
				})
				if (err == nil) != c.fresh {
					t.Errorf("dicoba lagi selagi yang pertama masih menunggu: %v", err)
				}
			})
			release()
			testkit.Eventually(t, "penukaran yang ditinggal tidak dibereskan", func() bool {
				return regexp.MustCompile(`old-\d+`).ReplaceAllString(strings.Join(testkit.NamesIn(t, dir), " "), "old-N") == c.left
			})
			if got, want := testkit.ReadText(t, exe), map[bool]string{true: "diulang", false: "lama"}[c.fresh]; got != want {
				t.Errorf("exe-nya berisi %q, harusnya %q", got, want)
			}
			if !c.shared {
				return
			}
			// yang melepasnya sesudah diminta hanya ditunggu
			swapFiles(t, dir)
			testkit.LetGo(holdOplock(t, target, true), 300*time.Millisecond)
			kept, err := putExe(exe, fresh, new(atomic.Bool))
			windows.CloseHandle(kept)
			if err != nil || testkit.ReadText(t, exe) != "baru" {
				t.Errorf("dilepas begitu diminta: %v; exe-nya berisi %q", err, testkit.ReadText(t, exe))
			}
		})
	}
}

// Yang sudah diketahui menggagalkan pemasangan tidak menunggu berkas unduhannya, yang ikut ditahan, sampai terhapus.
func TestUpdateOplockBoth(t *testing.T) {
	testkit.SetVar(t, &install.SwapHold, time.Second)
	exe, fresh := swapFiles(t, t.TempDir())
	defer testkit.MustHold(t, exe, holdKeep)()
	release := holdOplock(t, fresh, true)
	testkit.WhileHeld(t, release, func() {
		kept, err := putExe(exe, fresh, new(atomic.Bool))
		windows.CloseHandle(kept)
		if want := "exe lama tidak bisa diganti: " + config.ErrHeld.Error(); err == nil || err.Error() != want {
			t.Errorf("%v, harusnya %q", err, want)
		}
	})
	release()
	testkit.Eventually(t, "berkas unduhannya tertinggal", func() bool { return !testkit.Exists(fresh) })
}

// Folder yang tidak bisa ditulisi tetap dijelaskan dengan sarannya: mencoba exe lamanya dulu tidak menggantikan pesan itu.
func TestUpdateNoFolder(t *testing.T) {
	err := InstallExe(filepath.Join(t.TempDir(), "tidak ada", "FarGrip.exe"), func(*os.File) error { return errors.New("diunduh") })
	if err == nil || !strings.Contains(err.Error(), "Unduh versi baru secara manual") {
		t.Errorf("%v", err)
	}
}

// Jawaban agen hanya berarti bagi aplikasi di sesi yang sedang tampil, dan layanan yang sudah dihapus tidak ditunggu.
// (Agen yang sungguh menjawab: TestAgentPipeSystem.)
func TestUpdateServiceAccepts(t *testing.T) {
	testPipe(t, testkit.PipePrefixForTest) // tidak ada agen di nama ini
	mine := testkit.MySession(t)
	for _, c := range []struct {
		name, svc  string
		console    uint32
		ok, counts bool
	}{
		{"layanannya sudah dihapus", "fargrip-uji-tidak-ada", mine, true, true},
		{"sesi ini tidak sedang tampil", "EventLog", mine + 1, false, false},
		{"agennya tidak menjawab", "EventLog", mine, false, true},
	} {
		testkit.SetVar(t, &config.SvcName, c.svc)
		testkit.SetVar(t, &config.ConsoleSession, func() uint32 { return c.console })
		if ok, counts := ServiceAccepts(); ok != c.ok || counts != c.counts {
			t.Errorf("%s: diterima=%v, berarti=%v", c.name, ok, counts)
		}
	}
}
