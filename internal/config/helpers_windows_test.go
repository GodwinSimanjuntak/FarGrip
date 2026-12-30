package config

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/service/agentpipe_windows_test.go

// lockContent mengunci seluruh isi berkas p, seperti program lain yang hanya boleh membacanya.
func lockContent(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, winapi.ShareAll, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, math.MaxUint32, math.MaxUint32, new(windows.Overlapped)); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

// from internal/update/update_windows_test.go

// holdKeep membuka p untuk dibaca tanpa mengizinkan hapus: selama terbuka, berkas itu tidak bisa dihapus atau diganti namanya.
func holdKeep(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}

// from internal/winapi/winfile_windows_test.go

// makeJunction membuat junction link -> target (tidak perlu hak khusus, sama seperti yang bisa dibuat pengguna biasa).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(winapi.Utf16(link), windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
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
	h, err := winapi.OpenDirHandle(d, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return d, h
}

func mustAt(t *testing.T, dir windows.Handle, name string, disposition uint32) windows.Handle {
	t.Helper()
	h, err := winapi.OpenAt(dir, name, testkit.FileCreateRights, winapi.ShareAll, disposition, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return h
}

// rawDACL = DACL berkas / folder p persis seperti yang tersimpan. GetNamedSecurityInfo menghitung ulang tanda warisannya
// dari folder induk, jadi hasilnya bisa berubah walau berkasnya sendiri tidak disentuh.
func rawDACL(t *testing.T, p string) string {
	t.Helper()
	h, err := winapi.OpenDirHandle(p, windows.READ_CONTROL)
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
