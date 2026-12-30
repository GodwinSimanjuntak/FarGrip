package config

// Lapisan Win32 untuk owner.go: siapa yang sedang masuk ke Windows, dan akun mana yang dicatat sebagai pemilik.

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"unsafe"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	wtsapi32          = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuery      = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSEnumerateP = wtsapi32.NewProc("WTSEnumerateProcessesW")
)

// kelas WTSQuerySessionInformation
const (
	wtsUserName      = 5
	wtsDomainName    = 7
	wtsSessionInfoEx = 25
)

const NoSession = 0xFFFFFFFF // WTSGetActiveConsoleSessionId: tidak ada sesi di layar (sedang berganti)

// ---------- yang sedang masuk ----------

// Var karena tes menggantinya: hanya SYSTEM yang boleh meminta token pengguna lain.
var (
	queryUserToken = windows.WTSQueryUserToken
	ConsoleState   = readConsole
)

// readConsole membaca siapa yang masuk ke Windows di sesi session, beserta tokennya (0 bila tidak ada); pemanggil menutup token
// itu.
func readConsole(session uint32) (ConsoleUser, windows.Token) {
	if session == NoSession {
		return ConsoleUser{Err: errors.New("tidak ada sesi Windows di layar")}, 0
	}
	var user windows.Token
	if err := queryUserToken(session, &user); err == windows.ERROR_NO_TOKEN {
		return ConsoleUser{Nobody: true}, 0
	} else if err != nil {
		return ConsoleUser{Err: err}, 0
	}
	sid, err := winapi.TokenSID(user)
	if err != nil {
		user.Close()
		return ConsoleUser{Err: err}, 0
	}
	return ConsoleUser{SID: sid, Locked: SessionLocked(session)}, user
}

// ConsoleOf = ConsoleState tanpa token.
func ConsoleOf(session uint32) ConsoleUser {
	c, user := ConsoleState(session)
	if user != 0 {
		user.Close()
	}
	return c
}

// SessionLocked: sesi itu terkunci, atau tidak diketahui.
func SessionLocked(session uint32) bool {
	var info *struct { // awal WTSINFOEXW; Data rata 8 byte
		Level uint32
		_     uint32
		Data  struct { // WTSINFOEX_LEVEL1_W
			SessionID, State uint32
			Flags            int32
		}
	}
	var n uint32
	if r, _, _ := procWTSQuery.Call(0, uintptr(session), wtsSessionInfoEx, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&n))); r == 0 || info == nil {
		return true
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
	const unlocked = 1 // WTS_SESSIONSTATE_UNLOCK; 0 = terkunci, -1 = tidak diketahui
	return uintptr(n) < unsafe.Sizeof(*info) || info.Level != 1 || info.Data.Flags != unlocked
}

// ---------- yang dicatat sebagai pemilik ----------

// LookupOwner mengubah isi flag -owner (SID atau DOMAIN\nama) menjadi SID akun pengguna.
func LookupOwner(s string) (string, error) {
	var sid *windows.SID
	var use uint32
	var err error
	if up := strings.ToUpper(s); strings.HasPrefix(up, "S-1-") {
		if sid, err = windows.StringToSid(up); err == nil {
			_, _, use, err = sid.LookupAccount("")
		}
	} else {
		sid, _, use, err = windows.LookupSID("", s)
	}
	if err != nil {
		return "", fmt.Errorf("-owner: akun %q tidak ditemukan di PC ini: %w", s, err)
	}
	if use != windows.SidTypeUser || !userSID(sid.String()) {
		return "", fmt.Errorf("-owner: %q bukan akun pengguna Windows", s)
	}
	return sid.String(), nil
}

// RecordOwner mencatat pemilik akses tanpa pengawasan di host.json dan mengabarkannya. asked = SID dari flag -owner, "" bila
// tidak diberikan. Dipanggil selagi layanannya berhenti: agen yang masih jalan bisa menulis host.json bersamaan.
func RecordOwner(asked string) error {
	recorded, err := recordedOwner()
	if err != nil {
		return err
	}
	var f InstallFacts
	if asked == "" && recorded == "" {
		f = WhoInstalls()
	}
	f.Asked, f.Recorded = asked, recorded
	owner := f.Owner()
	if owner != "" && owner != recorded {
		if err := WriteHostOwner(owner); err != nil {
			return err
		}
	}
	how := howToOwn(InstallDir())
	note := f.note(accountName(owner), how)
	fmt.Println(note)
	log.Print(note)
	if owner == "" && InstTok != "" { // diminta dari dasbor, yang hanya menampilkan hasilnya
		return fmt.Errorf("%w. Cara mencatatnya, %s", errOwnerUnknown, how)
	}
	return nil
}

// WhoInstalls membaca siapa yang memasang. Var karena tes menggantinya: di mesin tes pengguna sesinya selalu sama dengan yang
// menjalankan tesnya.
var WhoInstalls = func() (f InstallFacts) {
	f.Session, f.Someone = mySessionUser(findUser)
	f.Runner = RunnerAccount()
	return f
}

// findUser = SID akun pengguna name (DOMAIN\nama); "" bila tidak ditemukan.
func findUser(name string) string {
	sid, _, use, err := windows.LookupSID("", name)
	if err != nil || use != windows.SidTypeUser {
		return ""
	}
	return sid.String()
}

// mySessionUser = sessionAccount untuk sesi Windows tempat proses ini jalan; find mencari SID dari DOMAIN\nama.
func mySessionUser(find func(name string) string) (a Account, someone bool) {
	var session uint32
	var user, domain string
	err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session)
	if err == nil {
		user, err = sessionText(session, wtsUserName)
		domain, _ = sessionText(session, wtsDomainName)
	}
	return sessionAccount(user, domain, err, find, func() []string { return desktopOwners(winProcesses(), session) })
}

// sessionText membaca satu isian teks tentang sesi itu.
func sessionText(session, class uint32) (string, error) {
	var p *uint16
	var n uint32
	if r, _, err := procWTSQuery.Call(0, uintptr(session), uintptr(class), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return "", err
	}
	if p == nil {
		return "", nil
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(p)))
	return windows.UTF16PtrToString(p), nil
}

// winProcesses = semua proses Windows. SID proses milik pengguna lain hanya terisi untuk Administrator dan SYSTEM.
func winProcesses() (procs []winProcess) {
	type process struct { // WTS_PROCESS_INFOW
		Session, PID uint32
		Name         *uint16
		User         *windows.SID
	}
	var p *process
	var n uint32
	if r, _, _ := procWTSEnumerateP.Call(0, 0, 1, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n))); r == 0 || p == nil {
		return nil
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(p)))
	for _, x := range unsafe.Slice(p, n) {
		sid := ""
		if x.User != nil {
			sid = x.User.String()
		}
		procs = append(procs, winProcess{x.Session, windows.UTF16PtrToString(x.Name), sid})
	}
	return procs
}

// RunnerAccount = akun yang menjalankan proses ini.
func RunnerAccount() (a Account) {
	a.SID, _ = winapi.TokenSID(windows.GetCurrentProcessToken())
	buf := make([]uint16, 512)
	n := uint32(len(buf))
	if windows.GetUserNameEx(windows.NameSamCompatible, &buf[0], &n) == nil {
		a.Name = windows.UTF16ToString(buf)
	}
	return a
}

// accountName = DOMAIN\nama untuk sid, atau sid itu sendiri bila namanya tidak ditemukan.
func accountName(sid string) string {
	if s, err := windows.StringToSid(sid); err == nil {
		if name, domain, _, err := s.LookupAccount(""); err == nil {
			return domain + `\` + name
		}
	}
	return sid
}
