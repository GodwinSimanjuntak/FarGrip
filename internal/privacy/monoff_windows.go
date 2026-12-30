package privacy

// Monitor PC ini untuk monoff.go: daftar dan cara tersambungnya dari Windows (QueryDisplayConfig), perintahnya lewat DDC/CI (dxva2.dll), dan
// kecerahan layar laptop lewat WMI. Semuanya hanya dijalankan proses "FarGrip.exe monitor" (RunMonitors): monitor atau drivernya bisa lama
// tidak menjawab.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/media"
	"fargrip/internal/winapi"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

var (
	procDcSizes     = winapi.User32.NewProc("GetDisplayConfigBufferSizes")
	procDcQuery     = winapi.User32.NewProc("QueryDisplayConfig")
	procDcInfo      = winapi.User32.NewProc("DisplayConfigGetDeviceInfo")
	procModeNow     = winapi.User32.NewProc("EnumDisplaySettingsExW")
	procModeSet     = winapi.User32.NewProc("ChangeDisplaySettingsExW")
	dxva2           = windows.NewLazySystemDLL("dxva2.dll")
	procPhysCount   = dxva2.NewProc("GetNumberOfPhysicalMonitorsFromHMONITOR")
	procPhysList    = dxva2.NewProc("GetPhysicalMonitorsFromHMONITOR")
	procPhysFree    = dxva2.NewProc("DestroyPhysicalMonitors")
	procVcpGet      = dxva2.NewProc("GetVCPFeatureAndVCPFeatureReply")
	procVcpSet      = dxva2.NewProc("SetVCPFeature")
	procShutdownPar = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetProcessShutdownParameters")
)

// ---------- susunan layar menurut Windows ----------

// dcPath = DISPLAYCONFIG_PATH_INFO: satu monitor yang aktif (Dst) dan layar Windows yang ditampilkannya (Src).
type dcPath struct {
	SrcAdapter                                  windows.LUID
	SrcID, SrcMode, SrcStatus                   uint32
	DstAdapter                                  windows.LUID
	DstID, DstMode, Tech                        uint32
	Rotation, Scaling, RateNum, RateDen, ScanUp uint32
	Available                                   int32
	DstStatus, Flags                            uint32
}

type dcHead struct { // DISPLAYCONFIG_DEVICE_INFO_HEADER
	Type, Size uint32
	Adapter    windows.LUID
	ID         uint32
}

type dcSource struct { // DISPLAYCONFIG_SOURCE_DEVICE_NAME
	dcHead
	GDI [32]uint16
}

type dcTarget struct { // DISPLAYCONFIG_TARGET_DEVICE_NAME
	dcHead
	Flags, Tech  uint32
	Mfr, Product uint16
	Connector    uint32
	Friendly     [64]uint16
	Path         [128]uint16
}

type physMonitor struct { // PHYSICAL_MONITOR
	Handle uintptr
	Desc   [128]uint16
}

// ukuran yang diharapkan Windows; yang salah gagal dikompilasi
var (
	_ [72]byte  = [unsafe.Sizeof(dcPath{})]byte{}
	_ [84]byte  = [unsafe.Sizeof(dcSource{})]byte{}
	_ [420]byte = [unsafe.Sizeof(dcTarget{})]byte{}
	_ [264]byte = [unsafe.Sizeof(physMonitor{})]byte{}
)

const techVirtual = 17 // INDIRECT_VIRTUAL: layar buatan program, tidak ada monitornya

// monAt = di mana sebuah monitor sekarang: layar Windows-nya, dan urutannya di antara monitor yang menampilkan layar yang sama.
type monAt struct {
	gdi string
	i   int
}

// winMonitors = monitor yang sebenarnya.
type winMonitors struct{ at map[string]monAt }

