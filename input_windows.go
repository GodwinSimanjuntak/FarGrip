//go:build windows

package main

// Injeksi input (mouse/keyboard) lewat SendInput, daftar monitor, dan aksi sistem.

import (
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	procSendInput        = user32.NewProc("SendInput")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procEnumDisplayMons  = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfo   = user32.NewProc("GetMonitorInfoW")
	procSetDpiCtx        = user32.NewProc("SetProcessDpiAwarenessContext")
	procLockWorkStation  = user32.NewProc("LockWorkStation")
	procMapVirtualKey    = user32.NewProc("MapVirtualKeyW")
	procGetCursorInfo    = user32.NewProc("GetCursorInfo")
	procGetIconInfo      = user32.NewProc("GetIconInfo")
	procGetDC            = user32.NewProc("GetDC")
	procReleaseDC        = user32.NewProc("ReleaseDC")
	procClipSeq          = user32.NewProc("GetClipboardSequenceNumber")
	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	procGetObject        = gdi32.NewProc("GetObjectW")
	procGetDIBits        = gdi32.NewProc("GetDIBits")
	procDeleteObject     = gdi32.NewProc("DeleteObject")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mMove       = 0x0001
	mLeftDown   = 0x0002
	mLeftUp     = 0x0004
	mRightDown  = 0x0008
	mRightUp    = 0x0010
	mMiddleDown = 0x0020
	mMiddleUp   = 0x0040
	mXDown      = 0x0080
	mXUp        = 0x0100
	mWheel      = 0x0800
	mHWheel     = 0x1000
	mVirtDesk   = 0x4000
	mAbsolute   = 0x8000

	kExtended = 0x0001
	kUp       = 0x0002
	kUnicode  = 0x0004
	kScancode = 0x0008
)

