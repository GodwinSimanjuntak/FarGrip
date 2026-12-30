package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// signedRelease = rilis yang tanda tangannya sah: selama tes ini kunci rilis build ini diganti kunci uji.
func signedRelease(t *testing.T, v, sha, url string) *releaseInfo {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	old := releasePubKey
	releasePubKey = hex.EncodeToString(pub)
	t.Cleanup(func() { releasePubKey = old })
	return &releaseInfo{Version: v, URL: url, SHA256: sha, Sig: hex.EncodeToString(ed25519.Sign(priv, releaseMsg(v, sha)))}
}

// updateProcess menjalankan exe (salinan exe tes ini) sebagai FarGrip versi running yang mengerjakan what (lihat
// TestUpdateProcess), dengan data aplikasi di folder data. Hasilnya keadaan panel Update, atau jawaban agennya.
func updateProcess(t *testing.T, exe, data, what, running string, rel *releaseInfo, env ...string) (state struct {
	Error, Failed, Latest string
	Progress              int
	Ready, Busy, OK       bool
}) {
	t.Helper()
	c := exec.Command(exe, "-test.run=^TestUpdateProcess$", "-test.v")
	c.Env = append(append(os.Environ(), "BD_UJI_UPDATE="+what, "BD_UJI_VERSI="+running, "BD_UJI_RILIS="+rel.spec(), "BD_UJI_KUNCI="+releasePubKey, "LOCALAPPDATA="+data), env...)
	out, err := c.CombinedOutput()
	if strings.Contains(string(out), "--- SKIP: ") {
		t.Skipf("%s", out)
	}
	_, res, ok := strings.Cut(string(out), "HASIL ")
	if res, _, _ = strings.Cut(res, "\n"); err != nil || !ok || json.Unmarshal([]byte(res), &state) != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
	return state
}

// serveRelease = rilis 1.5.0 bertanda tangan yang isinya berkas fresh, diumumkan dan diunduh dari hub uji (hubOf).
func serveRelease(t *testing.T, fresh string) (rel *releaseInfo) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/FarGrip.exe", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, fresh) })
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"latest": rel}) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return signedRelease(t, "1.5.0", fileSHA256(fresh), srv.URL+"/FarGrip.exe")
}

func hubOf(rel *releaseInfo) string { return strings.TrimSuffix(rel.URL, "/FarGrip.exe") }

// holdKeep membuka p untuk dibaca tanpa mengizinkan hapus: selama terbuka, berkas itu tidak bisa dihapus atau diganti namanya.
func holdKeep(p string) (release func(), err error) {
	h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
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
	setVar(t, &swapHold, time.Second)
	const (
		held   = "sedang dipakai program lain"
		noNew  = "exe baru tidak bisa dipasang: " + held
		noOld  = "exe lama tidak bisa diganti: " + held
		tmp    = "FarGrip.update.tmp"
		target = "FarGrip.exe"
	)
	alone := func(p string) (func(), error) {
		h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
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
			release := mustHold(t, filepath.Join(dir, c.file), c.hold)
			kept, err := putExe(exe, fresh, new(atomic.Bool))
			release()
			defer windows.CloseHandle(kept)
			if c.err != "" {
				if left := strings.Join(namesIn(t, dir), " "); err == nil || err.Error() != c.err || readText(t, exe) != "lama" || left != c.left {
					t.Errorf("%v; exe-nya berisi %q; isi folder %s", err, readText(t, exe), left)
				}
				return
			}
			if err != nil || readText(t, exe) != "baru" {
				t.Fatalf("%v; exe-nya berisi %q", err, readText(t, exe))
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
	setVar(t, &swapHold, 20*time.Second) // di mesin yang sangat sibuk pun belum lewat saat berkasnya dilepas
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
			time.AfterFunc(500*time.Millisecond, mustHold(t, filepath.Join(dir, c.file), c.hold))
			if err := c.do(exe, fresh); err != nil || readText(t, exe) != c.want {
				t.Errorf("%v; exe-nya berisi %q; isi folder %q", err, readText(t, exe), namesIn(t, dir))
			}
		})
	}
}

