//go:build windows

package host

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/account"
	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/desktop"
	"fargrip/internal/diag"
	hubpkg "fargrip/internal/hub"
	"fargrip/internal/input"
	"fargrip/internal/install"
	"fargrip/internal/lend"
	mediapkg "fargrip/internal/media"
	"fargrip/internal/migrate"
	"fargrip/internal/network"
	"fargrip/internal/power"
	"fargrip/internal/privacy"
	"fargrip/internal/proto"
	relaypkg "fargrip/internal/relay"
	"fargrip/internal/service"
	"fargrip/internal/transfer"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	h264FmtpBase = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
)

type Host struct {
	Cfg     *config.Config
	hubURLs []string
	ice     []webrtc.ICEServer
	Api     *webrtc.API // tes: jaringan tiruan untuk sesi tanpa kartu VPN; nil = setelan sesinya sendiri (sessionPC)
	media   *mediapkg.Media
	audio   *mediapkg.Audio
	boot    config.Config // nilai config saat mulai: pembanding "perlu mulai ulang"

	relayOnly bool // uji (-relay-only): sesi lewat hub hanya boleh memakai relay

	// dari halaman Pengaturan, langsung berlaku tanpa mulai ulang
	lockOnDC    atomic.Bool
	noRemote    atomic.Bool
	noFiles     atomic.Bool
	RotatePw    atomic.Bool
	CloseQuit   atomic.Bool
	sessEndOnce sync.Once                    // lihat ends
	sessEnds    *access.SessAfter            // password baru dan kunci PC sesudah sesi terakhir; dipakai lewat ends
	Priv        *privacy.PrivOwners          // siapa saja yang menyalakan mode privasi di PC ini (privacy.go)
	Lock        *InputLock                   // siapa saja yang memblokir keyboard dan mouse PC ini (inputlock.go)
	mutes       mediapkg.HostMutes           // sesi yang sedang membisukan PC ini (hostmute.go)
	noAcct      atomic.Bool                  // tolak akses akun yang sama (tanpa password)
	HubWS       atomic.Pointer[proto.WsConn] // koneksi ke hub saat ini (nil = tidak terhubung)
	statusMu    sync.Mutex                   // dipegang selama jumlah sesi dihitung dan dikirim ke hub (reportStatus)
	cards       cardWatch                    // kartu jaringan yang diketahui hub (watchCards)
	hubNow      atomic.Bool                  // sambung ulang ke hub sekarang (masuk / keluar akun, ganti alamat hub): tanpa jeda
	AcctHook    atomic.Value                 // func(): hub mengabari daftar mesin akun berubah (dasbor memuat ulang; No. 4)
	wol         wake.WolGate                 // perintah bangun dari hub: syarat dan batasnya (wol.go)
	wakeKeys    *wake.WakeKeeper             // kunci bangun akun (wolkey.go)
	fileDirV    atomic.Value                 // string; kosong = Downloads\FarGrip
	acctNewPw   sync.Mutex                   // dipegang selama password akun baru dibuat dari PC ini (AcctLocal.NewPw)
	google      *account.GoogleApp           // masuk dengan Google (googleapp.go); nil = host tanpa jendela
	ShowHook    atomic.Value                 // func(): jendela aplikasi ke depan
	AcctNow     chan struct{}                // periksa token akun ke hub sekarang (acctCheckNow)
	hubDoubt    chan struct{}                // koneksi ke hub mungkin mati: tanyakan sekarang (doubtHub)
	hubAddrs    addrBook                     // alamat IP hub yang terakhir berhasil
	Headless    bool                         // tanpa jendela: config.json milik aplikasi, bukan proses ini (lihat acctEdit)
	Disk        config.ConfigDisk            // config.json seperti yang terakhir diketahui proses ini (saveCfg); dijaga h.mu
	saveSoon    chan struct{}                // penyimpanan config.json yang gagal diteruskan sekarang (syncLoop)
	appHere     atomic.Bool                  // tanpa jendela: aplikasi dengan ID yang sama sedang jalan, jadi hub publik miliknya (watchApp)
	Fs          *transfer.FsLocal            // unduhan ke PC ini dari jendela Transfer file (nil di host SYSTEM)
	lend        *lend.Lender                 // mikrofon dan kamera pengontrol untuk program di PC ini (lend.go; nil di host SYSTEM)
	flows       network.FlowMemory           // bitrate Otomatis lewat internet yang terakhir muat di tiap jalur (flowleap.go)
	quit        atomic.Bool                  // orang di PC ini menutup FarGrip (SayQuit)
	virtWatched atomic.Bool                  // watchVirt sedang berjaga
	screensSoon *time.Timer                  // ScreensChanged yang menunggu susunan layarnya tenang; dijaga h.mu

	ffmpegFlag  string
	encoderFlag string
	noAudio     bool
	dl          mediapkg.DlState

	Mu       sync.Mutex
	Sessions map[string]*Session
	sids     access.SidLog
	// kanal file sesi yang sudah ditutup, selama file yang belum selesai masih dibuang (dijaga h.mu)
	discarding map[*FileRecv]bool
	Gate       *access.AuthGate // pemeriksa permintaan sambung (connauth.go)

	// approver menampilkan dialog persetujuan di PC ini (aplikasi): "allow" | "view" | "deny" | "" (tak dijawab).
	// kind "term" = permintaan Terminal (tanpa pilihan "lihat saja").
	// nil = tidak ada yang bisa menyetujui (host tanpa jendela / host SYSTEM).
	Approver func(from, kind string) string
	Asking   map[string]bool // sumber yang permintaannya sedang ditanyakan (dijaga h.mu)
	asks     *access.AskGate // batas permintaan izin (h.mu)

	owner string // host SYSTEM: SID pengguna Windows pemiliknya (owner.go)

	hubICE    []webrtc.ICEServer // ICE (TURN sementara) dari hub publik; dijaga h.mu
	hubICEExp time.Time
	svcTok    string // penanda permintaan pasang/hapus layanan terakhir (secure_windows.go); dijaga h.mu

	clip     clipDesk
	cursorMu sync.Mutex
	cursor   *input.CursorShape
}

func NewAPI(se webrtc.SettingEngine) (*webrtc.API, error) {
	se.LoggerFactory = common.PionLogs()
	se.SetICETimeouts(3*time.Second, 27*time.Second, 2*time.Second) // "disconnected" (doubtHub), "failed" 30 detik sesudah putus, dan jarak pemeriksaannya
	se.SetSCTPRTOMax(time.Second)                                   // sesudah jalurnya putus, pesan ke pengontrol dikirim lagi tiap detik, bukan 2, 4, 8 detik kemudian
	se.BufferFactory = network.ReportBuffer                         // laporan tentang aliran kiriman ulang
	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"},
		{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "transport-cc"}}
	for i, f := range []string{mediapkg.H264FmtpHigh, h264FmtpBase} {
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: f, RTCPFeedback: fb},
			PayloadType:        webrtc.PayloadType(102 + i),
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
		if err := network.RegisterVideoRTX(m, webrtc.PayloadType(102+i)); err != nil {
			return nil, err
		}
	}
	if err := network.RegisterVideoFEC(m); err != nil { // paket cadangan (sendfec.go)
		return nil, err
	}
	if err := mediapkg.RegisterAudioCodecs(m); err != nil { // Opus + RED, dengan NACK (redtrack.go)
		return nil, err
	}
	for _, uri := range []string{network.PlayoutDelayURI, network.AbsSendTimeURI} {
		if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: uri}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	ir := &interceptor.Registry{}
	ir.Add(network.FecFactory{Stream: videoStream}) // harus yang pertama, lalu DupFactory: yang pertama yang paling dekat dengan jaringan
	ir.Add(network.DupFactory{Stream: videoStream})
	if err := webrtc.RegisterDefaultInterceptorsWithOptions(m, ir, webrtc.WithInterceptorLoggerFactory(se.LoggerFactory),
		webrtc.WithNackResponderOptions(nack.ResponderSize(network.ResendMemory))); err != nil {
		return nil, err
	}
	ir.Add(network.RtpExtFactory{Stream: videoStream})
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)), nil
}

func toPionICE(in []proto.ICEServer) []webrtc.ICEServer {
	var out []webrtc.ICEServer
	for _, s := range in {
		out = append(out, webrtc.ICEServer{URLs: s.URLs, Username: s.Username, Credential: s.Credential})
	}
	return out
}

type HostOptions struct {
	Hub, Listen, Password, Turn, FFmpeg, Encoder string
	NewPass, LockOnDC, NoAudio, Minimized        bool
	System                                       bool // host SYSTEM dari layanan (akses tanpa pengawasan)
	RelayOnly                                    bool // uji: paksa sesi lewat relay
	Headless                                     bool // tanpa jendela: "FarGrip.exe host", juga host SYSTEM
}

func HostFlags(name string, args []string) *HostOptions {
	o := &HostOptions{Headless: name == "host"}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.StringVar(&o.Hub, "hub", "", "URL hub publik, mis. https://desk.domainmu.com (disimpan di config)")
	fs.StringVar(&o.Listen, "listen", ":8780", "alamat hub lokal")
	fs.StringVar(&o.Password, "password", "", "set password tetap")
	fs.BoolVar(&o.NewPass, "new-password", false, "buat password acak baru")
	fs.StringVar(&o.Turn, "turn", "", `TURN server, mis. "turn:1.2.3.4:3478|user|pass" (disimpan di config)`)
	fs.StringVar(&o.FFmpeg, "ffmpeg", "", "path ffmpeg.exe")
	fs.StringVar(&o.Encoder, "encoder", "auto", "auto | h264_qsv | h264_nvenc | h264_amf | libx264")
	fs.BoolVar(&o.LockOnDC, "lock-on-disconnect", false, "kunci PC saat sesi terakhir putus")
	fs.BoolVar(&o.NoAudio, "no-audio", false, "matikan audio")
	fs.BoolVar(&o.Minimized, "minimized", false, "mulai tersembunyi di tray (aplikasi)")
	fs.BoolVar(&o.System, "system", false, "host SYSTEM untuk akses tanpa pengawasan (dijalankan layanan)")
	fs.BoolVar(&o.RelayOnly, "relay-only", false, "uji: sesi yang masuk hanya boleh lewat relay (TURN), untuk mengecek relay hub")
	fs.Parse(args)
	return o
}

// Running = host yang sedang aktif beserta hub lokal & pencarian perangkat.
type Running struct {
	Host *Host
	Hub  *hubpkg.Hub
	Port int
	Disc *network.Discovery
	URLs []string
}

func StartHost(o *HostOptions) (*Running, error) {
	winapi.SetDPIAware()
	var cfg *config.Config
	var disk config.ConfigDisk
	owner := ""
	if o.System {
		config.SystemMode = true
		service.SvcStart("host")
		install.ExitWithService()
		var err error
		if cfg, owner, err = config.WaitHostJSON(); err != nil {
			return nil, fmt.Errorf("host.json belum ada / tidak valid (buka FarGrip sekali sebagai pengguna): %w", err)
		}
		if cfg.English {
			common.SetUILang("en")
		}
		config.ConfigPathOverride = config.HostJSONPath() // tidak ada yang disimpan lewat sini (ConfigDisk.save)
		o.NoAudio = true
		o.Password, o.NewPass, o.Hub, o.Turn = "", false, "", ""
	} else {
		cfg = config.LoadConfig()
		disk = config.OpenedConfig(cfg)
	}
	if o.Password != "" {
		cfg.Password = o.Password
	} else if o.NewPass {
		cfg.Password = common.RandPassword(8)
		disk.Invented(cfg)
	}
	if hub := strings.TrimRight(o.Hub, "/"); hub != "" && hub != cfg.Hub {
		cfg.SetHub(hub, common.DefaultHub)
		cfg.StayHub = false
	}
	if o.Turn != "" {
		cfg.Turn = o.Turn
	}
	disk.Save(cfg)

	iceList := hubpkg.ParseICE(cfg.Turn)
	h := &Host{Cfg: cfg, Disk: disk, ice: toPionICE(iceList), boot: *cfg,
		Sessions: map[string]*Session{}, Asking: map[string]bool{}, ffmpegFlag: o.FFmpeg, encoderFlag: o.Encoder, noAudio: o.NoAudio,
		relayOnly: o.RelayOnly, Priv: privacy.NewPrivOwners(privacy.WinScreen{}), AcctNow: make(chan struct{}, 1), hubDoubt: make(chan struct{}, 1), saveSoon: make(chan struct{}, 1), Headless: o.Headless, owner: owner}
	h.Gate = access.NewAuthGate(h.AuthConf, func(ws access.Sender, m proto.Msg, ke []byte) { h.afterAuth(ws.(*proto.WsConn), m, ke) })
	h.Gate.After = h.Ends()
	h.Lock = newInputLock()
	h.wireInputLock()
	h.Priv.Open = h.lockFirst
	h.Priv.Lock, h.Priv.Safe = lockPC, privacy.InputHeld
	h.mutes.Set = mediapkg.SetHostMute
	h.wakeKeys = h.newWakeKeeper()
	if !o.Headless && !config.SystemMode {
		name, _ := os.Hostname()
		h.google = &account.GoogleApp{Name: name, Open: func(url string) { exec.Command("explorer.exe", url).Start() }, Show: func() {
			if f, _ := h.ShowHook.Load().(func()); f != nil {
				f()
			}
		}}
	}
	h.lockOnDC.Store(o.LockOnDC || cfg.LockOnDC)
	h.noRemote.Store(cfg.NoRemote)
	h.noFiles.Store(cfg.NoFiles)
	h.noAcct.Store(cfg.NoAcct)
	h.RotatePw.Store(cfg.RotatePw)
	h.CloseQuit.Store(cfg.CloseQuit)
	h.fileDirV.Store(cfg.FileDir)
	privacy.PrivNoGuard.Store(cfg.PrivInput)
	h.Priv.Stops.Restore(privacy.SavedPrivStop())
	privacy.OnOverlayKilled = h.privacyKilled
	privacy.BeforeOverlayOpen = h.lockFirst
	privacy.OnOverlayTouched = h.Priv.Touched
	privacy.PointerInPicture = func() bool { m, _ := h.avail(); return m != nil && m.Viewers() > 0 && m.Settings().DrawCursor }
	if !config.SystemMode {
		privacy.Monitors.Tell = h.monitorsTold
		// Sebelum yang lain: selama layar privasinya belum tampil, desktopnya terlihat. Pemegang monitornya yang baru meneruskan catatan yang
		// tertinggal, jadi di sana tidak ada yang perlu dikembalikan.
		if dark := h.Priv.TakeOver(); !dark {
			go privacy.HealMonitors()
		}
	}
	go power.KeepAwakeLoop()
	power.Awake.Set(cfg.KeepAwake)
	power.Awake.SetHold(cfg.HoldScreen)
	h.initMedia()
	if config.SystemMode {
		h.RotatePw.Store(false) // password host SYSTEM selalu sama dengan aplikasi
	} else {
		desktop.ApplyProxy(cfg.Proxy)
		h.lend = lend.NewLender(h.lendGear())
		go h.autoUpdateLoop()
		service.MarkUserHost() // layanan menghentikan host SYSTEM selama aplikasi ini jalan
		config.OnConfigSaved = func(c *config.Config) {
			if _, err := service.SyncToService(c); err != nil {
				log.Printf("sinkron ke layanan: %v", err)
			}
		}
		go h.syncLoop()
		go install.WatchExes()
		go h.diagLoop()
	}

	ln, err := openPort(o.Listen, func(port string) bool { return !config.SystemMode && ownPort(port, cfg.ID) }, portWait)
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	name, _ := os.Hostname()
	hub := hubpkg.NewHub(iceList)
	disc := network.NewDiscovery(cfg.ID, name, port)
	disc.Ifaces = network.NetIfaces
	disc.Start()
	r := &Running{Host: h, Hub: hub, Port: port, Disc: disc}
	for _, ip := range localIPs() {
		r.URLs = append(r.URLs, fmt.Sprintf("http://%s:%d/#%s", ip, port, cfg.ID))
	}
	hub.Ident = func() any { return map[string]string{"id": h.AuthConf().ID, "name": name} }
	hub.Own = func(id, key string) bool {
		c := h.AuthConf()
		return id == c.ID && subtle.ConstantTimeCompare([]byte(key), []byte(c.IDKey)) == 1
	}
	hub.Local = func() any { return h.localInfo(r) }
	hub.Handle("/api/peers", hubpkg.LocalOnly(func(w http.ResponseWriter, _ *http.Request) { common.WriteJSON(w, disc.List()) }))
	// host SYSTEM tidak punya semua ini: berkasnya akan dibaca / ditulis, dan File Explorer atau dialognya dibuka, dengan hak SYSTEM
	if !config.SystemMode {
		h.Fs = transfer.NewFsLocal(hubpkg.LocalToken)
		h.Fs.Routes(hub.Handle)                                              // panel "PC ini" di jendela Transfer file (fslocal.go)
		hub.Handle("/api/local/feedback", hubpkg.LocalOnly(h.serveFeedback)) // Lapor bug / saran (diag_windows.go)
		hub.Handle("/api/local/diag", hubpkg.LocalOnly(h.serveDiag))         // data diagnostik otomatis
		hub.Handle("/api/local/wakeprep", hubpkg.LocalOnly(h.newWakePrep().ServeHTTP))
		hub.Handle("/api/local/push", hubpkg.LocalOnly(h.servePush)) // kirim file ke yang meremote (extras_windows.go)
		hub.Handle("/api/local/openfiles", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
			if r2.Method != http.MethodPost {
				http.Error(w, "POST", 405)
				return
			}
			dir, known := h.saveDir()
			if !known {
				common.WriteJSON(w, map[string]string{"error": "Folder itu belum menjawab. Coba lagi sebentar lagi."})
				return
			}
			go func() {
				defer common.Guard("buka folder")
				os.MkdirAll(dir, 0o755)
				exec.Command("explorer.exe", dir).Start()
			}()
			common.WriteJSON(w, map[string]string{"dir": dir})
		}))
		hub.Handle("/api/local/openlog", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
			if r2.Method != http.MethodPost {
				http.Error(w, "POST", 405)
				return
			}
			exec.Command("explorer.exe", config.AppDataDir()).Start()
			common.WriteJSON(w, map[string]bool{"ok": true})
		}))
		hub.Handle("/api/local/opensource", hubpkg.LocalOnly(common.OpenSource)) // Tentang › Kode sumber (lisensi.go)
		hub.Handle("/api/local/site", hubpkg.LocalOnly(desktop.OpenSite))
	}
	hub.Handle("/api/local/newpass", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method != http.MethodPost {
			http.Error(w, "POST", 405)
			return
		}
		h.Mu.Lock()
		cfg.Password = common.RandPassword(8)
		h.saveCfg()
		h.Mu.Unlock()
		common.WriteJSON(w, h.localInfo(r))
	}))
	hub.Handle("/api/local/service", hubpkg.LocalOnly(h.serveService))
	hub.Handle("/api/local/vault", hubpkg.LocalOnly(desktop.ServeVault)) // password PC lain yang diingat (vault_windows.go)
	hub.Handle("/api/local/wol", hubpkg.LocalOnly(h.serveWOL))
	hub.Handle("/api/local/update", hubpkg.LocalOnly(h.serveUpdate))
	hub.Handle("/api/local/clip", hubpkg.LocalOnly(serveClip)) // clipboard PC ini untuk jendela sesi (clip_windows.go)
	hub.Handle("/api/local/clipinvite", hubpkg.LocalOnly(h.serveClipInvite))
	hub.Handle("/api/local/account", hubpkg.LocalOnly(h.serveAccount))
	hub.Handle("/api/local/account/devices", hubpkg.LocalOnly(h.serveAcctDevices))
	hub.Handle("/api/local/account/wallpaper", hubpkg.LocalOnly(h.serveAcctWallpaper))
	if h.google != nil { // browser di PC ini kembali dari Google; tanpa token lokal, diperiksa GoogleBack
		h.google.Port = port
		hub.Handle("GET /google/{flow}/{ticket}", func(w http.ResponseWriter, r2 *http.Request) { h.acct().GoogleBack(w, r2) })
	}
	// putuskan satu sesi ({"sid": ...}, dari halaman "sedang dikendalikan") atau semua sesi (tanpa sid)
	hub.Handle("/api/local/kick", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method != http.MethodPost {
			http.Error(w, "POST", 405)
			return
		}
		var in struct{ SID string }
		json.NewDecoder(io.LimitReader(r2.Body, 1<<10)).Decode(&in)
		n := h.closeSessions("diputus dari PC ini", func(s *Session) bool { return in.SID == "" || s.Sid == in.SID })
		common.WriteJSON(w, map[string]any{"ok": in.SID == "" || n > 0, "closed": n})
	}))
	hub.Handle("/api/local/settings", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method == http.MethodPost {
			if msg := h.applySettings(r2); msg != "" {
				w.WriteHeader(http.StatusBadRequest)
				common.WriteJSON(w, map[string]string{"error": msg})
				return
			}
		}
		common.WriteJSON(w, h.settingsInfo())
	}))
	hub.Handle("/api/local/wallpaper", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		p := wallpaperPath()
		if p == "" {
			http.NotFound(w, r2)
			return
		}
		f, err := os.Open(p)
		if err != nil {
			http.NotFound(w, r2)
			return
		}
		defer f.Close()
		head := make([]byte, 512)
		n, _ := f.Read(head)
		f.Seek(0, 0)
		w.Header().Set("Content-Type", http.DetectContentType(head[:n]))
		w.Header().Set("Cache-Control", "no-store")
		io.Copy(w, f)
	}))
	hub.Handle("/api/local/ffmpeg", hubpkg.LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method == http.MethodPost {
			h.startFFmpegDownload()
		}
		common.WriteJSON(w, h.ffmpegStatus())
	}))
	go http.Serve(ln, hub.Handler())

	h.hubURLs = []string{fmt.Sprintf("ws://127.0.0.1:%d/ws/host", port)}
	if cfg.Hub != "" {
		u, err := url.Parse(cfg.Hub)
		if err == nil {
			switch u.Scheme {
			case "https":
				u.Scheme = "wss"
			case "http":
				u.Scheme = "ws"
			}
			h.hubURLs = append(h.hubURLs, u.String()+"/ws/host")
			r.URLs = append([]string{cfg.Hub + "/#" + cfg.ID}, r.URLs...)
		}
	}
	power.BeforeSuspend = func() {
		h.Priv.LockBeforeSleep(input.LockWorkstation, agent.OnSecureDesktop)
		h.Ends().Drop(nil) // pengontrol yang putus tidak ditunggu selama PC tidur
	}
	// Prioritas sedikit di atas normal: saat CPU PC ini penuh (game, render, kompilasi), pengiriman gambar dan input
	// tidak ikut tersendat. Sama dengan encoder audio; encoder video GPU juga (media_windows.go).
	if err := windows.SetPriorityClass(windows.CurrentProcess(), windows.ABOVE_NORMAL_PRIORITY_CLASS); err != nil {
		log.Printf("prioritas proses tidak bisa dinaikkan: %v", err)
	}
	if !config.SystemMode { // kursor & clipboard milik pengguna; host SYSTEM tidak punya keduanya
		go h.watchCursor()
		go h.watchClip()
	}
	go h.watchSecure()
	h.watchPower()
	if !config.SystemMode {
		go h.watchElev()
	}
	go h.runLocalHub(h.hubURLs[0]) // hub lokal PC ini: dipakai sambungan lewat LAN / dari PC ini sendiri
	if !h.Headless {
		go config.HoldAppLock(10 * time.Second)
	}
	go h.runHubLoop() // hub publik / server akun (bila ada)
	go h.wakeKeys.Run()
	go h.watchCards()
	if !config.SystemMode {
		go h.runLogouts()
	}
	return r, nil
}

