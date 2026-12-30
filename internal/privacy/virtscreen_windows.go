package privacy

// Susunan layar Windows untuk virtscreen.go (QueryDisplayConfig dan SetDisplayConfig). Semuanya dikerjakan proses pemegang monitornya
// ("FarGrip.exe monitor"), sebagai pengguna biasa; layar virtualnya dibuat agen SYSTEM (virtdriver_windows.go).

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/install"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	procDcSet     = winapi.User32.NewProc("SetDisplayConfig")
	procDcSetInfo = winapi.User32.NewProc("DisplayConfigSetDeviceInfo")
	procEnumDisps = winapi.User32.NewProc("EnumDisplayDevicesW")
)

const (
	qdcAll    = 1 // QDC_ALL_PATHS: juga yang bisa dipakai tetapi sedang tidak
	qdcActive = 2 // QDC_ONLY_ACTIVE_PATHS

	// SDC_APPLY | SDC_USE_SUPPLIED_DISPLAY_CONFIG | SDC_ALLOW_CHANGES, tanpa SDC_SAVE_TO_DATABASE: Windows tidak mengingatnya
	sdcTemporary = 0x80 | 0x20 | 0x400
	// SDC_APPLY | SDC_USE_DATABASE_CURRENT: susunan yang diingat Windows untuk monitor yang ada sekarang
	sdcRemembered = 0x80 | 0x0F

	dcNoMode = 0xFFFFFFFF // DISPLAYCONFIG_PATH_MODE_IDX_INVALID
)

// dcMode = DISPLAYCONFIG_MODE_INFO. Isinya hanya dibaca untuk layar Windows (Type 1, src).
type dcMode struct {
	Type, ID uint32
	Adapter  windows.LUID
	union    [6]uint64
}

type dcSrcMode struct { // DISPLAYCONFIG_SOURCE_MODE
	W, H, Format uint32
	X, Y         int32
}

func (m *dcMode) src() *dcSrcMode { return (*dcSrcMode)(unsafe.Pointer(&m.union)) }

type dcScaleGet struct { // skala tampilan, berupa langkah dari yang disarankan Windows. Tidak didokumentasikan; dipakai Settings sendiri
	dcHead
	Min, Cur, Max int32
}

type dcScaleSet struct {
	dcHead
	Rel int32
}

type displayDevice struct { // DISPLAY_DEVICEW
	Size    uint32
	Name    [32]uint16
	Adapter [128]uint16
	Flags   uint32
	ID, Key [128]uint16
}

var (
	_ [64]byte  = [unsafe.Sizeof(dcMode{})]byte{}
	_ [20]byte  = [unsafe.Sizeof(dcSrcMode{})]byte{}
	_ [32]byte  = [unsafe.Sizeof(dcScaleGet{})]byte{}
	_ [24]byte  = [unsafe.Sizeof(dcScaleSet{})]byte{}
	_ [840]byte = [unsafe.Sizeof(displayDevice{})]byte{}
)

// queryDisplays = susunan layar PC ini.
func queryDisplays(what uintptr) ([]dcPath, []dcMode, error) {
	for range 5 { // susunannya bisa berubah di antara kedua panggilan
		var np, nm uint32
		if r, _, _ := procDcSizes.Call(what, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&nm))); r != 0 {
			return nil, nil, syscall.Errno(r)
		}
		if np == 0 {
			return nil, nil, nil
		}
		paths, modes := make([]dcPath, np), make([]dcMode, nm+1)
		r, _, _ := procDcQuery.Call(what, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&paths[0])), uintptr(unsafe.Pointer(&nm)), uintptr(unsafe.Pointer(&modes[0])), 0)
		switch syscall.Errno(r) {
		case 0:
			return paths[:np], modes[:nm], nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
		default:
			return nil, nil, syscall.Errno(r)
		}
	}
	return nil, nil, windows.ERROR_INSUFFICIENT_BUFFER
}

