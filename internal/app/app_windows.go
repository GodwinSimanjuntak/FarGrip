//go:build windows

package app

// Aplikasi desktop FarGrip: jendela sendiri (WebView2) + ikon tray + hook keyboard.
// Satu exe sekaligus: host (PC ini bisa diremote) dan pengendali (meremote PC lain).

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fargrip/assets"
	"fargrip/internal/access"
	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/desktop"
	"fargrip/internal/diag"
	"fargrip/internal/host"
	"fargrip/internal/hub"
	"fargrip/internal/install"
	"fargrip/internal/migrate"
	"fargrip/internal/network"
	"fargrip/internal/privacy"
	"fargrip/internal/transfer"
	"fargrip/internal/winapi"

	"fyne.io/systray"
	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	procEnumResNames     = winapi.Kernel32.NewProc("EnumResourceNamesW")
	procCreateSolidBrush = winapi.Gdi32.NewProc("CreateSolidBrush")
	dwmapi               = syscall.NewLazyDLL("dwmapi.dll")
	procDwmSetAttr       = dwmapi.NewProc("DwmSetWindowAttribute")
)

const (
	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmSetFocus      = 0x0007
	wmClose         = 0x0010
	wmEraseBkgnd    = 0x0014
	wmEndSession    = 0x0016
	wmGetMinMaxInfo = 0x0024
	wmMoving        = 0x0216
	wmNCCalcSize    = 0x0083
	wmNCLButtonDown = 0x00A1
	wmAppDispatch   = 0x8001
	wmAppShow       = 0x8002
	wmAppQuit       = 0x8003

	wsOverlappedWindow = 0x00CF0000
	windowClass        = "FarGripWindow"
)

type windowPlacement struct {
	Length   uint32
	Flags    uint32
	ShowCmd  uint32
	MinPos   winapi.Point
	MaxPos   winapi.Point
	NormalRc winapi.Rect
}

type minMaxInfo struct {
	Reserved, MaxSize, MaxPosition, MinTrackSize, MaxTrackSize winapi.Point
}

// Win = satu jendela aplikasi: dasbor (utama) atau jendela sesi remote (satu per mesin yang dikendalikan).
type Win struct {
	a       *App
	hwnd    uintptr
	web     *edge.Chromium
	session bool

	dark bool // tema gelap (jendela sesi selalu gelap; dasbor mengikuti pilihan tema di halaman)
	// antarmuka warna latar WebView2: diambil sekali saat jendela dibuat, karena tiap pengambilan menambah referensi COM
	ctl2       *edge.ICoreWebView2Controller2
	full       bool
	ownCaption bool // title bar Windows disembunyikan, diganti bar HTML
	zoomed     bool
	savedStyle uintptr
	savedPlace windowPlacement
	capture    atomic.Bool  // hook keyboard meneruskan tombol sistem ke sesi di jendela ini
	localKeys  atomic.Value // map[string]bool: kombinasi yang tetap di PC ini (Pengaturan › Keyboard)
	closing    bool
	gone       chan struct{} // ditutup bersama jendelanya
	url        string        // halaman jendela ini (dimuat ulang bila tampilannya mati)
	media      *mediaGuard   // penjaga izin mikrofon dan kamera (mediaperm_windows.go)
	probe      int           // nomor pemeriksaan tampilan terakhir (checkPage)
	probeOK    bool          // pemeriksaan itu sudah dijawab halaman

	doorMu sync.Mutex
	doors  map[string]*hubDoor // soket ke hub yang dibuka untuk halamannya (hubdoor_windows.go)
}

type App struct {
	r     *host.Running
	hinst uintptr
	main  *Win

	winsMu sync.Mutex
	wins   map[uintptr]*Win

	mu    sync.Mutex
	queue []func()

	tickMu  sync.Mutex
	tickets map[string][]byte // tiket sekali pakai: data koneksi untuk jendela sesi baru

	askWay   func(keys json.RawMessage) any // jalan kabel (cableway.go)
	wayMoved func()

	swallowed map[uint32]string
	quitting  bool
	restart   bool // keluar lalu jalankan lagi (tombol "Mulai ulang" di Pengaturan)
	hiddenTip bool
	classOK   bool
	cascade   int32
	webEnv    *edge.ICoreWebView2Environment // lingkungan WebView2 semua jendela (webenv_windows.go; thread UI saja)

	brushes   map[uint32]uintptr // kuas latar jendela per warna (thread UI saja)
	themePref string             // pilihan tema dasbor terakhir: "system" / "light" / "dark" ("" = belum dibaca)

	trayMu             sync.Mutex
	trayOpen, trayQuit *systray.MenuItem // nil = ikon tray belum siap
}

var theApp *App

func messageBox(text string) {
	winapi.ProcMessageBox.Call(0, uintptr(unsafe.Pointer(winapi.Utf16(text))), uintptr(unsafe.Pointer(winapi.Utf16(common.AppName))), 0x10)
}

func setupLogFile() {
	dir := config.AppDataDir()
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "fargrip.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 5<<20 {
		os.Rename(p, p+".old")
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		log.SetOutput(f)
	}
	log.SetFlags(log.Ldate | log.Ltime)
}

// sayOldOpen: FarGrip menunggu aplikasi dengan nama lama ditutup. local = folder data aplikasi itu, yang masih menyimpan bahasanya.
func sayOldOpen(local string) {
	common.SetUILang(common.StartLang(filepath.Join(local, "lang"), installerLang, true, windowsLang))
	go messageBox(migrate.OldStillOpen())
}

