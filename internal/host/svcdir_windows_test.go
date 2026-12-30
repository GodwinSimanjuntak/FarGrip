package host

import (
	"errors"
	"sync"
	"testing"
	"unsafe"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// askOplock membuka p seperti pengguna biasa yang hanya boleh membaca, meminta oplock, lalu diam saat diminta melepasnya.
// shared = jenis yang tidak terganggu pembuka lain, hanya oleh yang menghapus atau mengganti nama. release menutupnya; asked =
// jawaban Windows, ERROR_IO_PENDING bila diberikan.
func askOplock(t *testing.T, p string, shared bool) (release func(), asked error) {
	t.Helper()
	k := new(testkit.OplockHold)
	testkit.OplockHolds = append(testkit.OplockHolds, k)
	k.In.Version, k.In.Length, k.In.Level, k.In.Flags = 1, uint16(unsafe.Sizeof(k.In)), 0x1|0x2, 1 // CACHE_READ | CACHE_HANDLE, diminta
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	k.Ov.HEvent = ev
	var h windows.Handle
	testkit.AsPlainUser(t, func() {
		h, err = windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, winapi.ShareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			return
		}
		if shared { // FSCTL_REQUEST_OPLOCK
			asked = windows.DeviceIoControl(h, 0x90240, (*byte)(unsafe.Pointer(&k.In)), uint32(unsafe.Sizeof(k.In)), (*byte)(unsafe.Pointer(&k.Out)), uint32(unsafe.Sizeof(k.Out)), &k.N, &k.Ov)
		} else { // FSCTL_REQUEST_BATCH_OPLOCK
			asked = windows.DeviceIoControl(h, 0x90008, nil, 0, nil, 0, &k.N, &k.Ov)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { windows.CloseHandle(h) })
	t.Cleanup(release)
	return release, asked
}

// holdOplock = askOplock yang harus diberikan.
func holdOplock(t *testing.T, p string, shared bool) (release func()) {
	t.Helper()
	release, asked := askOplock(t, p, shared)
	if !errors.Is(asked, windows.ERROR_IO_PENDING) {
		t.Skipf("oplock tidak bisa dipasang di disk ini: %v", asked)
	}
	return release
}