// Program yang mengincar setiap nama sementara juga tidak bisa membuat exe-nya hilang: penukarannya berhasil, atau batal seluruhnya.
func TestUpdateHeldRace(t *testing.T) {
	setVar(t, &swapHold, 20*time.Millisecond)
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
		removeOldExes(dir)
	}
}

// Exe baru yang sudah ditahan selagi masih ditulisi tidak menghapus exe yang lama. Sisanya dihapus saat mulai berikutnya, dan tidak
// menghalangi pemasangan berikutnya: namanya selalu baru.
func TestUpdateHeldNew(t *testing.T) {
	setVar(t, &swapHold, time.Second)
	dir := t.TempDir()
	exe, _ := swapFiles(t, dir)
	removeOldExes(dir)
	var held string
	var release func()
	err := installExe(exe, func(f *os.File) error {
		f.WriteString("baru")
		held = f.Name()
		release = sync.OnceFunc(mustHold(t, held, holdKeep))
		return nil
	})
	defer release()
	if want := "exe baru tidak bisa dipasang: " + errHeld.Error(); err == nil || !strings.HasPrefix(err.Error(), want) || readText(t, exe) != "lama" || !exists(held) {
		t.Errorf("%v, harusnya %q; exe-nya berisi %q; isi folder %q", err, want, readText(t, exe), namesIn(t, dir))
	}
	next := ""
	if err := installExe(exe, func(f *os.File) error { next = f.Name(); return errors.New("batal") }); err == nil || err.Error() != "batal" || next == held {
		t.Errorf("pemasangan berikutnya memakai %s, dan hasilnya %v", next, err)
	}
	eventually(t, "berkas yang batal dipasang tidak dihapus", func() bool { return !exists(next) })
	release()
	if removeOldExes(dir); exists(held) || readText(t, exe) != "lama" {
		t.Errorf("sesudah dilepas dan mulai lagi: isi folder %q", namesIn(t, dir))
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
		if err != nil || readText(t, exe) != body {
			t.Fatalf("memasang %q: %v; exe-nya berisi %q; isi folder %q", body, err, readText(t, exe), namesIn(t, dir))
		}
		time.Sleep(50 * time.Millisecond) // nama exe lama diambil dari jam, yang di sebagian PC baru maju tiap 16 milidetik
	}
	if names := namesIn(t, dir); len(names) != 3 {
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
		h, err := openFolder(p, 0)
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
	names := namesIn(t, local)
	if err != nil || readText(t, exe) != "baru" || len(names) != 2 || !strings.HasPrefix(names[1], "FarGrip.old-") {
		t.Errorf("%v; exe-nya berisi %q; isi folder %q", err, readText(t, exe), names)
	}

	h, err := openAt(d, "FarGrip.exe", windows.DELETE, shareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	name := "fargrip-uji-" + randHex(8)
	err = renameHandle(h, 0, name, false)
	t.Logf("nama saja lewat jaringan: %v, tetap di foldernya = %v", err, exists(filepath.Join(local, name)))
	deleteHandle(h) // di mana pun ia sekarang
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
			setVar(t, &swapWait, 2*time.Second)
			dir := t.TempDir()
			exe, fresh := swapFiles(t, dir)
			again := filepath.Join(dir, "FarGrip.update-2.tmp")
			if err := os.WriteFile(again, []byte("diulang"), 0o755); err != nil {
				t.Fatal(err)
			}
			target := map[bool]string{true: fresh, false: exe}[c.fresh]
			release := holdOplock(t, target, c.shared)
			whileHeld(t, release, func() {
				if err := swapExe(exe, fresh); err == nil || !strings.Contains(err.Error(), errStuck.Error()) {
					t.Errorf("berkasnya terus ditahan, dan pemasangnya melapor %v", err)
				}
				if !exists(exe) {
					t.Error("exe-nya tidak ada di tempatnya selama pemegangnya ditunggu")
				}
				err := swapWithin(time.After(swapWait), func(taken *atomic.Bool) error {
					kept, err := putExe(exe, again, taken)
					windows.CloseHandle(kept)
					return err
				})
				if (err == nil) != c.fresh {
					t.Errorf("dicoba lagi selagi yang pertama masih menunggu: %v", err)
				}
			})
			release()
			eventually(t, "penukaran yang ditinggal tidak dibereskan", func() bool {
				return regexp.MustCompile(`old-\d+`).ReplaceAllString(strings.Join(namesIn(t, dir), " "), "old-N") == c.left
			})
			if got, want := readText(t, exe), map[bool]string{true: "diulang", false: "lama"}[c.fresh]; got != want {
				t.Errorf("exe-nya berisi %q, harusnya %q", got, want)
			}
			if !c.shared {
				return
			}
			// yang melepasnya sesudah diminta hanya ditunggu
			swapFiles(t, dir)
			letGo(holdOplock(t, target, true), 300*time.Millisecond)
			kept, err := putExe(exe, fresh, new(atomic.Bool))
			windows.CloseHandle(kept)
			if err != nil || readText(t, exe) != "baru" {
				t.Errorf("dilepas begitu diminta: %v; exe-nya berisi %q", err, readText(t, exe))
			}
		})
	}
}

