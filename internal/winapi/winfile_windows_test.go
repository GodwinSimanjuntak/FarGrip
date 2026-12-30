package winapi

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"fargrip/internal/testkit"

	"golang.org/x/sys/windows"
)

// makeJunction membuat junction link -> target (tidak perlu hak khusus, sama seperti yang bisa dibuat pengguna biasa).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(Utf16(link), windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := testkit.SetJunction(h, target); err != nil {
		t.Fatal(err)
	}
}

// testDir = folder baru beserta handle-nya (boleh membuat dan menghapus isi).
func testDir(t *testing.T) (string, windows.Handle) {
	t.Helper()
	d := filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := OpenDirHandle(d, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return d, h
}

func mustAt(t *testing.T, dir windows.Handle, name string, disposition uint32) windows.Handle {
	t.Helper()
	h, err := OpenAt(dir, name, testkit.FileCreateRights, ShareAll, disposition, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return h
}

// Path folder diganti junction sesudah foldernya dibuka: berkas tetap dibuat di folder yang dibuka itu.
func TestWinFileRelativeToHandle(t *testing.T) {
	d, h := testDir(t)
	target := t.TempDir()
	if err := os.Rename(d, d+".pindah"); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, d, target)
	f := mustAt(t, h, "baru.txt", windows.FILE_CREATE)
	var n uint32
	if err := windows.WriteFile(f, []byte("isi"), &n, nil); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(f)
	if testkit.Exists(filepath.Join(target, "baru.txt")) {
		t.Fatal("berkas dibuat di sasaran junction")
	}
	if s := testkit.ReadText(t, filepath.Join(d+".pindah", "baru.txt")); s != "isi" {
		t.Fatalf("isi %q", s)
	}
	if _, err := OpenAt(h, "baru.txt", testkit.FileCreateRights, ShareAll, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, nil); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("berkas yang sudah ada: %v", err)
	}
	if _, err := OpenAt(h, "tidak-ada.txt", windows.FILE_GENERIC_READ, ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("berkas yang tidak ada: %v", err)
	}
	for _, name := range []string{`..\x.txt`, `sub\x.txt`, "x.txt:aliran", "..", ""} {
		if _, err := OpenAt(h, name, testkit.FileCreateRights, ShareAll, windows.FILE_OPEN_IF, windows.FILE_NON_DIRECTORY_FILE, nil); err == nil {
			t.Errorf("nama %q diterima", name)
		}
	}
}

