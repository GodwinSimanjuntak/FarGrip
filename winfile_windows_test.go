package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

const fileCreateRights = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.DELETE

var advapi32 = windows.NewLazySystemDLL("advapi32.dll")

// makeJunction membuat junction link -> target (tidak perlu hak khusus, sama seperti yang bisa dibuat pengguna biasa).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(utf16(link), windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := setJunction(h, target); err != nil {
		t.Fatal(err)
	}
}

// setJunction menjadikan folder kosong yang terbuka di h (hak menulis dan menulis atribut) junction ke target.
func setJunction(h windows.Handle, target string) error {
	sub, _ := windows.UTF16FromString(`\??\` + target)
	shown, _ := windows.UTF16FromString(target)
	// REPARSE_DATA_BUFFER jenis titik mount: tag, panjang data, letak & panjang kedua nama, lalu kedua namanya
	names := append(append([]uint16{}, sub...), shown...)
	buf := make([]uint32, 4+len(names)/2+1)
	w := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[0])), len(buf)*2)
	buf[0] = windows.IO_REPARSE_TAG_MOUNT_POINT
	w[2] = uint16(8 + len(names)*2)
	w[4], w[5] = 0, uint16((len(sub)-1)*2)
	w[6], w[7] = uint16(len(sub)*2), uint16((len(shown)-1)*2)
	copy(w[8:], names)
	var n uint32
	return windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, (*byte)(unsafe.Pointer(&buf[0])), uint32(16+len(names)*2), nil, 0, &n, nil)
}

// plainToken = token pengguna ini tanpa hak Administrator dan dengan integritas medium, seperti milik aplikasi biasa.
func plainToken(t *testing.T) windows.Token {
	t.Helper()
	var self, plain windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	const luaToken = 0x4
	if r, _, e := advapi32.NewProc("CreateRestrictedToken").Call(uintptr(self), luaToken, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&plain))); r == 0 {
		t.Skipf("token pengguna biasa tidak bisa dibuat: %v", e)
	}
	medium, err := windows.StringToSid("S-1-16-8192")
	if err != nil {
		t.Fatal(err)
	}
	l := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(plain, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&l)), uint32(unsafe.Sizeof(l))); err != nil {
		plain.Close()
		t.Skipf("integritas medium: %v", err)
	}
	return plain
}

// asPlainUser menjalankan fn dengan hak plainToken. Berguna di runner CI, yang prosesnya sendiri Administrator.
func asPlainUser(t *testing.T, fn func()) {
	t.Helper()
	plain := plainToken(t)
	defer plain.Close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, e := advapi32.NewProc("ImpersonateLoggedOnUser").Call(uintptr(plain)); r == 0 {
		t.Skipf("impersonasi: %v", e)
	}
	defer windows.RevertToSelf()
	fn()
}

// testDir = folder baru beserta handle-nya (boleh membuat dan menghapus isi).
func testDir(t *testing.T) (string, windows.Handle) {
	t.Helper()
	d := filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := openDirHandle(d, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return d, h
}

func mustAt(t *testing.T, dir windows.Handle, name string, disposition uint32) windows.Handle {
	t.Helper()
	h, err := openAt(dir, name, fileCreateRights, shareAll, disposition, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return h
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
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
	if exists(filepath.Join(target, "baru.txt")) {
		t.Fatal("berkas dibuat di sasaran junction")
	}
	if s := readText(t, filepath.Join(d+".pindah", "baru.txt")); s != "isi" {
		t.Fatalf("isi %q", s)
	}
	if _, err := openAt(h, "baru.txt", fileCreateRights, shareAll, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, nil); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("berkas yang sudah ada: %v", err)
	}
	if _, err := openAt(h, "tidak-ada.txt", windows.FILE_GENERIC_READ, shareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("berkas yang tidak ada: %v", err)
	}
	for _, name := range []string{`..\x.txt`, `sub\x.txt`, "x.txt:aliran", "..", ""} {
		if _, err := openAt(h, name, fileCreateRights, shareAll, windows.FILE_OPEN_IF, windows.FILE_NON_DIRECTORY_FILE, nil); err == nil {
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
	if _, err := openAt(h, "jun", windows.FILE_GENERIC_READ, shareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil); err == nil {
		t.Error("junction terbuka sebagai berkas")
	}
	j, err := openAt(h, "jun", windows.DELETE|windows.READ_CONTROL, shareAll, windows.FILE_OPEN, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ff, err := factsOf(j)
	if err != nil || !ff.link() || ff.distrust() == nil {
		t.Errorf("junction: %+v %v", ff, err)
	}
	if err := deleteHandle(j); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(j)
	if exists(filepath.Join(d, "jun")) || readText(t, keep) != "jangan hilang" {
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
	if ff, err := factsOf(b); err != nil || ff.Links != 2 || ff.Size != 1 || ff.Owner == "" || ff.Reparse || ff.Dir || ff.distrust(ff.Owner) == nil {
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
	if err := deleteHandle(f); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(f)
	if exists(p + ".pindah") {
		t.Error("berkas yang dibuka belum terhapus")
	}
	if s := readText(t, p); s != "milik orang lain" {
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
	if err := renameHandle(a, h, "b.txt", false); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("menimpa tanpa diminta: %v", err)
	}
	if err := renameHandle(a, h, "b.txt", true); err != nil {
		t.Fatal(err)
	}
	if err := renameHandle(a, h, "c", false); err != nil {
		t.Fatalf("nama satu huruf: %v", err)
	}
	if err := renameHandle(a, h, `..\keluar.txt`, false); err == nil {
		t.Error("nama berupa path diterima")
	}
	windows.CloseHandle(a)
	if exists(filepath.Join(d, "a.txt")) || exists(filepath.Join(d, "b.txt")) || readText(t, filepath.Join(d, "c")) != "a" {
		t.Error("hasil ganti nama salah")
	}
	// folder, relatif ke folder induknya
	up, err := openDirHandle(filepath.Dir(d), windows.FILE_LIST_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(up)
	self, err := openAt(up, "folder", windows.DELETE, shareAll, windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(self)
	if err := renameHandle(self, up, "folder.usang", false); err != nil {
		t.Fatal(err)
	}
	if exists(d) || readText(t, filepath.Join(d+".usang", "c")) != "a" {
		t.Error("folder tidak berganti nama")
	}
}

func TestWinFileStream(t *testing.T) {
	d, h := testDir(t)
	f := mustAt(t, h, "unduhan.exe", windows.FILE_CREATE)
	const mark = "[ZoneTransfer]\r\nZoneId=3\r\n"
	err := writeStream(f, ":Zone.Identifier", []byte(mark))
	windows.CloseHandle(f)
	if err != nil {
		t.Fatal(err)
	}
	if s := readText(t, filepath.Join(d, "unduhan.exe")+":Zone.Identifier"); s != mark {
		t.Errorf("tanda %q", s)
	}
}

// rawDACL = DACL berkas / folder p persis seperti yang tersimpan. GetNamedSecurityInfo menghitung ulang tanda warisannya
// dari folder induk, jadi hasilnya bisa berubah walau berkasnya sendiri tidak disentuh.
func rawDACL(t *testing.T, p string) string {
	t.Helper()
	h, err := openDirHandle(p, windows.READ_CONTROL)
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
	h, err := openDirHandle(d, windows.WRITE_DAC)
	if err != nil {
		t.Fatal(err)
	}
	err = setHandleDACL(h, sd)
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
	sid, err := processSID(uint32(os.Getpid()))
	if err != nil || !strings.HasPrefix(sid, "S-1-5-") {
		t.Fatalf("%q %v", sid, err)
	}
}
