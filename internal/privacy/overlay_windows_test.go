package privacy

import (
	"bufio"
	"errors"
	"fmt"
	"image/color"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// overlayProcess menjalankan program uji ini sekali lagi sebagai "FarGrip lain" dengan jendela privasinya sendiri. said = baris
// yang ditulisnya: "tampil", lalu "pintasan" bila ia menganggap pintasan daruratnya ditekan, "kunci" sebelum layarnya dibuka, dan
// "terbuka".
func overlayProcess(t *testing.T) (said <-chan string) {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestOverlayProcess$")
	c.Env = append(os.Environ(), "BD_UJI_OVERLAY=1")
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			if l, ok := strings.CutPrefix(sc.Text(), "overlay: "); ok {
				lines <- l
			}
		}
	}()
	return lines
}

func nextLine(t *testing.T, said <-chan string, want string) {
	t.Helper()
	select {
	case l := <-said:
		if l == "tanpa desktop" {
			t.Skip("jendela uji tidak bisa dibuat (mesin tanpa desktop)")
		}
		if l != want {
			t.Fatalf("proses lain: %q, harusnya %q", l, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("proses lain tidak pernah sampai ke %q", want)
	}
}

func TestOverlayProcess(t *testing.T) {
	if os.Getenv("BD_UJI_OVERLAY") == "" {
		t.Skip("hanya dijalankan tes lain (overlayProcess)")
	}
	runtime.LockOSThread()
	hwnd, err := newOverlayWindow()
	if err != nil {
		fmt.Println("overlay: tanpa desktop")
		return
	}
	OnOverlayKilled = func(uint64) { fmt.Println("overlay: pintasan") }
	BeforeOverlayOpen = func() { fmt.Println("overlay: kunci") }
	OvMu.Lock()
	OvCur = &OverlayWin{Gen: 1, Hwnd: hwnd}
	OvMu.Unlock()
	fmt.Println("overlay: tampil")
	var m winapi.WinMsg
	for {
		if r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			break
		}
		winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	fmt.Println("overlay: terbuka")
}

// Satu tekanan pintasan darurat membuka layar privasi semua FarGrip di PC ini, juga yang ketiga, tanpa berkas atau jam. Di
// masing-masing, kunci yang masih menunggu dikerjakan sebelum desktopnya terlihat.
func TestPrivacyShortcutOpensEveryProcess(t *testing.T) {
	a, b := overlayProcess(t), overlayProcess(t)
	nextLine(t, a, "tampil")
	nextLine(t, b, "tampil")
	w := &OverlayWin{Gen: 1} // jendela host ini baru saja hilang; penjaganya masih melihat pintasannya (linger)
	w.kill()
	for _, said := range []<-chan string{a, b} {
		nextLine(t, said, "pintasan")
		nextLine(t, said, "kunci")
		nextLine(t, said, "terbuka")
	}
}

// Penguncian yang macet tidak menahan layarnya: orang di depan PC selalu bisa membukanya.
func TestPrivacyStuckLockStillOpens(t *testing.T) {
	defer func() { BeforeOverlayOpen = nil }()
	stuck := make(chan struct{})
	defer close(stuck)
	BeforeOverlayOpen = func() { <-stuck }
	start := time.Now()
	lockBeforeOpen()
	if d := time.Since(start); d < ovLockWait || d > ovLockWait+3*time.Second {
		t.Errorf("menunggu %v", d)
	}
}

// needGDI memanggil p dan menghentikan tes dengan nama panggilannya bila gagal: mesin yang kehabisan objek tidak boleh
// terlihat seperti tata letak yang salah. Tanpa penanda di bawah, variabel yang alamatnya dikirim tetap di stack goroutine,
// yang bisa dipindahkan sebelum Windows memakainya.
//
//go:uintptrescapes
func needGDI(t *testing.T, p *windows.LazyProc, a ...uintptr) uintptr {
	t.Helper()
	r, _, err := p.Call(a...)
	if r == 0 {
		t.Fatalf("%s gagal: %v (%s)", p.Name, err, guiCount())
	}
	return r
}

// drawingDC = DC dengan DIB 32 bit W x H milik tes ini; pix = memorinya (0x00RRGGBB, baris teratas lebih dulu), jadi
// kedalaman warna layar dan jendela lain tidak ikut menentukan. Goroutine-nya tetap di satu thread sampai tes selesai:
// GDI menunda perintah gambar dalam antrean per thread, dan GdiFlush, yang wajib dipanggil sebelum pix dibaca, hanya
// menjalankan antrean thread pemanggilnya.
func drawingDC(t *testing.T, W, H int) (dc uintptr, pix []uint32) {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	probe, _, err := winapi.ProcCreateWindowEx.Call(0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
	if probe == 0 && guiObjects(1) < 1000 { // bukan karena objek USER proses ini habis
		t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
	}
	winapi.ProcDestroyWindow.Call(probe)
	info := struct {
		Size                     uint32
		W, H                     int32
		Planes, Bits             uint16
		Compression, SizeImage   uint32
		XPerMeter, YPerMeter     int32
		ColorsUsed, ColorsNeeded uint32
	}{Size: 40, W: int32(W), H: -int32(H), Planes: 1, Bits: 32} // H negatif: baris teratas lebih dulu
	dc = needGDI(t, OvGdi32.NewProc("CreateCompatibleDC"), 0)
	t.Cleanup(func() { OvGdi32.NewProc("DeleteDC").Call(dc) })
	var bits unsafe.Pointer
	bmp := needGDI(t, OvGdi32.NewProc("CreateDIBSection"), dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bits == nil {
		t.Fatalf("CreateDIBSection berhasil menurut Windows, tapi tidak memberi alamat memorinya (%s)", guiCount())
	}
	was := needGDI(t, OvSelect, dc, bmp)
	t.Cleanup(func() { OvSelect.Call(dc, was); OvDelete.Call(bmp) })
	return dc, unsafe.Slice((*uint32)(bits), W*H)
}

// overlayInk menyiapkan monitor tiruan W x H; hasilnya mencatat titik teks yang tergambar di baris top sampai bottom.
func overlayInk(t *testing.T, W, H int) func(sp OverlaySpec, top, bottom int) inkArea {
	t.Helper()
	dc, pix := drawingDC(t, W, H)
	flush, brush := OvGdi32.NewProc("GdiFlush"), OvGdi32.NewProc("CreateSolidBrush")
	return func(sp OverlaySpec, top, bottom int) inkArea {
		t.Helper()
		bg := uint32(colorref(sp.BG))
		bg = bg&0xFF<<16 | bg&0xFF00 | bg>>16 // di memori DIB: 0x00RRGGBB
		rc := OvRect{0, 0, int32(W), int32(H)}
		br := needGDI(t, brush, colorref(sp.BG))
		needGDI(t, ovFill, dc, uintptr(unsafe.Pointer(&rc)), br)
		flush.Call()
		OvDelete.Call(br)
		if k := scanInk(pix, W, bg, 0, H); k.n != 0 {
			t.Fatalf("FillRect berhasil menurut Windows, tapi latar %s belum rata: %v", sp.BG, k)
		}
		ovDrawText(dc, rc, sp)
		flush.Call()
		return scanInk(pix, W, bg, top, bottom)
	}
}

// scanInk mencatat titik gambar selebar W di baris top sampai bottom yang warnanya bukan bg. Bila tidak ada, ia mencari di
// seluruh gambar, supaya pesan kegagalan membedakan teks di tempat lain dari teks yang tidak tergambar.
func scanInk(pix []uint32, W int, bg uint32, top, bottom int) (k inkArea) {
	H := len(pix) / W
	k.box = OvRect{int32(W), int32(H), 0, 0}
	seen := map[uint32]bool{}
	for y := top; y < bottom; y++ {
		for x, c := range pix[y*W : (y+1)*W] {
			if c &= 0xFFFFFF; c == bg {
				continue
			}
			k.n++
			k.box = OvRect{min(k.box.L, int32(x)), min(k.box.T, int32(y)), max(k.box.R, int32(x)+1), max(k.box.B, int32(y)+1)}
			if len(seen) < 5 && !seen[c] {
				seen[c] = true
				k.some = append(k.some, fmt.Sprintf("(%d,%d) #%06X", x, y, c))
			}
		}
	}
	if k.n == 0 && (top > 0 || bottom < H) {
		if all := scanInk(pix, W, bg, 0, H); all.n != 0 {
			k.elsewhere = fmt.Sprintf("tidak ada titik selain latar di baris %d sampai %d, tapi di seluruh gambar ada %v", top, bottom, all)
		}
	}
	return k
}

// inkArea = titik yang warnanya berbeda dari latar: jumlahnya, kotak yang memuat semuanya, dan contoh lima warna pertama.
// elsewhere = isi seluruh gambar bila hanya baris yang diperiksa yang kosong.
type inkArea struct {
	n         int
	box       OvRect
	some      []string
	elsewhere string
}

func (k inkArea) String() string {
	if k.elsewhere != "" {
		return k.elsewhere
	}
	if k.n == 0 {
		return "seluruh gambar berwarna latar; " + guiCount()
	}
	return fmt.Sprintf("%d titik di kotak (%d,%d)-(%d,%d), mis. %s; %s", k.n, k.box.L, k.box.T, k.box.R, k.box.B, strings.Join(k.some, ", "), guiCount())
}

// guiObjects = jumlah objek GDI (0) atau USER (1) milik proses ini.
func guiObjects(kind uintptr) int {
	r, _, _ := winapi.OvUser32.NewProc("GetGuiResources").Call(uintptr(windows.CurrentProcess()), kind)
	return int(r)
}

func guiCount() string {
	return fmt.Sprintf("objek GDI proses ini %d, USER %d", guiObjects(0), guiObjects(1))
}

// Di monitor yang tidak selebar 16:9, judul preset tidak menimpa isinya, yang mulai di 52% tinggi monitor.
func TestPrivacyTitleClearOfBody(t *testing.T) {
	for _, m := range [][2]int{{1280, 1024}, {1080, 1920}} {
		H := m[1]
		inked := overlayInk(t, m[0], H)
		for _, title := range []string{"PC ini sedang diakses dari jauh.", "Sedang mengerjakan pembaruan"} { // preset terpanjang di web/app.js
			sp := OverlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Title: title}
			if k := inked(sp, H/5, H*52/100); k.n == 0 {
				t.Errorf("%dx%d: judul %q tidak tergambar: %v", m[0], H, title, k)
			}
			if k := inked(sp, H*52/100, H*2/3); k.n != 0 {
				t.Errorf("%dx%d: judul %q masuk ke tempat isi: %v", m[0], H, title, k)
			}
		}
	}
}

// Judul dan isi benar-benar tergambar, dan selain itu tidak ada tulisan lain.
func TestPrivacyTextDrawn(t *testing.T) {
	const W, H = 800, 600
	inked := overlayInk(t, W, H)
	const end = H * 9 / 10
	if k := inked(OverlaySpec{BG: "#000000", FG: "#FFFFFF"}, 0, H); k.n != 0 {
		t.Errorf("tanpa judul dan isi ada tulisannya: %v", k)
	}
	// teks yang ada di baris lain tidak dilaporkan sebagai gambar kosong
	if k := inked(OverlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Judul"}, 0, H/5); k.n != 0 || !strings.Contains(k.String(), " titik di kotak (") {
		t.Errorf("pesan untuk baris kosong tidak menyebut tempat teksnya: %v", k)
	}
	if k := inked(OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "Judul"}, H/5, end); k.n == 0 {
		t.Errorf("judul tidak tergambar: %v", k)
	}
	for _, mono := range []bool{false, true} {
		if k := inked(OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Sub: "Isi", Mono: mono}, H/20, end); k.n == 0 {
			t.Errorf("isi tidak tergambar (mono %v): %v", mono, k)
		}
	}
}

// Judul kiriman pengontrol boleh sampai 120 huruf: isinya mulai di bawah judul yang banyak barisnya, bukan menimpanya.
func TestPrivacyLongTitlePushesBody(t *testing.T) {
	for _, m := range [][3]int{{1280, 1024, 4}, {1080, 1920, 8}, {1920, 1080, 4}} { // lebar, tinggi, baris judul
		H := m[1]
		inked := overlayInk(t, m[0], H)
		// tanpa ganti baris di akhir: DT_CALCRECT di Windows (tidak di Wine) menghitungnya sebagai satu baris kosong lagi
		sp := OverlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Title: strings.TrimSpace(strings.Repeat("Mohon tunggu\n", m[2]))}
		title := inked(sp, H/5, H*9/10)
		end := int(title.box.B)
		if title.n == 0 || end <= H*52/100 {
			t.Fatalf("%dx%d: judul uji kurang panjang: %v", m[0], H, title)
		}
		sp.Sub = "Isi"
		if k := inked(sp, H/5, end); k.n != title.n {
			t.Errorf("%dx%d: isi menimpa judul: %v; judul saja: %v", m[0], H, k, title)
		}
		if k := inked(sp, end, H*9/10); k.n == 0 {
			t.Errorf("%dx%d: isi di bawah judul tidak tergambar: %v", m[0], H, k)
		}
		// gaya Terminal, isi yang panjang: juga di bawah judulnya
		sp = OverlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Mono: true, Title: "Judul"}
		title = inked(sp, 0, H*9/10)
		sp.Sub = strings.TrimSpace(strings.Repeat("baris isi\n", 14))
		if k := inked(sp, 0, int(title.box.B)); title.n == 0 || k.n != title.n {
			t.Errorf("%dx%d: isi gaya Terminal menimpa judul: %v; judul saja: %v", m[0], H, k, title)
		}
		if k := inked(sp, int(title.box.B), H*9/10); k.n == 0 {
			t.Errorf("%dx%d: isi gaya Terminal tidak tergambar: %v", m[0], H, k)
		}
	}
}