func runApp(args []string) {
	o := host.HostFlags("app", args)
	waitOldInstance()
	migrate.MoveUserData(sayOldOpen)
	setupLogFile()
	migrate.LogMove()
	common.SetUILang(common.StartLang(langFile(), installerLang, common.PathExists(config.ConfigPath()), windowsLang)) // sebelum kotak pesan yang pertama
	data := config.OpenUserDir()
	diag.SetupCrashOutput(data, "app") // crash dikirim saat aplikasi jalan lagi, bila diizinkan (diag_windows.go)
	data.Close()
	winapi.SetDPIAware()

	// Satu instance saja: kalau sudah jalan, tampilkan jendelanya lalu keluar.
	if _, err := windows.CreateMutex(nil, false, winapi.Utf16(migrate.AppMutex)); err == windows.ERROR_ALREADY_EXISTS {
		if hw, _, _ := winapi.ProcFindWindow.Call(uintptr(unsafe.Pointer(winapi.Utf16(windowClass))), uintptr(unsafe.Pointer(winapi.Utf16(common.AppName)))); hw != 0 {
			winapi.ProcPostMessage.Call(hw, wmAppShow, 0, 0)
		}
		return
	}
	migrate.HoldMutex(migrate.OldAppMutex) // juga bila program dengan nama lama dan identitas lain masih jalan (takeOver)
	migrate.HoldMutex(migrate.OurOldMutex)
	log.Printf("==== %s mulai", common.AppName)
	config.ConfigStuck = func(text string) { go messageBox(text) }
	r, err := host.StartHost(o)
	if err != nil {
		privacy.WinScreen{}.Hide() // layar privasi yang tetap menyala (takeOver) menutupi pesannya
		messageBox(common.Lt("FarGrip gagal mulai: ", "FarGrip couldn't start: ") + err.Error())
		return
	}
	r.Hub.Handle("/api/local/autostart", hub.LocalOnly(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			var v struct{ On bool }
			json.NewDecoder(req.Body).Decode(&v)
			if err := desktop.SetAutostart(v.On); err != nil {
				log.Printf("autostart: %v", err)
			}
		}
		common.WriteJSON(w, map[string]bool{"on": desktop.AutostartEnabled()})
	}))

	runtime.LockOSThread()
	a := &App{r: r, swallowed: map[uint32]string{}, wins: map[uintptr]*Win{}, tickets: map[string][]byte{}}
	theApp = a
	// tiket jendela sesi: dibaca sekali oleh halaman di jendela itu
	r.Hub.Handle("/api/local/ticket", hub.LocalOnly(func(w http.ResponseWriter, req *http.Request) {
		n := req.URL.Query().Get("n")
		a.tickMu.Lock()
		b, ok := a.tickets[n]
		delete(a.tickets, n)
		a.tickMu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	}))
	way := network.NewCableway(network.FreshIfaces) // sesi keluar lewat kabel walau PC ini memakai VPN
	r.Hub.Handle("/api/local/jalan", hub.LocalOnly(way.ServeHTTP))
	a.askWay, a.wayMoved = way.Ask, way.Moved
	r.Host.Approver = a.askApproval
	desktop.RequestRestart = func() {
		a.restart = true
		winapi.ProcPostMessage.Call(a.main.hwnd, wmAppQuit, 0, 0)
	}
	if !webViewReady() {
		privacy.WinScreen{}.Hide()
		return
	}
	main, err := a.newWin(false, fmt.Sprintf("http://127.0.0.1:%d/?app=1", a.r.Port), common.AppName, !o.Minimized)
	if err != nil {
		privacy.WinScreen{}.Hide()
		messageBox(err.Error())
		return
	}
	a.main = main
	// hub akun mengabari daftar mesin akun berubah (PC baru masuk akun, offline, dihapus): dasbor langsung memuat ulang
	r.Host.AcctHook.Store(func() { a.evalIn(a.main, "window.shell && shell.acctChanged && shell.acctChanged()") })
	r.Host.ShowHook.Store(func() { winapi.ProcPostMessage.Call(a.main.hwnd, wmAppShow, 0, 0) })
	go a.runTray()
	go a.runKeyboardHook()
	go a.watchRoute()
	a.loop()
	log.Printf("==== %s keluar", common.AppName)
	if a.restart {
		relaunch(r.Host.Priv.HandOver()...)
	}
	os.Exit(0)
}

// relaunch menjalankan FarGrip lagi (tanpa -minimized) dengan tambahan lingkungan env; instance baru menunggu proses ini selesai.
func relaunch(env ...string) {
	exe, err := os.Executable()
	if err != nil {
		log.Printf("mulai ulang: %v", err)
		return
	}
	var args []string
	for _, a := range os.Args[1:] {
		if n := strings.TrimLeft(a, "-"); n == "minimized" || strings.HasPrefix(n, "minimized=") {
			continue
		}
		args = append(args, a)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(append(os.Environ(), "BD_WAIT_PID="+strconv.Itoa(os.Getpid())), env...)
	if err := cmd.Start(); err != nil {
		log.Printf("mulai ulang: %v", err)
	}
}

// waitOldInstance: saat dimulai ulang, tunggu proses lama selesai dulu (mutex & port dilepas).
func waitOldInstance() {
	p := os.Getenv("BD_WAIT_PID")
	if p == "" {
		return
	}
	os.Unsetenv("BD_WAIT_PID")
	pid, err := strconv.Atoi(p)
	if err != nil {
		return
	}
	if hp, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)); err == nil {
		windows.WaitForSingleObject(hp, 15000)
		windows.CloseHandle(hp)
	}
}

func RunDefault(args []string) { runApp(args) }

func (a *App) winOf(hwnd uintptr) *Win {
	a.winsMu.Lock()
	defer a.winsMu.Unlock()
	return a.wins[hwnd]
}

// webViewReady: komponen yang menampilkan jendelanya ada, atau dipasang sekarang bila pengguna mau. Installer sudah memasangnya; ini untuk
// versi portable, dan untuk PC yang komponennya dihapus.
func webViewReady() bool {
	if install.HasWebView() {
		return true
	}
	const yesNo, info, yes = 0x4, 0x40, 6
	r, _, _ := winapi.ProcMessageBox.Call(0, uintptr(unsafe.Pointer(winapi.Utf16(common.Lt("FarGrip butuh Microsoft Edge WebView2 untuk menampilkan jendelanya, dan komponen itu belum ada di PC ini.\n\nPasang sekarang dari Microsoft? Sesudah itu FarGrip terbuka sendiri.",
		"FarGrip needs Microsoft Edge WebView2 to show its window, and this PC doesn't have it yet.\n\nInstall it from Microsoft now? FarGrip opens by itself afterwards.")))), uintptr(unsafe.Pointer(winapi.Utf16(common.AppName))), yesNo|info)
	if r != yes {
		return false
	}
	dir, err := os.MkdirTemp("", "fargrip-webview-")
	if err == nil {
		defer os.RemoveAll(dir)
		err = install.GetWebView(dir, false)
	}
	if err != nil {
		log.Printf("WebView2: %v", err)
		messageBox(common.Lt("Microsoft Edge WebView2 belum terpasang: ", "Microsoft Edge WebView2 couldn't be installed: ") + err.Error() +
			common.Lt("\n\nPasang sendiri dari https://go.microsoft.com/fwlink/p/?LinkId=2124703, lalu buka FarGrip lagi.", "\n\nInstall it yourself from https://go.microsoft.com/fwlink/p/?LinkId=2124703, then open FarGrip again."))
		return false
	}
	return true
}

