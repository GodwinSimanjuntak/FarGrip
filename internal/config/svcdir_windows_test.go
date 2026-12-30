package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// mkdirSD dan writeSD membuat folder / berkas p dengan pemilik dan izin sddl. "O:BA" = milik Administrators dengan izin
// warisan, seperti buatan versi lama.
func mkdirSD(t *testing.T, p, sddl string) {
	t.Helper()
	if err := windows.CreateDirectory(winapi.Utf16(p), testkit.SdAttrs(t, sddl)); err != nil {
		t.Fatal(err)
	}
}

func writeSD(t *testing.T, p, sddl, body string) {
	t.Helper()
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_WRITE, 0, testkit.SdAttrs(t, sddl), windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), p)
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

// Berkas yang keadaannya tidak terbaca belum tentu salah: ditolak, tapi bukan karena tidak dipercaya, jadi tidak disingkirkan.
func TestSvcDirUnreadable(t *testing.T) {
	dir, h := testDir(t)
	if err := os.WriteFile(filepath.Join(dir, "uji.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := winapi.OpenAt(h, "uji.txt", windows.FILE_READ_DATA, winapi.ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil) // tanpa READ_CONTROL
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(f)
	for _, d := range []*SafeDir{{H: h, svc: true}, {H: h, owner: "S-1-5-21-1-2-3-1001"}} {
		if _, why, err := d.check(f); err == nil || why != nil {
			t.Errorf("svc=%v: tidak dipercaya karena %v, galat %v", d.svc, why, err)
		}
	}
}

// Hak cadangkan dan pulihkan hanya berlaku selama fungsinya jalan, juga bila dipanggil dari dalam pemanggilan lain.
func TestSvcDirBackupRights(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	on := func() bool {
		var tok windows.Token
		if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &tok) != nil {
			return false
		}
		tok.Close()
		return true
	}
	WithBackupRights(func() {
		WithBackupRights(func() {
			if !on() {
				t.Error("di dalam: tidak menyala")
			}
		})
		if !on() {
			t.Error("hak pemanggil luar ikut dicabut")
		}
	})
	if on() {
		t.Error("masih menyala sesudahnya")
	}
}

// Semua isi folder didaftar: kalau hanya sebagian, pengguna yang membanjiri folder lama dengan nama lain mematikan pengumpulan
// crash untuk seterusnya. Handle dari dup tetap berlaku sesudah yang asli ditutup.
func TestSvcDirNames(t *testing.T) {
	dir, h := testDir(t)
	for i := range 50 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	own, err := dupHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	d := &SafeDir{H: own}
	c := d.Dup()
	d.Close()
	defer c.Close()
	if n := len(c.Names()); n != 50 {
		t.Errorf("%d nama", n)
	}
}

// Yang tidak selesai tepat waktu ditinggal, dan tetap mengenai folder yang benar walau pemanggilnya sudah menutup handle-nya.
func TestSvcDirFinishLate(t *testing.T) {
	dir, _ := testDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("isi"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := winapi.OpenDirHandle(dir, windows.FILE_LIST_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	err = Finish(mustAt(t, d, "a.txt", windows.FILE_OPEN), d, func(h, dir windows.Handle) error {
		<-gate
		return winapi.RenameHandle(h, dir, "b.txt", false)
	})
	windows.CloseHandle(d)
	close(gate)
	if !errors.Is(err, ErrStuck) {
		t.Errorf("selagi tertahan: %v", err)
	}
	testkit.Eventually(t, "berkasnya tidak jadi berganti nama", func() bool { return testkit.Exists(filepath.Join(dir, "b.txt")) })
}