// initMedia memasang encoder video & audio kalau ffmpeg tersedia.
func (h *Host) initMedia() {
	if config.SystemMode {
		m, err := mediapkg.NewAgentMedia()
		if err != nil {
			log.Printf("video agen: %v", err)
			return
		}
		m.OnEncoder = h.broadcastInfo
		h.Mu.Lock()
		h.media = m
		h.Mu.Unlock()
		return
	}
	ff := mediapkg.FindFFmpeg(h.ffmpegFlag)
	if ff == "" {
		log.Printf("ffmpeg tidak ditemukan: PC ini belum bisa dibagikan (masih bisa mengendalikan PC lain)")
		return
	}
	media, err := mediapkg.NewMedia(ff, h.encoderFlag)
	if err != nil && agent.OnSecureDesktop() {
		// Dimulai selagi Windows terkunci, mis. sesudah Windows Update: perekam layarnya baru bisa diuji sesudah kuncinya dibuka. Sampai
		// saat itu gambar layar kuncinya dari agen.
		log.Printf("Windows sedang terkunci: encoder-nya dipilih sesudah dibuka")
		if media, err = mediapkg.NewMedia(ff, "libx264"); err == nil {
			go h.pickUnlocked(media)
		}
	}
	if err != nil {
		log.Printf("video tidak tersedia: %v", err)
		return
	}
	var audio *mediapkg.Audio
	if !h.noAudio {
		if a, err := mediapkg.NewAudio(ff); err != nil {
			log.Printf("audio nonaktif: %v", err)
		} else {
			audio = a
		}
	}
	h.Mu.Lock()
	h.media, h.audio = media, audio
	h.Mu.Unlock()
}

func (h *Host) pickUnlocked(m *mediapkg.Media) {
	defer common.Guard("pilih encoder")
	for agent.OnSecureDesktop() {
		time.Sleep(time.Second)
	}
	if m.Repick() {
		h.broadcastInfo()
	}
}

func (h *Host) avail() (*mediapkg.Media, *mediapkg.Audio) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.media, h.audio
}

func (h *Host) localInfo(r *Running) map[string]any {
	m, _ := h.avail()
	enc := ""
	if m != nil {
		enc = m.Encoder()
	}
	h.Mu.Lock()
	pw, verify, stay, gone, newID, unsaved := h.Cfg.Password, h.Cfg.Verify, h.Cfg.OnHubNoAcct(common.DefaultHub), h.Cfg.AcctGone, h.Cfg.NewIDAt, h.Disk.Unsaved(time.Now())
	typedDef := h.Cfg.Hub != "" && h.Cfg.Hub == common.DefaultHub // yang diketik di Pengaturan alamat hub bawaan
	h.Mu.Unlock()
	name, _ := os.Hostname()
	info := map[string]any{"id": h.Cfg.ID, "password": pw, "verify": verify, "urls": r.URLs, "encoder": enc, "name": name,
		"hub": h.effHub(), "hubNoAcct": stay, "acctGone": gone, "hubDef": typedDef, "site": common.DefaultHub, "port": r.Port, "ffmpeg": h.ffmpegStatus(), "autostart": desktop.AutostartEnabled(),
		"sessions": h.SessionCount(), "live": h.liveList(), "allowRemote": !h.noRemote.Load(), "version": common.Version,
		"dropZone": h.Cfg.DropZone, "clipInvite": h.Cfg.ClipInvite}
	if newID != 0 {
		info["idChangedAt"] = newID // detik Unix; hanya ada bila ID PC ini pernah berganti sendiri (Config.NewIDAt)
	}
	if unsaved {
		info["unsaved"] = true // ada perubahan yang sudah lama tidak bisa ditulis ke config.json (ConfigDisk.unsaved)
	}
	return info
}

// saveCfg menyimpan h.cfg; dipanggil dengan h.mu terkunci. Yang ditulis hanya isian yang diubah proses ini, dan yang sementara itu
// disimpan program lain di config.json (aplikasi, atau "FarGrip.exe host") langsung dipakai di sini juga.
func (h *Host) saveCfg() {
	was := *h.Cfg
	if h.Disk.Save(h.Cfg) {
		h.tookCfg(was)
	}
	if h.Disk.Pending() {
		select {
		case h.saveSoon <- struct{}{}:
		default:
		}
	}
}

// flushCfg meneruskan penyimpanan yang belum berhasil, dengan menunggu lebih lama dan tanpa memegang h.mu selama itu. true = ada yang
// baru sekarang sampai ke berkas.
func (h *Host) flushCfg() bool {
	h.Mu.Lock()
	if !h.Disk.Pending() {
		h.Mu.Unlock()
		return false
	}
	j := h.Disk.Retry(h.Cfg)
	h.Mu.Unlock()
	now, backup, err := j.Run(time.Now().Add(config.ConfigSaveWait), false)
	h.Mu.Lock()
	defer h.Mu.Unlock()
	was := *h.Cfg
	if h.Disk.End(j, h.Cfg, now, backup, err) {
		h.tookCfg(was)
	}
	return err == nil
}

// tookCfg memberlakukan yang baru diambil h.cfg dari config.json (was = isinya sebelum itu); dipanggil dengan h.mu terkunci.
func (h *Host) tookCfg(was config.Config) {
	c := h.Cfg
	if c.LockOnDC != was.LockOnDC { // bisa juga menyala dari -lock-on-disconnect
		h.lockOnDC.Store(c.LockOnDC)
	}
	h.noRemote.Store(c.NoRemote)
	h.noFiles.Store(c.NoFiles)
	h.noAcct.Store(c.NoAcct)
	h.RotatePw.Store(c.RotatePw)
	h.CloseQuit.Store(c.CloseQuit)
	h.fileDirV.Store(c.FileDir)
	power.Awake.Set(c.KeepAwake)
	power.Awake.SetHold(c.HoldScreen)
	if c.PrivInput != was.PrivInput {
		h.guardChanged(c.PrivInput)
	}
	if key := c.AcctKey; key != was.AcctKey {
		go h.closeSessions("akses akun dicabut", func(s *Session) bool { return s.Cred.AcctGone(key) })
	}
	if c.Hub != was.Hub {
		h.hubICE = nil
	}
	if c.Hub != was.Hub || c.AcctToken != was.AcctToken || c.StayHub != was.StayHub || c.WakeKeys != was.WakeKeys ||
		c.WakeLAN != was.WakeLAN || c.NoWolRelay != was.NoWolRelay {
		go h.hubReconnect()
	}
}

// fileDir = folder tujuan file kiriman PC yang meremote.
func (h *Host) fileDir() string {
	if s, _ := h.fileDirV.Load().(string); s != "" {
		return s
	}
	return downloadsDir()
}

// saveDir = fileDir tanpa menunggu lama: folder Downloads di jaringan yang mati bisa lama tidak menjawab. known=false: letaknya
// belum pasti; dir lalu yang terakhir diketahui, atau "".
func (h *Host) saveDir() (dir string, known bool) {
	if dir, _ = h.fileDirV.Load().(string); dir != "" {
		return dir, true
	}
	return unduhan.Get(downloadsDir, common.DirWait)
}

// settingsInfo = isi halaman Pengaturan. restart=true bila ada nilai tersimpan yang baru berlaku setelah mulai ulang.
func (h *Host) settingsInfo() map[string]any {
	dir, known := h.saveDir() // sebelum h.mu, yang ditunggu semua yang lain
	h.Mu.Lock()
	defer h.Mu.Unlock()
	c, b := h.Cfg, h.boot
	return map[string]any{"hub": c.Hub, "turn": c.Turn, "restart": c.Turn != b.Turn || c.Proxy != b.Proxy, // hub langsung dipakai (applySettings)
		"proxy": c.Proxy, "wakeOnLan": c.WakeLAN, "wakeRelay": !c.NoWolRelay, "autoUpdate": c.AutoUpdate, "dropZone": c.DropZone, "clipInvite": c.ClipInvite, "version": common.Version,
		"lockOnDisconnect": h.lockOnDC.Load(), "keepAwake": c.KeepAwake, "awayLock": !c.HoldScreen, "closeQuit": h.CloseQuit.Load(),
		"allowRemote": !h.noRemote.Load(), "allowAcct": !h.noAcct.Load(), "allowFiles": !h.noFiles.Load(), "rotatePassword": h.RotatePw.Load(), "privacyBlock": !c.PrivInput,
		"fileDir": dir, "fileDirWait": !known, "fileDirCustom": c.FileDir != "", "verify": c.Verify, "diag": c.Diag}
}

// applySettings menyimpan perubahan dari halaman Pengaturan; mengembalikan pesan bila ada nilai yang ditolak.
func (h *Host) applySettings(r *http.Request) string {
	var v struct {
		Hub         *string `json:"hub"`
		LeaveHub    bool    `json:"leaveHub"` // "Lepas dari hub": akhiri Config.StayHub
		Turn        *string `json:"turn"`
		FileDir     *string `json:"fileDir"`
		LockOnDC    *bool   `json:"lockOnDisconnect"`
		PrivBlock   *bool   `json:"privacyBlock"`
		KeepAwake   *bool   `json:"keepAwake"`
		AwayLock    *bool   `json:"awayLock"` // sesi ditinggal: layar boleh mati dan terkunci (awake.go)
		CloseQuit   *bool   `json:"closeQuit"`
		AllowRemote *bool   `json:"allowRemote"`
		AllowFiles  *bool   `json:"allowFiles"`
		AllowAcct   *bool   `json:"allowAccountAccess"`
		RotatePw    *bool   `json:"rotatePassword"`
		Verify      *string `json:"verify"`
		Proxy       *string `json:"proxy"`
		WakeLAN     *bool   `json:"wakeOnLan"`
		WakeRelay   *bool   `json:"wakeRelay"`
		AutoUpdate  *bool   `json:"autoUpdate"`
		DropZone    *bool   `json:"dropZone"`
		ClipInvite  *bool   `json:"clipInvite"`
		Diag        *string `json:"diag"` // "on" / "off": izin data diagnostik otomatis
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&v) != nil {
		return "Data pengaturan tidak terbaca"
	}
	if v.Verify != nil && !config.VerifyModes[*v.Verify] {
		return "Metode verifikasi tidak dikenal"
	}
	if v.Diag != nil && *v.Diag != "on" && *v.Diag != "off" {
		return "Pilihan data diagnostik tidak dikenal"
	}
	// "Hanya perangkat di akun saya" butuh akun dan akses akun; tanpa keduanya tidak ada yang bisa menyambung
	h.Mu.Lock()
	verify, hasKey, allowAcct := h.Cfg.Verify, h.Cfg.AcctKey != "", !h.Cfg.NoAcct
	h.Mu.Unlock()
	if v.Verify != nil {
		verify = *v.Verify
	}
	if v.AllowAcct != nil {
		allowAcct = *v.AllowAcct
	}
	if verify == "acct" && v.Verify != nil && *v.Verify == "acct" && !hasKey {
		return "Masuk akun FarGrip dulu di PC ini: mode ini hanya menerima perangkat di akun yang sama. Kalau sudah masuk, buat atau masukkan password akun dari menu akun."
	}
	if verify == "acct" && !allowAcct {
		return "\"Hanya perangkat di akun saya\" butuh \"Izinkan akses dari akun yang sama\" menyala"
	}
	hub, turn, dir, proxy := "", "", "", ""
	if v.Proxy != nil {
		p, err := common.CheckProxy(*v.Proxy)
		if err != nil {
			return err.Error()
		}
		proxy = p
	}
	if v.Hub != nil {
		hub = strings.TrimRight(strings.TrimSpace(*v.Hub), "/")
		if hub != "" {
			u, err := url.Parse(hub)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return "Alamat hub harus diawali http:// atau https://, mis. https://desk.domainmu.com"
			}
		}
	}
	if v.Turn != nil {
		turn = strings.TrimSpace(*v.Turn)
		if turn != "" && !strings.HasPrefix(turn, "turn:") && !strings.HasPrefix(turn, "turns:") && !strings.HasPrefix(turn, "stun:") {
			return "TURN harus diawali turn:, mis. turn:1.2.3.4:3478|user|pass"
		}
	}
	if v.FileDir != nil {
		dir = strings.TrimSpace(*v.FileDir)
		if dir != "" {
			if !filepath.IsAbs(dir) {
				return "Folder harus berupa path lengkap, mis. D:\\Unduhan"
			}
			dir = filepath.Clean(dir)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "Folder itu tidak bisa dipakai: " + err.Error()
			}
			d, err := transfer.OpenTarget(dir, "") // yang akan ditolak saat menerima file ditolak sekarang juga
			if err != nil {
				return "Folder itu tidak bisa dipakai: " + transfer.FsErrText(err)
			}
			d.Shut()
			if def, known := unduhan.Get(downloadsDir, common.DirWait); known && strings.EqualFold(dir, def) {
				dir = "" // sama dengan bawaan
			}
		}
	}
	h.Mu.Lock()
	hubChanged := v.Hub != nil && hub != h.Cfg.Hub
	if hubChanged {
		h.Cfg.SetHub(hub, common.DefaultHub)
		h.hubICE = nil // daftar ICE hub lama tidak berlaku untuk hub baru
	}
	leave := v.LeaveHub && h.Cfg.StayHub
	if hubChanged || leave {
		h.Cfg.StayHub = false
	}
	if v.Turn != nil {
		h.Cfg.Turn = turn
	}
	if v.FileDir != nil {
		h.Cfg.FileDir = dir
		h.fileDirV.Store(dir)
	}
	// sisanya langsung berlaku
	if v.LockOnDC != nil {
		h.Cfg.LockOnDC = *v.LockOnDC
		h.lockOnDC.Store(*v.LockOnDC)
	}
	if v.PrivBlock != nil {
		h.Cfg.PrivInput = !*v.PrivBlock
		h.guardChanged(h.Cfg.PrivInput)
	}
	if v.KeepAwake != nil {
		h.Cfg.KeepAwake = *v.KeepAwake
		power.Awake.Set(*v.KeepAwake)
	}
	if v.AwayLock != nil {
		h.Cfg.HoldScreen = !*v.AwayLock
		power.Awake.SetHold(h.Cfg.HoldScreen)
	}
	if v.CloseQuit != nil {
		h.Cfg.CloseQuit = *v.CloseQuit
		h.CloseQuit.Store(*v.CloseQuit)
	}
	if v.AllowRemote != nil {
		h.Cfg.NoRemote = !*v.AllowRemote
		h.noRemote.Store(h.Cfg.NoRemote)
	}
	if v.AllowAcct != nil {
		h.Cfg.NoAcct = !*v.AllowAcct
		h.noAcct.Store(h.Cfg.NoAcct)
	}
	if v.AllowFiles != nil {
		h.Cfg.NoFiles = !*v.AllowFiles
		h.noFiles.Store(h.Cfg.NoFiles)
	}
	if v.RotatePw != nil {
		h.Cfg.RotatePw = *v.RotatePw
		h.RotatePw.Store(*v.RotatePw)
	}
	if v.Verify != nil {
		h.Cfg.Verify = *v.Verify
	}
	if v.Proxy != nil {
		h.Cfg.Proxy = proxy
	}
	if v.AutoUpdate != nil {
		h.Cfg.AutoUpdate = *v.AutoUpdate
	}
	if v.DropZone != nil {
		h.Cfg.DropZone = *v.DropZone
	}
	if v.ClipInvite != nil {
		h.Cfg.ClipInvite = *v.ClipInvite
	}
	wakeChanged := (v.WakeLAN != nil && *v.WakeLAN != h.Cfg.WakeLAN) || (v.WakeRelay != nil && *v.WakeRelay == h.Cfg.NoWolRelay)
	if v.WakeLAN != nil {
		h.Cfg.WakeLAN = *v.WakeLAN
	}
	if v.WakeRelay != nil {
		h.Cfg.NoWolRelay = !*v.WakeRelay
	}
	diagOffNow := false
	if v.Diag != nil {
		diagOffNow = *v.Diag == "off" && h.Cfg.Diag != "off"
		h.Cfg.Diag = *v.Diag
		if h.Cfg.Diag == "on" && h.Cfg.DiagID == "" {
			h.Cfg.DiagID = common.RandHex(16)
		}
	}
	h.saveCfg()
	h.Mu.Unlock()
	if diagOffNow {
		diag.DiagOff() // izin dicabut: yang belum terkirim tidak pernah dikirim
	}
	if wakeChanged || hubChanged || leave {
		// daftar ulang: hub tahu (atau lupa) MAC PC ini; alamat hub baru langsung dipakai, tanpa mulai ulang.
		// "Lepas dari hub": sambungan ke hub bawaan ditutup
		h.hubReconnect()
	}
	return ""
}