func (w *winMonitors) list() ([]monDev, error) {
	paths, _, err := queryDisplays(qdcActive)
	if err != nil {
		return nil, err
	}
	w.at = map[string]monAt{}
	same := map[string][]int{} // layar Windows -> monitornya di out; lebih dari satu bila layarnya digandakan
	var out []monDev
	for _, p := range paths {
		if p.Tech == techVirtual {
			continue
		}
		src := dcSource{dcHead: dcHead{Type: 1, Size: uint32(unsafe.Sizeof(dcSource{})), Adapter: p.SrcAdapter, ID: p.SrcID}}
		if r, _, _ := procDcInfo.Call(uintptr(unsafe.Pointer(&src))); r != 0 {
			return nil, syscall.Errno(r)
		}
		dst := targetOf(p) // tanpa namanya monitor itu tetap bisa diatur
		if virtTarget(windows.UTF16ToString(dst.Path[:])) {
			continue
		}
		gdi, name, key := windows.UTF16ToString(src.GDI[:]), windows.UTF16ToString(dst.Friendly[:]), windows.UTF16ToString(dst.Path[:])
		if name == "" {
			name = "monitor"
		}
		if key == "" {
			key = fmt.Sprintf("%s#%d", gdi, p.DstID)
		}
		w.at[key] = monAt{gdi, len(same[gdi])}
		same[gdi] = append(same[gdi], len(out))
		out = append(out, monDev{Key: key, Name: name + " (" + monLink(p.Tech) + ")", Kind: monKindOf(p.Tech)})
	}
	for _, l := range same {
		// Pada layar yang digandakan tidak pasti monitor mana yang menerima perintahnya, jadi semuanya harus boleh dimatikan.
		if len(l) > 1 && slices.ContainsFunc(l, func(i int) bool { return out[i].Kind == monDim }) {
			for _, i := range l {
				if out[i].Kind == monCable {
					out[i].Kind = monDim
				}
			}
		}
	}
	return out, nil
}

// monLink = cara monitornya tersambung, untuk log.
func monLink(tech uint32) string {
	switch tech {
	case 0:
		return "VGA"
	case 4:
		return "DVI"
	case 5:
		return "HDMI"
	case 10, 18:
		return "DisplayPort"
	case 15:
		return "nirkabel"
	}
	if monKindOf(tech) == monPanel {
		return "layar laptop"
	}
	return fmt.Sprintf("sambungan %d", int32(tech))
}

// ---------- DDC/CI ----------

var (
	monHandles  map[string]uintptr // diisi monHandleCB, hanya di utas RunMonitors
	monHandleCB = syscall.NewCallback(func(h, hdc, r, lp uintptr) uintptr {
		var mi winapi.MonitorInfoEx
		mi.Size = uint32(unsafe.Sizeof(mi))
		if ok, _, _ := winapi.ProcGetMonitorInfo.Call(h, uintptr(unsafe.Pointer(&mi))); ok != 0 {
			monHandles[windows.UTF16ToString(mi.Device[:])] = h
		}
		return 1
	})
)

// phys menjalankan f dengan pegangan monitor d.
func (w *winMonitors) phys(d monDev, f func(h uintptr) error) error {
	at, ok := w.at[d.Key]
	if !ok {
		return errors.New("tidak ada lagi")
	}
	monHandles = map[string]uintptr{}
	winapi.ProcEnumDisplayMons.Call(0, 0, monHandleCB, 0)
	hm := monHandles[at.gdi]
	if hm == 0 {
		return errors.New("layarnya tidak ditemukan")
	}
	var n uint32
	if r, _, err := procPhysCount.Call(hm, uintptr(unsafe.Pointer(&n))); r == 0 {
		return err
	}
	if at.i >= int(n) {
		return fmt.Errorf("Windows hanya mengenal %d monitor di sana", n)
	}
	list := make([]physMonitor, n)
	if r, _, err := procPhysList.Call(hm, uintptr(n), uintptr(unsafe.Pointer(&list[0]))); r == 0 {
		return err
	}
	defer procPhysFree.Call(uintptr(n), uintptr(unsafe.Pointer(&list[0])))
	return f(list[at.i].Handle)
}

func (w *winMonitors) get(d monDev, code byte) (v uint32, err error) {
	if d.Kind == monPanel {
		if code != vcpLight {
			return 0, windows.ERROR_NOT_SUPPORTED
		}
		return panelLight(nil)
	}
	err = w.phys(d, func(h uintptr) error {
		var kind, top uint32
		if r, _, err := procVcpGet.Call(h, uintptr(code), uintptr(unsafe.Pointer(&kind)), uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&top))); r == 0 {
			return err
		}
		return nil
	})
	if code == vcpPower {
		v &= 0xFF // byte atasnya tidak berarti, dan sebagian monitor mengisinya
	}
	return v, err
}

func (w *winMonitors) set(d monDev, code byte, v uint32) error {
	if d.Kind == monPanel {
		if code != vcpLight {
			return windows.ERROR_NOT_SUPPORTED
		}
		b := uint8(min(v, 100))
		_, err := panelLight(&b)
		return err
	}
	return w.phys(d, func(h uintptr) error {
		if r, _, err := procVcpSet.Call(h, uintptr(code), uintptr(v)); r == 0 {
			return err
		}
		return nil
	})
}

