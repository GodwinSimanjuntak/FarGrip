package main

// Pindah dari BebasDesk, nama FarGrip sampai Desember 2026. Aturannya di sini, tanpa Win32, supaya tiap urutan gagalnya dites di
// Linux; tindakannya di Windows ada di pindah_windows.go.
//
//   - Data pengguna Windows (%APPDATA% dan %LOCALAPPDATA%) dipindah aplikasinya sendiri saat pertama dibuka pengguna itu, sebelum
//     ada yang membaca atau menulisnya (moveUser). Folder yang belum bisa dipindah dipakai di tempat lamanya, dan dicoba lagi
//     saat dibuka berikutnya. ID baru tidak pernah dibuat karena pemindahannya gagal.
//   - Pemasangan lama (layanan, Program Files, ProgramData, registry) dipindah installer lewat "service install", dan yang
//     terputus di tengah diselesaikan layanan yang baru saat mulai (oldPart). Yang lama dihapus hanya sesudah salinannya ada.
//   - Update dari dalam aplikasi hanya menukar exe: FarGrip lalu jalan sebagai BebasDesk.exe dari folder dan layanan lamanya,
//     sampai installernya dijalankan (placeName).
//   - Hub dan penjaga di Linux memakai berkas lama selama yang baru belum ada (oldFile, oldDir).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const oldAppName = "BebasDesk"

// dirName = nama folder data di sistem goos: di Linux huruf kecil, seperti kebiasaannya di sana. Di Windows dan macOS
// (Application Support) sama dengan nama aplikasinya.
func dirName(goos string) string {
	if goos == "linux" {
		return strings.ToLower(appName)
	}
	return appName
}

// Nama folder data pengguna ini: %APPDATA% (roamDir) dan %LOCALAPPDATA% (localDir). Berisi nama lama hanya bila foldernya belum
// bisa dipindah; ditentukan sekali, sebelum yang lain jalan (moveUserData di pindah_windows.go).
var roamDir, localDir = dirName(runtime.GOOS), dirName(runtime.GOOS)

// ---------------- data pengguna ----------------

// mover memindahkan folder. Var di dalamnya diganti tes untuk menirukan kegagalan.
type mover struct {
	rename func(from, to string) error
	again  func() bool // ganti nama yang gagal: tunggu sebentar lalu coba lagi (true), atau menyerah
}

func (m mover) move(from, to string) error {
	for {
		err := m.rename(from, to)
		if err == nil || errors.Is(err, fs.ErrNotExist) || !m.again() {
			return err
		}
	}
}

// Berkas identitas PC di folder %APPDATA%, dan folder WebView2 di %LOCALAPPDATA%, yang berisi daftar PC dan password tersimpan.
// Dipindah lebih dulu, menurut urutannya, dan semuanya atau tidak sama sekali. Cadangan sebelum config.json: BebasDesk yang dibuka
// lagi memulihkan ID yang sama dari cadangan yang tertinggal.
var (
	roamFirst  = []string{configBackup, "config.json"}
	localFirst = []string{"webview"}
)

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, fs.ErrNotExist) // yang tidak terbaca ada
}

