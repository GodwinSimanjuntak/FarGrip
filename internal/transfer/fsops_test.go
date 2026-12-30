package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"fargrip/internal/winapi"
)

func TestSafeRel(t *testing.T) {
	for rel, want := range map[string]string{
		"a.txt":                "a.txt",
		"Liburan/foto 1.jpg":   "Liburan/foto 1.jpg",
		`Liburan\sub\b.png`:    "Liburan/sub/b.png",
		"x/CON.txt":            "x/_CON.txt",
		"x/ta:nda?.txt":        "x/ta_nda_.txt",
		"Folder./a.":           "Folder/a",
		"spasi /  depan.txt  ": "spasi/depan.txt",
	} {
		got, err := safeRel(rel)
		if err != nil || got != filepath.FromSlash(want) {
			t.Errorf("safeRel(%q) = %q, %v; harusnya %q", rel, got, err, want)
		}
	}
	for _, rel := range []string{"", "../luar.txt", "a/../../luar", "./a", "a//b", "/etc/passwd", `\\server\share\x`, `C:\Windows\x`,
		"C:x", "a/" + strings.Repeat("b/", fsDepthMax) + "c"} {
		if got, err := safeRel(rel); err == nil {
			t.Errorf("safeRel(%q) diterima: %q", rel, got)
		}
	}
}

// Nama perangkat dalam bentuk apa pun tidak pernah dipakai: program Windows biasa tidak bisa membuka file-nya.
func TestSafeNameWindows(t *testing.T) {
	for _, n := range []string{"CON", "nul", "Aux.txt", "COM1", "com9.log", "LPT1.a.b", "NUL.tar.gz", "COM1 .txt", "prn .a.b", "CONIN$", "conout$.txt",
		"COM¹", "lpt³.txt"} {
		if got := SafeName(n); got != "_"+n {
			t.Errorf("safeName(%q) = %q, harusnya diawali garis bawah", n, got)
		}
	}
	for _, n := range []string{"CONsole.txt", "NULL", "COM10.txt", "COM", "LPT.txt", "COMx.1", "a.con", "nul-1.txt"} {
		if got := SafeName(n); got != n {
			t.Errorf("safeName(%q) = %q, harusnya tetap", n, got)
		}
	}
}

// Nama perangkat, atau titik dan spasi di ujung, bisa baru muncul karena namanya dipotong ke 200 byte. Nama yang sudah bersih
// tidak berubah lagi: nama yang sama dibersihkan lebih dari sekali.
func TestSafeNameLong(t *testing.T) {
	n := SafeName(strings.Repeat("é", 150) + ".jpeg")
	if !utf8.ValidString(n) || len(n) > 200 || !strings.HasSuffix(n, ".jpeg") {
		t.Fatalf("nama panjang: %q (%d byte, utf8 %v)", n, len(n), utf8.ValidString(n))
	}
	pad := strings.Repeat
	for n, want := range map[string]string{
		"NUL" + pad(" ", 200) + "x":        "_NUL",
		"COM1" + pad(" ", 200) + "x.txt":   "_COM1" + pad(" ", 191) + ".txt",
		"LPT1." + pad("b", 195):            "_LPT1." + pad("b", 194), // garis bawahnya ikut dihitung
		pad("a", 199) + "." + pad("b", 30): pad("a", 199),
		pad("a", 199) + " " + pad("b", 30): pad("a", 199),
	} {
		if got := SafeName(n); got != want {
			t.Errorf("safeName(%q) = %q, harusnya %q", n, got, want)
		}
	}
	for _, stem := range []string{"NUL", "com1", "CONIN$", "é", "a"} {
		for _, gap := range []string{" ", ".", ". ", "é"} {
			for _, tail := range []string{"", "x", ".txt", " x.txt", "." + pad("b", 30)} {
				for i := 60; i < 210; i++ {
					n := stem + pad(gap, i) + tail
					once := SafeName(n)
					if twice := SafeName(once); twice != once || len(once) > 200 || strings.TrimRight(once, ". ") != once {
						t.Fatalf("safeName(%q) = %q (%d byte), lalu %q", n, once, len(once), twice)
					}
				}
			}
		}
	}
}