func (h *Host) SessionCount() int {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return len(h.Sessions)
}

func RunHost(args []string) {
	o := HostFlags("host", args)
	if !o.System {
		migrate.MoveUserData(func(string) { fmt.Println(migrate.OldStillOpen()) })
		migrate.LogMove()
	}
	r, err := StartHost(o)
	if err != nil {
		log.Fatal(err)
	}
	h := r.Host
	m, _ := h.avail()
	enc := "TIDAK ADA (ffmpeg belum terpasang)"
	if m != nil {
		enc = m.Encoder()
	}
	fmt.Println()
	fmt.Printf("  %s host aktif  (encoder: %s)\n", common.AppName, enc)
	fmt.Printf("  ID       : %s\n", common.FormatID(h.Cfg.ID))
	fmt.Printf("  Password : %s\n", h.Cfg.Password)
	fmt.Println("  Buka dari perangkat lain:")
	for _, u := range r.URLs {
		fmt.Println("   ", u)
	}
	fmt.Println()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM) // Ctrl+C, atau jendela konsolnya ditutup
	// ending: Windows sedang berakhir
	leave := func(ending bool) {
		switch {
		case !config.SystemMode:
			h.SayQuit()
		case ending && !power.WindowsRestarts():
			h.sayOff()
		} // selain itu host SYSTEM hanya diganti aplikasinya, dan pengontrolnya menyambung ulang ke sana
		h.lend.Stop(time.Second)
		h.finishEnds()
		os.Exit(0)
	}
	quit := func() { leave(false) }
	if config.SystemMode {
		install.OnServiceGone.Store(&quit)
		install.OnSysHostStop(leave)
	}
	<-stop
	quit()
}

func localIPs() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, it := range ifs {
		if it.Flags&net.FlagUp == 0 || it.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := it.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

// effHub = hub yang dipakai (ActiveHub di acctrevoke.go).
func (h *Host) effHub() string {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.effHubLocked()
}

// effHubLocked = effHub untuk pemanggil yang sudah memegang h.mu.
func (h *Host) effHubLocked() string { return h.Cfg.ActiveHub(common.DefaultHub) }

func wsHubURL(hub string) string {
	u, err := url.Parse(hub)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	return u.String() + "/ws/host"
}

// runHubLoop menjaga PC ini tetap terdaftar di hub; alamat hub dan status akun dibaca ulang tiap sambung. Sambung ulang
// yang diminta (hubReconnect) langsung jalan, tanpa jeda coba lagi: PC yang baru masuk akun langsung terdaftar. Token
// akunnya diperiksa selama itu juga (acctrevoke.go).
func (h *Host) runHubLoop() {
	go h.acct().Watch(h.AcctNow, account.AcctCheckEvery)
	if h.Headless && !config.SystemMode {
		h.appHere.Store(config.AppRunning())
		go h.watchApp()
	}
	var lost time.Time // koneksi yang tadinya jalan putus sejak ini
	for {
		// sebelum alamat dibaca, juga bila belum ada hub: kalau tetap menyala, hubWait tidak pernah menunggu dan
		// putaran ini menghabiskan satu inti CPU
		h.hubNow.Store(false)
		u := wsHubURL(h.effHub())
		if u == "" || h.appHere.Load() {
			h.hubWait(2 * time.Second)
			continue
		}
		way, start := routeTo(anywhere), time.Now()
		err, on := h.runHubOnce(u, true, h.hurry(lost))
		if on {
			lost = time.Now()
		}
		if h.hubNow.Load() {
			continue
		}
		wait := 3 * time.Second
		if time.Since(start) > 5*time.Second { // tadinya jalan. Diacak: hub yang dimulai ulang tidak diserbu semua PC sekaligus
			wait = time.Duration(300+rand.IntN(700)) * time.Millisecond
		}
		if h.hurry(lost) {
			wait = hubAgain
		}
		if errors.Is(err, errHubFull) {
			wait = time.Minute
		}
		log.Printf("koneksi hub %s putus: %v (coba lagi %v)", u, err, wait)
		if routeTo(anywhere) == way { // jaringannya berganti: langsung lewat jalan yang baru
			h.hubWait(wait)
		}
	}
}

// watchApp (tanpa jendela) menyerahkan hub publik ke aplikasi selama aplikasi itu jalan di PC ini dengan config.json yang sama. Dengan
// satu ID, keduanya saling menggantikan di hub, dan pengontrol sampai ke yang mana saja. Ia juga mengikuti yang disimpan aplikasi di
// config.json: password, metode verifikasi, izin, hub, akun, dan pengaturan lain.
func (h *Host) watchApp() {
	for {
		time.Sleep(2 * time.Second)
		h.syncConfig() // yang diganti di aplikasi langsung dipakai, juga sebelum hub-nya diambil alih lagi
		if on := config.AppRunning(); h.appHere.Swap(on) != on {
			log.Printf("aplikasi FarGrip jalan di PC ini: %v; hub publik dilayani olehnya selama ia jalan", on)
			h.hubReconnect()
		}
	}
}

// hubWait menunggu paling lama d, atau sampai sambung ulang ke hub diminta, atau jaringan PC ini berganti.
func (h *Host) hubWait(d time.Duration) {
	way := routeTo(anywhere)
	for end := time.Now().Add(d); time.Now().Before(end) && !h.hubNow.Load() && routeTo(anywhere) == way; {
		time.Sleep(100 * time.Millisecond)
	}
}

// runLocalHub mendaftarkan PC ini ke hub lokalnya sendiri (tanpa akun, tanpa laporan status).
func (h *Host) runLocalHub(u string) {
	for {
		err, _ := h.runHubOnce(u, false, false)
		log.Printf("koneksi hub lokal putus: %v (coba lagi 3 detik)", err)
		time.Sleep(3 * time.Second)
	}
}

// hubReconnect memutus koneksi hub supaya mendaftar ulang (mis. setelah masuk / keluar akun, ganti alamat hub).
func (h *Host) hubReconnect() {
	h.hubNow.Store(true)
	if ws := h.HubWS.Load(); ws != nil {
		ws.Close()
	}
}

// reportStatus memberi tahu hub jumlah sesi yang sedang berjalan di PC ini. Dihitung dan dikirim satu per satu: sesi yang
// ditutup bersamaan tidak boleh menyusulkan jumlah lama sesudah jumlah terakhir.
func (h *Host) reportStatus() {
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	if ws := h.HubWS.Load(); ws != nil {
		h.Mu.Lock()
		n := len(h.Sessions)
		h.Mu.Unlock()
		ws.Send(proto.Msg{T: "status", Count: n})
	}
}

// remote=true: hub publik / server akun (pakai token akun, laporkan status); false: hub lokal PC ini. hurry: lihat dialHub.
// on = PC ini sempat terdaftar di sana.
func (h *Host) runHubOnce(u string, remote, hurry bool) (err error, on bool) {
	c, err := h.dialHub(u, func() string { return routeTo(anywhere) }, hurry)
	if err != nil {
		return err, false
	}
	ws := proto.NewWS(c)
	defer ws.Close()
	name, _ := os.Hostname()
	reg := proto.Msg{T: "register", ID: h.Cfg.ID, Key: h.Cfg.Key, Name: name}
	home := ""
	if remote {
		if c := h.wolConf(""); c.Token != "" {
			home = wake.HomeNow()
			c.Home, reg.Token = home, c.Token
			h.cards.register(desktop.CardsUp()) // sebelum wakeMacs: yang berubah di antaranya terlihat watchCards
			wake.WolRegister(&reg, c, h.wakeMacs())
			reg.Pub = proto.HostPub(h.Cfg.Key) // kunci publik identitas PC ini, untuk bukti penjawab di mode akun (pakeid.go)
		}
	}
	if err := ws.Send(reg); err != nil {
		return err, false
	}
	if remote {
		h.HubWS.Store(ws)
		defer h.HubWS.CompareAndSwap(ws, nil)
		if h.hubNow.Load() { // diminta selagi menyambung (mis. tokennya ternyata dicabut): hubReconnect belum melihat ws ini
			return errors.New("akun atau alamat hub berubah selagi menyambung"), false
		}
		at := c.RemoteAddr().String()
		go ws.Watch(func() string { return routeTo(at) }, func() bool { return h.SessionCount() > 0 }, h.hubDoubt, func() { h.hubDead(ws) })
	}
	for {
		var m proto.Msg
		if err := c.ReadJSON(&m); err != nil {
			return err, on
		}
		switch m.T {
		case "registered":
			on = true
			log.Printf("terdaftar di %s sebagai %s", u, common.FormatID(m.ID))
			if remote {
				h.reportStatus()
				h.wakeKeys.See()
				h.acctCheckNow() // hub lama tidak mengabari token yang dicabut
			}
		case proto.AcctRevoked:
			if remote && reg.Token != "" {
				h.acctRevoked(reg.Token, u, m.Reason)
			}
		case "error":
			if m.Reason == hubpkg.HubFull {
				return errHubFull, on
			}
			return fmt.Errorf("hub menolak: %s", m.Reason), on
		case "connect":
			h.handleConnect(ws, m)
		case "pake-ok":
			h.Gate.Confirm(ws, m)
		case "wol": // hub akun: nyalakan PC akun lain di jaringan ini; diperiksa dulu (WolGate di wol.go)
			if remote {
				h.wol.Handle(h.wolConf(home), m, time.Now(), desktop.SendMagic, func(what string) { ws.Send(proto.Msg{T: "wol", SID: m.SID, Reason: what}) })
			}
		case "acct-devs": // hub akun: mesin akun ini masuk / keluar / berubah; dasbor langsung memuat ulang daftarnya
			if f, _ := h.AcctHook.Load().(func()); remote && f != nil {
				f()
			}
			if remote {
				h.wakeKeys.See()
			}
		case "answer", "ice", "bye":
			if m.T == "bye" {
				h.Gate.Drop(ws, m.SID) // client pergi sebelum verifikasi selesai (mis. password salah)
			}
			s := h.linked(ws, m.SID)
			if s == nil {
				continue
			}
			switch m.T {
			case "answer":
				s.setAnswer(m.SDP, m.Mac)
			case "ice":
				s.addICE(m.Candidate)
			case "bye":
				// "client-lost" = koneksi pengontrol ke hub putus tanpa pamit. Selama jalur langsung (WebRTC) masih hidup, atau
				// pengontrolnya masih bisa meneruskannya di jalur baru, sesinya dibiarkan: pamit yang sebenarnya datang lewat kanal
				// ctrl, dan pengontrol yang benar-benar hilang terdeteksi oleh WebRTC sendiri (status failed).
				if m.Reason == "client-lost" {
					if s.alive() {
						log.Printf("sesi %s: pengontrol lepas dari hub, sesi langsung dibiarkan", s.Sid[:6])
					} else {
						closeSoon(s, proto.ByeLost, false)
					}
					continue
				}
				if h.Priv.Active() && s.Pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
					time.AfterFunc(privacy.PrivByeWait, func() { s.Close("client keluar", false) })
					continue
				}
				closeSoon(s, "client keluar", false)
			}
		}
	}
}

func (h *Host) AuthConf() access.AuthConf {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return access.AuthConf{ID: h.Cfg.ID, Password: h.Cfg.Password, AcctKey: h.Cfg.AcctKey, Verify: h.Cfg.Verify, IDKey: h.Cfg.Key,
		NoRemote: h.noRemote.Load(), NoAcct: h.noAcct.Load()}
}

var errHubFull = errors.New("hub sedang tidak menerima ID baru")

// sessionID = bentuk ID sesi dari hub (RandHex di serveClient).
var sessionID = regexp.MustCompile(`^[0-9A-Za-z-]{8,64}$`)

// handleConnect: lihat AuthGate (connauth.go). Lolos -> afterAuth. ID sesinya datang dari hub, jadi diperiksa: yang terlalu pendek
// menghentikan program ini, dan yang sudah dipakai menyembunyikan sesi itu dari daftar dan dari "Putuskan semua" (KAM-17; yang datang
// dua kali selagi izinnya ditanyakan ditolak SidLog).
func (h *Host) handleConnect(ws *proto.WsConn, m proto.Msg) {
	h.Mu.Lock()
	used := h.Sessions[m.SID] != nil
	h.Mu.Unlock()
	if used || h.linked(ws, m.SID) != nil || !sessionID.MatchString(m.SID) {
		log.Printf("permintaan dari %s ditolak: ID sesinya tidak wajar", access.ConnName(m))
		access.Reject(ws, m.SID, "bad-request")
		return
	}
	h.Gate.Connect(ws, m)
}

// afterAuth: pemanggil sudah terbukti (ke = kunci sesi PAKE), atau mode "ask" (ke = nil, wajib disetujui).
func (h *Host) afterAuth(ws *proto.WsConn, m proto.Msg, ke []byte) {
	deny := func(reason string) { access.Reject(ws, m.SID, reason) }
	who := access.ConnName(m)
	if config.SystemMode { // diperiksa lagi di sini: layanan baru tahu beberapa saat sesudah ada yang masuk ke Windows
		why := "need-approval" // tanpa rahasia (mode "ask") tidak ada yang bisa menyetujui, dan keadaan PC ini tidak diceritakan
		if ke != nil {
			c := config.ConsoleOf(config.ConsoleSession())
			if c.Err != nil {
				log.Printf("yang sedang masuk ke Windows tidak terbaca: %v", c.Err)
			}
			why = c.Deny(h.owner)
		}
		if why != "" {
			log.Printf("permintaan dari %s ditolak: %s", who, why)
			deny(why)
			return
		}
	}
	if m.Action == wake.WakeKeyAction { // PC lain di akun ini meminta kunci bangun: tidak memberi kendali atas PC ini (wolkey.go)
		h.Mu.Lock()
		r := wake.WakeKeyReply(m, ke, h.Cfg.AcctKey, h.Cfg.WakeKeys)
		h.Mu.Unlock()
		if r.T == "done" {
			log.Printf("kunci bangun diberikan ke %s", who)
		} else {
			log.Printf("permintaan kunci bangun dari %s ditolak: %s", who, r.Reason)
		}
		ws.Send(r)
		return
	}
	if m.Action == AppsAction { // dialog Peluncur Cepat di pengontrol
		go func() { // membaca ikon-ikonnya bisa beberapa detik
			defer common.Guard("daftar aplikasi")
			h.sendApps(ws, m, ke)
		}()
		return
	}
	if m.Action == "kick" { // putuskan semua sesi (ambil alih)
		log.Printf("semua sesi diputus atas permintaan %s", who)
		h.closeSessions("diputus dari perangkat lain", func(*Session) bool { return true })
		ws.Send(proto.Msg{T: "done", SID: m.SID, Reason: "kick"})
		return
	}
	if m.Action == "term" { // Terminal remote (term_windows.go): PowerShell PC ini tanpa layar
		h.askThen(ws, m, "term", func(ans string) {
			if ans == "view" { // "lihat saja" tidak berlaku untuk terminal
				deny("denied")
				return
			}
			h.startTermSession(ws, m, ke)
		})
		return
	}
	if m.Action != "" { // perintah daya dari menu perangkat, tanpa membuka sesi video
		go func() { // agen yang sibuk ditunggu sebentar, dan loop pesan hub tidak boleh ikut menunggu
			defer common.Guard("aksi daya")
			lock := "ok"
			if m.Action == "lock" {
				lock = agent.LockScreenState()
			}
			a, why := power.PowerAction(m.Action, lock) // power.go: "lock" ditolak dulu bila layar kunci tak terjangkau (No. 22)
			if why != "" {
				deny(why)
				return
			}
			log.Printf("aksi daya %s dari %s", a, who)
			ws.Send(proto.Msg{T: "done", SID: m.SID, Reason: a})
			time.Sleep(400 * time.Millisecond)
			h.power(a)
		}()
		return
	}
	if m.Resume && h.resume(ws, m, ke) { // jaringannya yang berganti: sesinya sama, jadi tidak ada yang ditanyakan lagi
		return
	}
	h.Mu.Lock()
	media, audio := h.media, h.audio
	h.Mu.Unlock()
	if media == nil {
		deny("no-video")
		return
	}
	h.askThen(ws, m, "", func(ans string) { h.startSession(ws, media, audio, m, ke, ans == "view") })
}