// Huruf yang tidak bisa dibuat (mis. objek GDI habis) diganti huruf bawaan Windows: semua teks tetap tergambar, DC kembali
// memakai huruf semula, dan log mencatatnya sekali saja.
func TestPrivacyDrawsWithoutFonts(t *testing.T) {
	const W, H = 800, 600
	inked := overlayInk(t, W, H)
	real := ovFont
	ovFont = OvGdi32.NewProc("GetStockObject") // tinggi huruf negatif bukan nomor objek bawaan: hasilnya selalu 0
	ovFontLog = sync.Once{}
	var logged testkit.LockedBuffer // goroutine dari tes sebelumnya bisa ikut mencatat
	old := log.Writer()
	log.SetOutput(&logged)
	defer func() { ovFont, ovFontLog = real, sync.Once{}; log.SetOutput(old) }()
	title := OverlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Judul"}
	body := OverlaySpec{BG: "#000000", FG: "#FFFFFF", Sub: "Isi"}
	if k := inked(title, H/5, H*52/100); k.n == 0 {
		t.Errorf("judul tidak tergambar: %v", k)
	}
	if k := inked(body, H*52/100, H); k.n == 0 {
		t.Errorf("isi tidak tergambar: %v", k)
	}
	if n := strings.Count(logged.String(), "tidak bisa dibuat"); n != 1 {
		t.Errorf("dicatat %d kali, harusnya sekali: %q", n, logged.String())
	}

	dc, pix := drawingDC(t, W, H)
	current := func() uintptr { r, _, _ := OvGdi32.NewProc("GetCurrentObject").Call(dc, 6); return r } // OBJ_FONT
	// hanya isinya, di latar hitam
	plainFont := func() inkArea {
		clear(pix)
		ovDrawText(dc, OvRect{0, 0, W, H}, body)
		OvGdi32.NewProc("GdiFlush").Call()
		return scanInk(pix, W, 0, 0, H)
	}
	stock := plainFont() // DC baru: huruf bawaan Windows
	mine := needGDI(t, real, 120, 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 0, 0, uintptr(unsafe.Pointer(winapi.Utf16("Arial"))))
	was := needGDI(t, OvSelect, dc, mine)
	defer func() { OvSelect.Call(dc, was); OvDelete.Call(mine) }()
	// huruf besar yang masih terpilih (mis. huruf judul) tidak ikut dipakai: hanya ujung atas hurufnya yang akan terlihat
	if k := plainFont(); stock.n == 0 || k.n != stock.n || k.box != stock.box {
		t.Errorf("isinya tidak memakai huruf bawaan Windows: %v; harusnya %v", k, stock)
	}
	for name, proc := range map[string]*windows.LazyProc{"tanpa huruf": ovFont, "biasa": real} {
		ovFont = proc
		if ovDrawText(dc, OvRect{0, 0, W, H}, title); current() != mine {
			t.Errorf("%s: DC tidak kembali memakai huruf semula", name)
		}
	}

	// ovDraw meratakan latarnya di seluruh jendela sebelum teksnya
	vs := VirtualScreen()
	hwnd := needGDI(t, winapi.OvUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), 64, 64, 0, 0, 0, 0)
	defer winapi.ProcDestroyWindow.Call(hwnd)
	ovDraw(dc, hwnd, OverlaySpec{BG: "#0A2540", FG: "#8EE0FF"})
	OvGdi32.NewProc("GdiFlush").Call()
	if c := pix[0] & 0xFFFFFF; c != 0x0A2540 {
		t.Errorf("latar #0A2540 digambar #%06X (%s)", c, guiCount())
	}
}