// folder memindahkan folder from ke to. true = to yang dipakai; false = pakai from. Folder yang belum ada di tujuannya dipindah
// sekaligus. Bila tujuannya sudah ada (mis. pemindahan yang terputus), isinya dipindah satu per satu, tanpa menimpa apa pun.
func (m mover) folder(from, to string, first []string) (moved bool, err error) {
	if !pathExists(from) {
		return true, nil
	}
	if !pathExists(to) {
		if err = m.move(from, to); err == nil || errors.Is(err, fs.ErrNotExist) {
			return true, nil // tidak ada lagi: proses lain baru saja memindahkannya
		}
		if !pathExists(to) {
			return false, err
		}
	}
	list, err := os.ReadDir(from)
	if err != nil {
		return slices.ContainsFunc(first, func(n string) bool { return pathExists(filepath.Join(to, n)) }), err
	}
	names := []string{}
	for _, n := range first {
		if pathExists(filepath.Join(from, n)) {
			names = append(names, n)
		}
	}
	for _, e := range list {
		if !slices.Contains(first, e.Name()) {
			names = append(names, e.Name())
		}
	}
	// Selama yang terakhir di first belum ada di to, isi from-lah yang berlaku: yang di depannya boleh menimpa sisa percobaan lalu.
	settled := pathExists(filepath.Join(to, first[len(first)-1]))
	var done []string
	for _, n := range names {
		must := !settled && slices.Contains(first, n)
		if !must && pathExists(filepath.Join(to, n)) {
			continue
		}
		e := m.move(filepath.Join(from, n), filepath.Join(to, n))
		if e != nil && !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
			if must {
				for _, d := range done {
					m.rename(filepath.Join(to, d), filepath.Join(from, d)) // from yang dipakai, jadi utuh lagi
				}
				return false, err
			}
		} else if must && e == nil {
			done = append(done, n)
		}
	}
	os.Remove(from) // hanya bila sudah kosong
	return true, err
}

// identityIn = ID PC di folder %APPDATA% p, dari config.json atau cadangannya. found = berkasnya ada; "" = tidak terbaca atau
// rusak.
func identityIn(p string) (id string, found bool) {
	for _, n := range []string{"config.json", configBackup} {
		b, err := os.ReadFile(filepath.Join(p, n))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		found = true
		var c struct{ ID string }
		if err == nil && json.Unmarshal(b, &c) == nil && idRe.MatchString(c.ID) {
			return c.ID, true
		}
	}
	return "", found
}

// foreign: folder from dan to berisi identitas yang berbeda, atau tidak bisa dibandingkan. Terjadi bila BebasDesk dibuka lagi
// sesudah datanya pindah: ia membuat identitas baru, dan identitas itu tidak boleh menggantikan atau tercampur dengan milik FarGrip.
func foreign(from, to string) bool {
	a, hasA := identityIn(from)
	b, hasB := identityIn(to)
	return hasA && hasB && (a != b || a == "")
}

// userMove = pemindahan data satu pengguna. roam dan local = folder induknya.
type userMove struct {
	mover
	roam, local string
}

func (u userMove) pair(base string) (from, to string) {
	return filepath.Join(base, oldAppName), filepath.Join(base, dirName(runtime.GOOS))
}

// want = folder mana yang menunggu dipindah. Identitas lain di folder lama (foreign) tidak pernah diambil, tetapi folder WebView2 yang
// belum sempat pindah tetap diambil selama FarGrip belum punya: itu satu-satunya salinan daftar PC dan password tersimpan.
func (u userMove) want() (roam, local bool) {
	from, to := u.pair(u.roam)
	fromL, toL := u.pair(u.local)
	other := foreign(from, to)
	return pathExists(from) && !other, pathExists(fromL) && (!other || !pathExists(filepath.Join(toL, localFirst[0])))
}

func (u userMove) needed() bool {
	roam, local := u.want()
	return roam || local
}