// askThen menanyakan persetujuan orang di PC ini bila perlu, lalu menjalankan start dengan jawabannya ("allow",
// "view", atau "" bila tidak perlu ditanya). Pemilik akun yang sama tidak perlu ditanya; mode "ask" tanpa rahasia
// selalu ditanya. kind diteruskan ke dialog ("term" = Terminal).
func (h *Host) askThen(ws *proto.WsConn, m proto.Msg, kind string, start func(ans string)) {
	deny := func(reason string) { access.Reject(ws, m.SID, reason) }
	who := access.ConnName(m)
	h.Mu.Lock()
	verify := h.Cfg.Verify
	h.Mu.Unlock()
	if !needAsk(verify, m.Mode) {
		start("")
		return
	}
	if h.Approver == nil || config.SystemMode {
		deny("need-approval")
		return
	}
	src := access.LimitKey(m.From)
	h.Mu.Lock()
	busy := h.Asking[src] || len(h.Asking) >= 3 // satu permintaan per sumber, maks. 3 sekaligus
	if !busy && m.Mode == "ask" {               // yang sudah membuktikan password-nya tidak dibatasi di sini
		if h.asks == nil {
			h.asks = access.NewAskGate()
		}
		busy = !h.asks.Allow(src)
	}
	if !busy {
		h.Asking[src] = true
	}
	h.Mu.Unlock()
	if busy {
		deny("rate-limit")
		return
	}
	ws.Send(proto.Msg{T: "pending", SID: m.SID})
	// dialog bisa menunggu sampai 60 detik: jangan menahan loop pesan hub
	go func() {
		defer common.Guard("persetujuan")
		ans := h.Approver(who, kind)
		h.Mu.Lock()
		delete(h.Asking, src)
		if h.asks != nil {
			h.asks.Answered(src, ans)
		}
		h.Mu.Unlock()
		if ws.Gone.Load() { // hub-nya lepas selagi dialognya terbuka: peminta sudah dikabari, dan sesinya tidak akan pernah tersambung
			log.Printf("sambungan dari %s tidak dilanjutkan: sambungan ke hub terputus selagi ditanyakan (%s)", who, ans)
			return
		}
		switch ans {
		case "allow", "view":
			log.Printf("sambungan dari %s disetujui (%s)", who, ans)
			start(ans)
		case "deny":
			log.Printf("sambungan dari %s ditolak di PC ini", who)
			deny("denied")
		default:
			deny("no-answer")
		}
	}()
}

// startTermSession membuat sesi terminal untuk permintaan yang sudah diverifikasi (dan disetujui bila perlu).
func (h *Host) startTermSession(ws *proto.WsConn, m proto.Msg, ke []byte) {
	if !h.sids.Fresh(m.SID, time.Now()) { // hub menyebut ID yang sama lagi selagi izin untuk yang pertama ditanyakan
		log.Printf("sesi dari %s ditolak: ID-nya sudah dipakai", access.ConnName(m))
		access.Reject(ws, m.SID, "bad-request")
		return
	}
	who := access.ConnName(m)
	log.Printf("terminal baru %s dari %s", m.SID[:6], who)
	if err := h.newTermSession(ws, m.SID, who, ke, m.ICE, m.Cred); err != nil {
		log.Printf("gagal membuat terminal: %v", err)
		ws.Send(proto.Msg{T: "reject", SID: m.SID, Reason: "internal"})
		return
	}
	go h.reportStatus() // hub publik yang macet tidak menahan penerima pesan hub lain, mis. dari LAN
}

// startSession membuat sesi WebRTC untuk permintaan yang sudah diverifikasi.
func (h *Host) startSession(ws *proto.WsConn, media *mediapkg.Media, audio *mediapkg.Audio, m proto.Msg, ke []byte, viewOnly bool) {
	if !h.sids.Fresh(m.SID, time.Now()) { // hub menyebut ID yang sama lagi selagi izin untuk yang pertama ditanyakan
		log.Printf("sesi dari %s ditolak: ID-nya sudah dipakai", access.ConnName(m))
		access.Reject(ws, m.SID, "bad-request")
		return
	}
	who := access.ConnName(m)
	log.Printf("sesi baru %s dari %s", m.SID[:6], who)
	if err := h.newSession(ws, media, audio, m.SID, who, m.Caller, ke, viewOnly, m.ICE, m.Cred); err != nil {
		log.Printf("gagal membuat sesi: %v", err)
		ws.Send(proto.Msg{T: "reject", SID: m.SID, Reason: "internal"})
		return
	}
	if power.Awake.Wakes(m.SID) {
		go power.WakeScreen()
	}
	go h.reportStatus() // hub publik yang macet tidak menahan penerima pesan hub lain, mis. dari LAN
}

// Session = satu penonton (client) yang terhubung.
type Session struct {
	H        *Host
	Sig      *proto.WsConn
	Media    *mediapkg.Media
	audio    *mediapkg.Audio
	Sid      string
	from     string
	caller   string // ID FarGrip pengontrolnya menurut permintaan sambungnya; "" = browser / versi lama
	Pc       *webrtc.PeerConnection
	Input    *input.Input
	moves    input.MoveOrder // urutan gerak mouse terhadap kanal "input" (moveorder.go)
	Ctrl     *webrtc.DataChannel
	File     *FileRecv
	mu       sync.Mutex
	queued   []webrtc.ICECandidateInit
	gate     *network.VpnGate  // kandidat VPN ditahan supaya kabel menang lebih dulu (pathhold.go)
	path     network.PathState // jalur yang dipakai (pathclass.go); setelah tersambung hanya disentuh rateLoop (terminal: termPathLoop)
	remote   bool
	closed   bool
	View     Viewer // sesi ini dihitung sebagai penonton media dan audio
	keys     mediapkg.KeyGate
	viewSlow atomic.Bool    // pengontrolnya mengabarkan tidak sanggup mengikuti gambarnya
	Ke       []byte         // kunci sesi PAKE (nil = mode "ask" tanpa rahasia); berganti bila sesinya diteruskan (resume)
	sigSid   string         // nomor sesi ini di hub sekarang; "" = Sid. Berganti bersama Sig dan Ke, dijaga mu (link)
	asked    time.Time      // jalur barunya diminta saat ini, dan belum jadi (resume); dijaga mu
	keyed    bool           // ... dan gambar utuhnya sudah diminta (nudge)
	Cred     proto.SessCred // dengan apa sesi ini lolos verifikasi (acctrevoke.go)
	ssrc     uint32         // SSRC video sesi ini
	rtx      uint32         // ... dan aliran kiriman ulangnya
	fec      uint32         // ... dan aliran paket cadangannya (sendfec.go)
	net      netSignal      // sinyal jaringan dari RTCP penerima
	netOn    bool           // rateLoop sudah jalan
	near     atomic.Bool    // jalur yang terakhir dipakai itu jalur dekat (path.Near, untuk selain rateLoop) ...
	cable    atomic.Bool    // ... dan lewat kartu selain VPN
	fresh    atomic.Bool    // jalurnya baru saja diganti (resume): yang diingat rateLoop tentang jalur lama tidak berlaku
	settled  atomic.Int64   // ... dan sampai saat ini (unix nano) laporan RTCP masih bercerita tentang yang hilang bersamanya
	look     chan struct{}  // rateLoop menilai jalurnya sekarang, tanpa menunggu detik berikutnya
	gone     atomic.Bool    // Close sudah dipanggil: abaikan input yang masih datang sebelum koneksi benar-benar ditutup
	why      string         // alasan Close; ditulis sebelum gone, jadi dibaca hanya setelah gone
	noClip   atomic.Bool    // pengontrol versi lama mematikan "Sinkronkan clipboard": clipboard PC ini tidak dikirim ke sesi ini
	newClip  atomic.Bool    // pengontrolnya mengenal "clipnew" dan teks panjang yang dipotong ("cliptext")
	since    time.Time      // sesi dibuat (setelah lolos verifikasi): durasi di halaman "sedang dikendalikan"

	Term *TermSess // sesi terminal (term_windows.go); nil = sesi layar biasa

	Up          access.SessUp
	lockAfter   bool // dari menu Keamanan: kunci PC setelah sesi ini
	muting      bool // sesi ini sedang membisukan PC ini
	restoreMute bool // kembalikan suara saat sesi berakhir

	clipIn input.ClipAssembler           // gambar atau teks panjang clipboard dari pengontrol (hanya dipakai di penerima kanal ctrl)
	picIn  input.ClipAssembler           // begitu juga gambar untuk layar privasinya
	lend   atomic.Pointer[lend.LendPeer] // sesi ini di mata h.lend; nil = pengontrolnya belum pernah membuka Mikrofon & kamera

	sendFn func(v any) // tes: tangkap pesan ke pengontrol (biasanya dikirim lewat ctrl)
}

// relay = relay bawaan hub dengan kunci khusus sesi ini (dari pesan "connect"; kosong lewat LAN / hub lokal).
func (h *Host) newSession(sig *proto.WsConn, media *mediapkg.Media, audio *mediapkg.Audio, sid, from, caller string, ke []byte, viewOnly bool, relay []proto.ICEServer, cred proto.SessCred) error {
	pc, gate, err := h.sessionPC(relay)
	if err != nil {
		return err
	}
	s := &Session{H: h, Sig: sig, Media: media, audio: audio, Sid: sid, from: from, caller: caller, Pc: pc, gate: gate, Ke: ke, Cred: cred, since: time.Now(),
		look: make(chan struct{}, 1)}
	s.Input = input.NewInput(media, s.onClipText)
	s.Input.ViewOnly.Store(viewOnly)
	s.Input.OnUse = func() { power.Awake.Input(sid) }
	s.Input.Fwd = func(d []byte) bool {
		if config.SystemMode { // host SYSTEM: semua input lewat agen; tidak pernah SendInput dari proses ini
			agent.AgentSendInput(d, install.AgentBusyWait)
			return true
		}
		return agent.SecureNow.Load() && agent.AgentSendInput(d, install.AgentBusyWait) == nil
	}
	s.Input.Sas = func() bool {
		return agent.AgentUp() && agent.AgentSendInput([]byte(`["sas"]`), install.AgentBusyWait) == nil
	}
	if !config.SystemMode { // host SYSTEM sudah mengirim semua input lewat agen (fwd)
		s.Input.ViaAgent = agent.AgentInputDesktop
		s.Input.OnShortcut = h.privacyTyped
	}

	vs, err := pc.AddTrack(media.Video)
	if err != nil {
		pc.Close()
		return err
	}
	if enc := vs.GetParameters().Encodings; len(enc) > 0 {
		s.ssrc, s.rtx, s.fec = uint32(enc[0].SSRC), uint32(enc[0].RTX.SSRC), uint32(enc[0].FEC.SSRC)
	}
	go readRTCP(vs, s.ssrc, s.askKeyframe, &s.net)
	if audio != nil {
		if as, err := pc.AddTrack(audio.Track); err == nil {
			go readRTCP(as, 0, nil, nil)
		}
	}

	ordered := true
	inDC, err := pc.CreateDataChannel("input", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	inDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer common.Guard("input")
		s.onInput(msg.Data)
	})

	// pengontrol versi lama mengabaikan kanal ini dan tetap mengirim gerakannya lewat "input"
	moveDC, err := pc.CreateDataChannel(input.MoveLabel, input.MoveInit())
	if err != nil {
		pc.Close()
		return err
	}
	moveDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer common.Guard("gerak mouse")
		s.onMove(msg.Data)
	})

	ctrl, err := pc.CreateDataChannel("ctrl", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	s.Ctrl = ctrl
	ctrl.OnOpen(func() {
		s.sendInfo()
		power.Awake.Ready(sid)
		h.cursorMu.Lock()
		cur := h.cursor
		h.cursorMu.Unlock()
		if cur != nil {
			s.send(cur)
		}
		go s.sendWallpaper() // gambar kartu PC ini di dasbor pengendali
	})
	ctrl.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer common.Guard("ctrl")
		if !s.gone.Load() {
			s.OnCtrl(msg.Data)
		}
	})

	fileDC, err := pc.CreateDataChannel("file", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	s.File = &FileRecv{dc: fileDC, H: h, In: s.Input}
	fileDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer common.Guard("file")
		if !s.gone.Load() {
			s.File.Handle(msg)
		}
	})

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("sesi %s: %s", sid[:6], st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			s.Up.Once.Store(true)
			h.Ends().Connected(sid)
			h.Lock.Link(sid, true)
			s.onConnected() // jalur dicatat dulu, supaya restart untuk keyframe di bawah langsung memakai bitrate-nya
			media.RequestKeyframe(!s.onResumed())
			s.send(map[string]any{"t": "deaf", "on": false})
		case webrtc.PeerConnectionStateDisconnected: // tidak ada yang datang dari pengontrolnya, tetapi gambarnya bisa masih sampai ke sana
			s.send(map[string]any{"t": "deaf", "on": true})
			h.Lock.Link(sid, false)
			h.doubtHub()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			s.Close("koneksi "+st.String(), true)
		}
	})

	h.Priv.Opened(sid)
	if !h.AddSession(s) {
		return nil
	}
	trackAwake(s)
	if !s.watch() { // ditutup selagi dibuat; pengontrolnya sudah dikabari
		return nil
	}

	return s.sendOffer()
}

// watch menghitung sesi ini sebagai penonton: perekam layar dan suara jalan selama ada penonton. false = sudah ditutup.
func (s *Session) watch() bool {
	return s.View.start(func() {
		s.Media.AddUser()
		if s.audio != nil {
			s.audio.AddUser()
		}
	})
}

// onInput = satu pesan kanal input.
func (s *Session) onInput(data []byte) {
	takeInput(s.gone.Load, func() { s.moves.Input(data, s.Input.Handle) }, s.release)
}

// onMove = satu pesan kanal gerak mouse.
func (s *Session) onMove(data []byte) {
	takeInput(s.gone.Load, func() { s.moves.Move(data, s.Input.Handle) }, s.release)
}

// release melepas tombol dan klik yang masih ditahan sesi ini, juga yang lewat agen SYSTEM (layar kunci / UAC).
func (s *Session) release() {
	s.Input.ReleaseAll()
	agent.AgentRelease(s.Input.AtAgent.Release())
}

// sessionPC membuat PeerConnection sesi baru: server ICE PC ini / hub, ditambah relay khusus sesi dari hub. gate = penahan
// kandidat VPN-nya, disambungkan ke sesinya oleh sendOffer.
func (h *Host) sessionPC(relay []proto.ICEServer) (*webrtc.PeerConnection, *network.VpnGate, error) {
	ice := h.sessionICE()
	if r := relaypkg.CleanRelayICE(relay); len(r) > 0 {
		ice = append(append([]webrtc.ICEServer{}, ice...), toPionICE(r)...) // salinan: daftar dari sessionICE dipakai ulang
	}
	conf := webrtc.Configuration{ICEServers: ice}
	if h.relayOnly {
		conf.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	gate, api := network.NewVPNGate("", network.FreshIfaces(), !h.relayOnly, nil, nil, nil), h.Api
	if se, custom := gate.SessionSettings(); custom || api == nil { // saringan alamat dan prioritasnya milik satu sesi, jadi API-nya juga
		var err error
		if api, err = NewAPI(se); err != nil {
			return nil, nil, err
		}
	}
	pc, err := api.NewPeerConnection(conf)
	return pc, gate, err
}

// sendOffer mengirim offer lalu kandidat ICE lewat hub (StartOffer), dan menutup sesi yang tidak pernah tersambung dalam ConnectWait.
func (s *Session) sendOffer() error {
	pc := s.Pc
	err := network.StartOffer(pc, s.bindGate(s.gate), s.offerTo())
	if err != nil {
		if s.gone.Load() { // ditutup selagi dibuat; pengontrolnya sudah dikabari
			return nil
		}
		closeSoon(s, "offer gagal", true)
		return err
	}
	s.Up.Limit(access.ConnectWait, pc.ConnectionState, func() { s.Close("timeout menyambung", true) })
	return nil
}

// offerTo mengirim offer lewat sambungan hub yang sekarang. MAC atas fingerprint DTLS: client tahu offer ini benar dari PC yang lolos
// verifikasi, bukan sisipan hub.
func (s *Session) offerTo() func(sdp string) {
	ws, sid, ke := s.link()
	return func(sdp string) {
		ws.Send(proto.Msg{T: "offer", SID: sid, SDP: sdp, Mac: proto.SdpMAC(ke, "offer", sdp)})
	}
}

// sessionICE = server ICE untuk sesi baru. TURN dari Pengaturan lebih diutamakan; kalau kosong dan PC ini
// terdaftar di hub publik, pakai daftar /api/ice hub itu (bisa berisi kredensial TURN sementara).
func (h *Host) sessionICE() []webrtc.ICEServer {
	h.Mu.Lock()
	turn, hub, cached, exp := h.boot.Turn, h.effHubLocked(), h.hubICE, h.hubICEExp // h.ice dibuat dari TURN saat mulai; yang baru menunggu mulai ulang
	h.Mu.Unlock()
	if turn != "" || hub == "" {
		return h.ice
	}
	if cached != nil && time.Now().Before(exp) {
		return cached
	}
	c := &http.Client{Timeout: 4 * time.Second}
	resp, err := c.Get(hub + "/api/ice")
	if err != nil {
		return h.ice
	}
	defer resp.Body.Close()
	var list []proto.ICEServer
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&list) != nil || len(list) == 0 {
		return h.ice
	}
	out := toPionICE(list)
	h.Mu.Lock()
	h.hubICE, h.hubICEExp = out, time.Now().Add(time.Hour)
	h.Mu.Unlock()
	return out
}

