package winapi

import (
	"syscall"

	"golang.org/x/sys/windows"
)

var (
	Kernel32            = syscall.NewLazyDLL("kernel32.dll")
	ProcGetModuleHandle = Kernel32.NewProc("GetModuleHandleW")
)

// EnableShutdownPrivilege menyalakan SeShutdownPrivilege di token proses (syarat SetSuspendState).
func EnableShutdownPrivilege() {
	var tok windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok) != nil {
		return
	}
	defer tok.Close()
	var luid windows.LUID
	name, _ := windows.UTF16PtrFromString("SeShutdownPrivilege")
	if windows.LookupPrivilegeValue(nil, name, &luid) != nil {
		return
	}
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
}

// DiskFree = sisa ruang disk (byte) di folder dir; -1 bila tidak terbaca.
func DiskFree(dir string) int64 {
	var free uint64
	if windows.GetDiskFreeSpaceEx(Utf16(dir), &free, nil, nil) != nil {
		return -1
	}
	return int64(free)
}