func setDisplays(paths []dcPath, modes []dcMode, how uintptr) error {
	var p, m uintptr
	if len(paths) > 0 {
		p = uintptr(unsafe.Pointer(&paths[0]))
	}
	if len(modes) > 0 {
		m = uintptr(unsafe.Pointer(&modes[0]))
	}
	if r, _, _ := procDcSet.Call(uintptr(len(paths)), p, uintptr(len(modes)), m, how); r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

// targetOf = monitor di ujung p, menurut Windows.
func targetOf(p dcPath) dcTarget {
	dst := dcTarget{dcHead: dcHead{Type: 2, Size: uint32(unsafe.Sizeof(dcTarget{})), Adapter: p.DstAdapter, ID: p.DstID}}
	procDcInfo.Call(uintptr(unsafe.Pointer(&dst)))
	return dst
}

// virtTarget: monitor dengan jalur perangkat ini buatan Virtual Display Driver.
func virtTarget(key string) bool { return strings.Contains(strings.ToUpper(key), vddMonitor) }

func (p dcPath) virt() bool { d := targetOf(p); return virtTarget(windows.UTF16ToString(d.Path[:])) }

// findVirt = jalan ke layar virtualnya; yang sedang dipakai didahulukan.
func findVirt() (path dcPath, ok bool) {
	paths, _, err := queryDisplays(qdcAll)
	if err != nil {
		log.Printf("susunan layarnya tidak terbaca: %v", err)
		return path, false
	}
	type target struct {
		a  windows.LUID
		id uint32
	}
	known := map[target]bool{} // satu monitor muncul di banyak jalan
	for _, p := range paths {
		if p.Available == 0 {
			continue
		}
		t := target{p.DstAdapter, p.DstID}
		is, seen := known[t]
		if !seen {
			is = p.virt()
			known[t] = is
		}
		if is && (!ok || p.Flags&1 != 0) {
			path, ok = p, true
		}
	}
	return path, ok
}

// realCount = banyaknya monitor asli yang sedang menampilkan desktop.
func realCount() (n int, err error) {
	paths, _, err := queryDisplays(qdcActive)
	for _, p := range paths {
		if !p.virt() {
			n++
		}
	}
	return n, err
}

// winVirt = virtHW yang sebenarnya.
type winVirt struct {
	make  func(virtMode) (io.Closer, error) // membuat layar virtualnya; ia ada sampai ditutup
	made  io.Closer
	paths []dcPath // susunan sebelum dipindah
	modes []dcMode
	real  int // monitor asli di susunan itu
	mode  virtMode
	scale int  // skala tampilan monitor utamanya, dalam persen; 0 = tidak diketahui
	sized bool // skalanya sudah dipasang di layar virtualnya
}

func (v *winVirt) need() string {
	switch _, there := findVirt(); {
	case there: // sudah ada, juga bila orangnya sendiri yang memasang driver itu
		return ""
	case !hasVirtFiles() || !virtArch():
		return needNever
	case !agentTakesUs():
		return needService
	case !virtInstalled():
		return needSetup
	}
	return ""
}

// agentTakesUs: agennya jalan, dan menerima exe ini. Dicoba langsung: proses ini tidak menjalankan WatchExes, jadi di sini ServiceStale tidak
// tahu apakah layanannya versi lain.
func agentTakesUs() bool {
	if !agent.AgentUsable() {
		return false
	}
	_, err := agent.AgentVersion()
	return err == nil
}

const (
	virtMade = 40 * time.Second // paling lama menunggu agen membuat perangkatnya
	virtSeen = 40 * time.Second // lalu Windows mengenal monitornya; yang pertama kali memasang drivernya dulu
	virtCalm = 3 * time.Second  // lalu Windows memakainya sendiri; kalau tidak, ia memang tidak akan melakukannya
	virtGone = 8 * time.Second  // paling lama menunggu Windows menyalakan monitor aslinya
)

func (v *winVirt) open() error {
	if agent.OnSecureDesktop() { // Windows akan menolak only
		return errVirtLater
	}
	var err error
	if v.paths, v.modes, err = queryDisplays(qdcActive); err != nil {
		return fmt.Errorf("susunan layarnya tidak terbaca: %w", err)
	}
	v.real, v.sized = 0, false
	for _, p := range v.paths {
		if !p.virt() {
			v.real++
		}
	}
	if v.real == 0 {
		return errors.New("tidak ada monitor asli")
	}
	v.mode, v.scale = mainDisplay(v.paths, v.modes)
	if _, there := findVirt(); there {
		return nil
	}
	if v.made, err = v.make(v.mode); err != nil {
		return err
	}
	var seen time.Time
	for end := time.Now().Add(virtSeen); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		path, there := findVirt()
		switch {
		case !there:
		case path.Flags&1 != 0: // Windows sudah memperluas desktopnya ke sana, jadi tidak menyusunnya lagi sesudah only
			return nil
		case seen.IsZero():
			seen = time.Now()
		case time.Since(seen) > virtCalm:
			return nil
		}
	}
	return errors.New("Windows tidak menampilkan layar virtualnya")
}