// netSignal = sinyal jaringan dari RTCP penerima, dibaca rateLoop.
type netSignal struct {
	remb atomic.Int64  // estimasi bandwidth penerima (bps); 0 = belum ada
	seq  atomic.Uint32 // nomor urut tertinggi yang diterima, dan jumlah paket hilang, sejak awal sesi
	lost atomic.Int32
	loss atomic.Uint32 // fraction lost laporan terakhir (0..255); kiriman ulang tidak ikut dihitung (RegisterVideoRTX)
}

// askKeyframe: pengontrol ini kehilangan gambar yang tidak tertolong kiriman ulang. Selama ada penonton lain, permintaannya
// dijatah: yang dihitung hanya yang memang akan dilayani, supaya penonton yang baru masuk tidak menghabiskan jatahnya selagi
// gambar pertamanya masih disiapkan.
func (s *Session) askKeyframe() {
	if !s.Media.KeyframeDue() {
		return
	}
	if s.Media.Viewers() > 1 && !s.keys.Allow(time.Now()) {
		return
	}
	s.Media.RequestKeyframe(false)
}

func readRTCP(sender *webrtc.RTPSender, ssrc uint32, onKeyframe func(), ns *netSignal) {
	buf := make([]byte, 1500)
	for {
		n, _, err := sender.Read(buf)
		if err != nil {
			return
		}
		if onKeyframe == nil && ns == nil {
			continue
		}
		pkts, err := rtcp.Unmarshal(buf[:n])
		if err != nil {
			continue
		}
		for _, p := range pkts {
			switch p := p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				if onKeyframe != nil {
					onKeyframe()
				}
			case *rtcp.TransportLayerCC: // hanya datang selama paketnya diberi nomor (wire.go)
				if v := videoStream(ssrc); v != nil {
					v.Wire.Feedback(p)
				}
			case *rtcp.ReceiverEstimatedMaximumBitrate:
				if ns != nil {
					ns.remb.Store(int64(p.Bitrate))
				}
			case *rtcp.ReceiverReport:
				for _, r := range p.Reports {
					if ns != nil && r.SSRC == ssrc {
						ns.loss.Store(uint32(r.FractionLost))
						ns.lost.Store(int32(r.TotalLost<<8) >> 8) // 24 bit bertanda
						ns.seq.Store(r.LastSequenceNumber)
					}
				}
			}
		}
	}
}

// videoStream = keadaan aliran video dengan SSRC ini (buffer penerima, paket terkirim); lihat RtpExtFactory.
var videoStreams sync.Map // uint32 -> *StreamCtl

func videoStream(ssrc uint32) *network.StreamCtl {
	if v, ok := videoStreams.Load(ssrc); ok {
		return v.(*network.StreamCtl)
	}
	return nil
}

func (s *Session) dropStream() {
	videoStreams.Delete(s.ssrc)
	network.RtxWires.Delete(s.rtx)
	network.RtxWires.Delete(s.fec)
}

// onConnected: jalur sudah terpilih. Bitrate Otomatis mengikuti perlakuannya (LAN 30 Mbps; internet mulai 4 Mbps, lihat flowctl.go; mode Tajam 10) lalu kondisi
// jaringan. Keduanya dinilai ulang terus di rateLoop.
func (s *Session) onConnected() {
	s.mu.Lock()
	if s.netOn || s.closed {
		s.mu.Unlock()
		return
	}
	s.netOn = true
	s.mu.Unlock()
	s.path.Reports = true // sampai terbukti sebaliknya (wire.silent)
	s.readPath()
	s.near.Store(s.path.Near())
	v := &network.StreamCtl{Wire: network.NewWire(), Pace: network.NewPacer()} // gambarnya langsung tampil, sampai rateLoop menilainya
	videoStreams.Store(s.ssrc, v)
	network.RtxWires.Store(s.rtx, v.Wire)
	network.RtxWires.Store(s.fec, v.Wire) // Chrome mengalamatkan laporannya ke aliran paket yang terakhir diterimanya
	ctl := s.newCtl(time.Now())
	if set := s.Media.Settings(); network.FlowFor(set.Mode, s.path.Lan(set.Mode), true) {
		ctl.Cur = s.flowBegin(set)
	}
	s.Media.SetPath(s.Sid, &s.path, ctl.Cur)
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed { // diputus persis saat tersambung: Close mungkin sudah menghapus catatannya lebih dulu
		s.Media.EndSession(s.Sid)
		s.dropStream()
		v.Pace.Stop()
		return
	}
	log.Printf("sesi %s: %s", s.Sid[:6], &s.path)
	go s.rateLoop(ctl, v)
}

// flowBegin = bitrate awal di mode Otomatis lewat internet: yang terakhir kali muat di jalur ini, atau awal yang biasa.
func (s *Session) flowBegin(set network.VideoSettings) int {
	p := s.sessPath(set, true)
	start, ceil := network.FlowLevels(set.BitrateKbps, p.Top(set), p.Relay)
	return max(start, min(ceil, s.H.flows.Last(s.path.Known(), time.Now())))
}

// newCtl = pengatur bitrate sesi ini menurut pilihan bitrate dan mode yang sedang berlaku, dan jalurnya.
func (s *Session) newCtl(now time.Time) *network.RateCtl {
	set := s.Media.Settings()
	return network.PathCtl(set.BitrateKbps, set.Mode, &s.path, now)
}

// repick = pengatur baru sesudah pilihan di menu sesi berganti dari was ke set. Mulainya dari batas yang juga dihitung Media.Apply
// untuk pilihan itu dan sudah dipakai encoder (PickedKbps), jadi encoder tidak direstart sekali lagi.
func (s *Session) repick(ctl *network.RateCtl, flow *network.FlowCtl, v *network.StreamCtl, was, set network.VideoSettings, able bool, now time.Time) (*network.RateCtl, *network.FlowCtl) {
	p := s.sessPath(set, able)
	kbps := mediapkg.PickedKbps(was, set, p, ctl.Cur)
	if was.BitrateKbps != set.BitrateKbps || was.Mode != set.Mode {
		next := network.PathCtl(set.BitrateKbps, set.Mode, &s.path, now)
		next.Cur, next.Max = kbps, max(next.Max, kbps)
		ctl = ctl.Repick(next)
	} else if kbps < ctl.Cur { // gambarnya mengecil: batas atas Otomatis ikut turun
		ctl.Cur, ctl.Max = kbps, kbps
	}
	if flow = mediapkg.PickFlow(flow, v, set, p, kbps); flow != nil {
		ctl.Cur = flow.Limit
	}
	return ctl, flow
}

// repath memindahkan pengatur bitrate-nya ke jalur atau perlakuan yang sekarang, dari batas yang sedang berjalan, dengan paling banyak
// sekali memulai ulang encoder. moved = pasangannya berganti: yang diingat FlowCtl tentang jalur yang lama tidak berlaku lagi.
func (s *Session) repath(ctl *network.RateCtl, flow *network.FlowCtl, v *network.StreamCtl, set network.VideoSettings, able, moved bool, now time.Time) (*network.RateCtl, *network.FlowCtl) {
	was, next := ctl.Cur, s.newCtl(now)
	if moved && next.Lan && !ctl.Lan { // dari relay atau internet ke jaringan yang sama: seperti sesi yang baru tersambung di sana
		ctl = next
	} else {
		ctl = ctl.Repath(next) // juga tanpa ganti perlakuan: batas bawahnya ikut jaringan yang sama atau bukan
	}
	if flow = mediapkg.PickFlow(flow, v, set, s.sessPath(set, able), was); flow != nil {
		if moved {
			flow.Forget()
			v.Pace.Forget()
			flow.Resume(s.flowBegin(set))
		}
		ctl.Cur = flow.Limit
	}
	s.Media.ChangePath(s.Sid, &s.path, ctl.Cur)
	return ctl, flow
}

// climb: bitrate Otomatis dengan perlakuan LAN naik ke yang berguna untuk gambarnya (top), atau turun karena penontonnya tidak sanggup
// (LanClimb). "" = tidak berubah.
func (s *Session) climb(l *network.LanClimb, ctl *network.RateCtl, now time.Time, in network.ClimbIn, slow bool) string {
	if slow && ctl.Cur > network.AutoLANKbps {
		l.Fail(now, ctl, ctl.Cur/2)
		return "pengontrolnya tidak sanggup mengikuti"
	}
	in.Card, in.Wifi = s.path.Card, s.path.Wifi
	if s.path.Room > 0 {
		in.Top = min(in.Top, max(s.path.Room, network.AutoLANKbps))
	}
	why := l.Tick(now, ctl, in)
	if l.Note != "" {
		log.Printf("sesi %s: %s", s.Sid[:6], l.Note)
		l.Note = ""
	}
	return why
}

// SessPath = yang menentukan pengatur bitrate sesi ini dengan pilihan set.
func (s *Session) sessPath(set network.VideoSettings, able bool) network.SessPath {
	near := s.path.Near()
	return s.Media.SessPath(s.Sid, set, near, near && !s.path.SameNet(), s.path.Relay(), able)
}

// pathRTT = waktu bolak-balik jalur terpilih saat ini (0 = belum terukur).
func (s *Session) pathRTT() time.Duration {
	if sctp := s.Pc.SCTP(); sctp != nil && sctp.Transport() != nil {
		if st, ok := sctp.Transport().ICETransport().GetSelectedCandidatePairStats(); ok {
			return network.PairRTT(st)
		}
	}
	return 0
}

// rateLoop menyesuaikan bitrate encoder dengan kondisi jaringan sesi ini: FlowCtl di mode Otomatis lewat internet, selain itu
// RateCtl.
func (s *Session) rateLoop(ctl *network.RateCtl, v *network.StreamCtl) {
	defer common.Guard("rate")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	set := s.Media.Settings()
	var dly network.DelayCtl
	var fec network.FecCtl
	var win network.LossWindow
	var dup network.DupCtl
	// Tepat satu dari tiga pengatur yang menggerakkan batasnya (ctl.cur):
	//   - flow: mode Otomatis di luar perlakuan LAN. ctl hanya mengikutinya, supaya pengatur lain mulai dari batas yang sedang berjalan;
	//   - climb, lalu ctl: perlakuan LAN dengan bitrate Otomatis;
	//   - ctl: selain itu (pilihan sendiri, Mulus, Tajam lewat internet, pengontrol yang tidak melapor).
	// Yang mana, ditentukan FlowFor dan path.lan. Begitu berganti, yang baru mulai dari keadaan bersih.
	var flow *network.FlowCtl
	var climb network.LanClimb
	able := true // pengontrolnya melaporkan nasib tiap paket
	pick := func(limit int) {
		if flow = mediapkg.PickFlow(flow, v, set, s.sessPath(set, able), limit); flow != nil {
			ctl.Cur = flow.Limit
		}
	}
	defer v.Wire.Stop()
	defer v.Pace.Stop()
	// cover memasang paket cadangan untuk detik berikutnya, dan memberitahu apakah gambarnya ditahan di pengontrol. Di mode Otomatis lewat
	// internet saja: selain itu tidak ada laporan per paket, jadi tidak terbukti ada tempatnya.
	sent := 0 // kbps gambarnya di detik yang terakhir dinilai
	cover := func(idle bool) (hold bool) {
		f, part, kbps := network.FecOf(s.ssrc), 0.0, 0
		in := network.FecIn{Fate: network.PktFate{Sent: s.net.seq.Load(), Lost: uint32(s.net.lost.Load())}, Idle: idle, Fps: set.FPS}
		if flow != nil {
			in.Fate, in.Room, in.Video = v.Pace.Fate(), flow.Room(), float64(sent)/flow.Ratio
			in.Sure = v.Pace.Random()
		}
		part, kbps, hold = fec.Observe(f != nil && flow != nil, in)
		if f.Set(part, kbps); flow != nil {
			fec.Excuse(flow)
		}
		return hold
	}
	// top = batas untuk encoder: ctl.cur, atau kurang bila cadangannya mengambil tempat dari gambarnya
	top := func() int {
		if flow == nil {
			return ctl.Cur
		}
		return fec.Video(ctl.Cur)
	}
	begin := ctl.Cur // flowBegin, dan sudah dipakai encoder
	if pick(0); flow != nil && begin > flow.Start {
		flow.Resume(begin)
		ctl.Cur = flow.Limit
		log.Printf("sesi %s: bitrate mulai dari %d kbps, yang terakhir kali muat di jalur ini", s.Sid[:6], ctl.Cur)
	}
	if loss := s.H.flows.Hurts(s.path.Known(), time.Now()); flow != nil && loss > 0 {
		log.Printf("sesi %s: jalur ini belakangan kehilangan %.1f%% paketnya", s.Sid[:6], loss*100)
		fec.Loss = loss
		v.Pace.Recall()
		cover(true) // sejak gambar pertama
	}
	crowded := false   // antreannya penuh di detik yang terakhir dinilai
	measuring := false // dengan perlakuan LAN di jaringan yang sama: lebar dan antrean jalurnya diukur wire, seperti FlowCtl mengukurnya lewat internet
	// tune memasang cara mengirim yang sesuai dengan pengatur dan batas yang sekarang. Hanya di sini pacer, penomoran paket, dan jatah
	// kiriman ulang di luar FlowCtl diatur.
	tune := func() {
		lan := flow == nil && !ctl.Smooth && s.path.Near()
		on := lan && s.path.SameNet() // di jalur dekat lain perkiraan browser (REMB) tetap dipakai, dan itu hanya datang tanpa nomor
		if on && !measuring {
			v.Wire.Start(false)
		} else if !on && measuring && flow == nil {
			v.Wire.Stop()
		}
		measuring = on
		v.Flow.Store(on || flow != nil)
		switch near := s.path.Near(); {
		case near && flow == nil:
			v.Pace.Set(network.LanPace(ctl.Cur))
		case near:
			v.Pace.Set(fec.Pace(network.NearPace(fec.Load(ctl.Cur)), flow))
		case flow != nil:
			v.Pace.Set(fec.Pace(network.NetPace(fec.Load(ctl.Cur)), flow))
		default:
			v.Pace.Set(network.NetPace(ctl.Cur))
		}
		if flow == nil { // FlowCtl menjatahnya sendiri
			v.Wire.Budget(ctl.Cur, network.ResendSpare(ctl.Cur, on), false, !crowded && !lan)
		}
	}
	tune()
	told := false // pengontrol sudah diberi tahu jalur dan batasnya (kanal ctrl bisa belum terbuka saat mulai)
	net := func() map[string]any {
		mx := ctl.Max
		if flow != nil {
			mx = flow.Ceil
		}
		return s.netMsg(map[string]any{"kbps": ctl.Cur, "max": mx, "smooth": ctl.Smooth})
	}
	lastBytes, lastFrames, lastAt := s.Media.Bytes.Load(), s.Media.Frames.Load(), time.Now()
	idle := false
	// changed: batasnya baru saja diganti salah satu pengatur
	changed := func(was int, why string) {
		log.Printf("sesi %s: bitrate %d -> %d kbps (%s)", s.Sid[:6], was, ctl.Cur, why)
		if flow != nil && (ctl.Cur > was || flow.Undo != nil && flow.Undo.Drip) { // naik, atau hanya mencoba lebih rendah
			cover(true) // cadangannya ikut berubah: gambarnya langsung ke tingkat yang akhirnya dipakai
			s.Media.EaseNetCap(s.Sid, top(), fec.Extra)
		} else {
			s.Media.SetNetCap(s.Sid, top(), fec.Extra)
		}
		s.send(net())
		tune()
	}
	step := func() {
		if s.Media.KeyframeDue() && v.Wire.Broken() { // encoder yang baru dimulai belum melayaninya: ditanyakan lagi sebentar lagi
			s.askKeyframe()
		}
		flow.Sprint(v.Pace.Wide())
		flow.Hungry(fec.Part1())
		if flow.Tick(idle) {
			was := ctl.Cur
			flow.Whole(was, fec.Part1())
			ctl.Cur = flow.Limit
			changed(was, flow.Why)
		}
	}
	quick := time.NewTicker(network.FlowTick)
	defer quick.Stop()
	for {
		var now time.Time
		select {
		case <-quick.C: // jalur yang ambruk dijawab saat itu juga; yang lain cukup sedetik sekali
			if flow != nil {
				if note := v.Pace.Learn(v.Wire); note != "" {
					log.Printf("sesi %s: %s", s.Sid[:6], note)
				}
				if fec.Due(v.Pace.Fate(), v.Pace.Random()) {
					cover(false)
				}
				step()
			}
			continue
		case now = <-t.C:
		case <-s.look:
			now = time.Now()
			if d := 200*time.Millisecond - now.Sub(lastAt); d > 0 { // lajunya dihitung dari selisih waktunya
				time.Sleep(d)
				now = time.Now()
			}
		}
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		s.Media.JudgePace(now)
		if c := s.Media.Settings(); c != set { // diganti dari menu sesi
			ctl, flow = s.repick(ctl, flow, v, set, c, able, now) // batas atas Otomatis juga mengikuti fps dan ukurannya
			set, told = c, false
		}
		if flow != nil { // layarnya berganti ukuran, atau PC-nya tidak sanggup bitrate setinggi itu
			p := s.sessPath(set, able)
			if _, ceil := network.FlowLevels(set.BitrateKbps, p.Top(set), p.Relay); ceil != flow.Ceil || flow.Pad != p.Pad(set) {
				pick(ctl.Cur)
				told = false
			}
		}
		if was := ctl.Cur; measuring && set.BitrateKbps == 0 && ctl.GoalDown(s.sessPath(set, able).Top(set)) {
			climb.From = 0 // langkah yang belum terbukti tidak ditarik ke atas batas yang baru
			changed(was, "sebanyak yang berguna untuk gambarnya")
		}
		if s.Media.NetCap(s.Sid) != top() { // biasanya sudah sama: Media.Apply menghitung batas yang sama begitu pilihannya datang
			s.Media.EaseNetCap(s.Sid, top(), fec.Extra)
		}
		b, f := s.Media.Bytes.Load(), s.Media.Frames.Load()
		sent = int(float64(b-lastBytes) * 8 / 1000 / now.Sub(lastAt).Seconds())
		fps := int(float64(f-lastFrames)/now.Sub(lastAt).Seconds() + 0.5)
		lastBytes, lastFrames, lastAt = b, f, now
		idle = sent < network.RateIdleKbps
		// mode Mulus: buffer penerima mengikuti paket yang hilang dan RTT
		loss := float64(s.net.loss.Load()) / 256
		if now.UnixNano() < s.settled.Load() { // laporannya masih memuat yang hilang bersama jalur yang lama (resume)
			win, loss = network.LossWindow{}, 0
		}
		smooth := win.Observe(now, s.net.seq.Load(), s.net.lost.Load())
		rtt := s.pathRTT()
		covered, hold := fec.On > 0, cover(idle)
		if covered != (fec.On > 0) {
			log.Printf("sesi %s: paket cadangan %v (hilang %.1f%%, gambarnya %d dari %d kbps)", s.Sid[:6], fec.On > 0, fec.Loss*100, top(), ctl.Cur)
		}
		switch {
		case flow != nil: // salinan dan kiriman ulangnya dijatah wire
			loss = smooth
			if idle {
				loss = 0
			}
			v.Dup.Store(false)
			mn, mx := dly.Observe(now, loss, rtt)
			if !hold || s.path.Near() { // dekat, tetapi bukan jaringan yang sama: tanpa buffer, seperti perlakuan LAN
				mn, mx = 0, 0
			}
			v.SetDelay(mn, mx)
		case ctl.Smooth:
			was := dup.On
			loss = smooth
			if idle {
				// satu paket hilang baru ketahuan saat frame berikutnya datang, yaitu sedetik kemudian: ketikan akan telat
				// selama itu. Datanya sedikit, jadi selalu dikirim dua kali.
				dup.Idle(now)
				loss = 0
			} else if dup.Observe(now, smooth, rtt, ctl.Cur); dup.On != was {
				log.Printf("sesi %s: paket ganda %v (hilang %.1f%%)", s.Sid[:6], dup.On, smooth*100)
			}
			v.Dup.Store(dup.On || idle)
			if !idle && dup.On && loss < network.DupFull {
				loss = 0.03 // jalurnya tetap kehilangan paket, hanya tertutup salinan: bitrate jangan naik, buffer jangan mengecil
			}
			v.SetDelay(dly.Observe(now, loss, rtt))
		case s.path.Near():
			v.Dup.Store(false)
			v.SetDelay(0, 0)
		case hold:
			v.Dup.Store(false)
			v.SetDelay(0, network.PlayoutNetDelay)
		default:
			v.Dup.Store(false)
			v.SetDelay(0, 0)
		}
		loss, full := s.path.QueueLoss(ctl, rtt, sent, loss)
		lower := ctl.CanLower(sent, s.path.Judge.Full)
		l, r, fresh := s.path.L, s.path.R, s.fresh.Swap(false)
		if repathed, treat := s.judgePath(now, network.PathLoss(smooth, idle, ctl.Smooth && dup.On), lower); repathed || fresh {
			ctl, flow = s.repath(ctl, flow, v, set, able, fresh || l != s.path.L || r != s.path.R, now)
			if treat {
				win = network.LossWindow{} // kehilangan dari perlakuan sebelumnya bukan bukti untuk yang baru
				if !ctl.Smooth {
					dup, dly = network.DupCtl{}, network.DelayCtl{}
				}
			}
			climb, told = network.LanClimb{}, false
			log.Printf("sesi %s: jalur berubah: %s", s.Sid[:6], &s.path)
		}
		if flow != nil && v.Wire.Silent() {
			log.Printf("sesi %s: pengontrol tidak melaporkan nasib paketnya, bitrate memakai pengatur mode Mulus", s.Sid[:6])
			able, s.path.Reports = false, false
			s.Media.NoReports(s.Sid)
			ctl = s.newCtl(now)
			pick(0)
			s.Media.SetNetCap(s.Sid, top(), fec.Extra)
			told = false
		}
		if !told && s.Ctrl != nil && s.Ctrl.ReadyState() == webrtc.DataChannelStateOpen {
			told = true
			s.send(net())
		}
		if told { // untuk statistik: dibandingkan dengan yang sampai, kelihatan macetnya di PC ini atau di jalan
			src := s.Media.SrcMsg(s.Sid, fps)
			src["loss"], src["dup"] = int(smooth*1000+0.5), v.DupOn()
			s.send(src)
		}
		crowded = full
		tune()
		was, slow := ctl.Cur, s.viewSlow.Swap(false)
		if flow != nil {
			if slow && flow.Weak() {
				ctl.Cur = flow.Limit
				changed(was, flow.Why)
				continue
			}
			step()
			if was := ctl.Cur; fec.Pardon(flow) {
				ctl.Cur = flow.Limit
				changed(was, flow.Why)
			}
			s.H.flows.Keep(s.path.Known(), flow, now)
			s.H.flows.Hurt(s.path.Known(), fec.Loss, now)
			continue
		}
		full = full || s.path.CtlFull(loss, lower)
		jam := 0
		if measuring {
			jam = v.Wire.Jammed(loss)
		}
		climbing := measuring && set.BitrateKbps == 0
		if !climbing {
			climb = network.LanClimb{}
		} else {
			in := network.ClimbIn{Sent: sent, Loss: loss, Full: full || jam > 0, Line: v.Wire.Width(), Top: s.sessPath(set, able).Top(set)}
			if why := s.climb(&climb, ctl, now, in, slow); why != "" {
				changed(was, why)
				continue
			}
		}
		ctl.Jam = jam
		if kbps, ok := ctl.Observe(now, int(s.net.remb.Load()/1000), sent, loss, full); ok {
			if climbing && was > network.AutoLANKbps && kbps < was {
				climb.Lowered(now, ctl)
			}
			changed(was, fmt.Sprintf("jaringan: terima %d kbps, hilang %d%%, antrean %v", s.net.remb.Load()/1000, int(loss*100), jam > 0))
		}
	}
}

