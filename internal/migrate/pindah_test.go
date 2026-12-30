package migrate

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/testkit"
)

const otherID = "987654321"

// listing = isi semua berkas di bawah root.
func listing(root string) map[string]string {
	out := map[string]string{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			n, _ := filepath.Rel(root, p)
			out[filepath.ToSlash(n)] = string(b)
		}
		return nil
	})
	return out
}

func idJSON(id string) string { return fmt.Sprintf(`{"id":%q,"password":"rahasia1"}`, id) }

func oldRoam(id string) map[string]string {
	return map[string]string{"config.json": idJSON(id), "config-cadangan.json": idJSON(id), "privacy-stop": "1"}
}

var oldLocal = map[string]string{"webview/EBWebView/Default/Local Storage/x": "daftar PC", "theme": "dark", "lang": "en", "wake.json": "{}", "ffmpeg/ffmpeg.exe": "ff"}

func newUserMove(t *testing.T) userMove {
	base := t.TempDir()
	return userMove{mover{rename: os.Rename, again: func() bool { return false }}, filepath.Join(base, "Roaming"), filepath.Join(base, "Local")}
}

func TestMoveUserData(t *testing.T) {
	name := common.DirName(runtime.GOOS)
	u := newUserMove(t)
	os.MkdirAll(u.roam, 0o755)
	os.MkdirAll(u.local, 0o755)
	if u.needed() {
		t.Fatal("PC baru: tidak ada yang dipindah")
	}
	if r, l, notes := u.run(); r != name || l != name || len(notes) != 0 {
		t.Fatalf("PC baru: %s %s %v", r, l, notes)
	}
	from, to := u.pair(u.roam)
	fromL, toL := u.pair(u.local)
	testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
	testkit.Tree(t, fromL, oldLocal)
	if !u.needed() {
		t.Fatal("data lama tidak terlihat")
	}
	if r, l, notes := u.run(); r != name || l != name || len(notes) != 2 || common.PathExists(from) || common.PathExists(fromL) ||
		!maps.Equal(listing(to), oldRoam(testkit.HostIDForTest)) || !maps.Equal(listing(toL), oldLocal) || u.needed() {
		t.Fatalf("dipindah: %s %s %q", r, l, notes)
	}

	// BebasDesk dibuka lagi sesudahnya dan membuat ID baru: milik FarGrip tidak disentuh, dan tidak tercampur
	testkit.Tree(t, from, oldRoam(otherID))
	testkit.Tree(t, fromL, map[string]string{"webview/x": "kosong", "baru": "x"})
	if u.needed() {
		t.Error("identitas lain dianggap menunggu dipindah")
	}
	if r, l, _ := u.run(); r != name || l != name || !maps.Equal(listing(to), oldRoam(testkit.HostIDForTest)) || !maps.Equal(listing(toL), oldLocal) ||
		len(listing(from)) != 3 || len(listing(fromL)) != 2 {
		t.Errorf("identitas lain: %s %s", r, l)
	}
}

// Folder yang tujuannya sudah ada tanpa identitas (mis. log dari proses lain) tetap mendapat semua isi yang lama.
func TestMoveUserMerges(t *testing.T) {
	u := newUserMove(t)
	from, to := u.pair(u.roam)
	fromL, toL := u.pair(u.local)
	testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
	testkit.Tree(t, fromL, oldLocal)
	testkit.Tree(t, to, map[string]string{"config.lock": ""})
	testkit.Tree(t, toL, map[string]string{"service.log": "baru", "theme": "light"})
	r, l, notes := u.run()
	if r != common.DirName(runtime.GOOS) || l != r || common.PathExists(from) {
		t.Fatalf("%s %s %q", r, l, notes)
	}
	got := listing(toL)
	if got["theme"] != "light" || got["webview/EBWebView/Default/Local Storage/x"] != "daftar PC" || got["service.log"] != "baru" || listing(fromL)["theme"] != "dark" {
		t.Errorf("isi yang sudah ada tertimpa, atau yang lama hilang: %v", got)
	}
	if id, _ := identityIn(to); id != testkit.HostIDForTest {
		t.Errorf("identitasnya %q", id)
	}
}