// Yang sudah diketahui menggagalkan pemasangan tidak menunggu berkas unduhannya, yang ikut ditahan, sampai terhapus.
func TestUpdateOplockBoth(t *testing.T) {
	setVar(t, &swapHold, time.Second)
	exe, fresh := swapFiles(t, t.TempDir())
	defer mustHold(t, exe, holdKeep)()
	release := holdOplock(t, fresh, true)
	whileHeld(t, release, func() {
		kept, err := putExe(exe, fresh, new(atomic.Bool))
		windows.CloseHandle(kept)
		if want := "exe lama tidak bisa diganti: " + errHeld.Error(); err == nil || err.Error() != want {
			t.Errorf("%v, harusnya %q", err, want)
		}
	})
	release()
	eventually(t, "berkas unduhannya tertinggal", func() bool { return !exists(fresh) })
}

// Exe lepas dari ujung ke ujung: diunduh, ditukar, dicatat, lalu versinya diperiksa tiap kali exe itu dibuka. Dikerjakan
// salinan exe tes ini, karena yang ditukar adalah exe proses itu sendiri.
func TestUpdatePortable(t *testing.T) {
	dir, exe := testCopy(t, "FarGrip.exe")
	fresh := filepath.Join(dir, "rilis.exe")
	b, err := os.ReadFile(exe)
	if err == nil {
		err = os.WriteFile(fresh, append(b, "rilis baru"...), 0o755) // isi yang beda; exe-nya tetap bisa dijalankan
	}
	if err != nil {
		t.Fatal(err)
	}
	rel := serveRelease(t, fresh)
	data := filepath.Join(dir, "data")
	note := filepath.Join(data, appName, "update.json")
	// gagal dipasang, mis. oleh update otomatis: tanpa mengunduhnya dulu, dan cek ke hub yang berhasil sesudah itu tidak menghapus
	// kabarnya
	if s := updateProcess(t, exe, data, "pasang, exe-nya ditahan", "1.4.0", rel); !strings.Contains(s.Failed, "exe lama tidak bisa diganti: "+errHeld.Error()) ||
		s.Error != s.Failed || s.Latest != "1.5.0" || s.Progress != 0 || s.Ready || s.Busy || fileExists(note) {
		t.Errorf("exe-nya ditahan program lain: %+v, catatan %v", s, fileExists(note))
	}
	if s := updateProcess(t, exe, data, "pasang", "1.4.0", rel); s.Error+s.Failed != "" || !s.Ready || fileSHA256(exe) != rel.SHA256 {
		t.Fatalf("memasang: %+v", s)
	}
	if !fileExists(note) {
		t.Fatal("versi yang diharapkan tidak dicatat, jadi update yang gagal tidak akan ketahuan")
	}
	for i := 0; i < 2; i++ { // rilisnya ternyata berisi versi lama: gagal, tiap kali aplikasinya dibuka
		if s := updateProcess(t, exe, data, "buka", "1.4.0", rel); !strings.Contains(s.Failed, "1.5.0") || !strings.Contains(s.Failed, "1.4.0") || s.Error != s.Failed {
			t.Errorf("versinya tidak berubah, tapi dasbor berkata %q dan panel Update %q", s.Failed, s.Error)
		}
	}
	if s := updateProcess(t, exe, data, "buka", "1.5.0", rel); s.Error+s.Failed != "" || fileExists(note) {
		t.Errorf("update berhasil: %q, catatan masih ada: %v", s.Error, fileExists(note))
	}
}