// refresh memasang mode layar yang sama sekali lagi: sinyalnya terputus sesaat.
func (w *winMonitors) refresh(d monDev) {
	at, ok := w.at[d.Key]
	if !ok {
		return
	}
	var mode [55]uint32 // DEVMODEW, 220 byte
	mode[17] = 220      // dmSize
	name := uintptr(unsafe.Pointer(winapi.Utf16(at.gdi)))
	if r, _, _ := procModeNow.Call(name, 0xFFFFFFFF /* ENUM_CURRENT_SETTINGS */, uintptr(unsafe.Pointer(&mode[0])), 0); r == 0 {
		return
	}
	if r, _, _ := procModeSet.Call(name, uintptr(unsafe.Pointer(&mode[0])), 0, 0x40000000 /* CDS_RESET */, 0); r != 0 {
		log.Printf("%s: sinyalnya tidak bisa disegarkan (%d)", d.Name, int32(r))
	}
}

// ---------- layar laptop ----------

// panelLight membaca kecerahan layar laptop, dalam persen, atau mengaturnya bila set diisi.
func panelLight(set *uint8) (cur uint32, err error) {
	obj, err := oleutil.CreateObject("WbemScripting.SWbemLocator")
	if err != nil {
		return 0, err
	}
	defer obj.Release()
	loc, err := obj.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return 0, err
	}
	defer loc.Release()
	sv, err := oleutil.CallMethod(loc, "ConnectServer", ".", `root\WMI`)
	if err != nil {
		return 0, err
	}
	srv := sv.ToIDispatch()
	defer srv.Release()
	class := "WmiMonitorBrightness"
	if set != nil {
		class = "WmiMonitorBrightnessMethods"
	}
	rv, err := oleutil.CallMethod(srv, "ExecQuery", "SELECT * FROM "+class+" WHERE Active=TRUE")
	if err != nil {
		return 0, err
	}
	rows := rv.ToIDispatch()
	defer rows.Release()
	cv, err := oleutil.GetProperty(rows, "Count")
	if err != nil {
		return 0, err
	}
	err = windows.ERROR_NOT_SUPPORTED
	for i := range int(cv.Val) {
		iv, e := oleutil.CallMethod(rows, "ItemIndex", i)
		if e != nil {
			return 0, e
		}
		item := iv.ToIDispatch()
		if set != nil {
			_, err = oleutil.CallMethod(item, "WmiSetBrightness", int16(0), int16(*set))
		} else if v, e := oleutil.GetProperty(item, "CurrentBrightness"); e != nil {
			err = e
		} else {
			cur, err = uint32(v.Val&0xFF), nil
		}
		item.Release()
	}
	return cur, err
}

// ---------- catatan di disk ----------

func monNotePath() string { return config.ConfigSide("monitor-off.json") }

// monNoteWait = lama menunggu pemegang sebelumnya selesai menyalakan monitornya.
const monNoteWait = 20 * time.Second

// monFile = catatannya, dipegang sendirian selama monitornya dipegang: dua FarGrip di PC ini tidak bekerja pada monitor yang sama.
type monFile struct {
	f    *os.File
	path string
}

func openMonNote(path string, wait time.Duration) (*monFile, monNote, error) {
	var note monNote
	os.MkdirAll(filepath.Dir(path), 0o700)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, note, err
	}
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			n := &monFile{os.NewFile(uintptr(h), path), path}
			if b, err := io.ReadAll(n.f); err == nil {
				json.Unmarshal(b, &note) // yang rusak dianggap kosong
			}
			return n, note, nil
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || time.Now().After(end) {
			return nil, note, err
		}
	}
}

func (n *monFile) save(v monNote) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := n.f.WriteAt(b, 0); err != nil {
		return err
	}
	if err := n.f.Truncate(int64(len(b))); err != nil {
		return err
	}
	return n.f.Sync()
}

// done melepasnya, dan membuangnya bila tidak ada yang perlu diingat.
func (n *monFile) done(v monNote) {
	n.f.Close()
	if len(v.Marks) == 0 && len(v.Lost) == 0 {
		os.Remove(n.path) // gagal bila pemegang yang baru sudah membukanya
	}
}

// monNoteLeft: ada monitor yang belum dikembalikan, dan tidak ada yang sedang mengerjakannya.
func monNoteLeft(path string) bool {
	var note monNote
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, &note) == nil && len(note.Marks) > 0
}

// ---------- proses pemegangnya ----------

const (
	monHeal  = "pulih"
	monBlind = '!' // masukan: gambar layar virtualnya tidak sampai ke sesi
)

// RunMonitors = "FarGrip.exe monitor": mematikan monitor PC ini dan memegangnya. Satu baris masukan = layarnya berubah; masukan yang tertutup
// = nyalakan lagi, lalu selesai. "FarGrip.exe monitor pulih" hanya mengerjakan catatan yang tertinggal.
func RunMonitors(args []string) {
	runtime.LockOSThread()
	ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	procShutdownPar.Call(0x100, 1) // Windows mengakhirinya sesudah FarGrip, jadi monitornya sempat dinyalakan
	serveMonitors(args, &winMonitors{}, &winVirt{make: askVirt})
}