// askVirt meminta layar virtualnya ke agen SYSTEM; ia ada selama pipanya terbuka.
func askVirt(m virtMode) (io.Closer, error) {
	f, err := agent.AgentOpen(agent.AgentHello{Role: "layar", Act: virtOpen, W: m.W, H: m.H, FPS: m.Hz, GPU: m.GPU}, install.AgentBusyWait)
	if err != nil {
		return nil, fmt.Errorf("layanan FarGrip tidak menjawab: %w", err)
	}
	if err := VirtAnswer(f, virtMade); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// VirtAnswer membaca jawaban agen (virtReply), paling lama wait.
func VirtAnswer(f *os.File, wait time.Duration) error {
	f.SetReadDeadline(time.Now().Add(wait))
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		return fmt.Errorf("layanan FarGrip tidak menjawab: %w", err)
	}
	f.SetReadDeadline(time.Time{})
	var r virtReply
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		return err
	}
	if r.Err != "" {
		return errors.New(r.Err)
	}
	return nil
}

func (v *winVirt) lit() (n, all int, err error) {
	path, there := findVirt()
	if !there {
		return v.real, v.real, errVirtGone
	}
	n, err = realCount()
	if err != nil || path.Flags&1 == 0 { // desktopnya tidak di sana
		return v.real, v.real, err
	}
	if n == 0 && !v.sized {
		v.sized = true
		setScale(path, v.scale)
	}
	return min(n, v.real), v.real, nil
}

func (v *winVirt) only() error {
	path, there := findVirt()
	if !there {
		return errVirtGone
	}
	return v.apply(path)
}

// apply menjadikan layar virtual di path satu-satunya layar, sebesar monitor yang digantikannya.
func (v *winVirt) apply(path dcPath) error {
	path.Flags = 1 // DISPLAYCONFIG_PATH_ACTIVE
	path.SrcMode, path.DstMode = 0, dcNoMode
	path.Rotation, path.Scaling, path.ScanUp = 1, 128, 1 // IDENTITY, PREFERRED, PROGRESSIVE: tanpa yang terakhir kecepatannya ditolak
	path.RateNum, path.RateDen = uint32(v.mode.Hz), 1
	mode := dcMode{Type: 1, ID: path.SrcID, Adapter: path.SrcAdapter}
	*mode.src() = dcSrcMode{W: uint32(v.mode.W), H: uint32(v.mode.H), Format: 4} // 32BPP
	err := setDisplays([]dcPath{path}, []dcMode{mode}, sdcTemporary)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) { // layar kunci atau UAC sedang tampil
		return errVirtLater
	}
	if err != nil { // ukuran itu ditolak: Windows memilih sendiri
		log.Printf("layar virtual %dx%d %d Hz ditolak (%v), ukurannya dipilih Windows", v.mode.W, v.mode.H, v.mode.Hz, err)
		path.SrcMode, path.RateNum, path.RateDen, path.ScanUp = dcNoMode, 0, 0, 0
		err = setDisplays([]dcPath{path}, nil, sdcTemporary)
	}
	return err
}