// Folder yang tidak bisa ditulisi tetap dijelaskan dengan sarannya: mencoba exe lamanya dulu tidak menggantikan pesan itu.
func TestUpdateNoFolder(t *testing.T) {
	err := installExe(filepath.Join(t.TempDir(), "tidak ada", "FarGrip.exe"), func(*os.File) error { return errors.New("diunduh") })
	if err == nil || !strings.Contains(err.Error(), "Unduh versi baru secara manual") {
		t.Errorf("%v", err)
	}
}

// Oplock pada exe aplikasi yang sedang jalan menggagalkan updatenya, tapi tidak menahan kabarnya. Membuka exe itu untuk diganti
// menunggu pemegangnya (openSwap), dan memeriksa hasil pemasangan juga membacanya.
func TestUpdateHeldSelf(t *testing.T) {
	dir, exe := testCopy(t, "FarGrip.exe")
	fresh := filepath.Join(dir, "rilis.exe")
	copyTo(t, exe, fresh)
	s := updateProcess(t, exe, filepath.Join(dir, "data"), "pasang, exe-nya ditahan oplock", "1.4.0", serveRelease(t, fresh))
	if !strings.Contains(s.Failed, errStuck.Error()) || s.Progress != 0 || s.Busy {
		t.Errorf("%+v", s)
	}
	t.Log(s.Failed) // menunjukkan siapa yang berhenti menunggu: openNow, atau swapWithin
}