// receive menerima satu file utuh ke dir/rel; hasilnya path yang dipakai.
func receive(dir, rel, body string) (string, error) {
	f, err := CreateUnique(dir, rel, int64(len(body)))
	if err != nil {
		return "", err
	}
	if err := f.Write([]byte(body)); err != nil {
		return "", err
	}
	if !f.Close(true) {
		return "", errors.New("file yang lengkap tidak disimpan")
	}
	return f.Path, nil
}

func TestCreateUnique(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("lama"), 0o644)
	os.Mkdir(filepath.Join(dir, "Foto"), 0o755)
	for _, c := range [][2]string{{"a.txt", "a (1).txt"}, {"a.txt", "a (2).txt"}, {"Foto", "Foto (1)"}, {"Liburan/hari 1/foto.jpg", "Liburan/hari 1/foto.jpg"},
		{"Liburan/hari 1/foto.jpg", "Liburan/hari 1/foto (1).jpg"}} {
		p, err := receive(dir, c[0], "baru")
		if err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		if want := filepath.Join(dir, filepath.FromSlash(c[1])); p != want {
			t.Fatalf("%s disimpan sebagai %q, harusnya %q", c[0], p, want)
		}
		if b, _ := os.ReadFile(p); string(b) != "baru" {
			t.Fatalf("%s: isi %q", p, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "lama" {
		t.Fatal("file lama tertimpa")
	}
	if _, err := receive(dir, "../luar.txt", "x"); err == nil {
		t.Fatal("keluar dari folder tujuan diterima")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "luar.txt")); err == nil {
		t.Fatal("file dibuat di luar folder tujuan")
	}
	if _, err := receive(filepath.Join(dir, "a.txt"), "b.txt", "x"); err == nil {
		t.Fatal("file biasa diterima sebagai folder tujuan")
	}
	if p, err := MakeFolder(dir, "Baru/Sub"); err != nil || p != filepath.Join(dir, "Baru", "Sub") || !RealFolder(p) {
		t.Fatalf("folder baru: %q %v", p, err)
	}
	if _, err := MakeFolder(dir, "Baru/Sub"); err != nil {
		t.Fatalf("folder yang sudah ada: %v", err)
	}
	_, asSub := receive(dir, "a.txt/b.txt", "x")
	_, asNew := MakeFolder(dir, "a.txt")
	for _, err := range []error{asSub, asNew} {
		if err == nil || FsErrText(err) != `nama "a.txt" di folder itu sudah dipakai sebuah file` {
			t.Errorf("folder yang namanya dipakai file: %v", err)
		}
	}
}

// Folder tujuan dan subfolder yang hanya tautan ditolak, dan sasarannya tidak disentuh. Tautan di atas folder tujuan diikuti:
// folder pengguna memang bisa dipindah ke disk lain.
func TestTargetLinks(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "asli", "dalam"), 0o755)
	makeJunction(t, filepath.Join(root, "tautan"), filepath.Join(root, "asli"))
	makeJunction(t, filepath.Join(root, "asli", "keluar"), other)
	refused := func(what string, err error, name string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), `folder "`+name+`" bukan folder biasa`) {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := receive(filepath.Join(root, "tautan"), "a.txt", "x")
	refused("folder tujuan berupa tautan", err, "tautan")
	_, err = receive(root, "tautan/a.txt", "x")
	refused("subfolder berupa tautan", err, "tautan")
	_, err = receive(root, "asli/keluar/baru/a.txt", "x")
	refused("subfolder di dalam berupa tautan ke luar", err, "keluar")
	_, err = MakeFolder(filepath.Join(root, "tautan"), "Baru")
	refused("folder baru di dalam tautan", err, "tautan")
	_, err = MakeFolder(root, "asli/keluar/Baru")
	refused("folder baru lewat subfolder tautan", err, "keluar")
	if ents, _ := os.ReadDir(other); len(ents) != 0 {
		t.Errorf("sasaran tautan terisi: %v", ents)
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "asli")); len(ents) != 2 {
		t.Errorf("sasaran tautan terisi: %v", ents)
	}
	if _, err := receive(filepath.Join(root, "tautan", "dalam"), "a.txt", "x"); err != nil {
		t.Errorf("tautan di atas folder tujuan: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "asli", "dalam", "a.txt")); string(b) != "x" {
		t.Error("file tidak sampai lewat tautan di atas folder tujuan")
	}
}