// startWeb menjalankan WebView2 di jendela hwnd. Kegagalan yang baru dikabarkan Windows lewat callback tidak dikenali go-webview2:
// HRESULT 32-bit diperiksanya sebagai angka 64-bit, jadi selalu positif, dan ia lanjut memakai alamat nol. Tanpa recover di sini
// seluruh aplikasinya mati tanpa penjelasan.
func startWeb(embed func(hwnd uintptr) bool, hwnd uintptr) (err error) {
	defer func() {
		if e := recover(); e != nil {
			log.Printf("WebView2 gagal dimulai: %v", e)
			err = errors.New(common.Lt("Microsoft Edge WebView2 di PC ini tidak bisa dimulai. Mulai ulang PC ini. Kalau masih sama, pasang lagi dari https://go.microsoft.com/fwlink/p/?LinkId=2124703",
				"Microsoft Edge WebView2 can't start on this PC. Restart the PC. If that doesn't help, install it again from https://go.microsoft.com/fwlink/p/?LinkId=2124703"))
		}
	}()
	if !roomy(func() bool { return embed(hwnd) }) {
		return errors.New(common.Lt("Microsoft Edge WebView2 Runtime tidak ditemukan. Pasang dari https://go.microsoft.com/fwlink/p/?LinkId=2124703",
			"Microsoft Edge WebView2 Runtime wasn't found. Install it from https://go.microsoft.com/fwlink/p/?LinkId=2124703"))
	}
	return nil
}

// roomy menjalankan f dengan sisa tumpukan paling sedikit 60 KB. Windows menulis catatan galatnya, mis. untuk alamat nol di startWeb, di
// tumpukan goroutine-nya sendiri. Di prosesor server dengan AMX catatan itu ±11 KB, lebih dari yang disisakan Go, dan seluruh programnya
// dimatikan sebelum recover sempat jalan.
//
//go:noinline
func roomy(f func() bool) bool {
	var room [64 << 10]byte // dengan ini tumpukannya paling sedikit 128 KB, dan tidak dikecilkan selama f jalan
	room[len(room)-1] = 1
	return f() && room[len(room)-1] == 1
}

// newWin membuat jendela + WebView2. Wajib di thread UI dan TIDAK dari dalam callback WebView2
// (Embed menjalankan loop pesan sendiri sampai WebView siap); jendela sesi dibuat lewat a.dispatch.
func (a *App) newWin(session bool, url, title string, show bool) (*Win, error) {
	if !a.classOK {
		a.hinst, _, _ = winapi.ProcGetModuleHandle.Call(0)
		icon := loadAppIcon(a.hinst, 0)
		iconSm := loadAppIcon(a.hinst, int(winapi.Metric(49)))
		cursor, _, _ := winapi.ProcLoadCursor.Call(0, 32512)
		brush, _, _ := procCreateSolidBrush.Call(0x00FFFFFF)
		wc := winapi.WndClassEx{
			Size: uint32(unsafe.Sizeof(winapi.WndClassEx{})), WndProc: syscall.NewCallback(appWndProc),
			Instance: a.hinst, Icon: icon, IconSm: iconSm, Cursor: cursor, Background: brush,
			ClassName: winapi.Utf16(windowClass),
		}
		if r, _, err := winapi.ProcRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			return nil, fmt.Errorf("RegisterClassEx: %v", err)
		}
		a.classOK = true
	}
	dpi := uintptr(96)
	if winapi.ProcGetDpiForSystem.Find() == nil {
		dpi, _, _ = winapi.ProcGetDpiForSystem.Call()
	}
	w, h := int32(1200*dpi/96), int32(780*dpi/96)
	if session {
		w, h = int32(1280*dpi/96), int32(800*dpi/96)
	}
	var work winapi.Rect
	winapi.ProcSystemParamsInfo.Call(0x0030, 0, uintptr(unsafe.Pointer(&work)), 0) // SPI_GETWORKAREA
	if ww := work.R - work.L; ww > 0 && w > ww {
		w = ww
	}
	if wh := work.B - work.T; wh > 0 && h > wh {
		h = wh
	}
	x := work.L + (work.R-work.L-w)/2
	y := work.T + (work.B-work.T-h)/2
	if session { // jendela sesi bertumpuk sedikit supaya tidak menutupi persis
		off := (a.cascade % 6) * int32(28*dpi/96)
		a.cascade++
		x, y = x+off, y+off
	}
	win := &Win{a: a, session: session, url: url, gone: make(chan struct{})}
	win.hwnd, _, _ = winapi.ProcCreateWindowEx.Call(0, uintptr(unsafe.Pointer(winapi.Utf16(windowClass))),
		uintptr(unsafe.Pointer(winapi.Utf16(title))), wsOverlappedWindow,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, a.hinst, 0)
	if win.hwnd == 0 {
		return nil, errors.New(common.Lt("CreateWindowEx gagal", "CreateWindowEx failed"))
	}
	a.winsMu.Lock()
	a.wins[win.hwnd] = win
	a.winsMu.Unlock()
	win.setTheme(session || a.dashDark())
	if show {
		winapi.ProcShowWindow.Call(win.hwnd, 5)
		winapi.ProcUpdateWindow.Call(win.hwnd)
	}
	// Izin clipboard untuk halaman FarGrip sendiri: teks / gambar dari PC remote masuk ke clipboard PC ini tanpa
	// pertanyaan "127.0.0.1:8780 wants to see text and images copied to the clipboard" (muncul bila gambar datang
	// lebih dari ±5 detik setelah klik / ketikan terakhir). go-webview2 membaca jenis izin dengan salah (mengoper
	// nilai, bukan alamat, ke GetPermissionKind), jadi izin per jenis (SetPermission ClipboardRead) tidak pernah
	// berlaku; karena itu semua permintaan diizinkan. Aman: jendela ini hanya memuat halaman FarGrip di 127.0.0.1
	// (tanpa tautan ke situs luar). Mikrofon dan kamera diputuskan guardMedia di bawah.
	if err := a.openWeb(win, func() *edge.Chromium {
		web := edge.NewChromium()
		web.DataPath = filepath.Join(config.AppDataDir(), "webview")
		web.MessageCallback = win.onWebMessage
		web.SetGlobalPermission(edge.CoreWebView2PermissionStateAllow)
		return web
	}); err != nil {
		win.destroy() // tanpa ini jendela kosongnya tertinggal
		return nil, err
	}
	win.guardMedia()
	if session {
		go func() { // layanan Wi-Fi Windows bisa lama menjawab
			release := network.CalmWiFi()
			<-win.gone
			release()
		}()
	}
	if win.ctl2 = win.web.GetController().GetICoreWebView2Controller2(); win.ctl2 != nil {
		win.ctl2.PutDefaultBackgroundColor(win.webBG())
	}
	if s, err := win.web.GetSettings(); err == nil {
		debug := os.Getenv("BD_DEBUG") != ""
		s.PutAreDevToolsEnabled(debug)
		s.PutAreDefaultContextMenusEnabled(debug)
		s.PutAreBrowserAcceleratorKeysEnabled(false)
		s.PutIsZoomControlEnabled(false)
		s.PutIsStatusBarEnabled(false)
		s.PutIsPinchZoomEnabled(false)
		s.PutIsSwipeNavigationEnabled(false)
	}
	win.web.Resize()
	// Token API lokal (hub.go LocalToken) untuk halaman aplikasi ini, dipasang sebelum skrip halaman mana pun jalan di
	// setiap dokumen. Hanya bila dokumennya dari server lokal ini: halaman lain (seharusnya tidak pernah dimuat di
	// jendela ini) tidak mendapatkannya. Bersamanya bahasa yang diingat aplikasi: dipakai halaman selama
	// penyimpanannya belum memuat pilihan (web/i18n.js).
	if u, err := neturl.Parse(url); err == nil && u.Host != "" {
		win.web.Init(fmt.Sprintf("if(location.origin===%q){Object.defineProperty(window,'bdToken',{value:%q});window.bdLangInit=%q}", u.Scheme+"://"+u.Host, hub.LocalToken, common.UiLang()))
	}
	win.web.Navigate(url)
	if show {
		winapi.ProcSetForeground.Call(win.hwnd)
		win.web.Focus()
	} else {
		win.web.Hide() // mulai tersembunyi di tray: lihat setVisible
	}
	return win, nil
}

