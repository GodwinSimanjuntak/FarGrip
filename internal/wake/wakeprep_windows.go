package wake

// "Siapkan dan uji" di Windows (aturannya di wakeprep.go, ujinya di waketest.go): membaca dan mengubah setelan kartu jaringan,
// menidurkan PC, dan membaca sebab ia bangun.
//
//	FarGrip.exe setup wake -token T -card {GUID} [-nofast]   (Administrator) kartu itu boleh membangunkan PC ini
//	FarGrip.exe setup wake -token T -undo                    (Administrator) kembalikan nilai semulanya

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/network"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	FastVal = "HiberbootEnabled"
	idleVal = "PnPCapabilities" // setelan tab Power Management kartu jaringan
	idleOff = 0x18              // "Allow the computer to turn off this device" tidak dicentang
)

var (
	kernel32Wake       = windows.NewLazySystemDLL("kernel32.dll")
	procCreateTimer    = kernel32Wake.NewProc("CreateWaitableTimerExW")
	procSetTimer       = kernel32Wake.NewProc("SetWaitableTimer")
	procPowerStatus    = kernel32Wake.NewProc("GetSystemPowerStatus")
	procPowerInfo      = winapi.Powrprof.NewProc("CallNtPowerInformation")
	procActiveScheme   = winapi.Powrprof.NewProc("PowerGetActiveScheme")
	procReadACValue    = winapi.Powrprof.NewProc("PowerReadACValueIndex")
	procReadDCValue    = winapi.Powrprof.NewProc("PowerReadDCValueIndex")
	guidSleepSettings  = windows.GUID{Data1: 0x238c9fa8, Data2: 0x0aad, Data3: 0x41ed, Data4: [8]byte{0x83, 0xf4, 0x97, 0xbe, 0x24, 0x2c, 0x8f, 0x20}}
	guidAllowWakeTimer = windows.GUID{Data1: 0xbd3b718a, Data2: 0x0680, Data3: 0x4d9d, Data4: [8]byte{0x8a, 0xb2, 0xe1, 0xd2, 0xb4, 0xac, 0x80, 0x6d}}

	WakeTest atomic.Pointer[WakeTester] // ujinya, untuk kabar tidur dan bangun (watchPower)
)

// WinWake = wakeSys dan prepSys. Letak setelannya di registry; tes memakai kunci sementara di HKCU.
type WinWake struct {
	Root              registry.Key
	ClassKey, FastKey string
}