func serveMonitors(args []string, hw monHW, virt virtHW) {
	log.SetFlags(0)
	file, note, err := openMonNote(monNotePath(), monNoteWait)
	if err != nil {
		log.Printf("catatannya tidak bisa dibuka: %v", err)
		os.Exit(1)
	}
	poke, blind, gone := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	m := newMonDark(hw, note, file.save, func(d time.Duration) bool {
		select {
		case <-gone:
			return false
		case <-time.After(d):
		}
		select { // d habis bersamaan
		case <-gone:
			return false
		default:
			return true
		}
	})
	if len(args) > 0 && args[0] == monHeal {
		m.on()
	} else {
		go func() {
			defer close(gone)
			for r := bufio.NewReader(os.Stdin); ; {
				b, err := r.ReadByte()
				if err != nil {
					return
				}
				to := poke
				if b == monBlind {
					to = blind
				}
				select {
				case to <- struct{}{}:
				default:
				}
			}
		}()
		out := json.NewEncoder(os.Stdout)
		m.virt = virt
		m.hold(poke, blind, gone, func(r MonReport) { out.Encode(r) })
	}
	file.done(m.note)
}

// Monitors = "Matikan layar" di PC ini. Var karena tes menggantinya.
var Monitors = &MonSwitch{Start: startMonHolder, Heal: HealMonitors}

// Sinyal yang kembali membangunkan monitor yang dimatikan "Matikan layar" (display_windows.go).
func init() { media.OnScreenLit = func() { Monitors.Again() } }

// monLetGo = paling lama pemegangnya ditunggu menyalakan monitornya; sesudah itu ia dianggap macet.
const monLetGo = 40 * time.Second

func monCommand(args ...string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, append([]string{"monitor"}, args...)...)
	winapi.HideWindow(cmd)
	return cmd, nil
}

// monProc = pemegangnya, dilihat dari FarGrip. Tidak masuk JobAssign: ia harus tetap jalan sesudah FarGrip berhenti.
type monProc struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	done chan struct{}
}

func startMonHolder(say func(MonReport)) (MonHolder, error) {
	cmd, err := monCommand()
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &monProc{cmd, in, make(chan struct{})}
	if err := p.run(func() {
		dec := json.NewDecoder(out)
		for {
			var r MonReport
			if err := dec.Decode(&r); err != nil {
				break
			}
			say(r)
		}
		io.Copy(io.Discard, out)
	}); err != nil {
		return nil, err
	}
	return p, nil
}

// run menjalankan prosesnya; read membaca keluarannya sampai habis. Yang ditulisnya ke log masuk log FarGrip.
func (p *monProc) run(read func()) error {
	logs, err := p.cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := p.cmd.Start(); err != nil {
		return err
	}
	go func() {
		defer close(p.done)
		defer common.Guard("pemegang monitor")
		var wg sync.WaitGroup
		wg.Go(func() {
			for s := bufio.NewScanner(logs); s.Scan(); {
				log.Printf("monitor: %s", s.Text())
			}
		})
		read()
		wg.Wait()
		p.cmd.Wait()
	}()
	return nil
}

func (p *monProc) Poke()                  { p.in.Write([]byte{'\n'}) }
func (p *monProc) Blind()                 { p.in.Write([]byte{monBlind}) }
func (p *monProc) Ended() <-chan struct{} { return p.done }

func (p *monProc) Release() bool {
	p.in.Close()
	return p.let(monLetGo)
}

// let menunggu prosesnya berakhir, paling lama d; sesudah itu ia dihentikan (false).
func (p *monProc) let(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
	}
	log.Printf("monitor: pemegangnya belum selesai dalam %v, dihentikan", d)
	p.cmd.Process.Kill()
	common.WaitClosed(p.done, 2*time.Second)
	return false
}

// HealMonitors mengembalikan monitor yang tertinggal mati atau redup karena pemegangnya dihentikan paksa.
func HealMonitors() {
	if !monNoteLeft(monNotePath()) {
		return
	}
	log.Printf("monitor: sisa \"Matikan layar\" yang terputus dikembalikan")
	cmd, err := monCommand(monHeal)
	if err == nil {
		p := &monProc{cmd: cmd, done: make(chan struct{})}
		if err = p.run(func() {}); err == nil {
			p.let(monLetGo)
		}
	}
	if err != nil {
		log.Printf("monitor: tidak bisa dikembalikan: %v", err)
	}
}