// Pemandangannya tampil utuh di tiap monitor: tiap titik gambar menjadi kotak z x z piksel, dari pojok kiri atas monitornya.
func TestSceneOnScreen(t *testing.T) {
	vs := VirtualScreen()
	W, H := int(vs.R-vs.L), int(vs.B-vs.T)
	dc, pix := drawingDC(t, W, H)
	for i := range pix {
		pix[i] = 0x123456
	}
	hwnd := needGDI(t, winapi.OvUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), 64, 64, 0, 0, 0, 0)
	defer winapi.ProcDestroyWindow.Call(hwnd)
	sp := OverlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "This PC is out of range.", Sub: "Estimated landing: soon.", Scene: "angkasa", EN: true}
	const at = 4321 * time.Millisecond
	begin := time.Now()
	buf := ovScene(dc, hwnd, sp, at, begin, nil)
	if buf == nil {
		t.Fatalf("Windows menolak gambarnya (%s)", guiCount())
	}
	t.Logf("menggambarnya di layar %dx%d butuh %v", W, H, time.Since(begin))
	if again := ovScene(dc, hwnd, sp, at, begin, buf); &again[0] != &buf[0] {
		t.Error("penampung gambarnya dibuat lagi")
	}
	OvGdi32.NewProc("GdiFlush").Call()
	for _, m := range winapi.ListMonitors() {
		z, gw, gh := sceneGrid(int(m.W), int(m.H))
		want := make([]uint32, gw*gh)
		drawScene(want, sp.Scene, gw, gh, int(at.Milliseconds()), sceneText{Title: sp.Title, Sub: sp.Sub})
		bad := 0
		for y := range int(m.H) {
			row := pix[(int(m.Y-vs.T)+y)*W+int(m.X-vs.L):]
			for x := range int(m.W) {
				if row[x]&0xFFFFFF != want[y/z*gw+x/z] {
					if bad++; bad == 1 {
						t.Errorf("monitor %+v: titik %d,%d = #%06X, harusnya #%06X", m, x, y, row[x]&0xFFFFFF, want[y/z*gw+x/z])
					}
				}
			}
		}
		if bad > 0 {
			t.Errorf("monitor %+v: %d titik salah", m, bad)
		}
	}
}