// run memindahkan keduanya. Hasilnya nama folder yang harus dipakai, dan kabar untuk log.
func (u userMove) run() (roam, local string, notes []string) {
	roam, local = dirName(runtime.GOOS), dirName(runtime.GOOS)
	wantRoam, wantLocal := u.want()
	if from, to := u.pair(u.roam); foreign(from, to) {
		notes = append(notes, fmt.Sprintf("%s berisi identitas PC lain, jadi tidak dipakai", from))
	}
	one := func(want bool, base string, first []string, use *string) {
		if !want {
			return
		}
		from, to := u.pair(base)
		moved, err := u.folder(from, to, first)
		if moved && base == u.roam {
			err = errors.Join(err, u.retire(from))
		}
		switch {
		case !moved:
			*use = oldAppName
			notes = append(notes, fmt.Sprintf("%s belum bisa dipindah, jadi dipakai di sana dulu dan dicoba lagi saat dibuka berikutnya: %v", from, err))
		case err != nil:
			notes = append(notes, fmt.Sprintf("data BebasDesk pindah ke %s, kecuali: %v", to, err))
		case pathExists(from):
			notes = append(notes, fmt.Sprintf("data BebasDesk pindah ke %s; yang sudah ada di sana dibiarkan di %s", to, from))
		default:
			notes = append(notes, fmt.Sprintf("data BebasDesk pindah ke %s", to))
		}
	}
	one(wantRoam, u.roam, roamFirst, &roam)
	one(wantLocal, u.local, localFirst, &local)
	return roam, local, notes
}

// retire menyingkirkan identitas yang masih tertinggal di folder lama from, padahal FarGrip sudah punya yang sama: BebasDesk yang
// dibuka lagi akan jalan dengan ID itu di samping FarGrip. Isinya disimpan dengan nama lain.
func (u userMove) retire(from string) (err error) {
	for _, n := range roamFirst {
		if p := filepath.Join(from, n); pathExists(p) {
			err = errors.Join(err, u.move(p, p+".dipindah"))
		}
	}
	return err
}

// moveSystem = yang dibutuhkan takeOver dari Windows.
type moveSystem interface {
	// oldRuns: BebasDesk pengguna ini jalan, dengan atau tanpa jendela. Begitu jawabannya false, aplikasinya juga tidak bisa dibuka
	// lagi selama proses ini hidup.
	oldRuns() bool
	tell()              // kabar bahwa FarGrip menunggu BebasDesk ditutup
	pause()             // jeda sebelum oldRuns ditanya lagi
	retry() func() bool // mover.again untuk satu kali pemindahan
	held(kind string) bool
	hold(kind string) // penanda folder lama kind, dipegang sampai proses ini berakhir
	autostart()       // jalan otomatis BebasDesk diganti FarGrip; boleh berkali-kali
}

// Dua folder data, masing-masing dengan penandanya sendiri.
const (
	kindRoam  = "Roaming"
	kindLocal = "Local"
)

var errOldRuns = errors.New("BebasDesk dibuka lagi")

// takeOver menentukan folder yang dipakai proses FarGrip ini, dan memindahkan yang masih di tempat lama. Pemanggilnya memastikan
// hanya satu proses yang sedang di sini.
//
//   - Folder lama yang dipakai FarGrip lain yang masih jalan ditandai prosesnya (held). Ia tidak dipindah di bawah proses itu, dan
//     dipakai di sini juga. Folder lama tanpa penanda tidak pernah dipakai begitu saja: bisa jadi isinya identitas baru buatan
//     BebasDesk yang dibuka sesudah pindah.
//   - Selama BebasDesk jalan tidak ada yang dipindah, dan FarGrip tidak mulai: sebelum pemindahan, di tengahnya, dan sesudahnya.
//     Kecuali identitasnya jelas lain, dan tidak ada lagi yang perlu diambil.
func (u userMove) takeOver(s moveSystem) (roam, local string, notes []string) {
	roam, local = dirName(runtime.GOOS), dirName(runtime.GOOS)
	uses := map[string]*string{kindRoam: &roam, kindLocal: &local}
	shared := false
	for kind, dir := range uses {
		if s.held(kind) {
			*dir, shared = oldAppName, true
		}
	}
	blocked := func() bool { return s.oldRuns() && (u.needed() || !foreign(u.pair(u.roam))) }
	rename := u.rename
	u.rename = func(from, to string) error {
		if s.oldRuns() {
			return errOldRuns
		}
		return rename(from, to)
	}
	for told := false; ; {
		for blocked() {
			if !told {
				told = true
				s.tell()
			}
			s.pause()
		}
		if shared || !u.needed() { // shared: juga proses ini menunggu BebasDesk dan memegang namanya (oldRuns), tetapi tidak memindahkan
			break
		}
		s.autostart() // sebelum pemindahan: bila listriknya padam di tengahnya, Windows membuka FarGrip, bukan BebasDesk
		again := s.retry()
		u.again = func() bool { return !s.oldRuns() && again() }
		var n []string
		roam, local, n = u.run()
		if notes = append(notes, n...); !blocked() {
			break
		}
	}
	s.autostart()
	for kind, dir := range uses {
		if *dir == oldAppName {
			s.hold(kind)
		}
	}
	return roam, local, notes
}

