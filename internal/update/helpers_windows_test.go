package update

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/service/agentpipe_windows_test.go

// testPipe memberi tes nama pipa acak sendiri, supaya tidak bersinggungan dengan layanan FarGrip di PC ini. Tesnya dianggap
// jalan di sesi yang tampil di layar, juga lewat Remote Desktop, dan exe layanan belum pernah dibandingkan.
func testPipe(t *testing.T, prefix string) {
	t.Helper()
	testkit.SetVar(t, &agent.AgentPipePath, prefix+common.RandHex(8))
	testkit.SetVar(t, &agent.OldAgentPipePath, testkit.PipePrefixForTest+"lama-"+common.RandHex(8))
	session := testkit.MySession(t)
	testkit.SetVar(t, &config.ConsoleSession, func() uint32 { return session })
	install.SvcExe = install.ExeDiff{}
	trustAgain()
	t.Cleanup(trustAgain)
}

// trustAgain melupakan server lain yang baru saja terlihat, dan agen yang tadinya macet.
func trustAgain() {
	agent.AgentGate.Mu.Lock()
	agent.AgentGate.Until = time.Time{}
	agent.AgentGate.Mu.Unlock()
	agent.AgentDeskNext.Store(0)
	agent.AgentIn.Mu.Lock()
	agent.AgentIn.Stuck = false
	agent.AgentIn.Mu.Unlock()
}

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

// from internal/config/supervise_windows_test.go

// holdAlone membuka p tanpa berbagi, seperti program lain yang ingin menahannya.
func holdAlone(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}

// from internal/host/svcdir_windows_test.go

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