// watchDir = folder tujuan sungguhan yang dihitung selama handle-nya terbuka; checked dipanggil setiap kali keadaannya selesai
// diperiksa.
type watchDir struct {
	TargetDir
	open    *int
	checked func()
}

func (d watchDir) Facts() (winapi.FileFacts, error) {
	defer d.checked()
	return d.TargetDir.Facts()
}

func (d watchDir) Sub(name string) (TargetDir, error) {
	k, err := d.TargetDir.Sub(name)
	if err != nil {
		return nil, err
	}
	*d.open++
	return watchDir{k, d.open, d.checked}, nil
}

func (d watchDir) Shut() {
	id := dirID(d.TargetDir)
	d.TargetDir.Shut()
	if dirID(d.TargetDir) != id { // foldernya yang dibandingkan: nomor handle-nya bisa langsung dipakai berkas lain
		*d.open--
	}
}

// watchDirs mengawasi semua folder tujuan selama tes ini. Hasilnya jumlah folder yang sedang terbuka.
func watchDirs(t *testing.T, checked func()) *int {
	open, plain := 0, OpenDir
	OpenDir = func(p string) (TargetDir, error) {
		d, err := plain(p)
		if err != nil {
			return nil, err
		}
		open++
		return watchDir{d, &open, checked}, nil
	}
	t.Cleanup(func() { OpenDir = plain })
	return &open
}

// Path tujuan dialihkan tepat sesudah foldernya diperiksa: file dan folder baru tetap dibuat di folder yang diperiksa itu.
// Sesudahnya tidak ada folder yang tetap terbuka.
func TestTargetHeld(t *testing.T) {
	for what, c := range map[string]struct {
		run  func(dir string) error
		want string
	}{
		"file":              {func(dir string) error { _, err := receive(dir, "baru.txt", "x"); return err }, "baru.txt"},
		"file di subfolder": {func(dir string) error { _, err := receive(dir, "Foto/baru.txt", "x"); return err }, "Foto/baru.txt"},
		"folder baru":       {func(dir string) error { _, err := MakeFolder(dir, "Foto/Baru"); return err }, "Foto/Baru"},
	} {
		t.Run(what, func(t *testing.T) {
			link, mine, other := redirectable(t)
			moved := false
			open := watchDirs(t, func() {
				if !moved {
					moved = true
					redirect(t, link, other)
				}
			})
			if err := c.run(filepath.Join(link, "sub")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(mine, "sub", filepath.FromSlash(c.want))); err != nil || !moved {
				t.Errorf("tidak dibuat di folder yang diperiksa (dialihkan %v): %v", moved, err)
			}
			if ents, _ := os.ReadDir(filepath.Join(other, "sub")); len(ents) != 1 {
				t.Errorf("isi folder lain berubah: %v", ents)
			}
			if *open != 0 {
				t.Errorf("%d folder masih terbuka", *open)
			}
		})
	}
}

// memDir = folder tujuan tiruan. open menghitung folder yang masih terbuka.
type memDir struct {
	TargetDir
	f    winapi.FileFacts
	err  error
	kids map[string]*memDir
	made []string
	open *int
}

func (d *memDir) Facts() (winapi.FileFacts, error) { return d.f, d.err }
func (d *memDir) Shut()                            { *d.open-- }

func (d *memDir) Sub(name string) (TargetDir, error) {
	k := d.kids[name]
	if k == nil {
		d.made = append(d.made, name)
		k = &memDir{f: winapi.FileFacts{Dir: true}, open: d.open}
	}
	*d.open++
	return k, nil
}