// Putus di tiap langkah, lalu dibuka lagi: identitasnya selalu ada di folder yang dipakai, tidak ada berkas yang hilang, dan
// akhirnya semuanya pindah. Juga bila sebuah berkas terus ditahan program lain.
func TestMoveUserEveryFailure(t *testing.T) {
	all := map[string]string{}
	maps.Copy(all, oldRoam(testkit.HostIDForTest))
	maps.Copy(all, oldLocal)
	union := func(u userMove) map[string]string {
		out := map[string]string{}
		for _, b := range []string{u.roam, u.local} {
			from, to := u.pair(b)
			maps.Copy(out, listing(from))
			maps.Copy(out, listing(to))
		}
		return out
	}
	right := func(what string, u userMove, roam, local string) {
		t.Helper()
		if id, _ := identityIn(filepath.Join(u.roam, roam)); id != testkit.HostIDForTest {
			t.Errorf("%s: identitas di folder yang dipakai (%s): %q", what, roam, id)
		}
		if !common.PathExists(filepath.Join(u.local, local, "webview")) {
			t.Errorf("%s: daftar PC tidak ada di folder yang dipakai (%s)", what, local)
		}
		if got := union(u); !maps.Equal(got, all) {
			t.Errorf("%s: berkas berubah: %v", what, got)
		}
	}
	for _, merge := range []bool{false, true} { // folder barunya belum ada, atau sudah ada tanpa isi
		for stop := 0; stop < 10; stop++ {
			u := newUserMove(t)
			from, to := u.pair(u.roam)
			fromL, toL := u.pair(u.local)
			testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
			testkit.Tree(t, fromL, oldLocal)
			if merge {
				os.MkdirAll(to, 0o755)
				os.MkdirAll(toL, 0o755)
			}
			what := fmt.Sprintf("isi satu per satu %v, gagal sejak langkah %d", merge, stop)
			n := 0
			u.rename = func(a, b string) error {
				if n++; n > stop {
					return fs.ErrPermission
				}
				return os.Rename(a, b)
			}
			roam, local, _ := u.run()
			right(what, u, roam, local)
			u.rename = os.Rename
			roam, local, _ = u.run()
			right(what+", dibuka lagi", u, roam, local)
			if roam != common.DirName(runtime.GOOS) || local != roam || common.PathExists(from) || common.PathExists(fromL) {
				t.Errorf("%s: tidak selesai: %s %s", what, roam, local)
			}
		}
	}

	// foldernya sendiri ditahan, isinya tidak
	for _, base := range []string{"Roaming", "Local"} {
		u := newUserMove(t)
		from, _ := u.pair(u.roam)
		fromL, _ := u.pair(u.local)
		testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
		testkit.Tree(t, fromL, oldLocal)
		u.rename = func(a, b string) error {
			if a == filepath.Join(u.roam, "..", base, common.OldAppName) {
				return fs.ErrPermission
			}
			return os.Rename(a, b)
		}
		roam, local, _ := u.run()
		right("folder "+base+" ditahan", u, roam, local)
		if (roam == common.OldAppName) != (base == "Roaming") || (local == common.OldAppName) != (base == "Local") {
			t.Errorf("folder %s ditahan: memakai %s, %s", base, roam, local)
		}
	}

	// satu berkas saja yang ditahan
	for held := range all {
		u := newUserMove(t)
		from, to := u.pair(u.roam)
		fromL, toL := u.pair(u.local)
		testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
		testkit.Tree(t, fromL, oldLocal)
		os.MkdirAll(to, 0o755)
		os.MkdirAll(toL, 0o755)
		held, _, _ = strings.Cut(held, "/")
		u.rename = func(a, b string) error {
			if filepath.Base(a) == held {
				return fs.ErrPermission
			}
			return os.Rename(a, b)
		}
		roam, local, _ := u.run()
		right("ditahan "+held, u, roam, local)
		if wantOld := held == "config.json" || held == config.ConfigBackup; (roam == common.OldAppName) != wantOld {
			t.Errorf("ditahan %s: memakai %s", held, roam)
		}
		if wantOld := held == "webview"; (local == common.OldAppName) != wantOld {
			t.Errorf("ditahan %s: memakai %s", held, local)
		}
	}
}