// setVisible memberi tahu WebView2 bahwa jendelanya disembunyikan / ditampilkan. Menyembunyikan bingkai jendelanya saja
// tidak cukup: WebView2 lalu kadang tidak menggambar ulang saat jendela dibuka lagi dari tray, dan isinya putih terus.
func (w *Win) setVisible(on bool) {
	if w.web == nil {
		return
	}
	if !on {
		w.web.Hide()
		return
	}
	w.web.Show()
	w.web.Resize()
	w.web.NotifyParentWindowPositionChanged()
}

const pageWait = 4 * time.Second

// pageProbe dijalankan di halaman: menjawab "alive" begitu dasbornya sudah digambar (data-view, render di shell.js) atau sesinya
// tampil, dan ditunggu sekian ms (%d yang pertama), karena halaman yang baru dimuat belum tergambar. %d yang kedua = nomor pemeriksaan.
const pageProbe = `(()=>{const at=Date.now(),e=(s)=>{const x=document.querySelector(s);return x&&!x.hidden?x:null},look=()=>{const d=e('#shell'),on=!!((d&&d.dataset.view)||e('#session'));if(!on&&Date.now()-at<%d){setTimeout(look,200);return}window.chrome.webview.postMessage(JSON.stringify({cmd:'alive',id:'%d',on}))};look()})()`

// checkPage memastikan halaman jendela utama benar-benar hidup setelah ditampilkan. Proses tampilan WebView2 bisa mati
// selagi aplikasi lama di tray (PC tidur, driver grafis dimulai ulang, memori habis); jendelanya lalu putih tanpa ada
// yang memulihkan. Tidak dijawab: halaman dimuat ulang; tetap tidak dijawab: aplikasi dimulai ulang, kecuali ada sesi.
func (a *App) checkPage(retry bool) {
	w := a.main
	w.probe++
	n := w.probe
	w.probeOK = false
	w.web.Eval(fmt.Sprintf(pageProbe, (pageWait - 500*time.Millisecond).Milliseconds(), n))
	time.AfterFunc(pageWait, func() {
		a.dispatch(func() {
			if w.probe != n || w.probeOK || a.quitting {
				return
			}
			if !retry {
				log.Printf("tampilan tidak menjawab setelah jendela dibuka: halaman dimuat ulang")
				w.web.Navigate(w.url)
				time.AfterFunc(pageWait, func() { a.dispatch(func() { a.checkPage(true) }) })
				return
			}
			a.winsMu.Lock()
			wins := len(a.wins)
			a.winsMu.Unlock()
			busy := wins > 1
			a.r.Host.Each(func(*host.Session) { busy = true })
			if busy {
				log.Printf("tampilan tetap tidak menjawab; tidak dimulai ulang karena ada sesi yang berjalan")
				return
			}
			log.Printf("tampilan tetap tidak menjawab: aplikasi dimulai ulang")
			desktop.RequestRestart()
		})
	})
}

// openSession membuka jendela baru untuk satu sesi remote; data koneksi diserahkan lewat tiket sekali pakai.
var approvals = struct {
	mu sync.Mutex
	m  map[string]chan string
}{m: map[string]chan string{}}

// askApproval menampilkan jendela utama dengan dialog "Izinkan / Lihat saja / Tolak" untuk sambungan masuk
// dari `from` dan menunggu jawabannya (maks. 60 detik).
func (a *App) askApproval(from, kind string) string {
	id := common.RandHex(8)
	ch := make(chan string, 1)
	approvals.mu.Lock()
	approvals.m[id] = ch
	approvals.mu.Unlock()
	ib, _ := json.Marshal(id)
	fb, _ := json.Marshal(from)
	kb, _ := json.Marshal(kind)
	a.dispatch(func() {
		a.show()
		a.evalIn(a.main, "window.shell && shell.askApprove && shell.askApprove("+string(ib)+","+string(fb)+","+string(kb)+")")
	})
	var ans string
	select {
	case ans = <-ch:
	case <-time.After(60 * time.Second):
	}
	approvals.mu.Lock()
	delete(approvals.m, id)
	approvals.mu.Unlock()
	a.dispatch(func() { a.evalIn(a.main, "window.shell && shell.approveGone && shell.approveGone("+string(ib)+")") })
	switch ans {
	case "allow", "view", "deny":
		return ans
	}
	return ""
}

func (a *App) openSession(ticket []byte, title string) {
	n := common.RandHex(16)
	a.tickMu.Lock()
	a.tickets[n] = ticket
	a.tickMu.Unlock()
	time.AfterFunc(2*time.Minute, func() { // tiket yang tidak diambil dibuang
		a.tickMu.Lock()
		delete(a.tickets, n)
		a.tickMu.Unlock()
	})
	a.dispatch(func() {
		if _, err := a.newWin(true, fmt.Sprintf("http://127.0.0.1:%d/?app=1&s=%s", a.r.Port, n), title, true); err != nil {
			log.Printf("jendela sesi: %v", err)
			messageBox(err.Error())
		}
	})
}

// loadAppIcon mengambil ikon dari resource exe (dipasang lewat rsrc .syso).
func loadAppIcon(hinst uintptr, size int) uintptr {
	var name uintptr
	cb := syscall.NewCallback(func(_, _, n, _ uintptr) uintptr { name = n; return 0 })
	procEnumResNames.Call(hinst, 14, cb, 0) // RT_GROUP_ICON
	if name == 0 {
		return 0
	}
	flags := uintptr(0x8000) // LR_SHARED
	if size == 0 {
		flags |= 0x40 // LR_DEFAULTSIZE
	}
	h, _, _ := winapi.ProcLoadImage.Call(hinst, name, 1, uintptr(size), uintptr(size), flags)
	return h
}

func appWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	a := theApp
	var w *Win
	if a != nil {
		w = a.winOf(hwnd)
	}
	if w == nil {
		r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
		return r
	}
	switch msg {
	case wmEraseBkgnd: // latar per jendela (kuas kelasnya putih): jendela gelap tidak berkedip putih saat dibuka / diubah ukurannya
		if br := a.brush(w.bgColor()); br != 0 {
			var rc winapi.Rect
			winapi.ProcGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			winapi.ProcFillRect.Call(wp, uintptr(unsafe.Pointer(&rc)), br)
			return 1
		}
	case wmNCCalcSize:
		if wp != 0 && w.ownCaption && !w.full {
			rc := (*winapi.Rect)(unsafe.Pointer(lp)) // NCCALCSIZE_PARAMS.rgrc[0]
			top := rc.T
			r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
			rc.T = top // area judul jadi milik halaman; bingkai kiri/kanan/bawah tetap untuk resize
			if z, _, _ := winapi.ProcIsZoomed.Call(hwnd); z != 0 {
				rc.T += w.frameY()
			}
			return r
		}
	case wmSize:
		if w.web != nil {
			if w == a.main && wp == 1 { // SIZE_MINIMIZED
				w.setVisible(false)
				break
			}
			if v, _, _ := winapi.ProcIsWindowVisible.Call(hwnd); w == a.main && v != 0 {
				w.web.Show()
			}
			w.web.Resize()
			if z := wp == 2; z != w.zoomed { // SIZE_MAXIMIZED
				w.zoomed = z
				w.web.Eval(fmt.Sprintf("window.bdApp && bdApp.maxState && bdApp.maxState(%v)", z))
			}
		}
	case 0x007E: // WM_DISPLAYCHANGE
		if w == a.main { // pesan ini datang ke setiap jendela
			a.r.Host.ScreensChanged()
		}
	case wmMove, wmMoving:
		if w.web != nil {
			w.web.NotifyParentWindowPositionChanged()
		}
	case wmSetFocus: // Jendela yang diaktifkan mendapat fokusnya di sini, dari DefWindowProc untuk WM_ACTIVATE. Diteruskan ke halamannya
		// sebelum itu (di WM_ACTIVATE), fokusnya langsung direbut lagi: sesudah Alt+Tab tidak ada ketikan yang sampai, sampai gambarnya diklik.
		if w.web != nil {
			w.web.Focus()
			return 0
		}
	case wmGetMinMaxInfo:
		mi := (*minMaxInfo)(unsafe.Pointer(lp))
		mi.MinTrackSize = winapi.Point{X: 640, Y: 440}
		return 0
	case wmClose:
		if w.session { // jendela sesi: putuskan dengan rapi lalu tutup (paksa tutup bila halaman tidak menjawab)
			if !w.closing && w.web != nil {
				w.closing = true
				w.web.Eval("window.bdApp && bdApp.closing ? bdApp.closing() : window.chrome.webview.postMessage('{\"cmd\":\"destroy\"}')")
				time.AfterFunc(2*time.Second, func() { a.dispatch(func() { w.destroy() }) })
				return 0
			}
			w.destroy()
			return 0
		}
		if !a.quitting && a.r.Host.CloseQuit.Load() { // Pengaturan › Saat jendela ditutup: Keluar
			winapi.ProcPostMessage.Call(hwnd, wmAppQuit, 0, 0)
			return 0
		}
		if !a.quitting {
			a.hide()
			return 0
		}
	case wmDestroy:
		a.winsMu.Lock()
		delete(a.wins, hwnd)
		a.winsMu.Unlock()
		if w.gone != nil {
			close(w.gone)
		}
		if w.media != nil {
			w.media.w.Store(nil)
		}
		access.Outgoing.Set(w, "") // jendela sesi ditutup: PC yang dikendalikannya boleh menyambung ke sini lagi
		if w == a.main {
			if !a.restart { // selain itu pengontrolnya menyambung ulang ke proses yang baru
				a.r.Host.SayQuit()
			}
			a.r.Host.AbortFiles(host.QuitWait)
			winapi.ProcPostQuitMessage.Call(0)
		}
		return 0
	case wmEndSession: // Windows dimatikan, pengguna logout, atau pemasang program lain meminta FarGrip ditutup
		if w == a.main { // pesan ini datang ke setiap jendela
			if wp != 0 {
				a.r.Host.WindowsEnds(lp)
				a.r.Host.InterruptFiles(host.QuitWait)
			}
			time.AfterFunc(trayBackAfter(wp != 0), func() { a.dispatch(a.trayBack) })
		}
		return 0
	case wmAppDispatch:
		a.drain()
		return 0
	case wmAppShow:
		a.show()
		return 0
	case wmAppQuit:
		a.quitting = true
		a.winsMu.Lock()
		var others []uintptr
		for h, x := range a.wins {
			if x != a.main {
				others = append(others, h)
			}
		}
		a.winsMu.Unlock()
		for _, h := range others {
			winapi.ProcDestroyWindow.Call(h)
		}
		winapi.ProcDestroyWindow.Call(a.main.hwnd)
		return 0
	}
	r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

// destroy menutup jendela sesi (sekali saja).
func (w *Win) destroy() {
	if w.a.winOf(w.hwnd) == w {
		winapi.ProcDestroyWindow.Call(w.hwnd)
	}
}