// Overlay buatan sendiri: selama gambarnya masih di jalan layarnya sudah tertutup warna dan tulisannya, dan sesudah sampai tiap monitor memuat
// gambar jadinya, titik demi titik, tanpa tulisan kedua di atasnya.
func TestOwnOnScreen(t *testing.T) {
	oldPics(t)
	vs := VirtualScreen()
	W, H := int(vs.R-vs.L), int(vs.B-vs.T)
	dc, pix := drawingDC(t, W, H)
	hwnd := needGDI(t, winapi.OvUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), 64, 64, 0, 0, 0, 0)
	defer winapi.ProcDestroyWindow.Call(hwnd)
	sp := OverlaySpec{BG: "#102030", FG: "#FFFFFF", Title: "Lagi rapat", Pic: fileID(0), Layer: fileID(1)}
	look := func() (bg, other int) {
		for i := range pix {
			pix[i] = 0x123456
		}
		ovDraw(dc, hwnd, sp)
		OvGdi32.NewProc("GdiFlush").Call()
		for _, m := range winapi.ListMonitors() {
			for y := range int(m.H) {
				row := pix[(int(m.Y-vs.T)+y)*W+int(m.X-vs.L):]
				for x := range int(m.W) {
					if row[x]&0xFFFFFF == 0x102030 {
						bg++
					} else {
						other++
					}
				}
			}
		}
		return bg, other
	}
	if bg, ink := look(); ink == 0 || bg < ink {
		t.Errorf("sebelum gambarnya sampai: %d titik latar, %d titik tulisan (%s)", bg, ink, guiCount())
	}
	putPic(t, 0, pngOf(t, 320, 200, func(x, y int) color.NRGBA { return color.NRGBA{uint8(x / 2), uint8(y), 90, 255} }))
	if bg, ink := look(); ink == 0 || bg < ink { // sudah sampai, belum disusun: tidak menunggu
		t.Errorf("sebelum gambarnya disusun: %d titik latar, %d titik tulisan", bg, ink)
	}
	frames.build(sp, ovSizes(), func() bool { return true })
	if bg, _ := look(); bg != 0 {
		t.Errorf("gambarnya sampai, tapi %d titik masih warna latar", bg)
	}
	putPic(t, 1, pngOf(t, 1920, 1080, func(x, y int) color.NRGBA { return color.NRGBA{255, 255, 255, uint8(x / 960 * 255)} }))
	begin := time.Now()
	frames.build(sp, ovSizes(), func() bool { return true })
	made := time.Since(begin)
	begin = time.Now()
	look()
	t.Logf("layar %dx%d: menyusunnya %v, menampilkannya %v", W, H, made, time.Since(begin))
	for _, m := range winapi.ListMonitors() {
		want, said, _ := frames.get(sp, int(m.W), int(m.H))
		if !said {
			t.Fatal("lapisan tulisannya tidak dipakai")
		}
		bad := 0
		for y := range int(m.H) {
			row := pix[(int(m.Y-vs.T)+y)*W+int(m.X-vs.L):]
			for x := range int(m.W) {
				if row[x]&0xFFFFFF != want[y*int(m.W)+x] {
					if bad++; bad == 1 {
						t.Errorf("monitor %+v: titik %d,%d = #%06X, harusnya #%06X", m, x, y, row[x]&0xFFFFFF, want[y*int(m.W)+x])
					}
				}
			}
		}
		if bad > 0 {
			t.Errorf("monitor %+v: %d titik salah", m, bad)
		}
	}
}