// oldStillOpen = kabar selama BebasDesk masih jalan. Keduanya memakai ID yang sama, jadi FarGrip menunggu.
func oldStillOpen() string {
	return lt("BebasDesk masih jalan di PC ini. FarGrip adalah nama barunya, dengan ID, password, dan akun yang sama, jadi keduanya tidak bisa jalan bersamaan.\n\n"+
		"Keluar dari BebasDesk lewat ikonnya di tray. Kalau ikonnya tidak ada, BebasDesk jalan tanpa jendela: akhiri BebasDesk.exe milik akun Windows-mu di Task Manager › Details. Sesudah itu FarGrip terbuka sendiri.",
		"BebasDesk is still running on this PC. FarGrip is its new name and uses the same ID, password and account, so they can't run at the same time.\n\n"+
			"Quit BebasDesk from its tray icon. If there's no icon, BebasDesk is running without a window: end the BebasDesk.exe that belongs to your Windows account in Task Manager › Details. FarGrip then opens by itself.")
}

// oldHostArgs: proses BebasDesk dengan argumen args memakai identitas PC ini, yaitu aplikasinya atau "host" milik pengguna.
func oldHostArgs(args []string) bool {
	return len(args) == 0 || strings.HasPrefix(args[0], "-") || args[0] == "host" && !slices.Contains(args, "-system")
}

// ---------------- pemasangan di Windows ----------------

// placeName menentukan pemasangan mana yang dilayani proses ini: nama folder di Program Files dan ProgramData, awalan nama
// layanannya, dan kunci registry-nya. self = folder exe ini, dir = folder Program Files untuk sebuah nama, has = layanannya
// terpasang. Selama hanya layanan lama yang ada, itulah yang dipakai: layanan kedua tidak pernah dipasang di sampingnya. remove =
// perintahnya "service uninstall": program di folder lama lalu hanya menghapus pemasangan lama, juga bila FarGrip sudah terpasang.
func placeName(self string, dir func(name string) string, has func(svc string) bool, remove bool) string {
	in := func(name string) bool { return strings.EqualFold(filepath.Clean(self), filepath.Clean(dir(name))) }
	switch {
	case remove && in(oldAppName):
		return oldAppName
	case in(appName) || has(svcOf(appName)):
		return appName
	case in(oldAppName) || has(svcOf(oldAppName)):
		return oldAppName
	}
	return appName
}

func svcOf(name string) string { return name + "Helper" }

// svcDispOf = nama layanan yang tampil di services.msc. Windows menolak dua layanan dengan nama tampilan yang sama.
func svcDispOf(name string) string { return name + " (layar kunci & UAC)" }

func fwRuleOf(name string) string { return name + " (jaringan lokal)" }