// Aturan folder tujuan untuk keadaan yang tidak bisa dibuat di sini. Titik reparse ditolak apa pun jenisnya. Folder yang
// ditolak maupun yang sudah dilewati tidak tetap terbuka.
func TestEnterTarget(t *testing.T) {
	reparse := func(tag uint32) winapi.FileFacts { return winapi.FileFacts{Dir: true, Reparse: true, Tag: tag} }
	for _, c := range []struct {
		name      string
		root, sub winapi.FileFacts
		err       error
		ok        bool
	}{
		{"folder biasa", winapi.FileFacts{Dir: true}, winapi.FileFacts{Dir: true}, nil, true},
		{"tujuan junction", reparse(0xA0000003), winapi.FileFacts{Dir: true}, nil, false},
		{"tujuan symlink", reparse(0xA000000C), winapi.FileFacts{Dir: true}, nil, false},
		{"tujuan folder awan", reparse(0x9000601A), winapi.FileFacts{Dir: true}, nil, false},
		{"tujuan folder ProjFS", reparse(0x9000001C), winapi.FileFacts{Dir: true}, nil, false},
		{"tujuan bukan folder", winapi.FileFacts{}, winapi.FileFacts{Dir: true}, nil, false},
		{"keadaan tujuan tidak terbaca", winapi.FileFacts{Dir: true}, winapi.FileFacts{Dir: true}, os.ErrPermission, false},
		{"subfolder junction", winapi.FileFacts{Dir: true}, reparse(0xA0000003), nil, false},
		{"subfolder awan", winapi.FileFacts{Dir: true}, reparse(0x9000401A), nil, false},
	} {
		open := 1
		sub := &memDir{f: c.sub, open: &open}
		root := &memDir{f: c.root, err: c.err, kids: map[string]*memDir{"Foto": sub}, open: &open}
		d, err := enterTarget(root, "Unduhan", []string{"Foto", "baru"})
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
		if !c.ok && len(sub.made)+len(root.made) != 0 {
			t.Errorf("%s: ditolak tapi folder %v %v dibuat", c.name, root.made, sub.made)
		}
		if c.ok {
			d.Shut()
		}
		if open != 0 {
			t.Errorf("%s: %d folder masih terbuka", c.name, open)
		}
	}
}

// Path yang terlalu panjang untuk Windows lama diberi awalan yang meniadakan batasnya; yang lain dibiarkan.
func TestLongPath(t *testing.T) {
	long := strings.Repeat(`\folder`, 40)
	for p, want := range map[string]string{
		`C:\Data`:                `C:\Data`,
		`\\server\bagian`:        `\\server\bagian`,
		`C:` + long:              `\\?\C:` + long,
		`\\server\bagian` + long: `\\?\UNC\server\bagian` + long,
		`\\?\C:` + long:          `\\?\C:` + long,
	} {
		if got := longPath(p); got != want {
			t.Errorf("longPath(%q) = %q, harusnya %q", p, got, want)
		}
	}
}

// memFile mencatat apa yang dilakukan pada file yang sedang diterima.
type memFile struct {
	calls string
	fail  error
}

func (f *memFile) Write(b []byte) (int, error) {
	if f.fail != nil {
		return 0, f.fail
	}
	f.calls += "tulis "
	return len(b), nil
}
func (f *memFile) MarkWeb()      { f.calls += "tandai " }
func (f *memFile) Remove() error { f.calls += "hapus "; return nil }
func (f *memFile) Close() error  { f.calls += "tutup"; return nil }

// Tanda "dari internet" dan penghapusan terjadi lewat file yang masih terbuka; yang disimpan hanya file yang lengkap.
func TestIncoming(t *testing.T) {
	for _, c := range []struct {
		name  string
		size  int64
		keep  bool
		saved bool
		calls string
	}{
		{"lengkap", 4, true, true, "tulis tandai tutup"},
		{"dibatalkan", 4, false, false, "tulis hapus tutup"},
		{"kurang", 5, true, false, "tulis hapus tutup"},
	} {
		f := &memFile{}
		in := &Incoming{F: f, Size: c.size}
		if err := in.Write([]byte("1234")); err != nil {
			t.Fatal(err)
		}
		if saved := in.Close(c.keep); saved != c.saved || f.calls != c.calls {
			t.Errorf("%s: disimpan %v, urutannya %q, harusnya %v %q", c.name, saved, f.calls, c.saved, c.calls)
		}
	}
	f := &memFile{}
	in := &Incoming{F: f, Size: 3}
	if err := in.Write([]byte("1234")); err == nil || f.calls != "" {
		t.Errorf("isi berlebih: %v, %q", err, f.calls)
	}
	in = &Incoming{F: &memFile{fail: os.ErrPermission}, Size: 4}
	if err := in.Write([]byte("1234")); err == nil || in.Close(true) {
		t.Error("file yang gagal ditulis disimpan")
	}
}