// Tautan dibuka sebagai tautan: keadaannya terbaca, dan yang terhapus hanya tautannya.
func TestWinFileLinks(t *testing.T) {
	d, h := testDir(t)
	target := t.TempDir()
	keep := filepath.Join(target, "penting.txt")
	if err := os.WriteFile(keep, []byte("jangan hilang"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, filepath.Join(d, "jun"), target)
	if _, err := OpenAt(h, "jun", windows.FILE_GENERIC_READ, ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil); err == nil {
		t.Error("junction terbuka sebagai berkas")
	}
	j, err := OpenAt(h, "jun", windows.DELETE|windows.READ_CONTROL, ShareAll, windows.FILE_OPEN, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff, err := FactsOf(j)
	if err != nil || !ff.Link() || ff.Distrust() == nil {
		t.Errorf("junction: %+v %v", ff, err)
	}
	if err := DeleteHandle(j); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(j)
	if testkit.Exists(filepath.Join(d, "jun")) || testkit.ReadText(t, keep) != "jangan hilang" {
		t.Error("junction belum terhapus, atau sasarannya ikut terhapus")
	}
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(d, "a.txt"), filepath.Join(d, "b.txt")); err != nil {
		t.Fatal(err)
	}
	b := mustAt(t, h, "b.txt", windows.FILE_OPEN)
	defer windows.CloseHandle(b)
	if ff, err := FactsOf(b); err != nil || ff.Links != 2 || ff.Size != 1 || ff.Owner == "" || ff.Reparse || ff.Dir || ff.Distrust(ff.Owner) == nil {
		t.Errorf("hardlink: %+v %v", ff, err)
	}
}

// Yang dihapus berkas yang dibuka, bukan berkas yang belakangan memakai namanya.
func TestWinFileDeleteByHandle(t *testing.T) {
	d, h := testDir(t)
	p := filepath.Join(d, "parsial.bin")
	f := mustAt(t, h, "parsial.bin", windows.FILE_CREATE)
	if err := os.Rename(p, p+".pindah"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("milik orang lain"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := DeleteHandle(f); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(f)
	if testkit.Exists(p + ".pindah") {
		t.Error("berkas yang dibuka belum terhapus")
	}
	if s := testkit.ReadText(t, p); s != "milik orang lain" {
		t.Errorf("berkas lain ikut berubah: %q", s)
	}
}

func TestWinFileRename(t *testing.T) {
	d, h := testDir(t)
	for name, body := range map[string]string{"a.txt": "a", "b.txt": "b"} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := mustAt(t, h, "a.txt", windows.FILE_OPEN)
	if err := RenameHandle(a, h, "b.txt", false); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("menimpa tanpa diminta: %v", err)
	}
	if err := RenameHandle(a, h, "b.txt", true); err != nil {
		t.Fatal(err)
	}
	if err := RenameHandle(a, h, "c", false); err != nil {
		t.Fatalf("nama satu huruf: %v", err)
	}
	if err := RenameHandle(a, h, `..\keluar.txt`, false); err == nil {
		t.Error("nama berupa path diterima")
	}
	windows.CloseHandle(a)
	if testkit.Exists(filepath.Join(d, "a.txt")) || testkit.Exists(filepath.Join(d, "b.txt")) || testkit.ReadText(t, filepath.Join(d, "c")) != "a" {
		t.Error("hasil ganti nama salah")
	}
	// folder, relatif ke folder induknya
	up, err := OpenDirHandle(filepath.Dir(d), windows.FILE_LIST_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(up)
	self, err := OpenAt(up, "folder", windows.DELETE, ShareAll, windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(self)
	if err := RenameHandle(self, up, "folder.usang", false); err != nil {
		t.Fatal(err)
	}
	if testkit.Exists(d) || testkit.ReadText(t, filepath.Join(d+".usang", "c")) != "a" {
		t.Error("folder tidak berganti nama")
	}
}

func TestWinFileStream(t *testing.T) {
	d, h := testDir(t)
	f := mustAt(t, h, "unduhan.exe", windows.FILE_CREATE)
	const mark = "[ZoneTransfer]\r\nZoneId=3\r\n"
	err := WriteStream(f, ":Zone.Identifier", []byte(mark))
	windows.CloseHandle(f)
	if err != nil {
		t.Fatal(err)
	}
	if s := testkit.ReadText(t, filepath.Join(d, "unduhan.exe")+":Zone.Identifier"); s != mark {
		t.Errorf("tanda %q", s)
	}
}

// rawDACL = DACL berkas / folder p persis seperti yang tersimpan. GetNamedSecurityInfo menghitung ulang tanda warisannya
// dari folder induk, jadi hasilnya bisa berubah walau berkasnya sendiri tidak disentuh.
func rawDACL(t *testing.T, p string) string {
	t.Helper()
	h, err := OpenDirHandle(p, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	buf := make([]uint64, 512)
	var n uint32
	if r, _, e := windows.NewLazySystemDLL("advapi32.dll").NewProc("GetKernelObjectSecurity").Call(uintptr(h), windows.DACL_SECURITY_INFORMATION,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*8), uintptr(unsafe.Pointer(&n))); r == 0 {
		t.Fatal(e)
	}
	return (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&buf[0])).String()
}

func TestWinFileDACL(t *testing.T) {
	d, _ := testDir(t)
	old := filepath.Join(d, "lama.txt")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := rawDACL(t, old)
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	h, err := OpenDirHandle(d, windows.WRITE_DAC)
	if err != nil {
		t.Fatal(err)
	}
	err = SetHandleDACL(h, sd)
	windows.CloseHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	if got := rawDACL(t, d); !strings.HasPrefix(got, "D:P") || strings.Count(got, "(") != 3 {
		t.Errorf("DACL folder: %s", got)
	}
	if after := rawDACL(t, old); after != before {
		t.Errorf("isi folder ikut berubah: %s -> %s", before, after)
	}
}

func TestProcessSID(t *testing.T) {
	sid, err := ProcessSID(uint32(os.Getpid()))
	if err != nil || !strings.HasPrefix(sid, "S-1-5-") {
		t.Fatalf("%q %v", sid, err)
	}
}