// Menyusun gambarnya bisa lama. Selama itu layarnya sudah tertutup, isi yang lama tetap menutupinya waktu diganti, dan pintasan darurat membukanya seketika;
// gambar yang selesai belakangan tidak menyalakannya lagi.
func TestShortcutWhileComposing(t *testing.T) {
	oldPics(t)
	scr := WinScreen{}
	t.Cleanup(scr.Hide)
	solid := func(c color.NRGBA) []byte { return pngOf(t, 64, 36, func(int, int) color.NRGBA { return c }) }
	sp := OverlaySpec{BG: "#112233", FG: "#FFFFFF", ID: "own-1", Pic: putPic(t, 0, solid(red))}
	getDC, releaseDC, getPixel := winapi.OvUser32.NewProc("GetDC"), winapi.OvUser32.NewProc("ReleaseDC"), OvGdi32.NewProc("GetPixel")
	cur := func() *OverlayWin {
		OvMu.Lock()
		defer OvMu.Unlock()
		return OvCur
	}
	colour := func() uintptr { // 0x00BBGGRR
		w := cur()
		dc, _, _ := getDC.Call(w.Hwnd)
		defer releaseDC.Call(w.Hwnd, dc)
		c, _, _ := getPixel.Call(dc, 100, 100)
		return c
	}
	quick := func(what string, f func()) {
		t.Helper()
		begin := time.Now()
		if f(); time.Since(begin) > 5*time.Second {
			t.Fatalf("%s menunggu gambarnya", what)
		}
	}
	release := func() func() { frames.work.Lock(); return sync.OnceFunc(frames.work.Unlock) }

	go1 := release() // penyusunannya tertahan
	defer go1()
	var err error
	quick("menutup layarnya", func() { _, _, err = scr.Show(sp) })
	if errors.Is(err, errPrivCapture) {
		t.Skip("Windows di mesin ini tidak mengecualikan jendela dari tangkapan")
	} else if err != nil {
		t.Fatal(err)
	}
	if cur() == nil {
		t.Fatal("belum tertutup selagi gambarnya disusun")
	}
	if c := colour(); c != 0x332211 {
		t.Skipf("isi jendela berlapis tidak bisa dibaca di mesin ini (#%06X)", c)
	}
	go1()
	testkit.WaitUntil("gambar pertama tampil", t, func() bool { return colour() == 0x0000FF })

	next := sp
	next.Pic = putPic(t, 1, solid(blue))
	go2 := release()
	defer go2()
	quick("mengganti isinya", func() { _, _, err = scr.Show(next) })
	time.Sleep(100 * time.Millisecond)
	if c := colour(); err != nil || c != 0x0000FF {
		t.Errorf("selagi yang baru disusun: #%06X, %v", c, err)
	}
	w := cur()
	quick("pintasan darurat", func() {
		winapi.ProcPostMessage.Call(w.Hwnd, OvMsgKill, 0, 0)
		w.Wait()
	})
	if cur() != nil {
		t.Fatal("pintasan darurat tidak membuka layarnya selagi gambarnya disusun")
	}
	go2()
	time.Sleep(300 * time.Millisecond)
	if frames.mu.Lock(); cur() != nil || len(frames.sets) != 0 {
		t.Error("menyala lagi, atau gambarnya masih dipegang, sesudah dibuka")
	}
	frames.mu.Unlock()
}

