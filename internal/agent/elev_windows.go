package agent

// Jendela Administrator di depan (Task Manager, regedit, installer): Windows (UIPI) menolak semua input yang
// disuntikkan proses biasa selama jendela itu di depan, jadi pengontrol tidak bisa menggerakkan apa pun. Dengan layanan
// FarGrip, input lewat agen SYSTEM dan tetap jalan (AgentInputDesktop); tanpa itu pengontrol diberi tahu sebabnya,
// alih-alih mengira sesinya macet.

import (
	"errors"
	"path/filepath"
	"strings"
	"unsafe"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var ProcGetWindowThreadPid = winapi.User32.NewProc("GetWindowThreadProcessId")

// ForegroundBlocked: nama exe jendela di depan, dan true bila prosesnya berhak lebih tinggi dari proses ini
// (Administrator atau SYSTEM) sehingga input yang disuntikkan dari sini ditolak Windows.
func ForegroundBlocked() (string, bool) {
	hwnd, _, _ := winapi.ProcGetForeground.Call()
	if hwnd == 0 {
		return "", false
	}
	var pid uint32
	ProcGetWindowThreadPid.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 || pid == windows.GetCurrentProcessId() {
		return "", false
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(p)
	name := ""
	buf := make([]uint16, windows.MAX_LONG_PATH)
	if n := uint32(len(buf)); windows.QueryFullProcessImageName(p, 0, &buf[0], &n) == nil {
		name = filepath.Base(windows.UTF16ToString(buf[:n]))
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &tok); err != nil {
		// token proses Administrator / SYSTEM tidak boleh dibaca proses biasa: itu sendiri tandanya
		return name, errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer tok.Close()
	their, err1 := IntegrityLevel(tok)
	mine, err2 := IntegrityLevel(windows.GetCurrentProcessToken())
	if err1 != nil || err2 != nil {
		return name, tok.IsElevated() && !windows.GetCurrentProcessToken().IsElevated()
	}
	return name, their > mine
}

// IntegrityLevel = RID tingkat integritas token (0x2000 medium, 0x3000 high / Administrator, 0x4000 SYSTEM).
func IntegrityLevel(t windows.Token) (uint32, error) {
	var n uint32
	windows.GetTokenInformation(t, windows.TokenIntegrityLevel, nil, 0, &n)
	if n < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) {
		return 0, errors.New("ukuran label integritas tidak terbaca")
	}
	b := make([]byte, n)
	if err := windows.GetTokenInformation(t, windows.TokenIntegrityLevel, &b[0], n, &n); err != nil {
		return 0, err
	}
	sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&b[0])).Label.Sid
	c := sid.SubAuthorityCount()
	if c == 0 {
		return 0, errors.New("label integritas kosong")
	}
	return sid.SubAuthority(uint32(c - 1)), nil
}

// ElevSvc = kenapa input tidak bisa lewat agen SYSTEM (ServiceTrouble). Agen yang seharusnya melayani aplikasi ini tapi tetap
// menolaknya (mis. exe aplikasi ini sedang ditahan program lain) disebut tidak menjawab: sebabnya hanya ada di agent.log.
func ElevSvc() string {
	if s := SecureState(AgentUp()); s != "ok" {
		return s
	}
	return "agent-down"
}

// ElevMsg = kabar jendela Administrator untuk pengontrol; on=false menghapus pemberitahuannya.
func ElevMsg(on bool, app, svc string) map[string]any {
	return map[string]any{"t": "elev", "on": on, "app": strings.TrimSuffix(app, filepath.Ext(app)), "svc": svc}
}