func (a *App) loop() {
	var m winapi.WinMsg
	for {
		r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// dispatch menjalankan f di thread UI (wajib untuk semua panggilan WebView2).
func (a *App) dispatch(f func()) {
	a.mu.Lock()
	a.queue = append(a.queue, f)
	a.mu.Unlock()
	winapi.ProcPostMessage.Call(a.main.hwnd, wmAppDispatch, 0, 0)
}

func (a *App) drain() {
	a.mu.Lock()
	q := a.queue
	a.queue = nil
	a.mu.Unlock()
	for _, f := range q {
		f()
	}
}

// evalIn menjalankan JS di jendela w (bila jendela itu masih ada).
func (a *App) evalIn(w *Win, js string) {
	a.dispatch(func() {
		if w != nil && w.web != nil && a.winOf(w.hwnd) == w {
			w.web.Eval(js)
		}
	})
}

func (a *App) show() {
	h := a.main.hwnd
	winapi.ProcShowWindow.Call(h, 5)
	if r, _, _ := winapi.ProcIsIconic.Call(h); r != 0 {
		winapi.ProcShowWindow.Call(h, 9)
	}
	a.main.setVisible(true)
	winapi.ProcSetForeground.Call(h)
	a.main.web.Focus()
	a.checkPage(false)
}

func (a *App) hide() {
	w := a.main
	if w.full {
		w.setFullscreen(false)
	}
	w.web.Eval("window.bdApp && bdApp.onHide()")
	winapi.ProcShowWindow.Call(w.hwnd, 0)
	w.setVisible(false)
	w.capture.Store(false)
}

func (w *Win) onWebMessage(raw string) {
	a := w.a
	var m struct {
		Cmd      string          `json:"cmd"`
		On       bool            `json:"on"`
		Text     string          `json:"text"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Password string          `json:"password"`
		Base     string          `json:"base"`
		Acct     bool            `json:"acct"`
		Opts     json.RawMessage `json:"opts"`
		Args     json.RawMessage `json:"args"`
	}
	if json.Unmarshal([]byte(raw), &m) != nil {
		return
	}
	switch m.Cmd {
	case "alive": // jawaban checkPage; on=false: yang tampil bukan dasbor (mis. halaman galat karena dimuat terlalu dini)
		if m.ID == strconv.Itoa(w.probe) && m.On {
			w.probeOK = true
		}
	case "fullscreen":
		w.setFullscreen(m.On)
	case "capture":
		lk := map[string]bool{}
		for _, c := range strings.Split(m.Text, ",") {
			if c = strings.TrimSpace(c); c != "" && len(lk) < 64 {
				lk[c] = true
			}
		}
		w.localKeys.Store(lk)
		w.capture.Store(m.On)
	case "theme":
		w.setTheme(m.On)
		if !w.session && m.Text != "" { // dasbor: ingat pilihannya untuk pembukaan berikutnya
			a.rememberTheme(m.Text)
		}
	case "lang": // bahasa dasbor; jendela sesi bisa masih memakai bahasa yang lama
		if !w.session {
			a.rememberLang(m.Text)
		}
	case "title":
		t := common.AppName
		if m.Text != "" {
			t = m.Text
			if !w.session {
				t += " · " + common.AppName
			}
		}
		winapi.ProcSetWindowText.Call(w.hwnd, uintptr(unsafe.Pointer(winapi.Utf16(t))))
	case "caption":
		w.setOwnCaption(m.On)
	case "drag": // tekan di bar HTML = seret jendela seperti title bar biasa
		var pt winapi.Point
		winapi.ProcGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
		winapi.ProcReleaseCapture.Call()
		winapi.ProcPostMessage.Call(w.hwnd, wmNCLButtonDown, 2, uintptr(uint16(pt.X))|uintptr(uint16(pt.Y))<<16) // HTCAPTION
	case "min":
		winapi.ProcShowWindow.Call(w.hwnd, 6)
	case "max":
		if z, _, _ := winapi.ProcIsZoomed.Call(w.hwnd); z != 0 {
			winapi.ProcShowWindow.Call(w.hwnd, 9)
		} else {
			winapi.ProcShowWindow.Call(w.hwnd, 3)
		}
	case "close":
		winapi.ProcPostMessage.Call(w.hwnd, wmClose, 0, 0)
	case "peer": // jendela sesi: PC yang sedang dikendalikannya ("" = tidak lagi); host menolak kendali balik dari sana
		if w.session {
			access.Outgoing.Set(w, m.ID)
		}
	case "destroy": // jendela sesi selesai
		if w.session {
			a.dispatch(func() { w.destroy() })
		}
	case "hide":
		if !w.session {
			a.hide()
		}
	case "quit":
		winapi.ProcPostMessage.Call(a.main.hwnd, wmAppQuit, 0, 0)
	case "restart":
		a.restart = true
		winapi.ProcPostMessage.Call(a.main.hwnd, wmAppQuit, 0, 0)
	case "openSession": // dasbor: buka jendela remote baru untuk satu mesin
		if !common.IdRe.MatchString(strings.ReplaceAll(m.ID, " ", "")) {
			return
		}
		opts := m.Opts
		if len(opts) == 0 || !json.Valid(opts) {
			opts = json.RawMessage("{}")
		}
		t, _ := json.Marshal(map[string]any{"id": strings.ReplaceAll(m.ID, " ", ""), "password": m.Password,
			"base": m.Base, "acct": m.Acct, "opts": opts, "name": m.Name})
		title := m.Name
		if title == "" {
			title = common.FormatID(m.ID)
		}
		a.openSession(t, title)
	case "relay": // jendela sesi -> dasbor: kabar sesi (tersambung, galat, selesai)
		if !w.session || !json.Valid(m.Args) {
			return
		}
		nb, _ := json.Marshal(m.Name)
		ib, _ := json.Marshal(m.ID)
		a.evalIn(a.main, "window.shell && shell.relay && shell.relay("+string(nb)+","+string(ib)+","+string(m.Args)+")")
	case "hub", "hubSend", "hubClose", "way": // jendela sesi yang jaringannya berganti
		w.onDoor(m.Cmd, m.ID, m.Text, m.Args)
	case "approve": // jawaban dialog persetujuan sambungan masuk (hanya dari jendela utama)
		if w.session {
			return
		}
		approvals.mu.Lock()
		ch := approvals.m[m.ID]
		delete(approvals.m, m.ID)
		approvals.mu.Unlock()
		if ch != nil {
			ch <- m.Text
		}
	case "pickdir": // dialog pilih folder; dijalankan di luar event WebView2 karena dialognya modal
		start := m.Text
		a.dispatch(func() {
			p := w.pickFolder(start)
			b, _ := json.Marshal(p)
			w.web.Eval("window.bdPickedDir && bdPickedDir(" + string(b) + ")")
		})
	}
}

// pickFolder membuka dialog "Pilih folder" Windows (IFileOpenDialog); "" bila dibatalkan.
func (w *Win) pickFolder(start string) string {
	winapi.ProcCoInitializeEx.Call(0, 2) // STA; biasanya sudah oleh WebView2
	return desktop.ShellPick(w.hwnd, true, common.Lt("Pilih folder untuk file yang diterima", "Choose a folder for received files"), start)
}

// setOwnCaption menyembunyikan/memunculkan title bar Windows (diganti bar HTML). Keadaan maksimalnya dikabarkan setiap kali:
// halaman yang dimuat ulang (mis. sesudah berganti bahasa) belum tahu tombol mana yang harus digambar.
func (w *Win) setOwnCaption(on bool) {
	if w.ownCaption != on {
		w.ownCaption = on
		winapi.ProcSetWindowPos.Call(w.hwnd, 0, 0, 0, 0, 0, 0x0001|0x0002|0x0004|0x0010|0x0020) // NOSIZE|NOMOVE|NOZORDER|NOACTIVATE|FRAMECHANGED
		if w.web != nil {
			w.web.Resize()
		}
	}
	if w.web != nil {
		z, _, _ := winapi.ProcIsZoomed.Call(w.hwnd)
		w.zoomed = z != 0
		w.web.Eval(fmt.Sprintf("window.bdApp && bdApp.maxState && bdApp.maxState(%v)", w.zoomed))
	}
}

// frameY = tebal bingkai atas yang keluar layar saat jendela maksimal.
func (w *Win) frameY() int32 {
	if winapi.ProcGetDpiForWindow.Find() == nil && winapi.ProcMetricsForDpi.Find() == nil {
		dpi, _, _ := winapi.ProcGetDpiForWindow.Call(w.hwnd)
		f, _, _ := winapi.ProcMetricsForDpi.Call(33, dpi)  // SM_CYFRAME
		pb, _, _ := winapi.ProcMetricsForDpi.Call(92, dpi) // SM_CXPADDEDBORDER
		return int32(f) + int32(pb)
	}
	return winapi.Metric(33) + winapi.Metric(92)
}

// setTheme menyamakan bingkai / title bar Windows dan warna latar jendela dengan UI: jendela sesi selalu gelap,
// dasbor terang atau gelap mengikuti pilihan tema di halaman (web/theme.js).
func (w *Win) setTheme(dark bool) {
	w.dark = dark
	d, caption, text := int32(0), uint32(0x00FFFFFF), uint32(0x00181514)
	if dark {
		d, caption, text = 1, 0x00110F0E, 0x00EBE9E8
		if !w.session {
			caption = w.bgColor()
		}
	}
	procDwmSetAttr.Call(w.hwnd, 20, uintptr(unsafe.Pointer(&d)), 4)       // DWMWA_USE_IMMERSIVE_DARK_MODE
	procDwmSetAttr.Call(w.hwnd, 35, uintptr(unsafe.Pointer(&caption)), 4) // DWMWA_CAPTION_COLOR
	procDwmSetAttr.Call(w.hwnd, 36, uintptr(unsafe.Pointer(&text)), 4)    // DWMWA_TEXT_COLOR
	// warna sebelum halaman digambar (dan saat jendela diperbesar lebih cepat dari halamannya)
	if w.ctl2 != nil {
		w.ctl2.PutDefaultBackgroundColor(w.webBG())
	}
}

// bgColor = warna latar jendela (COLORREF), sama dengan latar halaman yang dimuat di dalamnya (lihat theme.go).
func (w *Win) bgColor() uint32 {
	switch {
	case w.session:
		return desktop.BgrOf(desktop.BgSession)
	case w.dark:
		return desktop.BgrOf(desktop.BgDashDark)
	}
	return desktop.BgrOf(desktop.BgDashLight)
}

func (w *Win) webBG() edge.COREWEBVIEW2_COLOR {
	c := w.bgColor()
	return edge.COREWEBVIEW2_COLOR{A: 255, R: uint8(c), G: uint8(c >> 8), B: uint8(c >> 16)}
}

func (a *App) brush(c uint32) uintptr {
	if b, ok := a.brushes[c]; ok {
		return b
	}
	b, _, _ := procCreateSolidBrush.Call(uintptr(c))
	if b == 0 {
		return 0 // gagal: pemanggil memakai kuas kelas jendela
	}
	if a.brushes == nil {
		a.brushes = map[uint32]uintptr{}
	}
	a.brushes[c] = b
	return b
}

func themeFile() string { return filepath.Join(config.AppDataDir(), "theme") }

// windowsAppsDark = "mode aplikasi" Windows sedang gelap (Settings › Personalization › Colors). WebView2 memakai
// setelan yang sama untuk prefers-color-scheme, jadi pilihan "Ikuti Windows" di halaman cocok dengan ini.
func windowsAppsDark() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && v == 0
}

// dashDark = dasbor akan tampil gelap? Dipakai saat jendela dibuat, sebelum halaman sempat mengabarkan temanya.
func (a *App) dashDark() bool {
	if a.themePref == "" {
		a.themePref = desktop.LoadThemePref(themeFile())
	}
	return desktop.ThemeIsDark(a.themePref, windowsAppsDark())
}

// rememberTheme menyimpan pilihan tema yang dikabarkan dasbor bila berubah.
func (a *App) rememberTheme(pref string) {
	pref = desktop.NormThemePref(pref)
	if pref == a.themePref {
		return
	}
	a.themePref = pref
	os.MkdirAll(config.AppDataDir(), 0o755)
	if err := desktop.SaveThemePref(themeFile(), pref); err != nil {
		log.Printf("tema: pilihan tidak tersimpan: %v", err)
	}
}

func langFile() string { return filepath.Join(config.AppDataDir(), "lang") }

// installerLang membaca bahasa yang dipilih di installer; "" bila tidak dipasang dengan installer atau tidak ditanya (/S).
func installerLang() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, common.UninstallKey, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(common.InstallerLangValue)
	return v
}

// windowsLang = bahasa tampilan Windows pengguna ini, mis. "en-US"; "" = tidak diketahui.
func windowsLang() string {
	l, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil || len(l) == 0 {
		return ""
	}
	return l[0]
}

// rememberLang memasang bahasa yang dikabarkan dasbor untuk teks milik Windows, dan menyimpannya bila berubah.
func (a *App) rememberLang(pref string) {
	pref = common.NormLang(pref)
	if pref == common.UiLang() {
		return
	}
	common.SetUILang(pref)
	a.retitleTray()
	os.MkdirAll(config.AppDataDir(), 0o755)
	if err := common.SaveLangPref(langFile(), pref); err != nil {
		log.Printf("bahasa: pilihan tidak tersimpan: %v", err)
	}
}

// retitleTray menulis ulang menu tray dalam bahasa yang berlaku sekarang.
func (a *App) retitleTray() {
	a.trayMu.Lock()
	defer a.trayMu.Unlock()
	if a.trayOpen == nil {
		return // runTray memanggilnya lagi begitu menunya ada
	}
	a.trayOpen.SetTitle(common.Lt("Buka FarGrip", "Open FarGrip"))
	a.trayQuit.SetTitle(common.Lt("Keluar", "Quit"))
	a.trayQuit.SetTooltip(common.Lt("Hentikan FarGrip (PC ini tidak bisa diremote)", "Stop FarGrip (this PC can no longer be controlled remotely)"))
}

func (w *Win) setFullscreen(on bool) {
	if on == w.full {
		w.web.Eval(fmt.Sprintf("window.bdApp && bdApp.fullscreen(%v)", on))
		return
	}
	gwlStyle := ^uintptr(15) // GWL_STYLE (-16)
	if on {
		w.savedStyle, _, _ = winapi.ProcGetWindowLongPtr.Call(w.hwnd, gwlStyle)
		w.savedPlace = windowPlacement{Length: uint32(unsafe.Sizeof(windowPlacement{}))}
		winapi.ProcGetWindowPlace.Call(w.hwnd, uintptr(unsafe.Pointer(&w.savedPlace)))
		mon, _, _ := winapi.ProcMonitorFromWindow.Call(w.hwnd, 2)
		var mi winapi.MonitorInfoEx
		mi.Size = uint32(unsafe.Sizeof(mi))
		winapi.ProcGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&mi)))
		winapi.ProcSetWindowLongPtr.Call(w.hwnd, gwlStyle, w.savedStyle&^wsOverlappedWindow)
		rc := mi.Monitor
		winapi.ProcSetWindowPos.Call(w.hwnd, 0, uintptr(rc.L), uintptr(rc.T), uintptr(rc.R-rc.L), uintptr(rc.B-rc.T), 0x0200|0x0020)
	} else {
		w.full = false // sebelum FRAMECHANGED, supaya WM_NCCALCSIZE tahu title bar sendiri dipakai lagi
		winapi.ProcSetWindowLongPtr.Call(w.hwnd, gwlStyle, w.savedStyle)
		winapi.ProcSetWindowPlace.Call(w.hwnd, uintptr(unsafe.Pointer(&w.savedPlace)))
		winapi.ProcSetWindowPos.Call(w.hwnd, 0, 0, 0, 0, 0, 0x0001|0x0002|0x0004|0x0200|0x0020)
	}
	w.full = on
	w.web.Eval(fmt.Sprintf("window.bdApp && bdApp.fullscreen(%v)", on))
}

func (a *App) runTray() {
	runtime.LockOSThread()
	id := common.FormatID(a.r.Host.Cfg.ID)
	systray.Run(func() {
		systray.SetIcon(assets.Icon)
		systray.SetTooltip(common.AppName + " · ID " + id)
		mOpen := systray.AddMenuItem("", "") // teksnya: retitleTray
		mID := systray.AddMenuItem("ID: "+id, "")
		mID.Disable()
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("", "")
		a.trayMu.Lock()
		a.trayOpen, a.trayQuit = mOpen, mQuit
		a.trayMu.Unlock()
		a.retitleTray()
		systray.SetOnTapped(func() { winapi.ProcPostMessage.Call(a.main.hwnd, wmAppShow, 0, 0) })
		go func() {
			for {
				select {
				case <-mOpen.ClickedCh:
					winapi.ProcPostMessage.Call(a.main.hwnd, wmAppShow, 0, 0)
				case <-mQuit.ClickedCh:
					systray.Quit()
					winapi.ProcPostMessage.Call(a.main.hwnd, wmAppQuit, 0, 0)
					return
				}
			}
		}()
	}, nil)
}

// trayBackAfter = kapan ikon tray dipasang lagi sesudah WM_ENDSESSION: pustakanya selalu membuang ikon itu, juga bila shutdown-nya
// dibatalkan (ending false). Bila Windows memang berakhir, aplikasi ini sudah berhenti sebelum waktunya; pemasang program lain
// yang meminta FarGrip ditutup mengirim pesan yang sama.
func trayBackAfter(ending bool) time.Duration {
	if ending {
		return 5 * time.Second
	}
	return time.Second
}

// trayBack memasang ikon tray lagi, dengan kabar yang sama seperti saat Explorer dimulai ulang. Tidak berbuat apa-apa bila ikonnya
// masih ada.
func (a *App) trayBack() {
	if a.quitting {
		return
	}
	if hwnd := ownWindow("SystrayClass"); hwnd != 0 { // jendela fyne.io/systray
		msg, _, _ := winapi.ProcRegisterWinMsg.Call(uintptr(unsafe.Pointer(winapi.Utf16("TaskbarCreated"))))
		winapi.ProcPostMessage.Call(hwnd, msg, 0, 0)
	}
}

// ownWindow = jendela teratas berkelas class milik proses ini; 0 bila tidak ada. Program lain bisa memakai nama kelas yang sama.
func ownWindow(class string) (hwnd uintptr) {
	for {
		hwnd, _, _ = transfer.ProcFdFindWindowEx.Call(0, hwnd, uintptr(unsafe.Pointer(winapi.Utf16(class))), 0)
		if hwnd == 0 {
			return 0
		}
		var pid uint32
		agent.ProcGetWindowThreadPid.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid == windows.GetCurrentProcessId() {
			return hwnd
		}
	}
}

// keepLocal: kombinasi tombol sistem ini ada di daftar "tombol yang tetap di PC ini".
// Format sama dengan lkCombo di app.js: 'Alt+Tab', 'Ctrl+Escape', Win sendirian 'MetaLeft'.
func (w *Win) keepLocal(code string, ctrl, alt bool) bool {
	lk, _ := w.localKeys.Load().(map[string]bool)
	if len(lk) == 0 {
		return false
	}
	if code == "MetaLeft" || code == "MetaRight" {
		return lk["MetaLeft"]
	}
	ks, _, _ := winapi.ProcGetAsyncKeyState.Call(0x10)
	shift := ks&0x8000 != 0
	c := code
	if alt {
		c = "Alt+" + c
	}
	if ctrl {
		c = "Ctrl+" + c
	}
	if lk[c] {
		return true
	}
	if shift {
		i := strings.LastIndex(c, code)
		return lk[c[:i]+"Shift+"+code]
	}
	return false
}

// runKeyboardHook: saat jendela sesi yang sedang di depan meminta "capture", tombol sistem
// (Win, Alt+Tab, Alt+F4, Ctrl/Alt+Esc, Print Screen) dicegat dan diteruskan ke PC remote di jendela itu,
// bukan dijalankan di PC ini.
func (a *App) runKeyboardHook() {
	runtime.LockOSThread()
	proc := syscall.NewCallback(func(nCode, wp, lp uintptr) uintptr {
		if int32(nCode) == 0 {
			fg, _, _ := winapi.ProcGetForeground.Call()
			if w := a.winOf(fg); w != nil && w.capture.Load() {
				k := (*winapi.KbdLLHook)(unsafe.Pointer(lp))
				if k.Flags&0x10 == 0 { // bukan input injeksi
					down := wp == 0x100 || wp == 0x104
					alt := k.Flags&0x20 != 0
					ks, _, _ := winapi.ProcGetAsyncKeyState.Call(0x11)
					ctrl := ks&0x8000 != 0
					code := ""
					if !down {
						code = a.swallowed[k.VkCode]
						delete(a.swallowed, k.VkCode)
					} else {
						switch {
						case k.VkCode == 0x5B:
							code = "MetaLeft"
						case k.VkCode == 0x5C:
							code = "MetaRight"
						case k.VkCode == 0x09 && alt:
							code = "Tab"
						case k.VkCode == 0x1B && (alt || ctrl):
							code = "Escape"
						case k.VkCode == 0x2C:
							code = "PrintScreen"
						case k.VkCode == 0x73 && alt:
							code = "F4"
						case k.VkCode == 0x20 && alt:
							code = "Space"
						}
						if code != "" && w.keepLocal(code, ctrl, alt) {
							code = "" // ada di daftar "tombol yang tetap di PC ini": biarkan Windows menjalankannya
						}
						if code != "" {
							a.swallowed[k.VkCode] = code
						}
					}
					if code != "" {
						a.evalIn(w, fmt.Sprintf("window.bdHostKey && bdHostKey(%q, %v)", code, down))
						return 1
					}
				}
			}
		}
		r, _, _ := winapi.ProcCallNextHookEx.Call(0, nCode, wp, lp)
		return r
	})
	h, _, err := winapi.ProcSetWindowsHookEx.Call(13, proc, a.hinst, 0) // WH_KEYBOARD_LL
	if h == 0 {
		log.Printf("hook keyboard gagal: %v", err)
		return
	}
	var m winapi.WinMsg
	for {
		r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
	}
}