func (s *Session) setAnswer(sdp, mac string) {
	if _, _, ke := s.link(); ke != nil && !proto.SdpMACOK(ke, "answer", sdp, mac) {
		// fingerprint DTLS diganti di tengah jalan: ada pihak (hub) yang mencoba menyelipkan diri
		log.Printf("sesi %s: MAC answer tidak cocok", s.Sid[:6])
		closeSoon(s, "tampered", true)
		return
	}
	s.holder().Answering(sdp)
	if err := s.Pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}); err != nil {
		log.Printf("answer ditolak: %s", common.LogText(err.Error())) // pion mengutip baris kandidat pengontrol apa adanya
		closeSoon(s, "answer tidak valid", true)
		return
	}
	s.mu.Lock()
	s.remote = true
	q, gate := s.queued, s.gate
	s.queued = nil
	s.mu.Unlock()
	gate.Answered()
	for _, c := range q {
		gate.RemoteCand(c)
	}
}

func (s *Session) addICE(raw json.RawMessage) {
	var c webrtc.ICECandidateInit
	if json.Unmarshal(raw, &c) != nil || c.Candidate == "" {
		return
	}
	s.mu.Lock()
	if !s.remote {
		s.queued = append(s.queued, c)
		s.mu.Unlock()
		return
	}
	gate := s.gate
	s.mu.Unlock()
	gate.RemoteCand(c)
}

// Close mengakhiri sesi; aman dipanggil dua kali. Koneksinya mulai ditutup paling lama byeFlush sejak dipanggil, apa pun yang
// sedang dikerjakan penerima filenya: file yang belum selesai dibuang di latar (sessEnd di sessend.go).
func (s *Session) Close(reason string, notify bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.why = reason
	s.gone.Store(true)
	muted, restore, lockAfter := s.muting, s.restoreMute, s.lockAfter
	s.mu.Unlock()
	s.lendGone(reason)
	h := s.H
	may := s.Term == nil && (s.Up.Once.Load() || s.Cred.Back != "") // Terminal tidak menyambung ulang sendiri
	end := sessEnd{
		hangUp: func() {
			// lewat jalur langsung juga: pesan hub tidak sampai bila hub sedang putus, dan tanpa kabar ini pengontrol
			// mengira jaringannya putus lalu menyambung ulang sendiri
			if notify && s.Ctrl != nil && s.Ctrl.ReadyState() == webrtc.DataChannelStateOpen {
				time.AfterFunc(byeFlush, func() { s.Pc.Close() })
				s.send(map[string]any{"t": "bye", "reason": reason})
			} else {
				go s.Pc.Close()
			}
		},
		release: s.release,
		leave: func() {
			h.Ends().Closed(s.Sid, proto.MayReturn(reason), may, lockAfter, func() int {
				h.Mu.Lock()
				if s.File != nil {
					if h.discarding == nil {
						h.discarding = map[*FileRecv]bool{}
					}
					h.discarding[s.File] = true
				}
				if h.Sessions[s.Sid] == s {
					delete(h.Sessions, s.Sid)
				}
				left := len(h.Sessions)
				h.Mu.Unlock()
				power.Awake.Close(s.Sid)
				return left
			})
			go h.Lock.Ended(s.Sid, reason)
			// Layar privasinya ditahan sebentar bila pengontrolnya mungkin menyambung ulang. Sesudah closed: di sana kunci PC-nya diputuskan,
			// dan sejak ini orang di depan PC bisa membuka layarnya dengan menyentuhnya.
			go h.Priv.Ended(s.Sid, reason)
		},
		rest: func() {
			log.Printf("sesi %s ditutup: %s", s.Sid[:6], reason)
			if s.Term != nil {
				s.Term.close()
			}
			s.View.end(func() {
				s.Media.RemoveUser()
				s.Media.EndSession(s.Sid) // jalur dan batas jaringan sesi ini tidak lagi membatasi penonton lain
				s.dropStream()
				if s.audio != nil {
					s.audio.RemoveUser()
				}
			})
			if muted { // sesi putus tanpa mematikan bisu: kembalikan kecuali pengguna memilih membiarkan bisu
				h.mutes.Off(restore)
			}
		},
	}
	if notify {
		end.tellHub = func() {
			ws, sid, _ := s.link()
			ws.Send(proto.Msg{T: "bye", SID: sid, Reason: reason})
		}
	}
	if s.File != nil {
		end.discard = func() {
			s.File.abort()
			h.Mu.Lock()
			delete(h.discarding, s.File)
			h.Mu.Unlock()
		}
	}
	end.run()
	h.reportStatus()
}

// Ends = yang dikerjakan sesudah sesi terakhir (sessafter.go).
func (h *Host) Ends() *access.SessAfter {
	h.sessEndOnce.Do(func() { h.sessEnds = access.NewSessAfter(h.SessionCount, h.oneTimePw, h.lockAfter, h.renewPw) })
	return h.sessEnds
}

// oneTimePw = password PC ini bila diganti setiap sesi selesai; host SYSTEM tidak pernah menggantinya.
func (h *Host) oneTimePw() string {
	if config.SystemMode || !h.RotatePw.Load() {
		return ""
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.Cfg.Password
}

// lockAfter mengunci PC sesudah sesi terakhir (SessAfter.lock).
func (h *Host) lockAfter(asked bool) bool {
	if !asked && !h.lockOnDC.Load() {
		return false
	}
	if h.Priv.HoldLock() {
		log.Printf("PC baru dikunci waktu layar privasinya dibuka atau sesi berikutnya mulai")
		return true
	}
	if err := input.LockWorkstation(); err != nil {
		log.Printf("PC tidak bisa dikunci setelah sesi terakhir: %v", err)
		return false
	}
	return true
}

// lockFirst (PrivOwners.open): kunci PC yang masih menunggu dikerjakan, dan layar kuncinya ditunggu sebentar.
func (h *Host) lockFirst() {
	locked := h.Ends().LockNow()
	if h.Priv.PayLock() || !locked {
		return
	}
	waitLockScreen(privacy.PrivLockWait)
}

func waitLockScreen(wait time.Duration) {
	for end := time.Now().Add(wait); !agent.OnSecureDesktop() && time.Now().Before(end); {
		time.Sleep(privacy.PrivLockPoll)
	}
}

// lockPC (PrivOwners.lock) mengunci PC ini dan menunggu sampai layar kuncinya sungguh tampil: Windows menguncinya di belakang.
func lockPC() {
	if err := input.LockWorkstation(); err != nil {
		log.Printf("PC tidak bisa dikunci sebelum layar privasinya dibuka: %v", err)
		return
	}
	waitLockScreen(2 * time.Second)
}

// renewPw mengganti password sesudah sesi terakhir (SessAfter.renew).
func (h *Host) renewPw(was string) {
	if pw := h.oneTimePw(); pw == "" || was != "" && pw != was { // sudah diganti orang di PC ini selagi pengontrolnya ditunggu
		return
	}
	h.Mu.Lock()
	h.Cfg.Password = common.RandPassword(8)
	h.saveCfg()
	h.Mu.Unlock()
	log.Printf("password diganti karena sesi terakhir selesai")
}

// SayQuit: orang di PC ini menutup FarGrip, jadi semua sesinya diakhiri, dan jendela pengontrolnya langsung tertutup. Prosesnya harus masih
// jalan sampai ini kembali. Tanpa kabar ini pengontrolnya mengira jaringannya putus: ia mencoba menyambung ulang, dan di PC yang layanannya
// terpasang ia masuk lagi lewat host SYSTEM. Proses yang segera jalan lagi (mulai ulang, update) atau diganti yang lain tidak
// memanggilnya: di sana pengontrolnya memang harus menyambung ulang sendiri.
func (h *Host) SayQuit() {
	h.quit.Store(true)
	if n := h.closeSessions(proto.ByeQuit, func(*Session) bool { return true }); n > 0 {
		time.Sleep(power.SuspendFlush) // supaya kabarnya sempat keluar lewat jalur langsung
		log.Printf("FarGrip ditutup, %d sesi diakhiri", n)
	}
}

// sayOff: Windows di PC ini dimatikan, jadi semua sesinya diakhiri dan jendela pengontrolnya langsung tertutup.
func (h *Host) sayOff() {
	if n := h.closeSessions(proto.ByeOff, func(*Session) bool { return true }); n > 0 {
		time.Sleep(power.SuspendFlush) // supaya kabarnya sempat keluar lewat jalur langsung
		log.Printf("Windows dimatikan, %d sesi diakhiri", n)
	}
}

// WindowsEnds dipanggil saat Windows mengakhiri semua program pengguna ini, dengan lParam WM_ENDSESSION. Windows hanya menunggu 5 detik,
// termasuk InterruptFiles sesudah ini.
func (h *Host) WindowsEnds(why uintptr) {
	const logoff, closeApp = 0x80000000, 1 // pengguna keluar; pemasang program lain meminta FarGrip ditutup
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer common.Guard("Windows berakhir")
		var wg sync.WaitGroup
		wg.Go(func() { privacy.Monitors.Finish(closeWait) }) // Windows bisa menghentikan pemegangnya lebih dulu
		if why&(logoff|closeApp) == 0 && !power.WindowsRestarts() {
			h.sayOff()
		}
		wg.Wait()
	}()
	common.WaitClosed(done, closeWait)
}

// finishEnds dipanggil saat proses ini akan berhenti: yang masih menunggu pengontrol yang putus dikerjakan sekarang, dan password
// barunya dikirim ke layanan dulu, karena host SYSTEM yang mengambil alih memakai password dari sana.
func (h *Host) finishEnds() {
	defer common.Guard("sesudah sesi")
	ended := h.Ends().Drop(nil) || h.quit.Load()
	h.Priv.PayLock()                                  // jendela layar privasinya ikut hilang bersama proses ini
	if config.SystemMode || !h.flushCfg() && !ended { // yang belum tersimpan dicoba sekali lagi
		return
	}
	if c, err := h.syncConfig(); err == nil {
		if _, err := service.SyncToService(&c); err != nil {
			log.Printf("sinkron ke layanan: %v", err)
		}
	}
}

// setMute membisukan / mengembalikan speaker host untuk sesi ini; status asli diingat sampai sesi terakhir yang membisukan selesai.
func (s *Session) setMute(on, restore bool) {
	s.mu.Lock()
	if s.closed { // Close yang mengembalikan suaranya
		s.mu.Unlock()
		return
	}
	s.restoreMute = restore
	was := s.muting
	s.muting = on
	s.mu.Unlock()
	switch {
	case on == was:
	case on:
		s.H.mutes.On()
	default:
		s.H.mutes.Off(true)
	}
}

func (s *Session) send(v any) {
	if s.sendFn != nil {
		s.sendFn(v)
		return
	}
	if s.Ctrl == nil || s.Ctrl.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	b, _ := json.Marshal(v)
	s.Ctrl.SendText(string(b))
}

func (s *Session) sendInfo() {
	mons := winapi.ListMonitors()
	type mon struct {
		W, H    int32
		Primary bool
		Hz      int
	}
	ml := []mon{}
	for _, m := range mons {
		ml = append(ml, mon{m.W, m.H, m.Primary, m.Hz})
	}
	name, _ := os.Hostname()
	info := map[string]any{
		"t": "info", "host": name, "encoder": s.Media.Encoder(), "monitors": ml,
		"settings": s.Media.Settings(), "audio": s.audio != nil,
		"caps": hostCaps(), "system": config.SystemMode, "viewOnly": s.Input.ViewOnly.Load(),
		"lockscreen": agent.LockScreenState(), // pengontrol memperingatkan sebelum mengunci PC yang layar kuncinya tak terjangkau
		"version":    common.Version,          // ikut laporan bug dari jendela sesi
		"hid":        s.H.selfID(),            // ID PC ini; hanya dipakai pengontrol versi lama (reverse.go)
		"viewers":    s.H.viewersBut(s),       // setelan gambar yang diingat pengontrol tidak mengubah gambar penonton lain
	}
	s.H.Priv.Tell(info)
	s.send(info)
	if agent.SecureNow.Load() {
		s.send(agent.SecureMsg(true, agent.AgentUsable()))
	}
}