func (v *winVirt) close() {
	if len(v.paths) > 0 {
		if n, err := realCount(); n == v.real && err == nil {
			// tidak pernah berubah
		} else if err := setDisplays(v.paths, v.modes, sdcTemporary); err != nil {
			log.Printf("susunan layarnya tidak bisa dipasang lagi (%v), jadi Windows yang mengembalikannya", err)
		}
	}
	if v.made != nil {
		v.made.Close()
		v.made = nil
	}
	for end := time.Now().Add(virtGone); len(v.paths) > 0; time.Sleep(200 * time.Millisecond) {
		if n, err := realCount(); err == nil && n > 0 {
			break
		}
		if time.Now().After(end) {
			err := setDisplays(nil, nil, sdcRemembered)
			log.Printf("monitor aslinya belum menyala dalam %v, susunan yang diingat Windows dipasang: %v", virtGone, err)
			break
		}
	}
	v.paths, v.modes = nil, nil
}

// mainDisplay = ukuran, kecepatan, dan kartu grafis monitor utama di susunan itu, dan skala tampilannya.
func mainDisplay(paths []dcPath, modes []dcMode) (m virtMode, scale int) {
	at := slices.IndexFunc(paths, func(p dcPath) bool {
		if int(p.SrcMode) >= len(modes) || modes[p.SrcMode].Type != 1 {
			return false
		}
		s := modes[p.SrcMode].src()
		return s.X == 0 && s.Y == 0 // monitor utama selalu di sini
	})
	if at < 0 {
		return m.fit(), 0
	}
	p := paths[at]
	s := modes[p.SrcMode].src()
	m.W, m.H = int(s.W), int(s.H)
	if p.RateDen > 0 {
		m.Hz = int((p.RateNum + p.RateDen/2) / p.RateDen)
	}
	src := dcSource{dcHead: dcHead{Type: 1, Size: uint32(unsafe.Sizeof(dcSource{})), Adapter: p.SrcAdapter, ID: p.SrcID}}
	if r, _, _ := procDcInfo.Call(uintptr(unsafe.Pointer(&src))); r == 0 {
		m.GPU = adapterOf(windows.UTF16ToString(src.GDI[:]))
	}
	return m.fit(), getScale(p)
}

// adapterOf = nama kartu grafis di balik layar gdi, mis. \\.\DISPLAY1.
func adapterOf(gdi string) string {
	for i := range 64 {
		d := displayDevice{}
		d.Size = uint32(unsafe.Sizeof(d))
		if r, _, _ := procEnumDisps.Call(0, uintptr(i), uintptr(unsafe.Pointer(&d)), 0); r == 0 {
			break
		}
		if windows.UTF16ToString(d.Name[:]) == gdi {
			return windows.UTF16ToString(d.Adapter[:])
		}
	}
	return ""
}

// ---------- skala tampilan ----------

// Settings › Display › Scale. Layar virtual biasanya mulai dari 100%, jadi tanpa ini tulisan di sesi ke laptop tiba-tiba mengecil.
var scaleSteps = []int{100, 125, 150, 175, 200, 225, 250, 300, 350, 400, 450, 500}

func readScale(p dcPath) (s dcScaleGet, ok bool) {
	s = dcScaleGet{dcHead: dcHead{Type: 0xFFFFFFFD, Size: uint32(unsafe.Sizeof(s)), Adapter: p.SrcAdapter, ID: p.SrcID}}
	r, _, _ := procDcInfo.Call(uintptr(unsafe.Pointer(&s)))
	return s, r == 0 && s.Min <= 0 && int(-s.Min) < len(scaleSteps)
}

func getScale(p dcPath) int {
	s, ok := readScale(p)
	if i := int(s.Cur - s.Min); ok && i >= 0 && i < len(scaleSteps) {
		return scaleSteps[i]
	}
	return 0
}

func setScale(p dcPath, percent int) {
	s, ok := readScale(p)
	want := slices.Index(scaleSteps, percent)
	if !ok || want < 0 {
		return
	}
	rel := min(int32(want)+s.Min, s.Max)
	if rel == s.Cur {
		return
	}
	set := dcScaleSet{dcHead: dcHead{Type: 0xFFFFFFFC, Size: uint32(unsafe.Sizeof(dcScaleSet{})), Adapter: p.SrcAdapter, ID: p.SrcID}, Rel: rel}
	if r, _, _ := procDcSetInfo.Call(uintptr(unsafe.Pointer(&set))); r != 0 {
		log.Printf("skala layar virtualnya tidak bisa diatur ke %d%%: %v", percent, syscall.Errno(r))
	}
}