// Listrik padam sesudah berkas pertama pindah: cadangannya tidak tertinggal sendirian, karena BebasDesk memulihkan ID yang sama
// darinya sesudah config.json pindah.
func TestMoveBackupFirst(t *testing.T) {
	u := newUserMove(t)
	from, to := u.pair(u.roam)
	testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
	os.MkdirAll(to, 0o755)
	n := 0
	u.rename = func(a, b string) error {
		if a == from {
			return fs.ErrPermission
		}
		if n++; n > 1 {
			panic(errCut)
		}
		return os.Rename(a, b)
	}
	func() {
		defer func() { recover() }()
		u.run()
	}()
	if !common.PathExists(filepath.Join(from, "config.json")) || common.PathExists(filepath.Join(from, config.ConfigBackup)) {
		t.Errorf("yang tertinggal: %v", listing(from))
	}
	u.rename = os.Rename
	if r, _, notes := u.run(); r != common.DirName(runtime.GOOS) || !maps.Equal(listing(to), oldRoam(testkit.HostIDForTest)) || common.PathExists(from) {
		t.Errorf("sesudah menyala lagi: %s %q %v", r, notes, listing(to))
	}
}

// Folder yang ditahan sebentar dicoba lagi (proses WebView2 yang belum berakhir).
func TestMoveRetries(t *testing.T) {
	n, waits := 0, 0
	m := mover{rename: func(a, b string) error {
		if n++; n < 4 {
			return fs.ErrPermission
		}
		return nil
	}, again: func() bool { waits++; return waits < 10 }}
	if err := m.move("a", "b"); err != nil || waits != 3 {
		t.Errorf("%v sesudah %d kali menunggu", err, waits)
	}
}