// selfID = ID FarGrip PC ini.
func (h *Host) selfID() string {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.Cfg.ID
}

// hostCaps = fitur yang dikenal host ini (client menyembunyikan tombol yang tidak ada). laju500 = bitrate sampai 500 Mbps; host
// SYSTEM tetap paling tinggi 100 (AgentPicks).
func hostCaps() []string {
	if config.SystemMode {
		return []string{"secure", "early", "jam", "inputlock", "resume"}
	}
	return []string{"privacy", "privkeep", "privtouch", "privown", "hostmute", "lockafter", "secure", "fetch", "clipimg", "cliptext", "dropto", "pastefiles", "fs", "laju500", "mickam", "early", "jam", "inputlock", "resume"}
}

// clock menjawab "jam" dari pengontrol, yang dikirimnya tiap detik selagi statistiknya terbuka. Dari jawabannya ia tahu selisih kedua jam
// (h dan c), kapan sebuah gambar tampil di layar PC ini (at, dalam jam PC ini; rtp = cap waktu gambar itu), dan berapa lama gambarnya di
// sini: menunggu ditangkap (grab) dan dikodekan (enc). Semuanya milidetik.
func (s *Session) clock(c float64) map[string]any {
	ms := func(d time.Duration) float64 { return math.Round(float64(d)/float64(time.Microsecond)) / 1000 }
	m := map[string]any{"t": "jam", "c": c, "h": ms(mediapkg.PreciseNow())}
	if v, ok := videoStreams.Load(s.ssrc); ok {
		if p := v.(*network.StreamCtl).Stamp(); p != nil {
			grab, enc := s.Media.Lag()
			m["rtp"], m["at"], m["grab"], m["enc"] = p.TS, ms(p.At), math.Round(grab*10)/10, math.Round(enc*10)/10
		}
	}
	return m
}

func (s *Session) OnCtrl(data []byte) {
	if lend.IsLend(data) {
		s.onLend(data)
		return
	}
	var m struct {
		T       string                `json:"t"`
		S       network.VideoSettings `json:"settings"`
		Keys    []string              `json:"keys"`
		Action  string                `json:"action"`
		Target  string                `json:"target"`
		On      bool                  `json:"on"`
		Restore bool                  `json:"restore"`
		Spec    privacy.OverlaySpec   `json:"spec"`
		Owner   string                `json:"owner"` // privacy: pemiliknya, sama setelah menyambung ulang (PrivKey)
		Again   bool                  `json:"again"` // privacy: dipasang lagi, bukan diminta orangnya sekarang; bye: pengontrol sedang menyambung ulang
		Same    bool                  `json:"same"`  // privacy, beserta Again: isinya tetap yang sedang tampil di sini
		End     bool                  `json:"end"`   // privacy: pengontrolnya sedang mengakhiri sesinya, bukan memilih "Tidak ada"
		New     bool                  `json:"new"`   // clipsync: mengenal clipnew dan cliptext
		ID      string                `json:"id"`    // clipimg, cliptext, privpic: potongan isinya
		I       int                   `json:"i"`
		N       int                   `json:"n"`
		D       string                `json:"d"`
		C       float64               `json:"c"` // jam: waktu pengontrolnya, dikembalikan apa adanya
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	h := s.H
	switch m.T {
	case "bye": // pengontrol mengakhiri sesi (juga dikirim lewat hub, tapi hub bisa sedang putus)
		if m.Again { // hanya sambungan ini yang ditinggalkannya: ia sedang menyambung ulang
			s.Close(proto.ByeAgain, false)
			return
		}
		s.Close("client keluar", false)
	case "settings":
		if s.Input.ViewOnly.Load() {
			return // penonton "lihat saja" tidak boleh mengubah gambar untuk semua penonton
		}
		s.Media.Apply(m.S)
		h.broadcastInfo()
	case "jam":
		s.send(s.clock(m.C))
	case "slow": // pengontrol membuang gambar karena tidak sanggup mendekodenya
		s.viewSlow.Store(true)
	case "phone": // pengontrolnya HP: bitrate Otomatis menghemat kuotanya
		s.Media.Phone(s.Sid)
	case "keyframe":
		s.askKeyframe()
	case "clipsync": // sekali di awal sesi; pengontrol sebelum 0.3.1 bisa mematikannya
		s.noClip.Store(!m.On)
		s.newClip.Store(m.New)
	case "combo":
		if len(m.Keys) > 0 && len(m.Keys) <= 4 {
			s.Input.Combo(m.Keys)
		}
	case "lockafter": // Keamanan: kunci PC setelah sesi ini berakhir
		if s.Term == nil && s.Input.ViewOnly.Load() {
			return // yang hanya diizinkan melihat tidak boleh mengunci PC ini
		}
		s.mu.Lock()
		s.lockAfter = m.On
		s.mu.Unlock()
	case "privacy": // Keamanan: overlay privasi di PC ini (tidak ikut tertangkap saat remote)
		if config.SystemMode || s.Input.ViewOnly.Load() {
			s.send(map[string]any{"t": "privacy", "ok": false, "on": false, "err": "Tidak tersedia di sesi ini"})
			return
		}
		if m.End && !m.On {
			s.leavePrivacy(privacy.PrivKey(m.Owner, s.Sid))
			return
		}
		s.setPrivacy(m.On, m.Spec, privacy.PrivKey(m.Owner, s.Sid), m.Again, m.Same)
	case "privpic":
		if !config.SystemMode && !s.Input.ViewOnly.Load() {
			s.privPic(m.ID, m.I, m.N, m.D)
		}
	case "privsetup": // layar virtual, supaya "Matikan layar" juga mematikan monitor yang tidak menuruti perintahnya sendiri (virtscreen.go)
		if !config.SystemMode && !s.Input.ViewOnly.Load() {
			go s.setupVirt()
		}
	case "inputlock": // Keamanan: keyboard dan mouse fisik PC ini diblokir, dan hanya yang dari jauh yang jalan
		go s.setInputLock(m.On, privacy.PrivKey(m.Owner, s.Sid))
	case "hostmute": // Keamanan: bisukan speaker PC ini selama sesi
		if config.SystemMode || s.Input.ViewOnly.Load() {
			return
		}
		s.setMute(m.On, m.Restore)
	case "power":
		if s.Input.ViewOnly.Load() {
			return
		}
		if power.SessionPower[m.Action] {
			log.Printf("aksi daya dari client: %s", m.Action)
			h.power(m.Action)
		}
	case "launch": // Peluncur Cepat: buka aplikasi/file/URL di PC ini
		if config.SystemMode || s.Input.ViewOnly.Load() {
			log.Printf("buka dari client ditolak (host SYSTEM / lihat saja)")
			return
		}
		if t := strings.TrimSpace(m.Target); t != "" && len(t) < 1024 {
			log.Printf("buka dari client: %s", t)
			if t == "terminal" {
				openTerminal()
			} else {
				launchTarget(t)
			}
		}
	case "clipimg", "cliptext": // isi clipboard PC pengontrol; pengontrol menekan Ctrl+V setelah jawaban "-ok"
		s.onClipPart(m.T, m.ID, m.I, m.N, m.D)
	}
}

// power menjalankan aksi daya dari pengontrol. Begitu Windows menerima perintah matinya, semua sesi diakhiri, juga milik pengontrol lain.
func (h *Host) power(a string) {
	if doPower(a) && a == "shutdown" {
		go func() { // yang memintanya salah satu sesi itu
			defer common.Guard("PC dimatikan")
			h.sayOff()
		}()
	}
}

// doPower menjalankan aksi daya di PC ini; false = Windows menolak restart atau shutdown-nya. BD_POWER_DRYRUN=1 hanya mencatat (untuk tes).
func doPower(a string) bool {
	if os.Getenv("BD_POWER_DRYRUN") != "" {
		log.Printf("(dry-run) aksi daya %s", a)
		return true
	}
	switch a {
	case "lock":
		input.LockWorkstation()
	case "sleep":
		if err := wake.SleepPC(); err != nil {
			log.Printf("gagal sleep: %v", err)
		}
	case "restart":
		return runHidden("shutdown", "/r", "/t", "5")
	case "shutdown":
		return runHidden("shutdown", "/s", "/t", "5")
	}
	return true
}

func runHidden(name string, args ...string) bool {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	err := cmd.Run()
	if err != nil {
		log.Printf("%s %v gagal: %v", name, args, err)
	}
	return err == nil
}

// openTerminal membuka Windows Terminal; kalau tidak ada, PowerShell, lalu CMD (mulai di folder user).
func openTerminal() {
	home, _ := os.UserHomeDir()
	dir, _ := windows.UTF16PtrFromString(home)
	op, _ := windows.UTF16PtrFromString("open")
	for _, exe := range []string{"wt.exe", "powershell.exe", "cmd.exe"} {
		fp, _ := windows.UTF16PtrFromString(exe)
		if err := windows.ShellExecute(0, op, fp, nil, dir, windows.SW_SHOWNORMAL); err == nil {
			log.Printf("terminal dibuka: %s", exe)
			return
		}
	}
	log.Printf("gagal membuka terminal")
}

// sendApps menjawab permintaan daftar aplikasi dari pemanggil yang sudah terbukti (apps.go).
func (h *Host) sendApps(ws *proto.WsConn, m proto.Msg, ke []byte) {
	h.Mu.Lock()
	verify := h.Cfg.Verify
	h.Mu.Unlock()
	who, why := access.ConnName(m), ""
	switch {
	case ke == nil:
		why = "bad-action"
	case config.SystemMode: // layanan tidak punya menu Start siapa pun
		why = "no-user"
	case needAsk(verify, m.Mode): // orang di PC ini ingin ditanya dulu, dan pertanyaan ini tidak ada di dialognya
		why = "need-approval"
	}
	if why != "" {
		log.Printf("daftar aplikasi untuk %s ditolak: %s", who, why)
		access.Reject(ws, m.SID, why)
		return
	}
	list, err := desktop.Apps()
	if err != nil {
		log.Printf("daftar aplikasi tidak terbaca: %v", err)
		access.Reject(ws, m.SID, "internal")
		return
	}
	for _, r := range appsReply(m.SID, ke, list) {
		if err := ws.Send(r); err != nil {
			log.Printf("daftar aplikasi untuk %s tidak terkirim: %v", who, err)
			return
		}
	}
	log.Printf("daftar aplikasi (%d) dikirim ke %s", len(list), who)
}

// launchTarget membuka program, file, folder atau URL lewat ShellExecute (seperti Win+R).
func launchTarget(t string) {
	if strings.HasPrefix(t, desktop.AppsFolder) { // dipilih dari daftar aplikasi; pengenalnya boleh berisi spasi
		if err := desktop.OpenApp(t); err != nil {
			log.Printf("gagal membuka %s: %v", t, err)
		}
		return
	}
	file, args := t, ""
	if strings.HasPrefix(t, `"`) {
		if i := strings.Index(t[1:], `"`); i >= 0 {
			file, args = t[1:i+1], strings.TrimSpace(t[i+2:])
		}
	} else if !common.FileExists(t) {
		if i := strings.Index(t, " "); i > 0 && !strings.Contains(t[:i], "://") {
			file, args = t[:i], strings.TrimSpace(t[i+1:])
		}
	}
	var argp *uint16
	if args != "" {
		argp, _ = windows.UTF16PtrFromString(args)
	}
	fp, _ := windows.UTF16PtrFromString(file)
	op, _ := windows.UTF16PtrFromString("open")
	if err := windows.ShellExecute(0, op, fp, argp, nil, windows.SW_SHOWNORMAL); err != nil {
		log.Printf("gagal membuka %s: %v", t, err)
	}
}

// wallpaperPath mencari file wallpaper desktop saat ini (untuk gambar kartu PC ini).
func wallpaperPath() string {
	if c := wallpaperCandidates(); len(c) > 0 {
		return c[0]
	}
	return ""
}

// wallpaperCandidates = berkas wallpaper yang ada: pilihan pengguna (Control Panel\Desktop), lalu salinan yang
// ditampilkan Windows (TranscodedWallpaper, JPEG; dipakai bila berkas pilihan tidak bisa dibaca, mis. BMP).
func wallpaperCandidates() []string {
	var out []string
	if k, err := registry.OpenKey(registry.CURRENT_USER, `Control Panel\Desktop`, registry.QUERY_VALUE); err == nil {
		v, _, err := k.GetStringValue("WallPaper")
		k.Close()
		if err == nil && common.FileExists(v) {
			out = append(out, v)
		}
	}
	if d, err := os.UserConfigDir(); err == nil {
		p := filepath.Join(d, "Microsoft", "Windows", "Themes", "TranscodedWallpaper")
		if common.FileExists(p) {
			out = append(out, p)
		}
	}
	return out
}

// wallCache = gambar kecil wallpaper terakhir (berkas + waktu ubah + ukuran), supaya wallpaper 4K tidak didekode ulang
// di setiap sesi.
var wallCache struct {
	sync.Mutex
	key string
	jpg []byte
}

// hostWallThumb = gambar kecil wallpaper PC ini (JPEG, lebar ≤ 800, ≤ 120 KB); nil bila tidak ada / tidak terbaca.
func hostWallThumb() []byte {
	for _, p := range wallpaperCandidates() {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		key := p + "|" + st.ModTime().String() + "|" + strconv.FormatInt(st.Size(), 10)
		wallCache.Lock()
		b := wallCache.jpg
		hit := wallCache.key == key
		wallCache.Unlock()
		if hit {
			return b
		}
		b, err = mediapkg.WallThumb(p, 800, 120_000)
		if err != nil {
			log.Printf("wallpaper %s: %v", p, err)
			continue
		}
		wallCache.Lock()
		wallCache.key, wallCache.jpg = key, b
		wallCache.Unlock()
		return b
	}
	return nil
}

// sendWallpaper: gambar kecil wallpaper PC ini untuk kartu PC ini di dasbor pengendali (juga PC yang disambung lewat
// ID + password). Dipotong per 48.000 karakter base64: satu pesan data channel paling besar ±64 KB.
func (s *Session) sendWallpaper() {
	defer common.Guard("wallpaper")
	if config.SystemMode {
		return // host SYSTEM tidak punya wallpaper pengguna
	}
	b := hostWallThumb()
	if len(b) == 0 {
		return
	}
	parts := mediapkg.WallChunks(base64.StdEncoding.EncodeToString(b), 48_000)
	for i, p := range parts {
		if s.gone.Load() {
			return
		}
		s.send(map[string]any{"t": "wall", "i": i, "n": len(parts), "d": p})
	}
}

// liveList = sesi yang sedang mengendalikan / melihat PC ini, urut dari yang paling lama, untuk halaman
// "PC ini sedang dikendalikan" (No. 2): nama atau alamat pengendali, jenis akses, dan kapan mulai.
func (h *Host) liveList() []map[string]any {
	var list []*Session
	h.Each(func(s *Session) {
		if !s.gone.Load() {
			list = append(list, s)
		}
	})
	sort.Slice(list, func(i, j int) bool { return list[i].since.Before(list[j].since) })
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		out = append(out, map[string]any{"sid": s.Sid, "from": s.from, "view": s.Term == nil && s.Input.ViewOnly.Load(),
			"term": s.Term != nil, "since": s.since.UnixMilli()})
	}
	return out
}

func (h *Host) Each(f func(*Session)) {
	h.Mu.Lock()
	list := make([]*Session, 0, len(h.Sessions))
	for _, s := range h.Sessions {
		list = append(list, s)
	}
	h.Mu.Unlock()
	for _, s := range list {
		f(s)
	}
}

// closeSessions menutup semua sesi yang dipilih which bersamaan dan menunggunya paling lama closeWait. Hasil = berapa sesi. Yang
// sedang putus dan ditunggu kembali (sessafter.go) tidak ditunggu lagi.
func (h *Host) closeSessions(reason string, which func(*Session) bool) int {
	var list []common.Closer
	h.Each(func(s *Session) {
		if which(s) {
			list = append(list, s)
		}
	})
	mine := func(s any) bool { return which(s.(*Session)) }
	h.Ends().Kick(mine, reason)
	done := common.CloseAll(list, reason)
	h.Ends().Drop(mine)
	common.WaitClosed(done, closeWait)
	return len(list)
}

func (h *Host) broadcastInfo() { h.eachScreen(func(s *Session) { s.sendInfo() }) }

// ScreensChanged: monitor PC ini bertambah, berkurang, atau berganti ukuran. Begitu tenang, perekam layar memakai monitor yang ada sekarang, dan
// pengontrolnya mendapat daftar yang baru.
func (h *Host) ScreensChanged() {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.screensSoon != nil {
		h.screensSoon.Stop()
	}
	h.screensSoon = time.AfterFunc(500*time.Millisecond, func() {
		defer common.Guard("monitor berubah")
		winapi.ForgetMonitors()
		h.Mu.Lock()
		m := h.media
		h.Mu.Unlock()
		if m != nil {
			m.ScreensChanged()
		}
		h.broadcastInfo()
	})
}

// viewersBut = banyaknya pengontrol lain yang sedang melihat layar PC ini. Sambungan lama pengontrol yang sama tidak dihitung.
func (h *Host) viewersBut(s *Session) (n int) {
	who := h.Ends().Whose(s.Sid)
	h.eachScreen(func(o *Session) {
		if o != s && o.Up.Once.Load() && h.Ends().Whose(o.Sid) != who {
			n++
		}
	})
	return n
}

// eachScreen = each, hanya sesi layar: kabar kursor, clipboard, layar aman, dan info monitor tidak berarti (dan tidak
// dikirim) untuk sesi terminal.
func (h *Host) eachScreen(f func(*Session)) {
	h.Each(func(s *Session) {
		if s.Term == nil {
			f(s)
		}
	})
}

// watchCursor mengirim bentuk kursor PC ini ke pengontrol.
func (h *Host) watchCursor() {
	t := time.NewTicker(30 * time.Millisecond)
	defer t.Stop()
	cur := input.NewCursorWatch()
	for range t.C {
		h.Mu.Lock()
		n := len(h.Sessions)
		h.Mu.Unlock()
		if n == 0 {
			continue
		}
		if shape := cur.Poll(time.Now()); shape != nil {
			h.cursorMu.Lock()
			h.cursor = shape
			h.cursorMu.Unlock()
			h.eachScreen(func(s *Session) { s.send(shape) })
		}
	}
}