func uninstallKeyOf(name string) string {
	return `Software\Microsoft\Windows\CurrentVersion\Uninstall\` + name
}

// exeIn = exe aplikasi di folder pemasangan dir: namanya sama dengan folder itu.
func exeIn(dir string) string { return dir + `\` + dir[strings.LastIndexAny(dir, `\/`)+1:] + ".exe" }

// oldPart = satu bagian pemasangan lama. copy menyalin yang masih diperlukan ke tempat barunya, drop menghapus yang lama; keduanya
// boleh dijalankan berkali-kali, juga bila tidak ada lagi yang harus dikerjakan. undo menghapus salinan yang dibuat copy, bila
// pemasangan yang baru gagal. nil = tidak ada. must = tanpa salinannya pemasangan yang baru tidak boleh dilanjutkan.
type oldPart struct {
	what             string
	must             bool
	copy, drop, undo func() error
}

// oldOps = tindakan di pemasangan lama, diisi pindah_windows.go. Urutannya di parts, supaya dites di Linux.
type oldOps struct {
	stopService, dropService      func() error
	copyHost, undoHost            func() error // host.json: identitas dan pemilik akses tanpa pengawasan
	copySAS, dropSAS              func() error // nilai semula kebijakan Ctrl+Alt+Del
	copyData, undoData, dropData  func() error // nilai semula kartu jaringan, di folder log layanan
	linkVideo                     func() error
	dropFirewall, moveRun         func() error
	dropEntries, dropProgramFiles func() error
}

func (o oldOps) parts() []oldPart {
	return []oldPart{
		{what: "layanan", must: true, copy: o.stopService, drop: o.dropService},
		{what: "identitas untuk akses tanpa pengawasan", must: true, copy: o.copyHost, undo: o.undoHost},
		{what: "catatan kebijakan Ctrl+Alt+Del", must: true, copy: o.copySAS, drop: o.dropSAS},
		{what: "folder log dan nilai semula kartu jaringan", copy: o.copyData, drop: o.dropData, undo: o.undoData},
		{what: "komponen video", copy: o.linkVideo},
		{what: "aturan firewall", drop: o.dropFirewall},
		{what: "jalan otomatis", copy: o.moveRun},
		{what: "shortcut dan uninstaller", drop: o.dropEntries},
		{what: "folder program", drop: o.dropProgramFiles}, // terakhir (dropOld)
	}
}

// mergeWakeOld menyatukan catatan nilai semula kartu jaringan milik BebasDesk (old) dengan yang sudah dibuat FarGrip (now; kosong =
// belum ada). Milik BebasDesk dibuat lebih dulu, jadi di kartu yang sama nilainya yang semula; kartu dan setelan yang hanya ada di
// catatan FarGrip tetap ada.
func mergeWakeOld(now, old []byte) ([]byte, error) {
	var mine, his wakeOld
	if err := json.Unmarshal(old, &his); err != nil {
		return nil, err
	}
	if json.Unmarshal(now, &mine) != nil {
		return old, nil
	}
	if his.Cards == nil && len(mine.Cards) > 0 {
		his.Cards = map[string]wakeOldCard{}
	}
	for id, c := range mine.Cards {
		h, both := his.Cards[id]
		if !both {
			h = c
		}
		if h.Wake == "" {
			h.Wake = c.Wake
		}
		if h.Magic == nil {
			h.Magic = c.Magic
		}
		if h.Any == nil {
			h.Any = c.Any
		}
		his.Cards[id] = h
	}
	if his.Fast == nil {
		his.Fast = mine.Fast
	}
	his.At = max(his.At, mine.At)
	return json.Marshal(his)
}

// undoOld menghapus salinan dari pemasangan yang gagal. Yang lama jalan terus dan bisa berubah, jadi salinannya basi; dan bila
// BebasDesk lalu dihapus lebih dulu, salinan itu akan hidup lagi saat FarGrip dipasang.
func undoOld(parts []oldPart) {
	for _, p := range parts {
		if p.undo != nil {
			if err := p.undo(); err != nil {
				log.Printf("salinan %s dari pemasangan yang gagal belum terhapus: %v", p.what, err)
			}
		}
	}
}

// copyOld menyalin semua bagian. Galatnya hanya dari bagian yang wajib; yang lain dicatat, dan dicoba lagi oleh dropOld.
func copyOld(parts []oldPart) error {
	for _, p := range parts {
		if p.copy == nil {
			continue
		}
		if err := p.copy(); err != nil && p.must {
			return fmt.Errorf("%s dari BebasDesk tidak bisa dipindah: %w", p.what, err)
		} else if err != nil {
			log.Printf("%s dari BebasDesk belum bisa dipindah: %v", p.what, err)
		}
	}
	return nil
}

// installFrom menjalankan setup, yang mendaftarkan layanan yang baru, sesudah bagian yang diperlukan disalin dari pemasangan lama.
// Bila gagal, pemasangan lama dijalankan lagi (restart). parts nil = tidak ada pemasangan lama.
func installFrom(parts []oldPart, setup func() error, registered func() bool, restart func()) error {
	err := copyOld(parts)
	if err == nil {
		err = setup()
	}
	if err != nil && parts != nil {
		if !registered() {
			undoOld(parts)
		}
		restart()
	}
	return err
}

// dropOld menghapus pemasangan lama, sesudah yang baru terdaftar. Tiap bagian hanya dihapus bila salinannya ada (copy dijalankan
// lagi: yang sudah ada tidak ditimpa), dan bagian terakhir, folder programnya, hanya bila semua yang lain beres: selama folder itu
// ada, layanan yang baru melanjutkannya setiap kali mulai.
func dropOld(parts []oldPart) error {
	var errs []error
	for i, p := range parts {
		if p.copy != nil {
			if err := p.copy(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p.what, err))
				continue
			}
		}
		if p.drop == nil || i == len(parts)-1 && len(errs) > 0 {
			continue
		}
		if err := p.drop(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.what, err))
		}
	}
	return errors.Join(errs...)
}

// runValue = isi baru nilai Run lama v; ok = nilai itu menjalankan exe di folder pemasangan lama dir. Perintah exe lepas dibiarkan:
// itu milik aplikasi pengguna itu sendiri, yang menggantinya saat dibuka.
func runValue(v, dir, exe string) (now string, ok bool) {
	p := strings.TrimPrefix(strings.TrimSpace(v), `"`)
	if len(p) <= len(dir) || !strings.EqualFold(p[:len(dir)], dir) || p[len(dir)] != '\\' {
		return "", false
	}
	return autostartCmd(exe), true
}