var WakeHKLM = WinWake{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Class\{4d36e972-e325-11ce-bfc1-08002be10318}`,
	`SYSTEM\CurrentControlSet\Control\Session Manager\Power`}

// sysTool menjalankan program Windows dari System32, tanpa jendela, paling lama 20 detik.
func sysTool(name string, args ...string) (string, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, name+".exe"), args...)
	winapi.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return string(out), err
}

// ---------------- keadaan ----------------

// driver membuka kunci registry driver kartu id. Tutup sesudah dipakai.
func (w WinWake) driver(id string, access uint32) (registry.Key, error) {
	top, err := registry.OpenKey(w.Root, w.ClassKey, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return 0, err
	}
	defer top.Close()
	names, _ := top.ReadSubKeyNames(-1)
	for _, n := range names {
		k, err := registry.OpenKey(w.Root, w.ClassKey+`\`+n, registry.QUERY_VALUE)
		if err != nil {
			continue // mis. subkunci Properties, yang hanya terbuka untuk SYSTEM
		}
		v, _, err := k.GetStringValue("NetCfgInstanceId")
		k.Close()
		if err == nil && strings.EqualFold(v, id) {
			return registry.OpenKey(w.Root, w.ClassKey+`\`+n, access)
		}
	}
	return 0, errors.New("kunci driver kartu itu tidak ditemukan")
}

func readString(k registry.Key, name string) (WakeValue, error) {
	v, _, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return WakeValue{}, nil
	}
	return WakeValue{true, v}, err
}

func (w WinWake) Value(id, name string) (WakeValue, error) {
	k, err := w.driver(id, registry.QUERY_VALUE)
	if err != nil {
		return WakeValue{}, err
	}
	defer k.Close()
	return readString(k, name)
}

// locked: "Allow the computer to turn off this device" mati, jadi izin membangunkan PC ikut terkunci mati.
func (w WinWake) locked(id string) bool {
	k, err := w.driver(id, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	n, _, err := k.GetIntegerValue(idleVal)
	return err == nil && n&idleOff == idleOff
}

// State = "on" / "off" menurut nilai setelan name, atau menurut bawaan drivernya; "" bila driver itu tidak mengenal setelannya.
func (w WinWake) State(id, name string) string {
	k, err := w.driver(id, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	p, err := registry.OpenKey(k, `Ndi\Params\`+name, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer p.Close()
	v, err := readString(k, name)
	if err == nil && !v.Set {
		v, err = readString(p, "default")
	}
	switch {
	case err != nil || !v.Set:
		return ""
	case v.V == "0":
		return "off"
	}
	return "on"
}

func (w WinWake) Facts() (f WakeFacts) {
	armed, err1 := sysTool("powercfg", "/devicequery", "wake_armed")
	able, err2 := sysTool("powercfg", "/devicequery", "wake_programmable")
	for _, c := range PhysCards() {
		switch {
		case err1 != nil || err2 != nil:
		case inDevList(armed, c.Dev):
			c.Wake = "on"
		case inDevList(able, c.Dev):
			c.Wake = "off"
		default:
			c.Wake = "no"
		}
		c.Magic, c.Any, c.Locked = w.State(c.ID, MagicVal), w.State(c.ID, patternVal), w.locked(c.ID)
		for _, name := range shutVals {
			switch w.State(c.ID, name) {
			case "off":
				c.Shut, c.Off = "off", append(c.Off, name)
			case "on":
				if c.Shut == "" {
					c.Shut = "on"
				}
			}
		}
		f.Cards = append(f.Cards, c)
	}
	caps, _ := PowerCaps()
	f.Sleep, f.Standby = caps.Sleep && !caps.Standby, caps.Standby
	f.Fast = "no"
	if caps.Hiber {
		if v, err := w.Fast(); err == nil && v.Set {
			f.Fast = "on"
			if v.V == "0" {
				f.Fast = "off"
			}
		}
	}
	f.Timer = wakeTimersAllowed()
	return f
}

// PhysCards = kartu jaringan fisik PC ini (wakeCards). Kabel lebih dulu.
func PhysCards() []WakeCard { return wakeCards(cardRows(), network.CardInst) }

// cardRows = semua antarmuka jaringan Windows. GetAdaptersAddresses tidak dipakai di sini: tanpa diminta ia melewatkan kartu yang tidak
// memegang protokol IP, seperti kartu fisik di bawah switch Hyper-V.
func cardRows() (out []cardRow) {
	var t *windows.MibIfTable2
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormal, &t); err != nil {
		common.LogRare("siapkan bangun: daftar kartu jaringan: %v", err)
		return nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(t))
	const filterInterface = 1 << 1 // InterfaceAndOperStatusFlags.FilterInterface
	for _, r := range unsafe.Slice(&t.Table[0], t.NumEntries) {
		if r.OperStatus == windows.IfOperStatusNotPresent {
			continue // dimatikan di Device Manager, atau sedang dimulai ulang (restart menunggu kartunya kembali)
		}
		out = append(out, cardRow{ifType: r.Type, filter: r.InterfaceAndOperStatusFlags&filterInterface != 0,
			WakeCard: WakeCard{ID: r.InterfaceGuid.String(), Name: windows.UTF16ToString(r.Alias[:]), Dev: windows.UTF16ToString(r.Description[:]),
				Up: r.OperStatus == windows.IfOperStatusUp, Mac: net.HardwareAddr(r.PhysicalAddress[:min(r.PhysicalAddressLength, windows.IF_MAX_PHYS_ADDRESS_LENGTH)]).String()}})
	}
	return out
}

// PowerCaps menanyakan ke Windows keadaan tidur yang ada di PC ini.
func PowerCaps() (SysPower, error) {
	var b [128]byte
	const systemPowerCapabilities = 4
	if r, _, _ := procPowerInfo.Call(systemPowerCapabilities, 0, 0, uintptr(unsafe.Pointer(&b[0])), 76); r != 0 {
		return SysPower{}, fmt.Errorf("CallNtPowerInformation: %w", windows.NTStatus(r))
	}
	return ParsePowerCaps(b[:76]), nil
}

// wakeTimersAllowed = "Allow wake timers" di paket daya yang sedang dipakai, untuk listrik atau baterai yang sedang dipakai.
func wakeTimersAllowed() bool {
	var scheme *windows.GUID
	if r, _, _ := procActiveScheme.Call(0, uintptr(unsafe.Pointer(&scheme))); r != 0 {
		return false
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(scheme)))
	read := procReadACValue
	var st [12]byte // SYSTEM_POWER_STATUS; byte pertama 0 = memakai baterai
	if r, _, _ := procPowerStatus.Call(uintptr(unsafe.Pointer(&st[0]))); r != 0 && st[0] == 0 {
		read = procReadDCValue
	}
	var v uint32
	r, _, _ := read.Call(0, uintptr(unsafe.Pointer(scheme)), uintptr(unsafe.Pointer(&guidSleepSettings)),
		uintptr(unsafe.Pointer(&guidAllowWakeTimer)), uintptr(unsafe.Pointer(&v)))
	return r == 0 && v == 1 // 2 = hanya pengatur waktu penting milik Windows
}

// ---------------- mengubah (Administrator) ----------------

func (w WinWake) SetValue(id, name string, v WakeValue) error {
	k, err := w.driver(id, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if v.Set {
		return k.SetStringValue(name, v.V)
	}
	if err = k.DeleteValue(name); errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func (w WinWake) SetWake(c WakeCard, on bool) error {
	verb := "/devicedisablewake"
	if on {
		verb = "/deviceenablewake"
	}
	out, err := sysTool("powercfg", verb, c.Dev)
	if out = strings.TrimSpace(out); err != nil && out != "" {
		log.Printf("powercfg %s: %s", verb, out)
	}
	return err
}

// Restart memulai ulang kartu id seperti "Disable" lalu "Enable" di Device Manager, supaya drivernya membaca setelannya lagi.
func (WinWake) Restart(id string) (reboot bool, err error) {
	done := errors.New("perangkatnya tidak ditemukan")
	if err := network.NetDevices(func(set windows.DevInfo, d *windows.DevInfoData, got, _ string) bool {
		if !strings.EqualFold(got, id) {
			return true
		}
		p := windows.PropChangeParams{ClassInstallHeader: *windows.MakeClassInstallHeader(windows.DIF_PROPERTYCHANGE),
			StateChange: windows.DICS_PROPCHANGE, Scope: windows.DICS_FLAG_GLOBAL}
		if done = set.SetClassInstallParams(d, &p.ClassInstallHeader, uint32(unsafe.Sizeof(p))); done == nil {
			done = set.CallClassInstaller(windows.DIF_PROPERTYCHANGE, d)
		}
		if p, err := set.DeviceInstallParams(d); done == nil && err == nil {
			reboot = p.Flags&(windows.DI_NEEDREBOOT|windows.DI_NEEDRESTART) != 0
		}
		return false
	}); err != nil {
		return false, err
	}
	if done != nil {
		return false, done
	}
	for range 30 { // kartunya hilang sebentar dari Windows
		time.Sleep(500 * time.Millisecond)
		if _, ok := (WakeFacts{Cards: PhysCards()}).card(id); ok {
			return reboot, nil
		}
	}
	return reboot, errors.New("kartunya belum kembali sesudah 15 detik")
}

func (w WinWake) Fast() (WakeValue, error) {
	k, err := registry.OpenKey(w.Root, w.FastKey, registry.QUERY_VALUE)
	if err != nil {
		return WakeValue{}, err
	}
	defer k.Close()
	n, _, err := k.GetIntegerValue(FastVal)
	if errors.Is(err, registry.ErrNotExist) {
		return WakeValue{}, nil
	}
	return WakeValue{true, strconv.FormatUint(n, 10)}, err
}

func (w WinWake) SetFast(v WakeValue) error {
	k, err := registry.OpenKey(w.Root, w.FastKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	n, err := strconv.ParseUint(v.V, 10, 32)
	if !v.Set || err != nil {
		return errors.New("nilai semulanya tidak ada")
	}
	return k.SetDWordValue(FastVal, uint32(n))
}

func readWakeOld(d *config.SafeDir) (o WakeOld, err error) {
	b, err := d.Read(WakeOldFile, WakeStepMax)
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &o)
	}
	return o, err
}

func (WinWake) Load() (WakeOld, error) { return readWakeOld(config.SvcData) }

func (WinWake) Save(o WakeOld) error {
	b, _ := json.Marshal(o)
	return config.SvcData.Replace(WakeOldFile, string(b))
}

func (WinWake) Forget() error { return config.SvcData.Remove(WakeOldFile) }

// RestoreWakeCards dijalankan "service uninstall", yang sudah membuka folder data layanan.
func RestoreWakeCards() {
	if err := RestoreWake(WakeHKLM); err != nil {
		log.Printf("setelan semula kartu jaringan: %v", err)
	}
}

// SetupWake = "setup wake": langkah Administrator yang diminta aplikasi (WinWake.admin). Laporannya dibaca halaman lewat
// berkas, seperti hasil pemasangan layanan.
func SetupWake(args []string, sys wakeSys) error {
	tok, s, err := parseWakeStep(args)
	d := WakeDone{Undo: s.Undo, Changed: []wakeChange{}}
	switch {
	case err != nil:
		d.Error = err.Error()
	case !winapi.IsElevated():
		d.Error = "perlu hak Administrator"
	default:
		d = runWakeStep(sys, s, time.Now())
	}
	text := wakeStepText(tok, d)
	log.Printf("setup wake: %s", text[len(tok)+1:])
	if err := config.SvcData.Overwrite(wakeStepFile, text); err != nil {
		log.Printf("setup wake: laporannya tidak tertulis: %v", err)
	}
	if d.Error != "" {
		return errors.New(d.Error)
	}
	return nil
}

// ---------------- di aplikasi ----------------

func (WinWake) Old() WakeOld {
	d := config.ReadSvcDir()
	defer d.Close()
	o, err := readWakeOld(d)
	if err != nil && d != nil {
		log.Printf("siapkan bangun: catatan nilai semula tidak terbaca: %v", err)
	}
	return o
}

func (WinWake) Admin(args string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, winapi.Utf16("runas"), winapi.Utf16(exe), winapi.Utf16(args), nil, 0)
}

func (WinWake) StepResult(tok string) string { return config.ReadInstallFile(wakeStepFile, tok) }

// Arm memasang pengatur waktu Windows yang membangunkan PC ini.
func (WinWake) Arm(at time.Time) (func(), bool) {
	const timerAllAccess = 0x1F0003
	h, _, err := procCreateTimer.Call(0, 0, 0, timerAllAccess)
	if h == 0 {
		log.Printf("uji bangun: pengatur waktu: %v", err)
		return nil, false
	}
	stop := func() { windows.CloseHandle(windows.Handle(h)) }
	ft := windows.NsecToFiletime(at.UnixNano())
	due := int64(ft.HighDateTime)<<32 | int64(ft.LowDateTime) // positif = waktu UTC, jadi tetap tepat walau PC-nya tidur
	r, _, err := procSetTimer.Call(h, uintptr(unsafe.Pointer(&due)), 0, 0, 0, 1)
	if r == 0 || errors.Is(err, windows.ERROR_NOT_SUPPORTED) { // terpasang, tapi tidak bisa membangunkan PC ini
		stop()
		return nil, false
	}
	return stop, true
}

func (WinWake) Sleep() error { return SleepPC() }

// Off mematikan PC ini seperti Start › Shut down: dengan Fast Startup menyala, lewat Fast Startup juga.
func (WinWake) Off(fast bool) error {
	if os.Getenv("BD_POWER_DRYRUN") != "" {
		return errors.New("dry-run")
	}
	args := []string{"/s", "/t", "5"}
	if fast {
		args = append(args, "/hybrid")
	}
	_, err := sysTool("shutdown", args...)
	return err
}

func (WinWake) Events(since int64) []WakeEvent {
	out, err := sysTool("wevtutil", "qe", "System", "/q:"+wakeLogQuery(since), "/f:xml", "/rd:false", "/c:100")
	ev := parseWakeLog([]byte(out))
	if err != nil && len(ev) == 0 {
		log.Printf("uji bangun: log Windows tidak terbaca: %v", err)
		// tanpa log: kapan Windows mulai menurut penghitungnya sendiri (tidak berubah bila lewat Fast Startup)
		ev = append(ev, WakeEvent{Source: EvBoot, ID: 27, At: time.Now().Add(-windows.DurationSinceBoot()).Unix()})
	}
	return ev
}

// BeforeScreenSleep = persiapan tidur (SuspendWatch.suspend) sebelum screenSleep; diisi watchPower.
var BeforeScreenSleep = func() {}

// SleepPC menidurkan PC ini. Kembali sesudah PC bangun lagi, kecuali di PC yang hanya punya Modern Standby (screenSleep).
func SleepPC() error {
	if os.Getenv("BD_POWER_DRYRUN") != "" {
		return errors.New("dry-run")
	}
	if caps, err := PowerCaps(); err == nil && caps.ScreenSleep() {
		screenSleep()
		return nil
	}
	winapi.EnableShutdownPrivilege()
	if r, _, err := winapi.ProcSetSuspendState.Call(0, 0, 0); r == 0 {
		return fmt.Errorf("SetSuspendState: %w", err)
	}
	return nil
}

// screenSleep memulai Modern Standby dengan mematikan layar. Sesinya diakhiri dulu, seperti sebelum tidur biasa: selama ada sesi,
// PC ini dijaga menyala, dan kabar tidur dari Windows bisa baru datang lama sesudah layarnya mati.
func screenSleep() {
	BeforeScreenSleep()
	log.Printf("daya: PC ini memakai Modern Standby, layarnya dimatikan supaya ia tidur")
	winapi.MonitorPower(2) // mati
}
