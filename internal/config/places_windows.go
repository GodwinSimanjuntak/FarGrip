package config

import (
	"os"
	"path/filepath"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var SvcDisp = common.SvcDispOf(common.AppName) // berubah menurut pemasangan yang dilayani (PickPlace)

var (
	SvcName = "FarGripHelper"
)

// InstName = pemasangan yang dilayani proses ini (PlaceName): AppName, atau OldAppName sesudah BebasDesk diperbarui dari dalam
// aplikasinya, sampai installer FarGrip dijalankan.
var InstName = common.AppName

func InstallDir() string { return ProgramDir(InstName) }

func ProgramDir(name string) string { return filepath.Join(os.Getenv("ProgramFiles"), name) }

var (
	SvcData *SafeDir // folder log dan kabar proses ini (openSvcLog); nil = tidak dipakai
)

func InstalledExe() string { return common.ExeIn(InstallDir()) }

// AppDataDir = %LOCALAPPDATA%\FarGrip (data aplikasi: ffmpeg, webview, log).
func AppDataDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, common.LocalDir)
}

// SystemMode: proses ini host SYSTEM yang dijalankan layanan saat tidak ada aplikasi pengguna (setelah restart /
// logout). Gambar & input lewat agen SYSTEM; fitur yang akan berjalan sebagai SYSTEM (buka program, dialog file,
// overlay) dimatikan supaya sesi remote tidak mendapat hak lebih tinggi dari pengguna biasa.
var SystemMode bool

var (
	ConsoleSession = windows.WTSGetActiveConsoleSessionId // sesi Windows yang sedang tampil di layar
)

// svcStatus membaca keadaan layanan tanpa hak Administrator; installed = layanannya ada.
func svcStatus() (st windows.SERVICE_STATUS_PROCESS, installed bool) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return st, false
	}
	defer windows.CloseServiceHandle(m)
	s, err := windows.OpenService(m, winapi.Utf16(SvcName), windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return st, false
	}
	defer windows.CloseServiceHandle(s)
	var need uint32
	windows.QueryServiceStatusEx(s, windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&st)), uint32(unsafe.Sizeof(st)), &need)
	return st, true
}

// SvcState: layanan terpasang? sedang jalan?
func SvcState() (installed, running bool) {
	st, installed := svcStatus()
	return installed, st.CurrentState == windows.SERVICE_RUNNING
}

// SvcPID = nomor proses layanan yang sedang jalan; 0 = tidak ada.
func SvcPID() uint32 {
	st, _ := svcStatus()
	return st.ProcessId
}
