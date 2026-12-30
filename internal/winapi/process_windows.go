package winapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func HideConsole(cmd *exec.Cmd) { HideWindow(cmd) }

func HideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

var (
	jobOnce   sync.Once
	jobHandle windows.Handle
)

func JobAssign(pid int) {
	jobOnce.Do(func() {
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			return
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		var pin runtime.Pinner // alamatnya dikirim sebagai uintptr: tanpa ini Go boleh memindahkan info sebelum Windows membacanya
		pin.Pin(&info)
		defer pin.Unpin()
		if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			windows.CloseHandle(h)
			return
		}
		jobHandle = h
	})
	if jobHandle == 0 {
		return
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	windows.AssignProcessToJobObject(jobHandle, ph)
	windows.CloseHandle(ph)
}

// IsElevated: proses ini Administrator (sudah lewat UAC) atau SYSTEM.
func IsElevated() bool { return windows.GetCurrentThreadEffectiveToken().IsElevated() }

// SamePath: dua path menunjuk berkas yang sama (Windows: huruf besar/kecil tidak dibedakan).
func SamePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func ExeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}