// Agen SYSTEM menolak rilis yang tanda tangannya salah, yang tidak lebih baru, dan yang isinya bukan yang ditandatangani, dan exe-nya
// tidak berubah. Hanya ketiga pemeriksaan itu yang mencegah exe sembarang dipasang sebagai SYSTEM.
func TestUpdateRefused(t *testing.T) {
	root, self := testCopy(t, "salinan.exe")
	t.Setenv("ProgramFiles", root)
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, fresh := filepath.Join(installDir(), "FarGrip.exe"), filepath.Join(root, "rilis.exe")
	copyTo(t, self, exe)
	if err := os.WriteFile(fresh, []byte("bukan program"), 0o644); err != nil {
		t.Fatal(err)
	}
	good, was := serveRelease(t, fresh), fileSHA256(exe)
	forged := *good
	forged.Sig = strings.Repeat("1", len(good.Sig))
	refused := func(what, running string, rel *releaseInfo, want string) {
		t.Helper()
		s := updateProcess(t, exe, filepath.Join(root, "data"), "agen yang menolak", running, rel)
		if s.OK || !strings.Contains(s.Error, want) || fileSHA256(exe) != was {
			t.Errorf("%s: agen menjawab %+v, exe-nya berubah = %v", what, s, fileSHA256(exe) != was)
			copyTo(t, self, exe)
		}
	}
	refused("tanda tangan salah", "1.4.0", &forged, "tanda tangan")
	refused("tidak lebih baru", good.Version, good, "tidak lebih baru")
	if err := os.WriteFile(fresh, []byte("diganti di tempat unduhan"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("isinya bukan yang ditandatangani", "1.4.0", good, "hash berkas update tidak cocok")
}

// Salinan terpasang (Program Files) diperbarui agennya. Agen tidak menjawab berhasil bila layanannya tidak bisa dimulai
// ulang, dan aplikasi yang sudah versi baru tetap mencatat updatenya sampai layanannya menerima exe ini.
func TestUpdateInstalledCopy(t *testing.T) {
	root, self := testCopy(t, "salinan.exe")
	t.Setenv("ProgramFiles", root)
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(installDir(), "FarGrip.exe")
	fresh := filepath.Join(root, "rilis.exe")
	if err := os.WriteFile(fresh, []byte("bukan program"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := serveRelease(t, fresh)
	data := filepath.Join(root, "data")
	updateProcess(t, self, data, "layanan dari exe lepas", "1.4.0", rel, "BD_UJI_TUJUAN="+exe)
	if s := updateProcess(t, exe, data, "agen", "1.4.0", rel); s.OK || !strings.Contains(s.Error, "layanannya tidak bisa dimulai ulang") || fileSHA256(exe) != rel.SHA256 {
		t.Errorf("exe baru terpasang tapi tidak bisa dijalankan, dan agen menjawab %+v", s)
	}

	eventually(t, "exe yang bukan program tidak bisa dihapus", func() bool { return os.Remove(exe) == nil }) // diulang: lihat mustHold
	copyTo(t, self, exe)
	note := filepath.Join(data, appName, "update.json")
	if err := new(updateOutcome).installed(&releaseInfo{Version: "1.5.0", SHA256: fileSHA256(exe)}, sumOf(exe), exe, note, nil); err != nil {
		t.Fatal(err)
	}
	if s := updateProcess(t, exe, data, "buka sebentar", "1.5.0", rel, "BD_UJI_LAYANAN=EventLog"); s.Error != "" || !fileExists(note) {
		t.Errorf("layanannya belum menerima aplikasi ini: %q, catatan masih ada: %v", s.Error, fileExists(note))
	}
	for _, what := range []string{"buka", "buka, sudah ditandai"} {
		if err := new(updateOutcome).installed(&releaseInfo{Version: "1.5.0", SHA256: fileSHA256(exe)}, sumOf(exe), exe, note, nil); err != nil {
			t.Fatal(err)
		}
		if s := updateProcess(t, exe, data, what, "1.5.0", rel, "BD_UJI_LAYANAN=fargrip-uji-tidak-ada"); s.Error != "" || fileExists(note) {
			t.Errorf("%s: layanannya sudah dihapus: %q, catatan masih ada: %v", what, s.Error, fileExists(note))
		}
	}
}

// TestUpdateProcess = proses milik updateProcess. "layanan dari exe lepas" memasang exe ini sebagai exe layanan di BD_UJI_TUJUAN.
// "pasang" memasang rilis lewat jalur tombol Update, selagi program lain sebentar memegang exe ini ("exe-nya ditahan" = terus
// memegangnya); "agen" memasangnya sebagai agen layanan; "buka" mulai seperti aplikasi biasa dan menunggu hasil update terakhir
// diperiksa, "buka sebentar" paling lama sedetik. "buka, sudah ditandai" = layanannya sudah sempat dinyatakan belum ikut versi baru.
func TestUpdateProcess(t *testing.T) {
	what := os.Getenv("BD_UJI_UPDATE")
	if what == "" {
		t.Skip("dijalankan TestUpdatePortable, TestUpdateHeldSelf, TestUpdateInstalledCopy, dan TestUpdateRefused")
	}
	version, releasePubKey, svcName = os.Getenv("BD_UJI_VERSI"), os.Getenv("BD_UJI_KUNCI"), os.Getenv("BD_UJI_LAYANAN")
	agentPipePath = testPipePrefix + randHex(8)
	os.Setenv("ProgramFiles", filepath.Dir(exeDir())) // exe di folder bernama FarGrip = salinan terpasang
	rel, err := parseRelease(os.Getenv("BD_UJI_RILIS"))
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{cfg: &Config{Hub: hubOf(rel)}}
	exe := filepath.Join(exeDir(), "FarGrip.exe")
	guarded := func() { // sampai proses ini berakhir: yang akan menjaganya, layanan atau aplikasi yang dimulai lagi, belum jalan
		if release, err := holdAlone(exe); err == nil {
			release()
			t.Error("exe yang baru dipasang bisa ditahan program lain")
		}
	}
	switch what {
	case "layanan dari exe lepas":
		self, _ := os.Executable()
		exe = os.Getenv("BD_UJI_TUJUAN")
		if err := copyFile(self, exe); err != nil {
			t.Error(err)
		}
		guarded()
	case "agen", "agen yang menolak":
		f, err := os.Create(filepath.Join(t.TempDir(), "jawaban"))
		if err != nil {
			t.Fatal(err)
		}
		agentUpdate(f, agentHello{Release: rel})
		f.Close()
		if what == "agen" { // yang ditolak: exe-nya tidak diganti, jadi tidak dijaga proses ini
			guarded()
		}
		lines := strings.Split(strings.TrimSpace(readText(t, f.Name())), "\n")
		fmt.Printf("HASIL %s\n", lines[len(lines)-1])
		return
	case "pasang, exe-nya ditahan":
		swapHold = time.Second
		upd.latest = rel
		release := mustHold(t, exe, holdKeep)
		h.installUpdate()
		release()
		h.refreshUpdate()
	case "pasang, exe-nya ditahan oplock":
		swapWait = 2 * time.Second
		upd.latest = rel
		release := holdOplock(t, exe, false)
		whileHeld(t, release, func() { h.installUpdate() })
		release()
	case "pasang":
		checkServiceExe() // seperti saat aplikasi mulai: belum ada layanannya
		upd.latest = rel
		time.AfterFunc(500*time.Millisecond, mustHold(t, exe, holdKeep)) // mis. antivirus yang memeriksa exe yang baru dijalankan
		h.installUpdate()
		guarded()
		// Layanan yang dipasang sesudah itu memakai exe yang baru, sedangkan proses ini masih versi yang lama.
		os.Setenv("ProgramFiles", exeDir())
		if err := os.MkdirAll(installDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		copyTo(t, exe, filepath.Join(installDir(), "FarGrip.exe"))
		if checkServiceExe(); !serviceStale() {
			t.Error("layanan versi baru dianggap sama dengan aplikasi yang belum dimulai ulang")
		}
	case "buka, sudah ditandai":
		updOutcome.serviceLate(version)
		checkLastUpdate()
		for i := 0; i < 100 && fileExists(updateNotePath()); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	default:
		go h.autoUpdateLoop()
		for i := 0; i < map[string]int{"buka": 100, "buka sebentar": 10}[what] && h.updateState()["error"] == "" && fileExists(updateNotePath()); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	b, _ := json.Marshal(h.updateState())
	fmt.Printf("HASIL %s\n", b)
}

// Jawaban agen hanya berarti bagi aplikasi di sesi yang sedang tampil, dan layanan yang sudah dihapus tidak ditunggu.
// (Agen yang sungguh menjawab: TestAgentPipeSystem.)
func TestUpdateServiceAccepts(t *testing.T) {
	testPipe(t, testPipePrefix) // tidak ada agen di nama ini
	mine := mySession(t)
	for _, c := range []struct {
		name, svc  string
		console    uint32
		ok, counts bool
	}{
		{"layanannya sudah dihapus", "fargrip-uji-tidak-ada", mine, true, true},
		{"sesi ini tidak sedang tampil", "EventLog", mine + 1, false, false},
		{"agennya tidak menjawab", "EventLog", mine, false, true},
	} {
		setVar(t, &svcName, c.svc)
		setVar(t, &consoleSession, func() uint32 { return c.console })
		if ok, counts := serviceAccepts(); ok != c.ok || counts != c.counts {
			t.Errorf("%s: diterima=%v, berarti=%v", c.name, ok, counts)
		}
	}
}

// Update otomatis tidak mengulang versi yang sudah dipasang tapi tidak jalan; versi yang lebih baru tetap dicoba.
func TestUpdateAutoSkipsFailed(t *testing.T) {
	setVar(t, &version, "1.4.0")
	for _, c := range []struct {
		latest, failed string
		want           bool
	}{
		{"1.5.0", "", true},
		{"1.5.0", "1.5.0", false},
		{"1.6.0", "1.5.0", true},
		{"1.4.0", "", false},
	} {
		setVar(t, &upd.latest, &releaseInfo{Version: c.latest})
		setVar(t, &updOutcome.skip, c.failed)
		if got := upd.wanted(); got != c.want {
			t.Errorf("rilis %s, gagal %q: %v", c.latest, c.failed, got)
		}
	}
}