type mouseInput struct {
	Type      uint32
	_         uint32
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keybdInput struct {
	Type      uint32
	_         uint32
	Vk, Scan  uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
	_         [8]byte
}

func sendMouse(dx, dy int32, data, flags uint32) {
	in := mouseInput{Type: inputMouse, Dx: dx, Dy: dy, MouseData: data, Flags: flags}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKey(vk, scan uint16, flags uint32) {
	in := keybdInput{Type: inputKeyboard, Vk: vk, Scan: scan, Flags: flags}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func setDPIAware() {
	if procSetDpiCtx.Find() == nil {
		procSetDpiCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	}
}

func metric(i int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int32(r)
}

type Monitor struct {
	X, Y, W, H int32
	Primary    bool
	Name       string
}

type rect struct{ L, T, R, B int32 }

type monitorInfoEx struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
	Device  [32]uint16
}

var (
	monMu    sync.Mutex
	monCache []Monitor
)

var monEnumCB = syscall.NewCallback(func(h, hdc, r, lp uintptr) uintptr {
	var mi monitorInfoEx
	mi.Size = uint32(unsafe.Sizeof(mi))
	procGetMonitorInfo.Call(h, uintptr(unsafe.Pointer(&mi)))
	monCache = append(monCache, Monitor{
		X: mi.Monitor.L, Y: mi.Monitor.T,
		W: mi.Monitor.R - mi.Monitor.L, H: mi.Monitor.B - mi.Monitor.T,
		Primary: mi.Flags&1 != 0, Name: syscall.UTF16ToString(mi.Device[:]),
	})
	return 1
})

// listMonitors: urutan diasumsikan sama dengan output DXGI (ddagrab output_idx).
func listMonitors() []Monitor {
	monMu.Lock()
	defer monMu.Unlock()
	monCache = nil
	procEnumDisplayMons.Call(0, 0, monEnumCB, 0)
	out := append([]Monitor(nil), monCache...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Primary && !out[j].Primary })
	return out
}

func lockWorkstation() error {
	if r, _, err := procLockWorkStation.Call(); r == 0 {
		return err
	}
	return nil
}

// keyCodes: KeyboardEvent.code (browser) -> scancode set 1. Bit 0x100 = extended (E0).
var keyCodes = map[string]uint16{
	"Escape": 0x01, "Digit1": 0x02, "Digit2": 0x03, "Digit3": 0x04, "Digit4": 0x05, "Digit5": 0x06,
	"Digit6": 0x07, "Digit7": 0x08, "Digit8": 0x09, "Digit9": 0x0A, "Digit0": 0x0B, "Minus": 0x0C,
	"Equal": 0x0D, "Backspace": 0x0E, "Tab": 0x0F, "KeyQ": 0x10, "KeyW": 0x11, "KeyE": 0x12,
	"KeyR": 0x13, "KeyT": 0x14, "KeyY": 0x15, "KeyU": 0x16, "KeyI": 0x17, "KeyO": 0x18, "KeyP": 0x19,
	"BracketLeft": 0x1A, "BracketRight": 0x1B, "Enter": 0x1C, "ControlLeft": 0x1D, "KeyA": 0x1E,
	"KeyS": 0x1F, "KeyD": 0x20, "KeyF": 0x21, "KeyG": 0x22, "KeyH": 0x23, "KeyJ": 0x24, "KeyK": 0x25,
	"KeyL": 0x26, "Semicolon": 0x27, "Quote": 0x28, "Backquote": 0x29, "ShiftLeft": 0x2A,
	"Backslash": 0x2B, "KeyZ": 0x2C, "KeyX": 0x2D, "KeyC": 0x2E, "KeyV": 0x2F, "KeyB": 0x30,
	"KeyN": 0x31, "KeyM": 0x32, "Comma": 0x33, "Period": 0x34, "Slash": 0x35, "ShiftRight": 0x36,
	"NumpadMultiply": 0x37, "AltLeft": 0x38, "Space": 0x39, "CapsLock": 0x3A, "F1": 0x3B, "F2": 0x3C,
	"F3": 0x3D, "F4": 0x3E, "F5": 0x3F, "F6": 0x40, "F7": 0x41, "F8": 0x42, "F9": 0x43, "F10": 0x44,
	"NumLock": 0x145, "ScrollLock": 0x46, "Numpad7": 0x47, "Numpad8": 0x48, "Numpad9": 0x49,
	"NumpadSubtract": 0x4A, "Numpad4": 0x4B, "Numpad5": 0x4C, "Numpad6": 0x4D, "NumpadAdd": 0x4E,
	"Numpad1": 0x4F, "Numpad2": 0x50, "Numpad3": 0x51, "Numpad0": 0x52, "NumpadDecimal": 0x53,
	"IntlBackslash": 0x56, "F11": 0x57, "F12": 0x58, "IntlRo": 0x73, "IntlYen": 0x7D,
	"NumpadEnter": 0x11C, "ControlRight": 0x11D, "NumpadDivide": 0x135, "PrintScreen": 0x137,
	"AltRight": 0x138, "Home": 0x147, "ArrowUp": 0x148, "PageUp": 0x149, "ArrowLeft": 0x14B,
	"ArrowRight": 0x14D, "End": 0x14F, "ArrowDown": 0x150, "PageDown": 0x151, "Insert": 0x152,
	"Delete": 0x153, "MetaLeft": 0x15B, "MetaRight": 0x15C, "ContextMenu": 0x15D,
	"AudioVolumeMute": 0x120, "AudioVolumeDown": 0x12E, "AudioVolumeUp": 0x130,
	"MediaPlayPause": 0x122, "MediaTrackNext": 0x119, "MediaTrackPrevious": 0x110,
}

// Input menyimpan tombol yang sedang ditekan per sesi agar bisa dilepas saat putus.
type Input struct {
	mu      sync.Mutex
	media   *Media
	keys    map[string]bool
	buttons map[int]bool
	onClip  func(string)
	fwd     func([]byte) bool // layar aman: kirim ke agen SYSTEM; true bila sudah ditangani
	// viaAgent: desktop biasa, kirim lewat agen SYSTEM bila ada (agentInputDesktop); false = suntik dari proses ini.
	// Windows (UIPI) menolak input dari proses biasa ke jendela Administrator (Task Manager, regedit, installer), dan
	// selama jendela itu di depan tidak ada input yang lewat sama sekali; dari agen SYSTEM semuanya sampai.
	viaAgent func([]byte) bool
	atAgent  heldInput   // yang sedang ditahan lewat fwd dan viaAgent
	sas      func() bool // Ctrl+Alt+Delete lewat agen SYSTEM
	virt     bool        // koordinat 0..1 = seluruh layar virtual (agen: gdigrab "desktop"), bukan satu monitor
	// viewOnly: host hanya mengizinkan melihat (dari dialog persetujuan); semua input diabaikan
	viewOnly atomic.Bool
	// onShortcut: pengontrol mengetik pintasan darurat mode privasi; true = sudah ditangani, F12-nya tidak dikirim
	onShortcut func() bool
	onUse      func() // pengontrol memakai mouse / keyboard-nya di sesi ini (awake.go)
	use        inputUse
}

func NewInput(m *Media, onClip func(string)) *Input {
	return &Input{media: m, keys: map[string]bool{}, buttons: map[int]bool{}, onClip: onClip}
}

// Handle memproses pesan DataChannel "input": array JSON, mis. ["m",0.5,0.5].
func (in *Input) Handle(data []byte) {
	if in.viewOnly.Load() {
		return // host memberi izin lihat saja
	}
	m, ok := parseInputMsg(data)
	if !ok || in.onUse == nil {
		in.inject(data, m, ok)
		return
	}
	now, used := in.use.take(m, data)
	if used {
		in.onUse()
	}
	for _, d := range now {
		m, ok := parseInputMsg(d)
		in.inject(d, m, ok)
	}
}

// inject meneruskan satu pesan ke agen SYSTEM atau menyuntikkannya dari proses ini.
func (in *Input) inject(data []byte, m inputMsg, ok bool) {
	if ok && m.Op == "k" && in.shortcut(m.Str, m.N[1] != 0) {
		return
	}
	if in.fwd != nil && in.fwd(data) {
		in.sentAgent(m)
		return
	}
	if !ok {
		return
	}
	if m.Op == "rel" { // lepas semua tombol (sesi selesai, dikirim ke agen)
		in.ReleaseAll()
		return
	}
	if in.viaAgent != nil && viaAgentOp(m.Op) {
		out := data
		if m.Op == "m" { // agen tidak tahu monitor yang dibagikan: posisinya dihitung di sini
			ax, ay, ok := in.absPoint(m.N[0], m.N[1])
			if !ok {
				return
			}
			out = moveMsg(ax, ay)
		}
		if in.viaAgent(out) {
			in.sentAgent(m)
			return
		}
	}
	if m.Op == "c" { // isi clipboard remote (dikirim sebelum Ctrl+V); bisa lama, jadi tidak memegang mu yang ditunggu ReleaseAll
		if in.onClip != nil {
			in.onClip(m.Str)
		}
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	switch m.Op {
	case "m": // posisi absolut 0..1 di dalam monitor yang sedang dibagikan
		in.moveAbs(m.N[0], m.N[1])
	case "M": // posisi absolut layar virtual 0..65535 (dari host, lewat agen)
		sendMouse(int32(clampF(m.N[0], 0, 65535)), int32(clampF(m.N[1], 0, 65535)), 0, mMove|mAbsolute|mVirtDesk)
	case "r": // gerak relatif (mode game / pointer lock)
		sendMouse(int32(clampF(m.N[0], -10000, 10000)), int32(clampF(m.N[1], -10000, 10000)), 0, mMove)
	case "b":
		in.button(int(m.N[0]), m.N[1] != 0)
	case "w":
		if dy := int32(clampF(m.N[1], -12000, 12000)); dy != 0 {
			sendMouse(0, 0, uint32(dy), mWheel)
		}
		if dx := int32(clampF(m.N[0], -12000, 12000)); dx != 0 {
			sendMouse(0, 0, uint32(dx), mHWheel)
		}
	case "k":
		in.key(m.Str, m.N[1] != 0)
	case "t": // ketik teks (unicode), untuk keyboard HP
		if len(m.Str) > 4096 {
			return
		}
		for _, r := range m.Str {
			for _, u := range utf16Units(r) {
				sendKey(0, u, kUnicode)
				sendKey(0, u, kUnicode|kUp)
			}
		}
	}
}

func utf16Units(r rune) []uint16 {
	if r < 0x10000 {
		return []uint16{uint16(r)}
	}
	r -= 0x10000
	return []uint16{uint16(0xD800 + (r >> 10)), uint16(0xDC00 + (r & 0x3FF))}
}

func (in *Input) moveAbs(nx, ny float64) {
	if ax, ay, ok := in.absPoint(nx, ny); ok {
		sendMouse(ax, ay, 0, mMove|mAbsolute|mVirtDesk)
	}
}

// absPoint = koordinat absolut SendInput (layar virtual, 0..65535) untuk posisi 0..1 di gambar sesi: di monitor yang
// sedang dibagikan, atau di seluruh layar virtual bila virt.
func (in *Input) absPoint(nx, ny float64) (int32, int32, bool) {
	if in.virt { // seluruh layar virtual (semua monitor), sama dengan gambar gdigrab "desktop"
		return int32(clamp01(nx) * 65535), int32(clamp01(ny) * 65535), true
	}
	mons := listMonitorsCached()
	if len(mons) == 0 {
		return 0, 0, false
	}
	idx := 0
	if in.media != nil {
		idx = in.media.Settings().Monitor
	}
	if idx < 0 || idx >= len(mons) {
		idx = 0
	}
	mo := mons[idx]
	return absVirt(nx, ny, mo.X, mo.Y, mo.W, mo.H, metric(76), metric(77), metric(78), metric(79)) // SM_*VIRTUALSCREEN
}

// screenPoint = titik layar (piksel fisik) untuk posisi 0..1 di gambar sesi, dengan hitungan yang sama seperti
// moveAbs: di monitor yang sedang dibagikan, atau di seluruh layar virtual bila virt.
func (in *Input) screenPoint(nx, ny float64) (int32, int32, bool) {
	if in.virt {
		vx, vy, vw, vh := metric(76), metric(77), metric(78), metric(79)
		if vw < 2 || vh < 2 {
			return 0, 0, false
		}
		return vx + int32(clamp01(nx)*float64(vw-1)), vy + int32(clamp01(ny)*float64(vh-1)), true
	}
	mons := listMonitorsCached()
	if len(mons) == 0 {
		return 0, 0, false
	}
	idx := 0
	if in.media != nil {
		idx = in.media.Settings().Monitor
	}
	if idx < 0 || idx >= len(mons) {
		idx = 0
	}
	mo := mons[idx]
	return mo.X + int32(clamp01(nx)*float64(mo.W-1)), mo.Y + int32(clamp01(ny)*float64(mo.H-1)), true
}

func (in *Input) button(b int, down bool) {
	var f, data uint32
	switch b {
	case 0:
		f = pick(down, mLeftDown, mLeftUp)
	case 1:
		f = pick(down, mMiddleDown, mMiddleUp)
	case 2:
		f = pick(down, mRightDown, mRightUp)
	case 3, 4:
		f = pick(down, mXDown, mXUp)
		data = uint32(b - 2) // XBUTTON1 = 1, XBUTTON2 = 2
	default:
		return
	}
	if down {
		in.buttons[b] = true
	} else {
		delete(in.buttons, b)
	}
	sendMouse(0, 0, data, f)
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}

func (in *Input) key(code string, down bool) {
	sc, ok := keyCodes[code]
	if !ok && code != "Pause" {
		return
	}
	if down {
		in.keys[code] = true
	} else {
		delete(in.keys, code)
	}
	if code == "Pause" {
		sendKey(0x13, 0, pick(down, 0, kUp))
		return
	}
	f := uint32(kScancode)
	if sc&0x100 != 0 {
		f |= kExtended
	}
	if !down {
		f |= kUp
	}
	sendKey(0, sc&0xff, f)
}

// shortcut mencatat satu tombol sebelum dikirim (hanya di host, tidak di agen); true = jangan dikirim: F12 ini melengkapi
// pintasan darurat (sentKeys).
func (in *Input) shortcut(code string, down bool) bool {
	return in.onShortcut != nil && privSent.key(code, down) && in.onShortcut()
}

// sentAgent: pesan m sampai ke agen. Kode yang tidak dikenal diabaikan agen, jadi tidak dicatat.
func (in *Input) sentAgent(m inputMsg) {
	if _, ok := keyCodes[m.Str]; m.Op != "k" || ok || m.Str == "Pause" {
		in.atAgent.sent(m)
	}
}

// ReleaseAll melepas semua tombol/klik yang masih tertahan (dipanggil saat sesi putus), kecuali yang lewat agen (atAgent).
func (in *Input) ReleaseAll() {
	if in.onShortcut != nil {
		privSent.clear()
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	for k := range in.keys {
		in.key(k, false)
	}
	for b := range in.buttons {
		in.button(b, false)
	}
}

// Combo mengirim kombinasi tombol, mis. ["MetaLeft"] atau ["ControlLeft","ShiftLeft","Escape"].
func (in *Input) Combo(codes []string) {
	if in.viewOnly.Load() {
		return
	}
	if in.onUse != nil {
		in.onUse()
	}
	if in.sas != nil && isCAD(codes) && in.sas() {
		return
	}
	if in.viaAgent != nil && in.comboViaAgent(codes) {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	press := func(code string, down bool) {
		if !in.shortcut(code, down) {
			in.key(code, down)
		}
	}
	for _, c := range codes {
		press(c, true)
	}
	for i := len(codes) - 1; i >= 0; i-- {
		press(codes[i], false)
	}
}

// comboViaAgent menekan lalu melepas kombinasi tombol lewat agen; false bila agen tidak bisa dihubungi (tombol pertama
// gagal terkirim). Bila pipanya putus di tengah, agen melepas sendiri tombol yang tertahan.
func (in *Input) comboViaAgent(codes []string) bool {
	send := func(code string, down bool) bool {
		if in.shortcut(code, down) {
			return true
		}
		msg := keyMsg(code, down)
		if !in.viaAgent(msg) {
			return false
		}
		m, _ := parseInputMsg(msg)
		in.sentAgent(m)
		return true
	}
	if len(codes) == 0 || !send(codes[0], true) {
		return false
	}
	for _, c := range codes[1:] {
		send(c, true)
	}
	for i := len(codes) - 1; i >= 0; i-- {
		send(codes[i], false)
	}
	return true
}

var (
	monListMu  sync.Mutex
	monListVal []Monitor
	monListGen int
)

// listMonitorsCached dipakai di jalur mouse (sering), di-refresh tiap ~200 panggilan.
func listMonitorsCached() []Monitor {
	monListMu.Lock()
	defer monListMu.Unlock()
	if monListGen < 0 { // ditahan tes
		return monListVal
	}
	if monListVal == nil || monListGen%200 == 0 {
		monListVal = listMonitors()
	}
	monListGen++
	return monListVal
}

// forgetMonitors: susunan monitornya berubah, jadi panggilan berikutnya membacanya lagi.
func forgetMonitors() {
	monListMu.Lock()
	defer monListMu.Unlock()
	if monListGen >= 0 {
		monListGen = 0
	}
}

func init() {
	if err := procSendInput.Find(); err != nil {
		log.Printf("SendInput tidak tersedia: %v", err)
	}
}

// isCAD: kombinasi Ctrl+Alt+Delete.
func isCAD(codes []string) bool {
	var c, a, d bool
	for _, k := range codes {
		switch k {
		case "ControlLeft", "ControlRight":
			c = true
		case "AltLeft", "AltRight":
			a = true
		case "Delete":
			d = true
		}
	}
	return c && a && d
}