// autostartCmd = perintah jalan otomatis exe, seperti yang ditulis Pengaturan dan installer.
func autostartCmd(exe string) string { return `"` + exe + `" -minimized` }

// ---------------- berkas hub dan penjaga ----------------

// oldFile = berkas atau folder name di dir, atau old bila hanya itu yang ada: hub lama tetap memakai datanya.
func oldFile(dir, name, old string) string {
	if p := filepath.Join(dir, old); pathExists(p) && !pathExists(filepath.Join(dir, name)) {
		return p
	}
	return filepath.Join(dir, name)
}

// hubDataFile = berkas akun hub untuk -data. Hub yang datanya sudah ada tidak boleh mulai kosong: PC yang tersambung akan langsung
// keluar dari akunnya. Jadi berkas dengan nama lama di folder yang sama tetap dipakai selama yang baru belum ada, juga bila -data
// menyebut nama baru lebih dulu daripada berkasnya diganti nama.
func hubDataFile(data string) string {
	const name = "fargrip-accounts.json"
	if filepath.Base(data) != name {
		return data
	}
	return oldFile(filepath.Dir(data), name, "bebasdesk-accounts.json")
}

// oldDir = berkas name di folder data aplikasi di bawah dir, atau di folder lamanya bila hanya di sana berkas itu ada.
func oldDir(dir, name string) string {
	return oldFile(dir, filepath.Join(dirName(runtime.GOOS), name), filepath.Join(oldAppName, name))
}

// moveWait = sampai kapan folder yang sedang dipakai program lain dicoba lagi: proses WebView2 milik BebasDesk yang baru ditutup
// masih memegang foldernya beberapa detik.
const moveWait = 10 * time.Second