func TestListDir(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("12345"), 0o644)
	os.WriteFile(filepath.Join(dir, "A.txt"), nil, 0o644)
	os.Mkdir(filepath.Join(dir, "zFolder"), 0o755)
	os.Mkdir(filepath.Join(dir, "aFolder"), 0o755)
	if runtime.GOOS != "windows" {
		os.WriteFile(filepath.Join(dir, ".tersembunyi"), nil, 0o644)
		os.Symlink(filepath.Join(dir, "zFolder"), filepath.Join(dir, "tautan"))
	}
	ents, more, err := ListDir(dir)
	if err != nil || more {
		t.Fatal(err, more)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name)
		if e.Name == "b.txt" && (e.Dir || e.Size != 5 || e.Mtime == 0) {
			t.Errorf("isi b.txt: %+v", e)
		}
	}
	want := "aFolder|zFolder|A.txt|b.txt"
	if runtime.GOOS != "windows" {
		want = "aFolder|tautan|zFolder|A.txt|b.txt" // tautan ditampilkan sebagai folder tujuannya
	}
	if strings.Join(names, "|") != want {
		t.Fatalf("urutan isi folder: %s, harusnya %s", strings.Join(names, "|"), want)
	}
	if _, _, err := ListDir(filepath.Join(dir, "tidak-ada")); err == nil {
		t.Fatal("folder yang tidak ada tidak memberi galat")
	}
}

func TestWalkFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Liburan")
	os.MkdirAll(filepath.Join(root, "hari 1"), 0o755)
	os.MkdirAll(filepath.Join(root, "kosong"), 0o755)
	os.WriteFile(filepath.Join(root, "a.jpg"), []byte("123"), 0o644)
	os.WriteFile(filepath.Join(root, "hari 1", "b.jpg"), []byte("4567"), 0o644)
	if runtime.GOOS != "windows" {
		os.Symlink(root, filepath.Join(root, "hari 1", "putar")) // tautan ke atas: tidak boleh diikuti
	}
	files, size, skipped, err := WalkFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]walkEntry{}
	for _, f := range files {
		got[f.Rel] = f
	}
	for rel, dir := range map[string]bool{"Liburan": true, "Liburan/a.jpg": false, "Liburan/hari 1": true, "Liburan/hari 1/b.jpg": false, "Liburan/kosong": true} {
		if e, ok := got[rel]; !ok || e.Dir != dir {
			t.Errorf("%s: %+v ada=%v", rel, e, ok)
		}
	}
	if len(files) != 5 || size != 7 || skipped != 0 {
		t.Fatalf("isi %d, ukuran %d, dilewati %d: %+v", len(files), size, skipped, files)
	}
	if got["Liburan/hari 1/b.jpg"].Size != 4 {
		t.Fatal("ukuran file salah")
	}
	if _, _, _, err := WalkFiles(filepath.Join(root, "a.jpg")); err == nil {
		t.Fatal("file biasa diterima sebagai folder")
	}
	if _, _, _, err := WalkFiles(string(filepath.Separator)); err == nil {
		t.Fatal("akar drive diterima untuk dikirim utuh")
	}
}

func TestFsParentAbsDir(t *testing.T) {
	dir := t.TempDir()
	if FsParent(dir) != filepath.Dir(dir) || FsParent(string(filepath.Separator)) != "" {
		t.Fatal("fsParent salah")
	}
	if d, err := AbsDir(dir + string(filepath.Separator) + "."); err != nil || d != dir {
		t.Fatalf("absDir: %q %v", d, err)
	}
	for _, p := range []string{"", "relatif", filepath.Join(dir, "tidak-ada")} {
		if _, err := AbsDir(p); err == nil {
			t.Errorf("absDir(%q) diterima", p)
		}
	}
}
