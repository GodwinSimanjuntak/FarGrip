package main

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

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	fastVal = "HiberbootEnabled"
	idleVal = "PnPCapabilities" // setelan tab Power Management kartu jaringan
	idleOff = 0x18              // "Allow the computer to turn off this device" tidak dicentang
)

var (
	netClass = windows.GUID{Data1: 0x4d36e972, Data2: 0xe325, Data3: 0x11ce, Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18}}

	kernel32Wake       = windows.NewLazySystemDLL("kernel32.dll")
	procCreateTimer    = kernel32Wake.NewProc("CreateWaitableTimerExW")
	procSetTimer       = kernel32Wake.NewProc("SetWaitableTimer")
	procPowerStatus    = kernel32Wake.NewProc("GetSystemPowerStatus")
	procPowerInfo      = powrprof.NewProc("CallNtPowerInformation")
	procActiveScheme   = powrprof.NewProc("PowerGetActiveScheme")
	procReadACValue    = powrprof.NewProc("PowerReadACValueIndex")
	procReadDCValue    = powrprof.NewProc("PowerReadDCValueIndex")
	guidSleepSettings  = windows.GUID{Data1: 0x238c9fa8, Data2: 0x0aad, Data3: 0x41ed, Data4: [8]byte{0x83, 0xf4, 0x97, 0xbe, 0x24, 0x2c, 0x8f, 0x20}}
	guidAllowWakeTimer = windows.GUID{Data1: 0xbd3b718a, Data2: 0x0680, Data3: 0x4d9d, Data4: [8]byte{0x8a, 0xb2, 0xe1, 0xd2, 0xb4, 0xac, 0x80, 0x6d}}

	wakeTest atomic.Pointer[wakeTester] // ujinya, untuk kabar tidur dan bangun (watchPower)
)

// winWake = wakeSys dan prepSys. Letak setelannya di registry; tes memakai kunci sementara di HKCU.
type winWake struct {
	root              registry.Key
	classKey, fastKey string
}