// "Gelapkan layar" dan "Matikan layar" sungguh hitam: tidak ada satu titik pun yang digambar di atasnya.
func TestBlackOverlayIsBlack(t *testing.T) {
	vs := VirtualScreen()
	W, H := int(vs.R-vs.L), int(vs.B-vs.T)
	dc, pix := drawingDC(t, W, H)
	hwnd := needGDI(t, winapi.OvUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), uintptr(W), uintptr(H), 0, 0, 0, 0)
	defer winapi.ProcDestroyWindow.Call(hwnd)
	ink := func(sp OverlaySpec) (n int) {
		for i := range pix {
			pix[i] = 0x123456
		}
		ovDraw(dc, hwnd, sp)
		OvGdi32.NewProc("GdiFlush").Call()
		for _, p := range pix {
			if p&0xFFFFFF != 0 {
				n++
			}
		}
		return n
	}
	for _, sp := range []OverlaySpec{{BG: "#000000", FG: "#FFFFFF"}, {BG: "#000000", FG: "#FFFFFF", Dark: true, EN: true}, {BG: "#000000", FG: "#FFFFFF", Mono: true}} {
		if n := ink(sp); n != 0 {
			t.Errorf("%+v: %d titik tidak hitam (%s)", sp, n, guiCount())
		}
	}
	if ink(OverlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Lagi AFK, ngopi dulu."}) == 0 {
		t.Errorf("preset yang bertulisan kosong (%s)", guiCount())
	}
}