func TestPlaceName(t *testing.T) {
	dir := func(name string) string { return `C:\Program Files\` + name }
	for _, c := range []struct {
		what, self, svcs, want string
	}{
		{"PC bersih, portable", `C:\Users\a\Downloads`, "", "FarGrip"},
		{"dari installer, layanan lama masih ada", `C:\Program Files\FarGrip`, "BebasDeskHelper", "FarGrip"},
		{"diperbarui dari dalam aplikasi", `c:\program files\bebasdesk`, "BebasDeskHelper", "BebasDesk"},
		{"diperbarui, tanpa layanan", `C:\Program Files\BebasDesk`, "", "BebasDesk"},
		{"portable di samping layanan lama", `C:\Users\a\Downloads`, "BebasDeskHelper", "BebasDesk"},
		{"pemindahan terputus, dua layanan", `C:\Users\a\Downloads`, "BebasDeskHelper FarGripHelper", "FarGrip"},
	} {
		if runtime.GOOS != "windows" { // filepath.Clean di Linux tidak mengenal garis miring terbalik, jadi path-nya dibiarkan
			c.self = strings.ReplaceAll(c.self, "/", `\`)
		}
		if got := common.PlaceName(c.self, dir, func(s string) bool { return slices.Contains(strings.Fields(c.svcs), s) }, false); got != c.want {
			t.Errorf("%s: %s, harusnya %s", c.what, got, c.want)
		}
	}
	// uninstaller lama yang tertinggal tidak boleh menghapus FarGrip
	both := func(string) bool { return true }
	if got := common.PlaceName(`C:\Program Files\BebasDesk`, dir, both, true); got != common.OldAppName {
		t.Errorf("service uninstall dari folder lama melayani %s", got)
	}
	if got := common.PlaceName(`C:\Program Files\FarGrip`, dir, both, true); got != common.AppName {
		t.Errorf("service uninstall dari folder baru melayani %s", got)
	}
	if common.SvcDispOf(common.AppName) == common.SvcDispOf(common.OldAppName) {
		t.Error("dua layanan dengan nama tampilan yang sama: Windows menolak yang kedua")
	}
	if common.ExeIn(dir("BebasDesk")) != `C:\Program Files\BebasDesk\BebasDesk.exe` || common.ExeIn(dir("FarGrip")) != `C:\Program Files\FarGrip\FarGrip.exe` {
		t.Error("nama exe di folder pemasangan")
	}
	if common.DirName("windows") != "FarGrip" || common.DirName("darwin") != "FarGrip" || common.DirName("linux") != "fargrip" {
		t.Error("nama folder data")
	}
}

func TestRunValue(t *testing.T) {
	const old, now = `C:\Program Files\BebasDesk`, `C:\Program Files\FarGrip\FarGrip.exe`
	for v, ok := range map[string]bool{
		`"C:\Program Files\BebasDesk\BebasDesk.exe" -minimized`: true,
		`C:\PROGRAM FILES\BEBASDESK\BebasDesk.exe`:              true,
		`"C:\Users\a\Downloads\BebasDesk.exe" -minimized`:       false,
		`"C:\Program Files\BebasDesk2\x.exe"`:                   false,
		old:                                                     false,
		"":                                                      false,
	} {
		got, is := runValue(v, old, now)
		if is != ok || ok && got != `"C:\Program Files\FarGrip\FarGrip.exe" -minimized` {
			t.Errorf("%s: %q %v", v, got, is)
		}
	}
	for args, want := range map[string]bool{"": true, "-minimized": true, "host": true, "host -hub https://x": true, "host -system": false,
		"server -listen :8780": false, "service run": false, "agent -session 1": false, "setup ffmpeg": false, "release sign": false} {
		if oldHostArgs(strings.Fields(args)) != want {
			t.Errorf("BebasDesk.exe %s memakai identitas PC ini: %v", args, !want)
		}
	}
}

// ---------------- pemasangan lama ----------------

var errCut = errors.New("listrik padam")

// movePC = PC dengan pemasangan lama dan/atau baru; tiap tindakan bisa menjadi yang terakhir sebelum listriknya padam (cut) atau gagal
// (fail).
type movePC struct {
	oldSvc, oldRuns, newSvc bool
	oldData, newData        map[string]string
	oldDir                  bool
	oldRest                 int // 1 = aturan firewall, 2 = shortcut dan uninstaller
	left, fail              int // tindakan sebelum terputus; tindakan ke berapa yang gagal (0 = tidak ada)
	n                       int
	stuck                   string // data yang salinannya selalu gagal
}

func (p *movePC) act(f func()) error {
	if p.left == 0 {
		panic(errCut)
	}
	p.left--
	if p.n++; p.n == p.fail {
		return errors.New("ditahan")
	}
	f()
	return nil
}

func (p *movePC) parts() []oldPart {
	if !p.oldSvc && !p.oldDir {
		return nil
	}
	copied := map[string]bool{}
	cp := func(name string) func() error {
		return func() error {
			if p.stuck == name {
				return errors.New("ditahan")
			}
			return p.act(func() {
				if v, ok := p.oldData[name]; ok && (p.newData[name] == "" || !p.newSvc) {
					p.newData[name], copied[name] = v, true
				}
			})
		}
	}
	undo := func(name string) func() error {
		return func() error {
			if copied[name] {
				delete(p.newData, name)
			}
			return nil
		}
	}
	rm := func(name string) func() error {
		return func() error { return p.act(func() { delete(p.oldData, name) }) }
	}
	do := func(f func()) func() error { return func() error { return p.act(f) } }
	return oldOps{
		stopService: do(func() { p.oldRuns = false }), dropService: do(func() { p.oldSvc = false }),
		copyHost: cp("host.json"), undoHost: undo("host.json"),
		copySAS: cp("sas"), dropSAS: rm("sas"),
		copyData: cp("wake"), undoData: undo("wake"), dropData: rm("wake"),
		linkVideo:    do(func() {}),
		dropFirewall: do(func() { p.oldRest &^= 1 }), moveRun: do(func() {}), dropEntries: do(func() { p.oldRest &^= 2 }),
		dropProgramFiles: do(func() { p.oldDir = false; delete(p.oldData, "host.json") }),
	}.parts()
}

// install = urutan "service install"; start = layanan yang baru mulai sesudah PC menyala lagi.
func (p *movePC) install() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errCut
		}
	}()
	parts := p.parts()
	err = InstallFrom(parts, func() error { return p.act(func() { p.newSvc = true }) },
		func() bool { return p.newSvc }, func() { p.oldRuns = p.oldSvc })
	if err == nil {
		dropOld(parts)
	}
	return err
}

func (p *movePC) start() {
	if parts := p.parts(); p.newSvc && parts != nil {
		dropOld(parts)
	}
}

// Pemasangan yang terputus atau gagal di tiap tindakan: selalu ada satu pemasangan yang datanya utuh, dan sesudah PC menyala lagi
// atau installernya diulang tersisa tepat satu layanan dengan semua datanya.
func TestOldInstallEveryFailure(t *testing.T) {
	data := map[string]string{"host.json": "id", "sas": "1", "wake": "kartu"}
	for _, kind := range []string{"terputus", "gagal"} {
		for at := 1; at < 35; at++ {
			p := &movePC{oldSvc: true, oldRuns: true, oldDir: true, oldRest: 3, oldData: maps.Clone(data), newData: map[string]string{}, left: 1000}
			what := fmt.Sprintf("%s di tindakan %d", kind, at)
			if kind == "terputus" {
				p.left = at - 1
			} else {
				p.fail = at
			}
			err := p.install()
			for name, v := range data {
				if p.oldData[name] != v && p.newData[name] != v {
					t.Errorf("%s: %s hilang", what, name)
				}
			}
			if p.newSvc && (p.newData["host.json"] == "" || p.newData["sas"] == "") {
				t.Errorf("%s: layanan yang baru terpasang tanpa datanya", what)
			}
			if !p.newSvc && !(p.oldSvc && p.oldDir) {
				t.Errorf("%s: tidak ada pemasangan yang utuh", what)
			}
			if kind == "gagal" && err != nil && !p.oldRuns {
				t.Errorf("%s: layanan lama tidak dijalankan lagi", what)
			}
			p.left, p.fail = 1000, 0
			p.start()
			if !p.newSvc {
				if err := p.install(); err != nil {
					t.Errorf("%s, diulang: %v", what, err)
				}
			}
			if p.oldSvc || p.oldDir || p.oldRest != 0 || len(p.oldData) != 0 || !p.newSvc || !maps.Equal(p.newData, data) {
				t.Errorf("%s: akhirnya %+v", what, p)
			}
		}
	}
}

// Data yang terus gagal disalin tidak dihapus dari tempat lamanya, dan pemindahannya dilanjutkan saat layanan mulai lagi.
func TestOldInstallKeepsOnlyCopy(t *testing.T) {
	for _, name := range []string{"host.json", "sas", "wake"} {
		data := map[string]string{"host.json": "id", "sas": "1", "wake": "kartu"}
		p := &movePC{oldSvc: true, oldRuns: true, oldDir: true, oldRest: 3, oldData: maps.Clone(data), newData: map[string]string{}, left: 1000, stuck: name}
		err := p.install()
		if p.oldData[name] == "" || !p.oldDir || (err == nil) != (name == "wake") || p.newSvc != (name == "wake") {
			t.Errorf("%s: %v, %+v", name, err, p)
		}
		p.stuck = ""
		if p.start(); !p.newSvc {
			p.install()
		}
		if p.oldDir || !maps.Equal(p.newData, data) {
			t.Errorf("%s, sesudah tidak ditahan: %+v", name, p)
		}
	}
}

// Daftar yang sebenarnya: apa yang wajib, dan urutannya. Folder program terakhir, karena selama folder itu ada pemindahannya
// dilanjutkan.
func TestOldInstallParts(t *testing.T) {
	var ran []string
	op := func(name string) func() error { return func() error { ran = append(ran, name); return nil } }
	parts := oldOps{
		stopService: op("hentikan"), dropService: op("hapus layanan"), copyHost: op("salin host"), undoHost: op("batal host"),
		copySAS: op("salin sas"), dropSAS: op("hapus sas"), copyData: op("salin data"), undoData: op("batal data"), dropData: op("hapus data"),
		linkVideo: op("video"), dropFirewall: op("firewall"), moveRun: op("run"), dropEntries: op("shortcut"), dropProgramFiles: op("folder"),
	}.parts()
	must := []string{}
	for _, p := range parts {
		if p.must {
			must = append(must, p.What)
		}
	}
	if want := []string{"layanan", "identitas untuk akses tanpa pengawasan", "catatan kebijakan Ctrl+Alt+Del"}; !slices.Equal(must, want) {
		t.Errorf("yang wajib: %q", must)
	}
	check := func(what, want string) {
		t.Helper()
		if got := strings.Join(ran, ", "); got != want {
			t.Errorf("%s: %s\nharusnya %s", what, got, want)
		}
		ran = nil
	}
	copyOld(parts)
	check("menyalin", "hentikan, salin host, salin sas, salin data, video, run")
	dropOld(parts)
	check("menghapus", "hentikan, hapus layanan, salin host, salin sas, hapus sas, salin data, hapus data, video, firewall, run, shortcut, folder")
	undoOld(parts)
	check("membatalkan", "batal host, batal data")
}

// Pemasangan gagal, BebasDesk jalan terus dan passwordnya berganti, lalu pemasangannya diulang: yang dipakai password yang baru.
// Juga bila yang pertama terputus, jadi salinannya masih ada.
func TestOldInstallRetryTakesNewest(t *testing.T) {
	for at := 1; at < 10; at++ {
		for _, cut := range []bool{false, true} {
			p := &movePC{oldSvc: true, oldRuns: true, oldDir: true, oldData: map[string]string{"host.json": "lama", "sas": "1", "wake": "kartu 1"}, newData: map[string]string{}, left: 1000, fail: at}
			if cut {
				p.left, p.fail = at, 0
			}
			if p.install() == nil || p.newSvc {
				continue
			}
			what := fmt.Sprintf("gagal di tindakan %d, terputus %v", at, cut)
			if !cut && (p.newData["host.json"] != "" || p.newData["wake"] != "") {
				t.Errorf("%s: salinannya tertinggal: %v", what, p.newData)
			}
			p.left, p.fail = 1000, 0
			p.oldData["host.json"], p.oldData["wake"] = "baru", "kartu 2"
			if err := p.install(); err != nil || p.newData["host.json"] != "baru" || p.newData["wake"] != "kartu 2" {
				t.Errorf("%s: %v %v", what, err, p.newData)
			}
		}
	}
}

// ---------------- hub, installer ----------------

func TestOldHubFiles(t *testing.T) {
	d := t.TempDir()
	const name, old = "fargrip-accounts.json", "bebasdesk-accounts.json" // nama lama
	pick := func() string { return filepath.Base(common.OldFile(d, name, old)) }
	if pick() != name {
		t.Error("hub baru memakai nama lama")
	}
	testkit.Tree(t, d, map[string]string{old: "{}"})
	if pick() != old {
		t.Error("data hub lama tidak dipakai")
	}
	testkit.Tree(t, d, map[string]string{name: "{}"})
	if pick() != name {
		t.Error("data yang baru dikalahkan yang lama")
	}
	src := testkit.GoSource(t, "main.go")
	for _, want := range []string{"*data = migrate.HubDataFile(*data)", `"bebasdesk-hosts.json"`, `"bebasdesk-laporan"`} {
		if !strings.Contains(src, want) {
			t.Errorf("hub tidak mencari berkas lama: %s", want)
		}
	}
	// -data yang sudah diganti nama di layanannya, sementara berkasnya masih bernama lama: hub tidak mulai kosong
	d = t.TempDir()
	testkit.Tree(t, d, map[string]string{old: "{}"})
	if got := HubDataFile(filepath.Join(d, name)); got != filepath.Join(d, old) {
		t.Errorf("hub mulai kosong di samping data lama: %s", got)
	}
	if got := HubDataFile(filepath.Join(d, "lain.json")); got != filepath.Join(d, "lain.json") {
		t.Errorf("-data yang disebut sendiri diganti: %s", got)
	}
	testkit.Tree(t, d, map[string]string{name: "{}"})
	if got := HubDataFile(filepath.Join(d, name)); got != filepath.Join(d, name) {
		t.Errorf("data yang baru dikalahkan yang lama: %s", got)
	}
}

// Installer berhenti dulu di semua nama, dan memakai kunci registry yang sama dengan Go.
func TestInstallerOldName(t *testing.T) {
	nsi := testkit.GoSource(t, "installer/fargrip.nsi")
	for _, want := range []string{`!define OLDAPP "` + common.OldAppName + `"`, `!define SVC "` + common.SvcOf(common.AppName) + `"`,
		strings.Replace(common.UninstallKeyOf("${OLDAPP}"), `\\`, `\`, -1), `stop ${OLDAPP}Helper'`, `/IM ${OLDAPP}.exe'`,
		`DeleteRegValue HKCU "${RUNKEY}" "${OLDAPP}"`, `!define UNKEY "` + common.UninstallKeyOf(common.AppName) + `"`} {
		if !strings.Contains(nsi, want) {
			t.Errorf("installer tanpa %s", want)
		}
	}
	if a, b := strings.Index(nsi, "/IM ${OLDAPP}.exe'"), strings.Index(nsi, "service install'"); a < 0 || a > b {
		t.Error("BebasDesk masih jalan saat datanya dipindah")
	}
}

// Tiap jalan masuk memindahkan data sebelum yang lain, dan layanan melanjutkan pemindahan yang terputus sebelum menjalankan agennya.
func TestMoveWiring(t *testing.T) {
	for _, c := range []struct{ file, fn, first, then string }{
		{"main.go", "func main()", "migrate.PickPlace()", "switch os.Args[1]"},
		{"app_windows.go", "func runApp(", "waitOldInstance()", "migrate.MoveUserData("},
		{"app_windows.go", "func runApp(", "migrate.MoveUserData(", "setupLogFile()"},
		{"app_windows.go", "func runApp(", "winapi.Utf16(migrate.AppMutex)", "migrate.HoldMutex(migrate.OldAppMutex)"},
		{"host_windows.go", "func RunHost(", "migrate.MoveUserData(", "StartHost(o)"},
		{"svc_windows.go", "func svcInstall(", "migrate.InstallFrom(from,", "setupService(m, s, self)"},
		{"svc_windows.go", "func svcInstall(", "config.RecordOwner(owner)", "migrate.DropOldInstall(from)"},
		{"svc_windows.go", "func (h *svcHandler) Execute(", "migrate.FinishOldInstall()", "SuperviseAgent(stop, poke)"},
	} {
		_, body, _ := strings.Cut(testkit.GoSource(t, c.file), "\n"+c.fn)
		body, _, _ = strings.Cut(body, "\n}\n")
		if a, b := strings.Index(body, c.first), strings.Index(body, c.then); a < 0 || b < 0 || a > b {
			t.Errorf("%s: %s harus menjalankan %s sebelum %s", c.file, c.fn, c.first, c.then)
		}
	}
}

// Kartu jaringan yang disiapkan BebasDesk lalu FarGrip: uninstall FarGrip harus mengembalikan nilai yang pertama, di semua kartu.
func TestMergeWakeOld(t *testing.T) {
	for _, c := range []struct{ what, now, old, want string }{
		{"FarGrip belum punya catatan", ``, `{"at":5,"cards":{"a":{"name":"A","wake":"off"}}}`, `{"at":5,"cards":{"a":{"name":"A","wake":"off"}}}`},
		{"kartu lain", `{"at":9,"cards":{"b":{"name":"B","wake":"off"}},"fast":{"set":true,"v":"1"}}`, `{"at":5,"cards":{"a":{"name":"A","wake":"off"}}}`,
			`{"at":9,"cards":{"a":{"name":"A","wake":"off"},"b":{"name":"B","wake":"off"}},"fast":{"set":true,"v":"1"}}`},
		{"kartu yang sama: yang lebih dulu", `{"at":9,"cards":{"a":{"name":"A","wake":"on","magic":{"set":true,"v":"0"}}},"fast":{"set":true,"v":"0"}}`,
			`{"at":5,"cards":{"a":{"name":"A","wake":"off"}},"fast":{"set":false}}`,
			`{"at":9,"cards":{"a":{"name":"A","wake":"off","magic":{"set":true,"v":"0"}}},"fast":{"set":false}}`},
		{"catatan FarGrip rusak", `{"at":`, `{"at":5}`, `{"at":5}`},
	} {
		if got, err := mergeWakeOld([]byte(c.now), []byte(c.old)); err != nil || string(got) != c.want {
			t.Errorf("%s: %s %v, harusnya %s", c.what, got, err, c.want)
		}
	}
	if _, err := mergeWakeOld([]byte(`{"at":5}`), []byte(`rusak`)); err == nil {
		t.Error("catatan lama yang rusak menggantikan milik FarGrip")
	}
}
