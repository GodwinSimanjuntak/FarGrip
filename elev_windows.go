package main

// Jendela Administrator di depan (Task Manager, regedit, installer): Windows (UIPI) menolak semua input yang
// disuntikkan proses biasa selama jendela itu di depan, jadi pengontrol tidak bisa menggerakkan apa pun. Dengan layanan
// FarGrip, input lewat agen SYSTEM dan tetap jalan (agentInputDesktop); tanpa itu pengontrol diberi tahu sebabnya,
// alih-alih mengira sesinya macet.

import (
	"errors"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetWindowThreadPid = user32.NewProc("GetWindowThreadProcessId")

// foregroundBlocked: nama exe jendela di depan, dan true bila prosesnya berhak lebih tinggi dari proses ini
// (Administrator atau SYSTEM) sehingga input yang disuntikkan dari sini ditolak Windows.
func foregroundBlocked() (string, bool) {
	hwnd, _, _ := procGetForeground.Call()
	if hwnd == 0 {
		return "", false
	}
	var pid uint32
	procGetWindowThreadPid.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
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
	their, err1 := integrityLevel(tok)
	mine, err2 := integrityLevel(windows.GetCurrentProcessToken())
	if err1 != nil || err2 != nil {
		return name, tok.IsElevated() && !windows.GetCurrentProcessToken().IsElevated()
	}
	return name, their > mine
}

// integrityLevel = RID tingkat integritas token (0x2000 medium, 0x3000 high / Administrator, 0x4000 SYSTEM).
func integrityLevel(t windows.Token) (uint32, error) {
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

// elevSvc = kenapa input tidak bisa lewat agen SYSTEM (serviceTrouble). Agen yang seharusnya melayani aplikasi ini tapi tetap
// menolaknya (mis. exe aplikasi ini sedang ditahan program lain) disebut tidak menjawab: sebabnya hanya ada di agent.log.
func elevSvc() string {
	if s := secureState(agentUp()); s != "ok" {
		return s
	}
	return "agent-down"
}

// elevMsg = kabar jendela Administrator untuk pengontrol; on=false menghapus pemberitahuannya.
func elevMsg(on bool, app, svc string) map[string]any {
	return map[string]any{"t": "elev", "on": on, "app": strings.TrimSuffix(app, filepath.Ext(app)), "svc": svc}
}

// watchElev memeriksa jendela di depan selama ada sesi. Hanya bila input tidak bisa lewat agen: dengan agen,
// jendela Administrator juga bisa dikendalikan dan tidak ada yang perlu diberitahukan.
func (h *Host) watchElev() {
	sent := map[*Session]string{}
	for {
		time.Sleep(700 * time.Millisecond)
		var list []*Session
		h.eachScreen(func(s *Session) { list = append(list, s) })
		if len(list) == 0 {
			clear(sent)
			continue
		}
		on, app, svc := false, "", ""
		if !secureNow.Load() {
			if name, blocked := foregroundBlocked(); blocked && !agentDeskReady() {
				on, app, svc = true, name, elevSvc()
			}
		}
		key := ""
		if on {
			key = app + "|" + svc
		}
		live := map[*Session]bool{}
		for _, s := range list {
			live[s] = true
			if prev, ok := sent[s]; !ok || prev != key {
				sent[s] = key
				s.send(elevMsg(on, app, svc))
			}
		}
		for s := range sent {
			if !live[s] {
				delete(sent, s)
			}
		}
	}
}