var wakeHKLM = winWake{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Class\{4d36e972-e325-11ce-bfc1-08002be10318}`,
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
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return string(out), err
}

// ---------------- keadaan ----------------

// driver membuka kunci registry driver kartu id. Tutup sesudah dipakai.
func (w winWake) driver(id string, access uint32) (registry.Key, error) {
	top, err := registry.OpenKey(w.root, w.classKey, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return 0, err
	}
	defer top.Close()
	names, _ := top.ReadSubKeyNames(-1)
	for _, n := range names {
		k, err := registry.OpenKey(w.root, w.classKey+`\`+n, registry.QUERY_VALUE)
		if err != nil {
			continue // mis. subkunci Properties, yang hanya terbuka untuk SYSTEM
		}
		v, _, err := k.GetStringValue("NetCfgInstanceId")
		k.Close()
		if err == nil && strings.EqualFold(v, id) {
			return registry.OpenKey(w.root, w.classKey+`\`+n, access)
		}
	}
	return 0, errors.New("kunci driver kartu itu tidak ditemukan")
}

func readString(k registry.Key, name string) (wakeValue, error) {
	v, _, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return wakeValue{}, nil
	}
	return wakeValue{true, v}, err
}

func (w winWake) value(id, name string) (wakeValue, error) {
	k, err := w.driver(id, registry.QUERY_VALUE)
	if err != nil {
		return wakeValue{}, err
	}
	defer k.Close()
	return readString(k, name)
}

// locked: "Allow the computer to turn off this device" mati, jadi izin membangunkan PC ikut terkunci mati.
func (w winWake) locked(id string) bool {
	k, err := w.driver(id, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	n, _, err := k.GetIntegerValue(idleVal)
	return err == nil && n&idleOff == idleOff
}

// state = "on" / "off" menurut nilai setelan name, atau menurut bawaan drivernya; "" bila driver itu tidak mengenal setelannya.
func (w winWake) state(id, name string) string {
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

func (w winWake) facts() (f wakeFacts) {
	armed, err1 := sysTool("powercfg", "/devicequery", "wake_armed")
	able, err2 := sysTool("powercfg", "/devicequery", "wake_programmable")
	for _, c := range physCards() {
		switch {
		case err1 != nil || err2 != nil:
		case inDevList(armed, c.Dev):
			c.Wake = "on"
		case inDevList(able, c.Dev):
			c.Wake = "off"
		default:
			c.Wake = "no"
		}
		c.Magic, c.Any, c.Locked = w.state(c.ID, magicVal), w.state(c.ID, patternVal), w.locked(c.ID)
		f.Cards = append(f.Cards, c)
	}
	caps, _ := powerCaps()
	f.Sleep, f.Standby = caps.sleep && !caps.standby, caps.standby
	f.Fast = "no"
	if caps.hiber {
		if v, err := w.fast(); err == nil && v.Set {
			f.Fast = "on"
			if v.V == "0" {
				f.Fast = "off"
			}
		}
	}
	f.Timer = wakeTimersAllowed()
	return f
}

// netDevices menjalankan f untuk tiap perangkat jaringan yang terpasang, sampai f menjawab false. id = GUID adapternya.
func netDevices(f func(set windows.DevInfo, d *windows.DevInfoData, id, inst string) bool) error {
	set, err := windows.SetupDiGetClassDevsEx(&netClass, "", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return err
	}
	defer set.Close()
	for i := 0; ; i++ {
		d, err := set.EnumDeviceInfo(i)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return nil
		}
		if err != nil {
			return err
		}
		h, err := set.OpenDevRegKey(d, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DRV, windows.KEY_QUERY_VALUE)
		if err != nil {
			continue
		}
		id, _, err := registry.Key(h).GetStringValue("NetCfgInstanceId")
		windows.RegCloseKey(h)
		if err != nil {
			continue
		}
		if inst, _ := set.DeviceInstanceID(d); !f(set, d, id, inst) {
			return nil
		}
	}
}

// physCards = kartu jaringan fisik PC ini (wakeCards). Kabel lebih dulu.
func physCards() []wakeCard { return wakeCards(cardRows(), cardInst) }

// cardRows = semua antarmuka jaringan Windows. GetAdaptersAddresses tidak dipakai di sini: tanpa diminta ia melewatkan kartu yang tidak
// memegang protokol IP, seperti kartu fisik di bawah switch Hyper-V.
func cardRows() (out []cardRow) {
	var t *windows.MibIfTable2
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormal, &t); err != nil {
		logRare("siapkan bangun: daftar kartu jaringan: %v", err)
		return nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(t))
	const filterInterface = 1 << 1 // InterfaceAndOperStatusFlags.FilterInterface
	for _, r := range unsafe.Slice(&t.Table[0], t.NumEntries) {
		if r.OperStatus == windows.IfOperStatusNotPresent {
			continue // dimatikan di Device Manager, atau sedang dimulai ulang (restart menunggu kartunya kembali)
		}
		out = append(out, cardRow{ifType: r.Type, filter: r.InterfaceAndOperStatusFlags&filterInterface != 0,
			wakeCard: wakeCard{ID: r.InterfaceGuid.String(), Name: windows.UTF16ToString(r.Alias[:]), Dev: windows.UTF16ToString(r.Description[:]),
				Up: r.OperStatus == windows.IfOperStatusUp, mac: net.HardwareAddr(r.PhysicalAddress[:min(r.PhysicalAddressLength, windows.IF_MAX_PHYS_ADDRESS_LENGTH)]).String()}})
	}
	return out
}

// powerCaps menanyakan ke Windows keadaan tidur yang ada di PC ini.
func powerCaps() (sysPower, error) {
	var b [128]byte
	const systemPowerCapabilities = 4
	if r, _, _ := procPowerInfo.Call(systemPowerCapabilities, 0, 0, uintptr(unsafe.Pointer(&b[0])), 76); r != 0 {
		return sysPower{}, fmt.Errorf("CallNtPowerInformation: %w", windows.NTStatus(r))
	}
	return parsePowerCaps(b[:76]), nil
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

func (w winWake) setValue(id, name string, v wakeValue) error {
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

func (w winWake) setWake(c wakeCard, on bool) error {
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

// restart memulai ulang kartu id seperti "Disable" lalu "Enable" di Device Manager, supaya drivernya membaca setelannya lagi.
func (winWake) restart(id string) (reboot bool, err error) {
	done := errors.New("perangkatnya tidak ditemukan")
	if err := netDevices(func(set windows.DevInfo, d *windows.DevInfoData, got, _ string) bool {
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
		if _, ok := (wakeFacts{Cards: physCards()}).card(id); ok {
			return reboot, nil
		}
	}
	return reboot, errors.New("kartunya belum kembali sesudah 15 detik")
}

func (w winWake) fast() (wakeValue, error) {
	k, err := registry.OpenKey(w.root, w.fastKey, registry.QUERY_VALUE)
	if err != nil {
		return wakeValue{}, err
	}
	defer k.Close()
	n, _, err := k.GetIntegerValue(fastVal)
	if errors.Is(err, registry.ErrNotExist) {
		return wakeValue{}, nil
	}
	return wakeValue{true, strconv.FormatUint(n, 10)}, err
}

func (w winWake) setFast(v wakeValue) error {
	k, err := registry.OpenKey(w.root, w.fastKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	n, err := strconv.ParseUint(v.V, 10, 32)
	if !v.Set || err != nil {
		return errors.New("nilai semulanya tidak ada")
	}
	return k.SetDWordValue(fastVal, uint32(n))
}

func readWakeOld(d *safeDir) (o wakeOld, err error) {
	b, err := d.read(wakeOldFile, wakeStepMax)
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &o)
	}
	return o, err
}

func (winWake) load() (wakeOld, error) { return readWakeOld(svcData) }

func (winWake) save(o wakeOld) error {
	b, _ := json.Marshal(o)
	return svcData.replace(wakeOldFile, string(b))
}

func (winWake) forget() error { return svcData.remove(wakeOldFile) }

// restoreWakeCards dijalankan "service uninstall", yang sudah membuka folder data layanan.
func restoreWakeCards() {
	if err := restoreWake(wakeHKLM); err != nil {
		log.Printf("setelan semula kartu jaringan: %v", err)
	}
}

// setupWake = "setup wake": langkah Administrator yang diminta aplikasi (winWake.admin). Laporannya dibaca halaman lewat
// berkas, seperti hasil pemasangan layanan.
func setupWake(args []string, sys wakeSys) error {
	tok, s, err := parseWakeStep(args)
	d := wakeDone{Undo: s.Undo, Changed: []wakeChange{}}
	switch {
	case err != nil:
		d.Error = err.Error()
	case !isElevated():
		d.Error = "perlu hak Administrator"
	default:
		d = runWakeStep(sys, s, time.Now())
	}
	text := wakeStepText(tok, d)
	log.Printf("setup wake: %s", text[len(tok)+1:])
	if err := svcData.overwrite(wakeStepFile, text); err != nil {
		log.Printf("setup wake: laporannya tidak tertulis: %v", err)
	}
	if d.Error != "" {
		return errors.New(d.Error)
	}
	return nil
}

// ---------------- di aplikasi ----------------

func (winWake) old() wakeOld {
	d := readSvcDir()
	defer d.close()
	o, err := readWakeOld(d)
	if err != nil && d != nil {
		log.Printf("siapkan bangun: catatan nilai semula tidak terbaca: %v", err)
	}
	return o
}

func (winWake) admin(args string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, utf16("runas"), utf16(exe), utf16(args), nil, 0)
}

func (winWake) stepResult(tok string) string { return readInstallFile(wakeStepFile, tok) }

// arm memasang pengatur waktu Windows yang membangunkan PC ini.
func (winWake) arm(at time.Time) (func(), bool) {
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

func (winWake) sleep() error { return sleepPC() }

// off mematikan PC ini seperti Start › Shut down: dengan Fast Startup menyala, lewat Fast Startup juga.
func (winWake) off(fast bool) error {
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

func (winWake) events(since int64) []wakeEvent {
	out, err := sysTool("wevtutil", "qe", "System", "/q:"+wakeLogQuery(since), "/f:xml", "/rd:false", "/c:100")
	ev := parseWakeLog([]byte(out))
	if err != nil && len(ev) == 0 {
		log.Printf("uji bangun: log Windows tidak terbaca: %v", err)
		// tanpa log: kapan Windows mulai menurut penghitungnya sendiri (tidak berubah bila lewat Fast Startup)
		ev = append(ev, wakeEvent{Source: evBoot, ID: 27, At: time.Now().Add(-windows.DurationSinceBoot()).Unix()})
	}
	return ev
}

// beforeScreenSleep = persiapan tidur (suspendWatch.suspend) sebelum screenSleep; diisi watchPower.
var beforeScreenSleep = func() {}

// sleepPC menidurkan PC ini. Kembali sesudah PC bangun lagi, kecuali di PC yang hanya punya Modern Standby (screenSleep).
func sleepPC() error {
	if os.Getenv("BD_POWER_DRYRUN") != "" {
		return errors.New("dry-run")
	}
	if caps, err := powerCaps(); err == nil && caps.screenSleep() {
		screenSleep()
		return nil
	}
	enableShutdownPrivilege()
	if r, _, err := procSetSuspendState.Call(0, 0, 0); r == 0 {
		return fmt.Errorf("SetSuspendState: %w", err)
	}
	return nil
}

// screenSleep memulai Modern Standby dengan mematikan layar. Sesinya diakhiri dulu, seperti sebelum tidur biasa: selama ada sesi,
// PC ini dijaga menyala, dan kabar tidur dari Windows bisa baru datang lama sesudah layarnya mati.
func screenSleep() {
	beforeScreenSleep()
	log.Printf("daya: PC ini memakai Modern Standby, layarnya dimatikan supaya ia tidur")
	monitorPower(2) // mati
}

// newWakePrep menyiapkan /api/local/wakeprep, dan menilai uji Shut down yang baru saja selesai.
func (h *Host) newWakePrep() *wakePrep {
	t := newWakeTester(wakeHKLM, filepath.Join(appDataDir(), "wake.json"), func() (wakeApp, string, []string) {
		h.mu.Lock()
		id := h.cfg.ID
		h.mu.Unlock()
		return wakeApp{hub: h.acctHub, conf: h.wolConf(homeNow()), send: sendMagic, reg: h.hubWS.Load() != nil}, id, h.wakeMacs()
	})
	t.again = h.hubReconnect
	wakeTest.Store(t)
	go func() {
		defer guard("uji bangun")
		t.resume()
	}()
	return &wakePrep{sys: wakeHKLM, test: t}
}