// FileRecv menerima file dari client ke folder file kiriman (bawaan Downloads\FarGrip, bisa diganti di Pengaturan).
type FileRecv struct {
	dc *webrtc.DataChannel
	H  *Host
	In *input.Input // izin lihat saja dari host juga menolak kirim / ambil file
	mu sync.Mutex

	sending atomic.Bool        // sedang mengirim file PC ini ke client (unduh)
	dlStop  atomic.Bool        // client membatalkan unduhan
	cur     *transfer.Incoming // file yang sedang diterima
	ended   bool               // sesi sudah ditutup: pesan yang masih di jalan diabaikan

	// tujuan file (filedest.go): batch = id kiriman yang tujuannya sudah ditentukan, batchTo "drop" (folder di titik
	// lepas) atau "clip" (folder tempel, lalu clipboard); clipPaths = file tempel yang sudah lengkap
	batch, batchTo, batchDir string
	curClip                  bool
	clipPaths                []string

	ReplyFn func([]byte) // tes: tangkap jawaban (biasanya dikirim lewat dc)
}

var unduhan common.LateDir // letak downloadsDir untuk halaman Pengaturan

var downloadsDir = func() string { // var: tes menirukan folder yang tidak menjawab
	p, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	if err != nil {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, "Downloads")
	}
	return filepath.Join(p, common.AppName)
}

func (fr *FileRecv) reply(v any) {
	b, _ := json.Marshal(v)
	if fr.ReplyFn != nil {
		fr.ReplyFn(b)
		return
	}
	fr.dc.SendText(string(b))
}

// denied = kalimat penolakan untuk permintaan file dari pengontrol (filedest.go); "" bila boleh.
func (fr *FileRecv) denied(t transfer.DenyText) string {
	return t.Why(config.SystemMode, fr.In.ViewOnly.Load(), fr.H.noFiles.Load())
}

// sendList menjawab "ls": isi folder p (atau drive & folder umum bila p kosong), per halaman.
func (fr *FileRecv) sendList(id, p string) {
	defer common.Guard("ls")
	if p == "" {
		fr.reply(map[string]any{"t": "ls", "id": id, "path": "", "roots": transfer.FsRoots(), "last": true})
		return
	}
	dir, err := transfer.AbsDir(p)
	if err != nil {
		fr.reply(map[string]any{"t": "ls", "id": id, "path": p, "err": err.Error()})
		return
	}
	ents, more, err := transfer.ListDir(dir)
	if err != nil {
		fr.reply(map[string]any{"t": "ls", "id": id, "path": dir, "err": transfer.FsErrText(err)})
		return
	}
	for i := 0; i < len(ents) || i == 0; i += transfer.FsPage {
		end := min(len(ents), i+transfer.FsPage)
		fr.reply(map[string]any{"t": "ls", "id": id, "path": dir, "parent": transfer.FsParent(dir), "entries": ents[i:end],
			"more": more, "last": end == len(ents)})
	}
}

// sendWalk menjawab "walk": isi folder p beserta subfolder (untuk diambil utuh), per halaman.
func (fr *FileRecv) sendWalk(id, p string) {
	defer common.Guard("walk")
	if !filepath.IsAbs(p) {
		fr.reply(map[string]any{"t": "walk", "id": id, "err": "folder tidak valid"})
		return
	}
	files, size, skipped, err := transfer.WalkFiles(filepath.Clean(p))
	if err != nil {
		fr.reply(map[string]any{"t": "walk", "id": id, "err": transfer.FsErrText(err)})
		return
	}
	for i := 0; i < len(files); i += transfer.FsPage {
		end := min(len(files), i+transfer.FsPage)
		fr.reply(map[string]any{"t": "walk", "id": id, "files": files[i:end], "size": size, "skipped": skipped,
			"last": end == len(files)})
	}
}

func (fr *FileRecv) Handle(msg webrtc.DataChannelMessage) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.ended {
		return
	}
	if !msg.IsString {
		if fr.cur == nil {
			return
		}
		if err := fr.cur.Write(msg.Data); err != nil {
			fr.dropLocked()
			fr.reply(map[string]any{"t": "error", "text": err.Error()})
		}
		return
	}
	var m struct {
		T     string  `json:"t"`
		Name  string  `json:"name"`
		Size  int64   `json:"size"`
		To    string  `json:"to"`    // "" folder file kiriman, "drop" folder di titik lepas, "clip" untuk ditempel, "dir" folder pilihan
		Batch string  `json:"batch"` // id kiriman (beberapa file sekaligus)
		X     float64 `json:"x"`     // titik lepas 0..1 di gambar sesi
		Y     float64 `json:"y"`
		// jendela Transfer file
		ID   string `json:"id"`   // id permintaan, diulang di jawaban
		Path string `json:"path"` // ls / walk / get
		Dir  string `json:"dir"`  // begin to:"dir" / mkdir: folder tujuan
		Rel  string `json:"rel"`  // path relatif di dalam Dir (folder yang dikirim utuh)
		Big  bool   `json:"big"`  // pengontrol menulis ke disk (tanpa batas 2 GB unduhan ke memori browser)
	}
	if json.Unmarshal(msg.Data, &m) != nil {
		return
	}
	switch m.T {
	case "pick": // client minta file dari PC ini: dialog "Buka file" tampil di layar PC ini, dipilih lewat remote
		if why := fr.denied(transfer.DenyPick); why != "" {
			fr.reply(map[string]any{"t": "dl-error", "text": why})
			return
		}
		if !fr.sending.CompareAndSwap(false, true) {
			fr.reply(map[string]any{"t": "dl-error", "text": "Masih ada file yang sedang dikirim"})
			return
		}
		fr.dlStop.Store(false)
		go fr.sendPicked()
	case "dl-abort":
		fr.dlStop.Store(true)
	case "ls": // jendela Transfer file: isi folder PC ini
		if why := fr.denied(transfer.DenyOpen); why != "" {
			fr.reply(map[string]any{"t": "ls", "id": m.ID, "path": m.Path, "err": why})
			return
		}
		go fr.sendList(m.ID, m.Path)
	case "walk": // isi folder beserta subfolder, untuk diambil utuh
		if why := fr.denied(transfer.DenyOpen); why != "" {
			fr.reply(map[string]any{"t": "walk", "id": m.ID, "err": why})
			return
		}
		go fr.sendWalk(m.ID, m.Path)
	case "get": // ambil satu file PC ini ke pengontrol
		fail := func(text string) { fr.reply(map[string]any{"t": "dl-error", "id": m.ID, "text": text}) }
		if why := fr.denied(transfer.DenyOpen); why != "" {
			fail(why)
			return
		}
		p := filepath.Clean(m.Path)
		if m.Path == "" || !filepath.IsAbs(p) {
			fail("file tidak valid")
			return
		}
		if !fr.sending.CompareAndSwap(false, true) {
			fail("Masih ada file yang sedang dikirim")
			return
		}
		fr.dlStop.Store(false)
		go func() {
			defer common.Guard("ambil file")
			defer fr.sending.Store(false)
			fr.sendPath(p, filepath.Base(p), false, m.ID, m.Big)
		}()
	case "mkdir": // folder baru (tombol Folder baru, atau folder kosong saat folder dikirim utuh)
		fail := func(text string) { fr.reply(map[string]any{"t": "mkdir", "id": m.ID, "err": text}) }
		if why := fr.denied(transfer.DenyOpen); why != "" {
			fail(why)
			return
		}
		dir, err := transfer.AbsDir(m.Dir)
		if err != nil {
			fail(err.Error())
			return
		}
		p, err := transfer.MakeFolder(dir, m.Rel)
		if err != nil {
			fail(transfer.FsErrText(err))
			return
		}
		fr.reply(map[string]any{"t": "mkdir", "id": m.ID, "path": p})
	case "begin":
		fr.dropLocked() // kiriman sebelumnya yang belum selesai
		fail := func(text string) { fr.reply(map[string]any{"t": "error", "text": text}) }
		if why := fr.denied(transfer.DenyRecv); why != "" {
			fail(why)
			return
		}
		if m.Size < 0 {
			fail("ukuran file tidak valid")
			return
		}
		var dir string
		var err error
		rel := transfer.SafeName(m.Name)
		if m.To == "dir" { // jendela Transfer file: folder yang sedang dibuka di panel PC ini
			dir, err = transfer.AbsDir(m.Dir)
			if m.Rel != "" {
				rel = m.Rel // isi folder yang dikirim utuh: subfolder ikut dibuat
			}
		} else {
			dir, err = fr.destDir(m.To, m.Batch, m.X, m.Y)
		}
		if err != nil {
			fail(err.Error())
			return
		}
		fr.curClip = m.To == "clip"
		if fr.curClip {
			rel = m.Batch + "/" + rel // tiap kiriman punya subfolder sendiri, jadi nama file-nya tidak berubah
		}
		os.MkdirAll(dir, 0o755)
		if free := winapi.DiskFree(dir); free >= 0 && m.Size > free-(512<<20) { // sisakan 512 MB
			fail("ruang disk PC tujuan tidak cukup")
			return
		}
		if fr.cur, err = transfer.CreateUnique(dir, rel, m.Size); err != nil {
			text := transfer.FsErrText(err)
			if m.To != "dir" && dir == fr.H.fileDir() { // bukan pilihan pengirimnya, jadi sebutkan di mana menggantinya
				text += `. Ganti "Folder file yang diterima" di Pengaturan FarGrip di PC itu`
			}
			fail(text)
		}
	case "end":
		if fr.cur == nil {
			return
		}
		f := fr.cur
		fr.cur = nil
		if !f.Close(true) {
			fr.reply(map[string]any{"t": "error", "text": "ukuran file tidak cocok"})
			return
		}
		log.Printf("file diterima: %s", f.Path)
		if fr.curClip {
			fr.clipPaths = append(fr.clipPaths, f.Path)
		}
		fr.reply(map[string]any{"t": "saved", "name": filepath.Base(f.Path), "path": f.Path})
	case "abort":
		fr.dropLocked()
	case "clipfiles": // semua file tempel sudah sampai: masukkan ke clipboard PC ini, pengontrol lalu menekan Ctrl+V
		fail := func(text string) { fr.reply(map[string]any{"t": "clipfiles-err", "batch": m.Batch, "text": text}) }
		if why := fr.denied(transfer.DenyRecv); why != "" {
			fail(why)
			return
		}
		if m.Batch == "" || m.Batch != fr.batch || fr.batchTo != "clip" || len(fr.clipPaths) == 0 {
			fail("file yang akan ditempel tidak ditemukan")
			return
		}
		if err := fr.H.setClipFiles(fr.In, fr.clipPaths); err != nil {
			log.Printf("clipboard file: %v", err)
			fail("clipboard PC tujuan sedang dipakai, coba tempel lagi")
			return
		}
		log.Printf("%d file siap ditempel", len(fr.clipPaths))
		fr.reply(map[string]any{"t": "clipfiles-ok", "batch": m.Batch, "n": len(fr.clipPaths)})
	}
}

// destDir = folder untuk file yang akan diterima. to "drop": folder File Explorer / Desktop di titik lepas (x, y),
// bila di sana tidak ada, folder file kiriman; "clip": folder tempel sementara (isinya satu subfolder per kiriman). Tujuan
// ditentukan sekali per kiriman (batch), jadi semua file yang diseret bersamaan masuk ke folder yang sama.
func (fr *FileRecv) destDir(to, batch string, x, y float64) (string, error) {
	if to == "" {
		return fr.H.fileDir(), nil
	}
	if !transfer.BatchRe.MatchString(batch) {
		return "", errors.New("kiriman tidak valid")
	}
	if batch == fr.batch && to == fr.batchTo {
		return fr.batchDir, nil
	}
	dir := fr.H.fileDir()
	switch to {
	case "clip":
		dir = transfer.PasteRoot()
		transfer.CleanPasteDirs(dir, batch, transfer.PasteKeep)
		fr.clipPaths = nil
	case "drop":
		if px, py, ok := fr.In.ScreenPoint(x, y); ok {
			if d, err := transfer.FolderAtPoint(px, py); err != nil {
				log.Printf("folder di titik lepas: %v", err)
			} else if d != "" {
				dir = d
			}
		}
		log.Printf("file yang diseret masuk ke %s", dir)
	default:
		return "", errors.New("tujuan file tidak dikenal")
	}
	fr.batch, fr.batchTo, fr.batchDir = batch, to, dir
	return dir, nil
}

// maxDownload = batas ukuran file yang dikirim ke client (client menampungnya di memori browser).
const maxDownload = 2 << 30

// sendPicked membuka dialog pilih file di PC ini lalu mengirim isinya ke client lewat kanal file.
func (fr *FileRecv) sendPicked() {
	defer common.Guard("unduh file")
	defer fr.sending.Store(false)
	p := desktop.PickFileForRemote()
	if p == "" {
		fr.reply(map[string]any{"t": "dl-none"})
		return
	}
	fr.sendPath(p, filepath.Base(p), false, "", false)
}

// sendPath mengirim isi berkas p ke client sebagai name. push=true: dikirim atas inisiatif PC ini. id = permintaan
// jendela Transfer file (diulang di setiap jawaban); big = pengontrol menulis langsung ke disk, tanpa batas 2 GB.
func (fr *FileRecv) sendPath(p, name string, push bool, id string, big bool) {
	msg := func(v map[string]any) map[string]any {
		if id != "" {
			v["id"] = id
		}
		return v
	}
	f, err := os.Open(p)
	if err != nil {
		fr.reply(msg(map[string]any{"t": "dl-error", "text": transfer.FsErrText(err)}))
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		fr.reply(msg(map[string]any{"t": "dl-error", "text": "berkas tidak bisa dibaca"}))
		return
	}
	if st.Size() > maxDownload && !big {
		fr.reply(msg(map[string]any{"t": "dl-error", "text": "berkas lebih dari 2 GB; untuk saat ini kirim lewat cara lain"}))
		return
	}
	log.Printf("mengirim file ke client: %s (%d byte)", p, st.Size())
	fr.reply(msg(map[string]any{"t": "dl-begin", "name": name, "size": st.Size(), "push": push}))
	buf := make([]byte, 16<<10)
	// dibatalkan pengontrol: kabari sesudah benar-benar berhenti, supaya sisa isi yang masih di jalan tidak tercampur
	// ke unduhan berikutnya (jendela Transfer file)
	stopped := func() bool {
		if fr.dc.ReadyState() != webrtc.DataChannelStateOpen {
			return true
		}
		if !fr.dlStop.Load() {
			return false
		}
		log.Printf("kirim file dibatalkan: %s", p)
		if id != "" {
			fr.reply(msg(map[string]any{"t": "dl-stop"}))
		}
		return true
	}
	for {
		if stopped() {
			return
		}
		for fr.dc.BufferedAmount() > 8<<20 { // tunggu antrean kanal turun
			time.Sleep(20 * time.Millisecond)
			if stopped() {
				return
			}
		}
		n, err := f.Read(buf)
		if n > 0 {
			if e := fr.dc.Send(append([]byte(nil), buf[:n]...)); e != nil {
				return
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			fr.reply(msg(map[string]any{"t": "dl-error", "text": err.Error()}))
			return
		}
	}
	fr.reply(msg(map[string]any{"t": "dl-end"}))
}

// dropLocked membuang file yang belum selesai diterima.
func (fr *FileRecv) dropLocked() {
	if fr.cur != nil {
		fr.cur.Close(false)
		fr.cur = nil
	}
}

// abort dipanggil saat sesi ditutup.
func (fr *FileRecv) abort() {
	fr.dlStop.Store(true)
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fr.ended = true
	fr.dropLocked()
}

// interrupt membuang kiriman yang sedang jalan di sesi yang masih hidup. Pengirimnya diberi tahu, karena ia menunggu jawaban
// sebelum mengirim file berikutnya.
func (fr *FileRecv) interrupt() {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.cur != nil {
		fr.dropLocked()
		fr.reply(map[string]any{"t": "error", "text": "Windows di PC tujuan meminta FarGrip ditutup, jadi kiriman ini dihentikan. Coba kirim lagi"})
	}
}

// QuitWait = paling lama file yang belum selesai ditunggu sampai terbuang. Windows yang sedang dimatikan hanya menunggu 5 detik.
const QuitWait = 3 * time.Second

// AbortFiles dipanggil saat aplikasi keluar, sesudah SayQuit; bila akan dimulai ulang, tanpa menutup sesinya. Semua file yang belum
// selesai dibuang di sini, dan sesudah itu tidak ada yang dibuka lagi.
func (h *Host) AbortFiles(wait time.Duration) {
	var wg sync.WaitGroup
	wg.Go(func() { h.lend.Stop(wait) })
	h.endFiles((*FileRecv).abort, (*transfer.FsLocal).Abort, wait)
	wg.Wait()
}

// InterruptFiles dipanggil saat Windows meminta aplikasi berhenti. Prosesnya biasanya langsung dihentikan, tapi bisa juga tetap
// jalan, jadi file berikutnya dilayani seperti biasa.
func (h *Host) InterruptFiles(wait time.Duration) {
	h.endFiles((*FileRecv).interrupt, (*transfer.FsLocal).Drop, wait)
}

// endFiles menjalankan recv untuk kanal file setiap sesi dan local untuk unduhan jendela Transfer file, semuanya bersamaan.
// Password baru dan kunci PC yang masih menunggu (finishEnds) dikerjakan juga. Yang belum selesai sesudah wait ditinggal: disk
// jaringan yang macet tidak boleh menahan aplikasi, juga tidak file di disk lain.
func (h *Host) endFiles(recv func(*FileRecv), local func(*transfer.FsLocal), wait time.Duration) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Go(h.finishEnds)
		h.Mu.Lock()
		for _, s := range h.Sessions {
			if s.File != nil { // sesi terminal tidak punya kanal file
				wg.Go(func() { recv(s.File) })
			}
		}
		for fr := range h.discarding { // sesinya sudah ditutup, filenya belum tentu sudah terbuang
			wg.Go(func() { recv(fr) })
		}
		h.Mu.Unlock()
		if h.Fs != nil {
			wg.Go(func() { local(h.Fs) })
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(wait):
	}
}
