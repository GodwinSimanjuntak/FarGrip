//go:build windows

package main

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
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

	"github.com/atotto/clipboard"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	h264FmtpHigh = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640032"
	h264FmtpBase = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
)

type Host struct {
	cfg     *Config
	hubURLs []string
	ice     []webrtc.ICEServer
	api     *webrtc.API
	media   *Media
	audio   *Audio
	boot    Config // nilai config saat mulai: pembanding "perlu mulai ulang"

	relayOnly bool // uji (-relay-only): sesi lewat hub hanya boleh memakai relay

	// dari halaman Pengaturan, langsung berlaku tanpa mulai ulang
	lockOnDC    atomic.Bool
	noRemote    atomic.Bool
	noFiles     atomic.Bool
	rotatePw    atomic.Bool
	closeQuit   atomic.Bool
	sessEndOnce sync.Once              // lihat ends
	sessEnds    *sessAfter             // password baru dan kunci PC sesudah sesi terakhir; dipakai lewat ends
	priv        *privOwners            // siapa saja yang menyalakan mode privasi di PC ini (privacy.go)
	mutes       hostMutes              // sesi yang sedang membisukan PC ini (hostmute.go)
	noAcct      atomic.Bool            // tolak akses akun yang sama (tanpa password)
	hubWS       atomic.Pointer[wsConn] // koneksi ke hub saat ini (nil = tidak terhubung)
	statusMu    sync.Mutex             // dipegang selama jumlah sesi dihitung dan dikirim ke hub (reportStatus)
	cards       cardWatch              // kartu jaringan yang diketahui hub (watchCards)
	hubNow      atomic.Bool            // sambung ulang ke hub sekarang (masuk / keluar akun, ganti alamat hub): tanpa jeda
	acctHook    atomic.Value           // func(): hub mengabari daftar mesin akun berubah (dasbor memuat ulang; No. 4)
	wol         wolGate                // perintah bangun dari hub: syarat dan batasnya (wol.go)
	wakeKeys    *wakeKeeper            // kunci bangun akun (wolkey.go)
	fileDirV    atomic.Value           // string; kosong = Downloads\FarGrip
	acctNewPw   sync.Mutex             // dipegang selama password akun baru dibuat dari PC ini (acctLocal.newPw)
	acctNow     chan struct{}          // periksa token akun ke hub sekarang (acctCheckNow)
	hubDoubt    chan struct{}          // koneksi ke hub mungkin mati: tanyakan sekarang (doubtHub)
	headless    bool                   // tanpa jendela: config.json milik aplikasi, bukan proses ini (lihat acctEdit)
	disk        configDisk             // config.json seperti yang terakhir diketahui proses ini (saveCfg); dijaga h.mu
	saveSoon    chan struct{}          // penyimpanan config.json yang gagal diteruskan sekarang (syncLoop)
	appHere     atomic.Bool            // tanpa jendela: aplikasi dengan ID yang sama sedang jalan, jadi hub publik miliknya (watchApp)
	fs          *fsLocal               // unduhan ke PC ini dari jendela Transfer file (nil di host SYSTEM)
	lend        *lender                // mikrofon dan kamera pengontrol untuk program di PC ini (lend.go; nil di host SYSTEM)
	flows       flowMemory             // bitrate Otomatis lewat internet yang terakhir muat di tiap jalur (flowleap.go)
	quit        atomic.Bool            // orang di PC ini menutup FarGrip (sayQuit)
	virtWatched atomic.Bool            // watchVirt sedang berjaga
	screensSoon *time.Timer            // screensChanged yang menunggu susunan layarnya tenang; dijaga h.mu

	ffmpegFlag  string
	encoderFlag string
	noAudio     bool
	dl          dlState

	mu       sync.Mutex
	sessions map[string]*Session
	sids     sidLog
	// kanal file sesi yang sudah ditutup, selama file yang belum selesai masih dibuang (dijaga h.mu)
	discarding map[*fileRecv]bool
	gate       *authGate // pemeriksa permintaan sambung (connauth.go)

	// approver menampilkan dialog persetujuan di PC ini (aplikasi): "allow" | "view" | "deny" | "" (tak dijawab).
	// kind "term" = permintaan Terminal (tanpa pilihan "lihat saja").
	// nil = tidak ada yang bisa menyetujui (host tanpa jendela / host SYSTEM).
	approver func(from, kind string) string
	asking   map[string]bool // sumber yang permintaannya sedang ditanyakan (dijaga h.mu)
	asks     *askGate        // batas permintaan izin (h.mu)

	owner string // host SYSTEM: SID pengguna Windows pemiliknya (owner.go)

	hubICE    []webrtc.ICEServer // ICE (TURN sementara) dari hub publik; dijaga h.mu
	hubICEExp time.Time
	svcTok    string // penanda permintaan pasang/hapus layanan terakhir (secure_windows.go); dijaga h.mu

	clipSeq  atomic.Uint32
	clipMu   sync.Mutex    // menulis clipboard + mencatat nomor urutnya sekaligus (isi dari pengontrol tidak dikirim balik)
	clipGen  atomic.Uint64 // naik tiap isi clipboard berganti: kiriman gambar lama ke penonton berhenti
	cursorMu sync.Mutex
	cursor   *CursorShape
}

func newAPI(se webrtc.SettingEngine) (*webrtc.API, error) {
	se.LoggerFactory = pionLogs()
	se.SetICETimeouts(3*time.Second, 27*time.Second, 2*time.Second) // "disconnected" (doubtHub), "failed" 30 detik sesudah putus, dan jarak pemeriksaannya
	se.BufferFactory = reportBuffer                                 // laporan tentang aliran kiriman ulang
	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"},
		{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "transport-cc"}}
	for i, f := range []string{h264FmtpHigh, h264FmtpBase} {
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: f, RTCPFeedback: fb},
			PayloadType:        webrtc.PayloadType(102 + i),
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
		if err := registerVideoRTX(m, webrtc.PayloadType(102+i)); err != nil {
			return nil, err
		}
	}
	if err := registerVideoFEC(m); err != nil { // paket cadangan (sendfec.go)
		return nil, err
	}
	if err := registerAudioCodecs(m); err != nil { // Opus + RED, dengan NACK (redtrack.go)
		return nil, err
	}
	for _, uri := range []string{playoutDelayURI, absSendTimeURI} {
		if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: uri}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	ir := &interceptor.Registry{}
	ir.Add(fecFactory{stream: videoStream}) // harus yang pertama, lalu dupFactory: yang pertama yang paling dekat dengan jaringan
	ir.Add(dupFactory{stream: videoStream})
	if err := webrtc.RegisterDefaultInterceptorsWithOptions(m, ir, webrtc.WithInterceptorLoggerFactory(se.LoggerFactory),
		webrtc.WithNackResponderOptions(nack.ResponderSize(resendMemory))); err != nil {
		return nil, err
	}
	ir.Add(rtpExtFactory{stream: videoStream})
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)), nil
}

func toPionICE(in []ICEServer) []webrtc.ICEServer {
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

// systemMode: proses ini host SYSTEM yang dijalankan layanan saat tidak ada aplikasi pengguna (setelah restart /
// logout). Gambar & input lewat agen SYSTEM; fitur yang akan berjalan sebagai SYSTEM (buka program, dialog file,
// overlay) dimatikan supaya sesi remote tidak mendapat hak lebih tinggi dari pengguna biasa.
var systemMode bool

func hostFlags(name string, args []string) *HostOptions {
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
	Hub  *Hub
	Port int
	Disc *Discovery
	URLs []string
}

func startHost(o *HostOptions) (*Running, error) {
	setDPIAware()
	var cfg *Config
	var disk configDisk
	owner := ""
	if o.System {
		systemMode = true
		svcStart("host")
		exitWithService()
		var err error
		if cfg, owner, err = waitHostJSON(); err != nil {
			return nil, fmt.Errorf("host.json belum ada / tidak valid (buka FarGrip sekali sebagai pengguna): %w", err)
		}
		configPathOverride = hostJSONPath() // tidak ada yang disimpan lewat sini (configDisk.save)
		o.NoAudio = true
		o.Password, o.NewPass, o.Hub, o.Turn = "", false, "", ""
	} else {
		cfg = loadConfig()
		disk = openedConfig(cfg)
	}
	if o.Password != "" {
		cfg.Password = o.Password
	} else if o.NewPass {
		cfg.Password = randPassword(8)
		disk.invented(cfg)
	}
	if hub := strings.TrimRight(o.Hub, "/"); hub != "" && hub != cfg.Hub {
		cfg.setHub(hub, defaultHub)
		cfg.StayHub = false
	}
	if o.Turn != "" {
		cfg.Turn = o.Turn
	}
	disk.save(cfg)

	iceList := parseICE(cfg.Turn)
	api, err := newAPI(webrtc.SettingEngine{})
	if err != nil {
		return nil, err
	}
	h := &Host{cfg: cfg, disk: disk, ice: toPionICE(iceList), api: api, boot: *cfg,
		sessions: map[string]*Session{}, asking: map[string]bool{}, ffmpegFlag: o.FFmpeg, encoderFlag: o.Encoder, noAudio: o.NoAudio,
		relayOnly: o.RelayOnly, priv: newPrivOwners(winScreen{}), acctNow: make(chan struct{}, 1), hubDoubt: make(chan struct{}, 1), saveSoon: make(chan struct{}, 1), headless: o.Headless, owner: owner}
	h.gate = newAuthGate(h.authConf, func(ws sender, m Msg, ke []byte) { h.afterAuth(ws.(*wsConn), m, ke) })
	h.gate.after = h.ends()
	h.priv.open = h.lockFirst
	h.priv.lock, h.priv.safe = lockPC, inputHeld
	h.mutes.set = setHostMute
	h.wakeKeys = h.newWakeKeeper()
	h.lockOnDC.Store(o.LockOnDC || cfg.LockOnDC)
	h.noRemote.Store(cfg.NoRemote)
	h.noFiles.Store(cfg.NoFiles)
	h.noAcct.Store(cfg.NoAcct)
	h.rotatePw.Store(cfg.RotatePw)
	h.closeQuit.Store(cfg.CloseQuit)
	h.fileDirV.Store(cfg.FileDir)
	privNoGuard.Store(cfg.PrivInput)
	h.priv.stops.restore(savedPrivStop())
	onOverlayKilled = h.privacyKilled
	beforeOverlayOpen = h.lockFirst
	onOverlayTouched = h.priv.touched
	if !systemMode {
		monitors.tell = h.monitorsTold
		// Sebelum yang lain: selama layar privasinya belum tampil, desktopnya terlihat. Pemegang monitornya yang baru meneruskan catatan yang
		// tertinggal, jadi di sana tidak ada yang perlu dikembalikan.
		if dark := h.priv.takeOver(); !dark {
			go healMonitors()
		}
	}
	go keepAwakeLoop()
	awake.set(cfg.KeepAwake)
	awake.setHold(cfg.HoldScreen)
	h.initMedia()
	if systemMode {
		h.rotatePw.Store(false) // password host SYSTEM selalu sama dengan aplikasi
	} else {
		applyProxy(cfg.Proxy)
		h.lend = newLender(h.lendGear())
		go h.autoUpdateLoop()
		markUserHost() // layanan menghentikan host SYSTEM selama aplikasi ini jalan
		onConfigSaved = func(c *Config) {
			if _, err := syncToService(c); err != nil {
				log.Printf("sinkron ke layanan: %v", err)
			}
		}
		go h.syncLoop()
		go watchExes()
		go h.diagLoop()
	}

	ln, err := net.Listen("tcp", o.Listen)
	if err != nil {
		log.Printf("port %s dipakai (%v), pakai port acak", o.Listen, err)
		if ln, err = net.Listen("tcp", ":0"); err != nil {
			return nil, err
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	name, _ := os.Hostname()
	hub := NewHub(iceList)
	disc := NewDiscovery(cfg.ID, name, port)
	disc.ifaces = netIfaces
	disc.Start()
	r := &Running{Host: h, Hub: hub, Port: port, Disc: disc}
	for _, ip := range localIPs() {
		r.URLs = append(r.URLs, fmt.Sprintf("http://%s:%d/#%s", ip, port, cfg.ID))
	}
	hub.ident = func() any { return map[string]string{"id": h.authConf().ID, "name": name} }
	hub.own = func(id, key string) bool {
		c := h.authConf()
		return id == c.ID && subtle.ConstantTimeCompare([]byte(key), []byte(c.IDKey)) == 1
	}
	hub.local = func() any { return h.localInfo(r) }
	hub.Handle("/api/peers", LocalOnly(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, disc.List()) }))
	// host SYSTEM tidak punya semua ini: berkasnya akan dibaca / ditulis, dan File Explorer atau dialognya dibuka, dengan hak SYSTEM
	if !systemMode {
		h.fs = newFsLocal(localToken)
		h.fs.routes(hub.Handle)                                       // panel "PC ini" di jendela Transfer file (fslocal.go)
		hub.Handle("/api/local/feedback", LocalOnly(h.serveFeedback)) // Lapor bug / saran (diag_windows.go)
		hub.Handle("/api/local/diag", LocalOnly(h.serveDiag))         // data diagnostik otomatis
		hub.Handle("/api/local/wakeprep", LocalOnly(h.newWakePrep().serveHTTP))
		hub.Handle("/api/local/push", LocalOnly(h.servePush)) // kirim file ke yang meremote (extras_windows.go)
		hub.Handle("/api/local/openfiles", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
			if r2.Method != http.MethodPost {
				http.Error(w, "POST", 405)
				return
			}
			dir, known := h.saveDir()
			if !known {
				writeJSON(w, map[string]string{"error": "Folder itu belum menjawab. Coba lagi sebentar lagi."})
				return
			}
			go func() {
				defer guard("buka folder")
				os.MkdirAll(dir, 0o755)
				exec.Command("explorer.exe", dir).Start()
			}()
			writeJSON(w, map[string]string{"dir": dir})
		}))
		hub.Handle("/api/local/openlog", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
			if r2.Method != http.MethodPost {
				http.Error(w, "POST", 405)
				return
			}
			exec.Command("explorer.exe", appDataDir()).Start()
			writeJSON(w, map[string]bool{"ok": true})
		}))
		hub.Handle("/api/local/opensource", LocalOnly(openSource)) // Tentang › Kode sumber (lisensi.go)
		hub.Handle("/api/local/site", LocalOnly(openSite))
	}
	hub.Handle("/api/local/newpass", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method != http.MethodPost {
			http.Error(w, "POST", 405)
			return
		}
		h.mu.Lock()
		cfg.Password = randPassword(8)
		h.saveCfg()
		h.mu.Unlock()
		writeJSON(w, h.localInfo(r))
	}))
	hub.Handle("/api/local/service", LocalOnly(h.serveService))
	hub.Handle("/api/local/vault", LocalOnly(serveVault)) // password PC lain yang diingat (vault_windows.go)
	hub.Handle("/api/local/wol", LocalOnly(h.serveWOL))
	hub.Handle("/api/local/update", LocalOnly(h.serveUpdate))
	hub.Handle("/api/local/clipinvite", LocalOnly(h.serveClipInvite))
	hub.Handle("/api/local/account", LocalOnly(h.serveAccount))
	hub.Handle("/api/local/account/devices", LocalOnly(h.serveAcctDevices))
	hub.Handle("/api/local/account/wallpaper", LocalOnly(h.serveAcctWallpaper))
	// putuskan satu sesi ({"sid": ...}, dari halaman "sedang dikendalikan") atau semua sesi (tanpa sid)
	hub.Handle("/api/local/kick", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method != http.MethodPost {
			http.Error(w, "POST", 405)
			return
		}
		var in struct{ SID string }
		json.NewDecoder(io.LimitReader(r2.Body, 1<<10)).Decode(&in)
		n := h.closeSessions("diputus dari PC ini", func(s *Session) bool { return in.SID == "" || s.sid == in.SID })
		writeJSON(w, map[string]any{"ok": in.SID == "" || n > 0, "closed": n})
	}))
	hub.Handle("/api/local/settings", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method == http.MethodPost {
			if msg := h.applySettings(r2); msg != "" {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]string{"error": msg})
				return
			}
		}
		writeJSON(w, h.settingsInfo())
	}))
	hub.Handle("/api/local/wallpaper", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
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
	hub.Handle("/api/local/ffmpeg", LocalOnly(func(w http.ResponseWriter, r2 *http.Request) {
		if r2.Method == http.MethodPost {
			h.startFFmpegDownload()
		}
		writeJSON(w, h.ffmpegStatus())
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
	beforeSuspend = func() {
		h.priv.lockBeforeSleep(lockWorkstation, onSecureDesktop)
		h.ends().drop(nil) // pengontrol yang putus tidak ditunggu selama PC tidur
	}
	// Prioritas sedikit di atas normal: saat CPU PC ini penuh (game, render, kompilasi), pengiriman gambar dan input
	// tidak ikut tersendat. Sama dengan encoder audio; encoder video GPU juga (media_windows.go).
	if err := windows.SetPriorityClass(windows.CurrentProcess(), windows.ABOVE_NORMAL_PRIORITY_CLASS); err != nil {
		log.Printf("prioritas proses tidak bisa dinaikkan: %v", err)
	}
	if !systemMode { // kursor & clipboard milik pengguna; host SYSTEM tidak punya keduanya
		go h.watchers()
	}
	go h.watchSecure()
	h.watchPower()
	if !systemMode {
		go h.watchElev()
	}
	go h.runLocalHub(h.hubURLs[0]) // hub lokal PC ini: dipakai sambungan lewat LAN / dari PC ini sendiri
	if !h.headless {
		go holdAppLock(10 * time.Second)
	}
	go h.runHubLoop() // hub publik / server akun (bila ada)
	go h.wakeKeys.run()
	go h.watchCards()
	if !systemMode {
		go h.runLogouts()
	}
	return r, nil
}

// initMedia memasang encoder video & audio kalau ffmpeg tersedia.
func (h *Host) initMedia() {
	if systemMode {
		m, err := NewAgentMedia()
		if err != nil {
			log.Printf("video agen: %v", err)
			return
		}
		h.mu.Lock()
		h.media = m
		h.mu.Unlock()
		return
	}
	ff := findFFmpeg(h.ffmpegFlag)
	if ff == "" {
		log.Printf("ffmpeg tidak ditemukan: PC ini belum bisa dibagikan (masih bisa mengendalikan PC lain)")
		return
	}
	media, err := NewMedia(ff, h.encoderFlag)
	if err != nil && onSecureDesktop() {
		// Dimulai selagi Windows terkunci, mis. sesudah Windows Update: perekam layarnya baru bisa diuji sesudah kuncinya dibuka. Sampai
		// saat itu gambar layar kuncinya dari agen.
		log.Printf("Windows sedang terkunci: encoder-nya dipilih sesudah dibuka")
		if media, err = NewMedia(ff, "libx264"); err == nil {
			go h.pickUnlocked(media)
		}
	}
	if err != nil {
		log.Printf("video tidak tersedia: %v", err)
		return
	}
	var audio *Audio
	if !h.noAudio {
		if a, err := NewAudio(ff); err != nil {
			log.Printf("audio nonaktif: %v", err)
		} else {
			audio = a
		}
	}
	h.mu.Lock()
	h.media, h.audio = media, audio
	h.mu.Unlock()
}

func (h *Host) pickUnlocked(m *Media) {
	defer guard("pilih encoder")
	for onSecureDesktop() {
		time.Sleep(time.Second)
	}
	if m.Repick() {
		h.broadcastInfo()
	}
}

func (h *Host) avail() (*Media, *Audio) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.media, h.audio
}

func (h *Host) localInfo(r *Running) map[string]any {
	m, _ := h.avail()
	enc := ""
	if m != nil {
		enc = m.Encoder()
	}
	h.mu.Lock()
	pw, verify, stay, gone, newID, unsaved := h.cfg.Password, h.cfg.Verify, h.cfg.onHubNoAcct(defaultHub), h.cfg.AcctGone, h.cfg.NewIDAt, h.disk.unsaved(time.Now())
	typedDef := h.cfg.Hub != "" && h.cfg.Hub == defaultHub // yang diketik di Pengaturan alamat hub bawaan
	h.mu.Unlock()
	name, _ := os.Hostname()
	info := map[string]any{"id": h.cfg.ID, "password": pw, "verify": verify, "urls": r.URLs, "encoder": enc, "name": name,
		"hub": h.effHub(), "hubNoAcct": stay, "acctGone": gone, "hubDef": typedDef, "site": defaultHub, "port": r.Port, "ffmpeg": h.ffmpegStatus(), "autostart": autostartEnabled(),
		"sessions": h.sessionCount(), "live": h.liveList(), "allowRemote": !h.noRemote.Load(), "version": version,
		"dropZone": h.cfg.DropZone, "clipInvite": h.cfg.ClipInvite}
	if newID != 0 {
		info["idChangedAt"] = newID // detik Unix; hanya ada bila ID PC ini pernah berganti sendiri (Config.NewIDAt)
	}
	if unsaved {
		info["unsaved"] = true // ada perubahan yang sudah lama tidak bisa ditulis ke config.json (configDisk.unsaved)
	}
	return info
}

// saveCfg menyimpan h.cfg; dipanggil dengan h.mu terkunci. Yang ditulis hanya isian yang diubah proses ini, dan yang sementara itu
// disimpan program lain di config.json (aplikasi, atau "FarGrip.exe host") langsung dipakai di sini juga.
func (h *Host) saveCfg() {
	was := *h.cfg
	if h.disk.save(h.cfg) {
		h.tookCfg(was)
	}
	if h.disk.pending() {
		select {
		case h.saveSoon <- struct{}{}:
		default:
		}
	}
}

// flushCfg meneruskan penyimpanan yang belum berhasil, dengan menunggu lebih lama dan tanpa memegang h.mu selama itu. true = ada yang
// baru sekarang sampai ke berkas.
func (h *Host) flushCfg() bool {
	h.mu.Lock()
	if !h.disk.pending() {
		h.mu.Unlock()
		return false
	}
	j := h.disk.retry(h.cfg)
	h.mu.Unlock()
	now, backup, err := j.run(time.Now().Add(configSaveWait), false)
	h.mu.Lock()
	defer h.mu.Unlock()
	was := *h.cfg
	if h.disk.end(j, h.cfg, now, backup, err) {
		h.tookCfg(was)
	}
	return err == nil
}

// tookCfg memberlakukan yang baru diambil h.cfg dari config.json (was = isinya sebelum itu); dipanggil dengan h.mu terkunci.
func (h *Host) tookCfg(was Config) {
	c := h.cfg
	if c.LockOnDC != was.LockOnDC { // bisa juga menyala dari -lock-on-disconnect
		h.lockOnDC.Store(c.LockOnDC)
	}
	h.noRemote.Store(c.NoRemote)
	h.noFiles.Store(c.NoFiles)
	h.noAcct.Store(c.NoAcct)
	h.rotatePw.Store(c.RotatePw)
	h.closeQuit.Store(c.CloseQuit)
	h.fileDirV.Store(c.FileDir)
	awake.set(c.KeepAwake)
	awake.setHold(c.HoldScreen)
	if c.PrivInput != was.PrivInput {
		privNoGuard.Store(c.PrivInput)
		privGuardChanged()
	}
	if key := c.AcctKey; key != was.AcctKey {
		go h.closeSessions("akses akun dicabut", func(s *Session) bool { return s.cred.acctGone(key) })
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
	return unduhan.get(downloadsDir, dirWait)
}

// settingsInfo = isi halaman Pengaturan. restart=true bila ada nilai tersimpan yang baru berlaku setelah mulai ulang.
func (h *Host) settingsInfo() map[string]any {
	dir, known := h.saveDir() // sebelum h.mu, yang ditunggu semua yang lain
	h.mu.Lock()
	defer h.mu.Unlock()
	c, b := h.cfg, h.boot
	return map[string]any{"hub": c.Hub, "turn": c.Turn, "restart": c.Turn != b.Turn || c.Proxy != b.Proxy, // hub langsung dipakai (applySettings)
		"proxy": c.Proxy, "wakeOnLan": c.WakeLAN, "wakeRelay": !c.NoWolRelay, "autoUpdate": c.AutoUpdate, "dropZone": c.DropZone, "clipInvite": c.ClipInvite, "version": version,
		"lockOnDisconnect": h.lockOnDC.Load(), "keepAwake": c.KeepAwake, "awayLock": !c.HoldScreen, "closeQuit": h.closeQuit.Load(),
		"allowRemote": !h.noRemote.Load(), "allowAcct": !h.noAcct.Load(), "allowFiles": !h.noFiles.Load(), "rotatePassword": h.rotatePw.Load(), "privacyBlock": !c.PrivInput,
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
	if v.Verify != nil && !verifyModes[*v.Verify] {
		return "Metode verifikasi tidak dikenal"
	}
	if v.Diag != nil && *v.Diag != "on" && *v.Diag != "off" {
		return "Pilihan data diagnostik tidak dikenal"
	}
	// "Hanya perangkat di akun saya" butuh akun dan akses akun; tanpa keduanya tidak ada yang bisa menyambung
	h.mu.Lock()
	verify, hasKey, allowAcct := h.cfg.Verify, h.cfg.AcctKey != "", !h.cfg.NoAcct
	h.mu.Unlock()
	if v.Verify != nil {
		verify = *v.Verify
	}
	if v.AllowAcct != nil {
		allowAcct = *v.AllowAcct
	}
	if verify == "acct" && v.Verify != nil && *v.Verify == "acct" && !hasKey {
		return "Masuk akun FarGrip dulu di PC ini: mode ini hanya menerima perangkat di akun yang sama. Kalau sudah masuk, buat password akun baru dari menu akun."
	}
	if verify == "acct" && !allowAcct {
		return "\"Hanya perangkat di akun saya\" butuh \"Izinkan akses dari akun yang sama\" menyala"
	}
	hub, turn, dir, proxy := "", "", "", ""
	if v.Proxy != nil {
		p, err := checkProxy(*v.Proxy)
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
			d, err := openTarget(dir, "") // yang akan ditolak saat menerima file ditolak sekarang juga
			if err != nil {
				return "Folder itu tidak bisa dipakai: " + fsErrText(err)
			}
			d.close()
			if def, known := unduhan.get(downloadsDir, dirWait); known && strings.EqualFold(dir, def) {
				dir = "" // sama dengan bawaan
			}
		}
	}
	h.mu.Lock()
	hubChanged := v.Hub != nil && hub != h.cfg.Hub
	if hubChanged {
		h.cfg.setHub(hub, defaultHub)
		h.hubICE = nil // daftar ICE hub lama tidak berlaku untuk hub baru
	}
	leave := v.LeaveHub && h.cfg.StayHub
	if hubChanged || leave {
		h.cfg.StayHub = false
	}
	if v.Turn != nil {
		h.cfg.Turn = turn
	}
	if v.FileDir != nil {
		h.cfg.FileDir = dir
		h.fileDirV.Store(dir)
	}
	// sisanya langsung berlaku
	if v.LockOnDC != nil {
		h.cfg.LockOnDC = *v.LockOnDC
		h.lockOnDC.Store(*v.LockOnDC)
	}
	if v.PrivBlock != nil {
		h.cfg.PrivInput = !*v.PrivBlock
		privNoGuard.Store(h.cfg.PrivInput)
		privGuardChanged()
	}
	if v.KeepAwake != nil {
		h.cfg.KeepAwake = *v.KeepAwake
		awake.set(*v.KeepAwake)
	}
	if v.AwayLock != nil {
		h.cfg.HoldScreen = !*v.AwayLock
		awake.setHold(h.cfg.HoldScreen)
	}
	if v.CloseQuit != nil {
		h.cfg.CloseQuit = *v.CloseQuit
		h.closeQuit.Store(*v.CloseQuit)
	}
	if v.AllowRemote != nil {
		h.cfg.NoRemote = !*v.AllowRemote
		h.noRemote.Store(h.cfg.NoRemote)
	}
	if v.AllowAcct != nil {
		h.cfg.NoAcct = !*v.AllowAcct
		h.noAcct.Store(h.cfg.NoAcct)
	}
	if v.AllowFiles != nil {
		h.cfg.NoFiles = !*v.AllowFiles
		h.noFiles.Store(h.cfg.NoFiles)
	}
	if v.RotatePw != nil {
		h.cfg.RotatePw = *v.RotatePw
		h.rotatePw.Store(*v.RotatePw)
	}
	if v.Verify != nil {
		h.cfg.Verify = *v.Verify
	}
	if v.Proxy != nil {
		h.cfg.Proxy = proxy
	}
	if v.AutoUpdate != nil {
		h.cfg.AutoUpdate = *v.AutoUpdate
	}
	if v.DropZone != nil {
		h.cfg.DropZone = *v.DropZone
	}
	if v.ClipInvite != nil {
		h.cfg.ClipInvite = *v.ClipInvite
	}
	wakeChanged := (v.WakeLAN != nil && *v.WakeLAN != h.cfg.WakeLAN) || (v.WakeRelay != nil && *v.WakeRelay == h.cfg.NoWolRelay)
	if v.WakeLAN != nil {
		h.cfg.WakeLAN = *v.WakeLAN
	}
	if v.WakeRelay != nil {
		h.cfg.NoWolRelay = !*v.WakeRelay
	}
	diagOffNow := false
	if v.Diag != nil {
		diagOffNow = *v.Diag == "off" && h.cfg.Diag != "off"
		h.cfg.Diag = *v.Diag
		if h.cfg.Diag == "on" && h.cfg.DiagID == "" {
			h.cfg.DiagID = randHex(16)
		}
	}
	h.saveCfg()
	h.mu.Unlock()
	if diagOffNow {
		diagOff() // izin dicabut: yang belum terkirim tidak pernah dikirim
	}
	if wakeChanged || hubChanged || leave {
		// daftar ulang: hub tahu (atau lupa) MAC PC ini; alamat hub baru langsung dipakai, tanpa mulai ulang.
		// "Lepas dari hub": sambungan ke hub bawaan ditutup
		h.hubReconnect()
	}
	return ""
}

func (h *Host) sessionCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)
}

func runHost(args []string) {
	o := hostFlags("host", args)
	if !o.System {
		moveUserData(func(string) { fmt.Println(oldStillOpen()) })
		logMove()
	}
	r, err := startHost(o)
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
	fmt.Printf("  %s host aktif  (encoder: %s)\n", appName, enc)
	fmt.Printf("  ID       : %s\n", formatID(h.cfg.ID))
	fmt.Printf("  Password : %s\n", h.cfg.Password)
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
		case !systemMode:
			h.sayQuit()
		case ending && !windowsRestarts():
			h.sayOff()
		} // selain itu host SYSTEM hanya diganti aplikasinya, dan pengontrolnya menyambung ulang ke sana
		h.lend.stop(time.Second)
		h.finishEnds()
		os.Exit(0)
	}
	quit := func() { leave(false) }
	if systemMode {
		onServiceGone.Store(&quit)
		onSysHostStop(leave)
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

// effHub = hub yang dipakai (activeHub di acctrevoke.go).
func (h *Host) effHub() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.effHubLocked()
}

// effHubLocked = effHub untuk pemanggil yang sudah memegang h.mu.
func (h *Host) effHubLocked() string { return h.cfg.activeHub(defaultHub) }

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
	go h.acct().watch(h.acctNow, acctCheckEvery)
	if h.headless && !systemMode {
		h.appHere.Store(appRunning())
		go h.watchApp()
	}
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
		err := h.runHubOnce(u, true)
		if h.hubNow.Load() {
			continue
		}
		wait := 3 * time.Second
		if time.Since(start) > 5*time.Second { // tadinya jalan. Diacak: hub yang dimulai ulang tidak diserbu semua PC sekaligus
			wait = time.Duration(300+rand.IntN(700)) * time.Millisecond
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
		if on := appRunning(); h.appHere.Swap(on) != on {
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
		err := h.runHubOnce(u, false)
		log.Printf("koneksi hub lokal putus: %v (coba lagi 3 detik)", err)
		time.Sleep(3 * time.Second)
	}
}

// hubReconnect memutus koneksi hub supaya mendaftar ulang (mis. setelah masuk / keluar akun, ganti alamat hub).
func (h *Host) hubReconnect() {
	h.hubNow.Store(true)
	if ws := h.hubWS.Load(); ws != nil {
		ws.close()
	}
}

// reportStatus memberi tahu hub jumlah sesi yang sedang berjalan di PC ini. Dihitung dan dikirim satu per satu: sesi yang
// ditutup bersamaan tidak boleh menyusulkan jumlah lama sesudah jumlah terakhir.
func (h *Host) reportStatus() {
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	if ws := h.hubWS.Load(); ws != nil {
		h.mu.Lock()
		n := len(h.sessions)
		h.mu.Unlock()
		ws.send(Msg{T: "status", Count: n})
	}
}

// remote=true: hub publik / server akun (pakai token akun, laporkan status); false: hub lokal PC ini.
func (h *Host) runHubOnce(u string, remote bool) error {
	c, err := dialHub(u, func() string { return routeTo(anywhere) })
	if err != nil {
		return err
	}
	ws := newWS(c)
	defer ws.close()
	name, _ := os.Hostname()
	reg := Msg{T: "register", ID: h.cfg.ID, Key: h.cfg.Key, Name: name}
	home := ""
	if remote {
		if c := h.wolConf(""); c.Token != "" {
			home = homeNow()
			c.Home, reg.Token = home, c.Token
			h.cards.register(cardsUp()) // sebelum wakeMacs: yang berubah di antaranya terlihat watchCards
			wolRegister(&reg, c, h.wakeMacs())
			reg.Pub = hostPub(h.cfg.Key) // kunci publik identitas PC ini, untuk bukti penjawab di mode akun (pakeid.go)
		}
	}
	if err := ws.send(reg); err != nil {
		return err
	}
	if remote {
		h.hubWS.Store(ws)
		defer h.hubWS.CompareAndSwap(ws, nil)
		if h.hubNow.Load() { // diminta selagi menyambung (mis. tokennya ternyata dicabut): hubReconnect belum melihat ws ini
			return errors.New("akun atau alamat hub berubah selagi menyambung")
		}
		at := c.RemoteAddr().String()
		go ws.watch(func() string { return routeTo(at) }, h.hubDoubt, func() { h.hubDead(ws) })
	}
	for {
		var m Msg
		if err := c.ReadJSON(&m); err != nil {
			return err
		}
		switch m.T {
		case "registered":
			log.Printf("terdaftar di %s sebagai %s", u, formatID(m.ID))
			if remote {
				h.reportStatus()
				h.wakeKeys.see()
				h.acctCheckNow() // hub lama tidak mengabari token yang dicabut
			}
		case acctRevoked:
			if remote && reg.Token != "" {
				h.acctRevoked(reg.Token, u, m.Reason)
			}
		case "error":
			if m.Reason == hubFull {
				return errHubFull
			}
			return fmt.Errorf("hub menolak: %s", m.Reason)
		case "connect":
			h.handleConnect(ws, m)
		case "pake-ok":
			h.gate.confirm(ws, m)
		case "wol": // hub akun: nyalakan PC akun lain di jaringan ini; diperiksa dulu (wolGate di wol.go)
			if remote {
				h.wol.handle(h.wolConf(home), m, time.Now(), sendMagic, func(what string) { ws.send(Msg{T: "wol", SID: m.SID, Reason: what}) })
			}
		case "acct-devs": // hub akun: mesin akun ini masuk / keluar / berubah; dasbor langsung memuat ulang daftarnya
			if f, _ := h.acctHook.Load().(func()); remote && f != nil {
				f()
			}
			if remote {
				h.wakeKeys.see()
			}
		case "answer", "ice", "bye":
			if m.T == "bye" {
				h.gate.drop(ws, m.SID) // client pergi sebelum verifikasi selesai (mis. password salah)
			}
			h.mu.Lock()
			s := h.sessions[m.SID]
			h.mu.Unlock()
			if s == nil || s.sig != ws {
				continue
			}
			switch m.T {
			case "answer":
				s.setAnswer(m.SDP, m.Mac)
			case "ice":
				s.addICE(m.Candidate)
			case "bye":
				// "client-lost" = koneksi pengontrol ke hub putus tanpa pamit. Selama jalur langsung (WebRTC) masih
				// hidup, sesi diteruskan: pamit yang sebenarnya datang lewat kanal ctrl, dan pengontrol yang benar-benar
				// hilang terdeteksi oleh WebRTC sendiri (status failed).
				if m.Reason == "client-lost" {
					if s.pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
						log.Printf("sesi %s: pengontrol lepas dari hub, sesi langsung tetap jalan", s.sid[:6])
					} else {
						closeSoon(s, byeLost, false)
					}
					continue
				}
				if h.priv.active() && s.pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
					time.AfterFunc(privByeWait, func() { s.Close("client keluar", false) })
					continue
				}
				closeSoon(s, "client keluar", false)
			}
		}
	}
}

func (h *Host) authConf() authConf {
	h.mu.Lock()
	defer h.mu.Unlock()
	return authConf{ID: h.cfg.ID, Password: h.cfg.Password, AcctKey: h.cfg.AcctKey, Verify: h.cfg.Verify, IDKey: h.cfg.Key,
		NoRemote: h.noRemote.Load(), NoAcct: h.noAcct.Load()}
}

var errHubFull = errors.New("hub sedang tidak menerima ID baru")

// sessionID = bentuk ID sesi dari hub (randHex di serveClient).
var sessionID = regexp.MustCompile(`^[0-9A-Za-z-]{8,64}$`)

// handleConnect: lihat authGate (connauth.go). Lolos -> afterAuth. ID sesinya datang dari hub, jadi diperiksa: yang terlalu pendek
// menghentikan program ini, dan yang sudah dipakai menyembunyikan sesi itu dari daftar dan dari "Putuskan semua" (KAM-17; yang datang
// dua kali selagi izinnya ditanyakan ditolak sidLog).
func (h *Host) handleConnect(ws *wsConn, m Msg) {
	h.mu.Lock()
	used := h.sessions[m.SID] != nil
	h.mu.Unlock()
	if used || !sessionID.MatchString(m.SID) {
		log.Printf("permintaan dari %s ditolak: ID sesinya tidak wajar", connName(m))
		reject(ws, m.SID, "bad-request")
		return
	}
	h.gate.connect(ws, m)
}

// afterAuth: pemanggil sudah terbukti (ke = kunci sesi PAKE), atau mode "ask" (ke = nil, wajib disetujui).
func (h *Host) afterAuth(ws *wsConn, m Msg, ke []byte) {
	deny := func(reason string) { reject(ws, m.SID, reason) }
	who := connName(m)
	if systemMode { // diperiksa lagi di sini: layanan baru tahu beberapa saat sesudah ada yang masuk ke Windows
		why := "need-approval" // tanpa rahasia (mode "ask") tidak ada yang bisa menyetujui, dan keadaan PC ini tidak diceritakan
		if ke != nil {
			c := consoleOf(consoleSession())
			if c.Err != nil {
				log.Printf("yang sedang masuk ke Windows tidak terbaca: %v", c.Err)
			}
			why = c.deny(h.owner)
		}
		if why != "" {
			log.Printf("permintaan dari %s ditolak: %s", who, why)
			deny(why)
			return
		}
	}
	if m.Action == wakeKeyAction { // PC lain di akun ini meminta kunci bangun: tidak memberi kendali atas PC ini (wolkey.go)
		h.mu.Lock()
		r := wakeKeyReply(m, ke, h.cfg.AcctKey, h.cfg.WakeKeys)
		h.mu.Unlock()
		if r.T == "done" {
			log.Printf("kunci bangun diberikan ke %s", who)
		} else {
			log.Printf("permintaan kunci bangun dari %s ditolak: %s", who, r.Reason)
		}
		ws.send(r)
		return
	}
	if m.Action == "kick" { // putuskan semua sesi (ambil alih)
		log.Printf("semua sesi diputus atas permintaan %s", who)
		h.closeSessions("diputus dari perangkat lain", func(*Session) bool { return true })
		ws.send(Msg{T: "done", SID: m.SID, Reason: "kick"})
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
			defer guard("aksi daya")
			lock := "ok"
			if m.Action == "lock" {
				lock = lockScreenState()
			}
			a, why := powerAction(m.Action, lock) // power.go: "lock" ditolak dulu bila layar kunci tak terjangkau (No. 22)
			if why != "" {
				deny(why)
				return
			}
			log.Printf("aksi daya %s dari %s", a, who)
			ws.send(Msg{T: "done", SID: m.SID, Reason: a})
			time.Sleep(400 * time.Millisecond)
			h.power(a)
		}()
		return
	}
	h.mu.Lock()
	media, audio := h.media, h.audio
	h.mu.Unlock()
	if media == nil {
		deny("no-video")
		return
	}
	h.askThen(ws, m, "", func(ans string) { h.startSession(ws, media, audio, m, ke, ans == "view") })
}

// askThen menanyakan persetujuan orang di PC ini bila perlu, lalu menjalankan start dengan jawabannya ("allow",
// "view", atau "" bila tidak perlu ditanya). Pemilik akun yang sama tidak perlu ditanya; mode "ask" tanpa rahasia
// selalu ditanya. kind diteruskan ke dialog ("term" = Terminal).
func (h *Host) askThen(ws *wsConn, m Msg, kind string, start func(ans string)) {
	deny := func(reason string) { reject(ws, m.SID, reason) }
	who := connName(m)
	h.mu.Lock()
	verify := h.cfg.Verify
	h.mu.Unlock()
	needAsk := m.Mode == "ask" || ((verify == "pw+ask" || verify == "ask") && m.Mode != "acct")
	if !needAsk {
		start("")
		return
	}
	if h.approver == nil || systemMode {
		deny("need-approval")
		return
	}
	src := limitKey(m.From)
	h.mu.Lock()
	busy := h.asking[src] || len(h.asking) >= 3 // satu permintaan per sumber, maks. 3 sekaligus
	if !busy && m.Mode == "ask" {               // yang sudah membuktikan password-nya tidak dibatasi di sini
		if h.asks == nil {
			h.asks = newAskGate()
		}
		busy = !h.asks.allow(src)
	}
	if !busy {
		h.asking[src] = true
	}
	h.mu.Unlock()
	if busy {
		deny("rate-limit")
		return
	}
	ws.send(Msg{T: "pending", SID: m.SID})
	// dialog bisa menunggu sampai 60 detik: jangan menahan loop pesan hub
	go func() {
		defer guard("persetujuan")
		ans := h.approver(who, kind)
		h.mu.Lock()
		delete(h.asking, src)
		if h.asks != nil {
			h.asks.answered(src, ans)
		}
		h.mu.Unlock()
		if ws.gone.Load() { // hub-nya lepas selagi dialognya terbuka: peminta sudah dikabari, dan sesinya tidak akan pernah tersambung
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
func (h *Host) startTermSession(ws *wsConn, m Msg, ke []byte) {
	if !h.sids.fresh(m.SID, time.Now()) { // hub menyebut ID yang sama lagi selagi izin untuk yang pertama ditanyakan
		log.Printf("sesi dari %s ditolak: ID-nya sudah dipakai", connName(m))
		reject(ws, m.SID, "bad-request")
		return
	}
	who := connName(m)
	log.Printf("terminal baru %s dari %s", m.SID[:6], who)
	if err := h.newTermSession(ws, m.SID, who, ke, m.ICE, m.cred); err != nil {
		log.Printf("gagal membuat terminal: %v", err)
		ws.send(Msg{T: "reject", SID: m.SID, Reason: "internal"})
		return
	}
	go h.reportStatus() // hub publik yang macet tidak menahan penerima pesan hub lain, mis. dari LAN
}

// startSession membuat sesi WebRTC untuk permintaan yang sudah diverifikasi.
func (h *Host) startSession(ws *wsConn, media *Media, audio *Audio, m Msg, ke []byte, viewOnly bool) {
	if !h.sids.fresh(m.SID, time.Now()) { // hub menyebut ID yang sama lagi selagi izin untuk yang pertama ditanyakan
		log.Printf("sesi dari %s ditolak: ID-nya sudah dipakai", connName(m))
		reject(ws, m.SID, "bad-request")
		return
	}
	who := connName(m)
	log.Printf("sesi baru %s dari %s", m.SID[:6], who)
	if err := h.newSession(ws, media, audio, m.SID, who, m.Caller, ke, viewOnly, m.ICE, m.cred); err != nil {
		log.Printf("gagal membuat sesi: %v", err)
		ws.send(Msg{T: "reject", SID: m.SID, Reason: "internal"})
		return
	}
	if awake.wakes(m.SID) {
		go wakeScreen()
	}
	go h.reportStatus() // hub publik yang macet tidak menahan penerima pesan hub lain, mis. dari LAN
}

// Session = satu penonton (client) yang terhubung.
type Session struct {
	h        *Host
	sig      *wsConn
	media    *Media
	audio    *Audio
	sid      string
	from     string
	caller   string // ID FarGrip pengontrolnya menurut permintaan sambungnya; "" = browser / versi lama
	pc       *webrtc.PeerConnection
	input    *Input
	moves    moveOrder // urutan gerak mouse terhadap kanal "input" (moveorder.go)
	ctrl     *webrtc.DataChannel
	file     *fileRecv
	mu       sync.Mutex
	queued   []webrtc.ICECandidateInit
	gate     *vpnGate  // kandidat VPN ditahan supaya kabel menang lebih dulu (pathhold.go)
	path     pathState // jalur yang dipakai (pathclass.go); setelah tersambung hanya disentuh rateLoop (terminal: termPathLoop)
	remote   bool
	closed   bool
	view     viewer // sesi ini dihitung sebagai penonton media dan audio
	keys     keyGate
	viewSlow atomic.Bool // pengontrolnya mengabarkan tidak sanggup mengikuti gambarnya
	ke       []byte      // kunci sesi PAKE (nil = mode "ask" tanpa rahasia)
	cred     sessCred    // dengan apa sesi ini lolos verifikasi (acctrevoke.go)
	ssrc     uint32      // SSRC video sesi ini
	rtx      uint32      // ... dan aliran kiriman ulangnya
	fec      uint32      // ... dan aliran paket cadangannya (sendfec.go)
	net      netSignal   // sinyal jaringan dari RTCP penerima
	netOn    bool        // rateLoop sudah jalan
	gone     atomic.Bool // Close sudah dipanggil: abaikan input yang masih datang sebelum koneksi benar-benar ditutup
	why      string      // alasan Close; ditulis sebelum gone, jadi dibaca hanya setelah gone
	noClip   atomic.Bool // pengontrol mematikan "Sinkronkan clipboard": clipboard PC ini tidak dikirim ke sesi ini
	since    time.Time   // sesi dibuat (setelah lolos verifikasi): durasi di halaman "sedang dikendalikan"

	term *termSess // sesi terminal (term_windows.go); nil = sesi layar biasa

	up          sessUp
	lockAfter   bool // dari menu Keamanan: kunci PC setelah sesi ini
	muting      bool // sesi ini sedang membisukan PC ini
	restoreMute bool // kembalikan suara saat sesi berakhir

	clipIn clipAssembler            // gambar clipboard dari pengontrol (hanya dipakai di penerima kanal ctrl)
	lend   atomic.Pointer[lendPeer] // sesi ini di mata h.lend; nil = pengontrolnya belum pernah membuka Mikrofon & kamera

	sendFn func(v any) // tes: tangkap pesan ke pengontrol (biasanya dikirim lewat ctrl)
}

// relay = relay bawaan hub dengan kunci khusus sesi ini (dari pesan "connect"; kosong lewat LAN / hub lokal).
func (h *Host) newSession(sig *wsConn, media *Media, audio *Audio, sid, from, caller string, ke []byte, viewOnly bool, relay []ICEServer, cred sessCred) error {
	pc, gate, err := h.sessionPC(relay)
	if err != nil {
		return err
	}
	s := &Session{h: h, sig: sig, media: media, audio: audio, sid: sid, from: from, caller: caller, pc: pc, gate: gate, ke: ke, cred: cred, since: time.Now()}
	s.input = NewInput(media, h.setClipboard)
	s.input.viewOnly.Store(viewOnly)
	s.input.onUse = func() { awake.input(sid) }
	s.input.fwd = func(d []byte) bool {
		if systemMode { // host SYSTEM: semua input lewat agen; tidak pernah SendInput dari proses ini
			agentSendInput(d, agentBusyWait)
			return true
		}
		return secureNow.Load() && agentSendInput(d, agentBusyWait) == nil
	}
	s.input.sas = func() bool { return agentUp() && agentSendInput([]byte(`["sas"]`), agentBusyWait) == nil }
	if !systemMode { // host SYSTEM sudah mengirim semua input lewat agen (fwd)
		s.input.viaAgent = agentInputDesktop
		s.input.onShortcut = h.privacyTyped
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
		defer guard("input")
		s.onInput(msg.Data)
	})

	// pengontrol versi lama mengabaikan kanal ini dan tetap mengirim gerakannya lewat "input"
	moveDC, err := pc.CreateDataChannel(moveLabel, moveInit())
	if err != nil {
		pc.Close()
		return err
	}
	moveDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer guard("gerak mouse")
		s.onMove(msg.Data)
	})

	ctrl, err := pc.CreateDataChannel("ctrl", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	s.ctrl = ctrl
	ctrl.OnOpen(func() {
		s.sendInfo()
		awake.ready(sid)
		h.cursorMu.Lock()
		cur := h.cursor
		h.cursorMu.Unlock()
		if cur != nil {
			s.send(cur)
		}
		go s.sendWallpaper() // gambar kartu PC ini di dasbor pengendali
	})
	ctrl.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer guard("ctrl")
		if !s.gone.Load() {
			s.onCtrl(msg.Data)
		}
	})

	fileDC, err := pc.CreateDataChannel("file", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	s.file = &fileRecv{dc: fileDC, h: h, in: s.input}
	fileDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer guard("file")
		if !s.gone.Load() {
			s.file.handle(msg)
		}
	})

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("sesi %s: %s", sid[:6], st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			s.up.once.Store(true)
			h.ends().connected(sid)
			s.onConnected() // jalur dicatat dulu, supaya restart untuk keyframe di bawah langsung memakai bitrate-nya
			media.RequestKeyframe(true)
			s.send(map[string]any{"t": "deaf", "on": false})
		case webrtc.PeerConnectionStateDisconnected: // tidak ada yang datang dari pengontrolnya, tetapi gambarnya bisa masih sampai ke sana
			s.send(map[string]any{"t": "deaf", "on": true})
			h.doubtHub()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			s.Close("koneksi "+st.String(), true)
		}
	})

	h.priv.opened(sid)
	if !h.addSession(s) {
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
	return s.view.start(func() {
		s.media.AddUser()
		if s.audio != nil {
			s.audio.AddUser()
		}
	})
}

// onInput = satu pesan kanal input.
func (s *Session) onInput(data []byte) {
	takeInput(s.gone.Load, func() { s.moves.input(data, s.input.Handle) }, s.release)
}

// onMove = satu pesan kanal gerak mouse.
func (s *Session) onMove(data []byte) {
	takeInput(s.gone.Load, func() { s.moves.move(data, s.input.Handle) }, s.release)
}

// release melepas tombol dan klik yang masih ditahan sesi ini, juga yang lewat agen SYSTEM (layar kunci / UAC).
func (s *Session) release() {
	s.input.ReleaseAll()
	agentRelease(s.input.atAgent.release())
}

// sessionPC membuat PeerConnection sesi baru: server ICE PC ini / hub, ditambah relay khusus sesi dari hub. gate = penahan
// kandidat VPN-nya, disambungkan ke sesinya oleh sendOffer.
func (h *Host) sessionPC(relay []ICEServer) (*webrtc.PeerConnection, *vpnGate, error) {
	ice := h.sessionICE()
	if r := cleanRelayICE(relay); len(r) > 0 {
		ice = append(append([]webrtc.ICEServer{}, ice...), toPionICE(r)...) // salinan: daftar dari sessionICE dipakai ulang
	}
	conf := webrtc.Configuration{ICEServers: ice}
	if h.relayOnly {
		conf.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	gate, api := newVPNGate("", freshIfaces(), !h.relayOnly, nil, nil, nil), h.api
	if se, custom := gate.settings(); custom { // saringan alamatnya milik satu sesi, jadi API-nya juga
		var err error
		if api, err = newAPI(se); err != nil {
			return nil, nil, err
		}
	}
	pc, err := api.NewPeerConnection(conf)
	return pc, gate, err
}

// sendOffer mengirim offer lalu kandidat ICE lewat hub (startOffer), dan menutup sesi yang tidak pernah tersambung dalam connectWait.
func (s *Session) sendOffer() error {
	pc, sig, sid := s.pc, s.sig, s.sid
	err := startOffer(pc, s.bindGate(), func(sdp string) {
		// MAC atas fingerprint DTLS: client tahu offer ini benar dari PC yang lolos verifikasi, bukan sisipan hub
		sig.send(Msg{T: "offer", SID: sid, SDP: sdp, Mac: sdpMAC(s.ke, "offer", sdp)})
	})
	if err != nil {
		if s.gone.Load() { // ditutup selagi dibuat; pengontrolnya sudah dikabari
			return nil
		}
		closeSoon(s, "offer gagal", true)
		return err
	}
	s.up.limit(connectWait, pc.ConnectionState, func() { s.Close("timeout menyambung", true) })
	return nil
}

// sessionICE = server ICE untuk sesi baru. TURN dari Pengaturan lebih diutamakan; kalau kosong dan PC ini
// terdaftar di hub publik, pakai daftar /api/ice hub itu (bisa berisi kredensial TURN sementara).
func (h *Host) sessionICE() []webrtc.ICEServer {
	h.mu.Lock()
	turn, hub, cached, exp := h.boot.Turn, h.effHubLocked(), h.hubICE, h.hubICEExp // h.ice dibuat dari TURN saat mulai; yang baru menunggu mulai ulang
	h.mu.Unlock()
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
	var list []ICEServer
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&list) != nil || len(list) == 0 {
		return h.ice
	}
	out := toPionICE(list)
	h.mu.Lock()
	h.hubICE, h.hubICEExp = out, time.Now().Add(time.Hour)
	h.mu.Unlock()
	return out
}

// netSignal = sinyal jaringan dari RTCP penerima, dibaca rateLoop.
type netSignal struct {
	remb atomic.Int64  // estimasi bandwidth penerima (bps); 0 = belum ada
	seq  atomic.Uint32 // nomor urut tertinggi yang diterima, dan jumlah paket hilang, sejak awal sesi
	lost atomic.Int32
	loss atomic.Uint32 // fraction lost laporan terakhir (0..255); kiriman ulang tidak ikut dihitung (registerVideoRTX)
}

// askKeyframe: pengontrol ini kehilangan gambar yang tidak tertolong kiriman ulang. Selama ada penonton lain, permintaannya
// dijatah: yang dihitung hanya yang memang akan dilayani, supaya penonton yang baru masuk tidak menghabiskan jatahnya selagi
// gambar pertamanya masih disiapkan.
func (s *Session) askKeyframe() {
	if !s.media.KeyframeDue() {
		return
	}
	if s.media.Viewers() > 1 && !s.keys.allow(time.Now()) {
		return
	}
	s.media.RequestKeyframe(false)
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
					v.wire.feedback(p)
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

// videoStream = keadaan aliran video dengan SSRC ini (buffer penerima, paket terkirim); lihat rtpExtFactory.
var videoStreams sync.Map // uint32 -> *streamCtl

func videoStream(ssrc uint32) *streamCtl {
	if v, ok := videoStreams.Load(ssrc); ok {
		return v.(*streamCtl)
	}
	return nil
}

func (s *Session) dropStream() {
	videoStreams.Delete(s.ssrc)
	rtxWires.Delete(s.rtx)
	rtxWires.Delete(s.fec)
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
	s.path.reports = true // sampai terbukti sebaliknya (wire.silent)
	s.readPath()
	v := &streamCtl{wire: newWire(), pace: newPacer()} // gambarnya langsung tampil, sampai rateLoop menilainya
	videoStreams.Store(s.ssrc, v)
	rtxWires.Store(s.rtx, v.wire)
	rtxWires.Store(s.fec, v.wire) // Chrome mengalamatkan laporannya ke aliran paket yang terakhir diterimanya
	ctl := s.newCtl(time.Now())
	if set := s.media.Settings(); flowFor(set.Mode, s.path.lan(set.Mode), true) {
		ctl.cur = s.flowBegin(set)
	}
	s.media.SetPath(s.sid, &s.path, ctl.cur)
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed { // diputus persis saat tersambung: Close mungkin sudah menghapus catatannya lebih dulu
		s.media.EndSession(s.sid)
		s.dropStream()
		v.pace.stop()
		return
	}
	log.Printf("sesi %s: %s", s.sid[:6], &s.path)
	go s.rateLoop(ctl, v)
}

// flowBegin = bitrate awal di mode Otomatis lewat internet: yang terakhir kali muat di jalur ini, atau awal yang biasa.
func (s *Session) flowBegin(set VideoSettings) int {
	p := s.sessPath(set, true)
	start, ceil := flowLevels(set.BitrateKbps, p.top(set), p.relay)
	return max(start, min(ceil, s.h.flows.last(s.path.known(), time.Now())))
}

// newCtl = pengatur bitrate sesi ini menurut pilihan bitrate dan mode yang sedang berlaku, dan jalurnya.
func (s *Session) newCtl(now time.Time) *rateCtl {
	set := s.media.Settings()
	return pathCtl(set.BitrateKbps, set.Mode, &s.path, now)
}

// repick = pengatur baru sesudah pilihan di menu sesi berganti dari was ke set. Mulainya dari batas yang juga dihitung Media.Apply
// untuk pilihan itu dan sudah dipakai encoder (pickedKbps), jadi encoder tidak direstart sekali lagi.
func (s *Session) repick(ctl *rateCtl, flow *flowCtl, v *streamCtl, was, set VideoSettings, able bool, now time.Time) (*rateCtl, *flowCtl) {
	p := s.sessPath(set, able)
	kbps := pickedKbps(was, set, p, ctl.cur)
	if was.BitrateKbps != set.BitrateKbps || was.Mode != set.Mode {
		next := pathCtl(set.BitrateKbps, set.Mode, &s.path, now)
		next.cur, next.max = kbps, max(next.max, kbps)
		ctl = ctl.repick(next)
	} else if kbps < ctl.cur { // gambarnya mengecil: batas atas Otomatis ikut turun
		ctl.cur, ctl.max = kbps, kbps
	}
	if flow = pickFlow(flow, v, set, p, kbps); flow != nil {
		ctl.cur = flow.limit
	}
	return ctl, flow
}

// repath memindahkan pengatur bitrate-nya ke jalur atau perlakuan yang sekarang, dari batas yang sedang berjalan, dengan paling banyak
// sekali memulai ulang encoder. moved = pasangannya berganti: yang diingat flowCtl tentang jalur yang lama tidak berlaku lagi.
func (s *Session) repath(ctl *rateCtl, flow *flowCtl, v *streamCtl, set VideoSettings, able, moved bool, now time.Time) (*rateCtl, *flowCtl) {
	was, next := ctl.cur, s.newCtl(now)
	if moved && next.lan && !ctl.lan { // dari relay atau internet ke jaringan yang sama: seperti sesi yang baru tersambung di sana
		ctl = next
	} else {
		ctl = ctl.repath(next) // juga tanpa ganti perlakuan: batas bawahnya ikut jaringan yang sama atau bukan
	}
	if flow = pickFlow(flow, v, set, s.sessPath(set, able), was); flow != nil {
		if moved {
			flow.forget()
			v.pace.forget()
			flow.resume(s.flowBegin(set))
		}
		ctl.cur = flow.limit
	}
	s.media.ChangePath(s.sid, &s.path, ctl.cur)
	return ctl, flow
}

// climb: bitrate Otomatis dengan perlakuan LAN naik ke yang berguna untuk gambarnya (top), atau turun karena penontonnya tidak sanggup
// (lanClimb). "" = tidak berubah.
func (s *Session) climb(l *lanClimb, ctl *rateCtl, now time.Time, in climbIn, slow bool) string {
	if slow && ctl.cur > autoLANKbps {
		l.fail(now, ctl, ctl.cur/2)
		return "pengontrolnya tidak sanggup mengikuti"
	}
	in.card, in.wifi = s.path.card, s.path.wifi
	if s.path.room > 0 {
		in.top = min(in.top, max(s.path.room, autoLANKbps))
	}
	why := l.tick(now, ctl, in)
	if l.note != "" {
		log.Printf("sesi %s: %s", s.sid[:6], l.note)
		l.note = ""
	}
	return why
}

// sessPath = yang menentukan pengatur bitrate sesi ini dengan pilihan set.
func (s *Session) sessPath(set VideoSettings, able bool) sessPath {
	near := s.path.near()
	return s.media.SessPath(s.sid, set, near, near && !s.path.sameNet(), s.path.relay(), able)
}

// pathRTT = waktu bolak-balik jalur terpilih saat ini (0 = belum terukur).
func (s *Session) pathRTT() time.Duration {
	if sctp := s.pc.SCTP(); sctp != nil && sctp.Transport() != nil {
		if st, ok := sctp.Transport().ICETransport().GetSelectedCandidatePairStats(); ok {
			return pairRTT(st)
		}
	}
	return 0
}

// rateLoop menyesuaikan bitrate encoder dengan kondisi jaringan sesi ini: flowCtl di mode Otomatis lewat internet, selain itu
// rateCtl.
func (s *Session) rateLoop(ctl *rateCtl, v *streamCtl) {
	defer guard("rate")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	set := s.media.Settings()
	var dly delayCtl
	var fec fecCtl
	var win lossWindow
	var dup dupCtl
	// Tepat satu dari tiga pengatur yang menggerakkan batasnya (ctl.cur):
	//   - flow: mode Otomatis di luar perlakuan LAN. ctl hanya mengikutinya, supaya pengatur lain mulai dari batas yang sedang berjalan;
	//   - climb, lalu ctl: perlakuan LAN dengan bitrate Otomatis;
	//   - ctl: selain itu (pilihan sendiri, Mulus, Tajam lewat internet, pengontrol yang tidak melapor).
	// Yang mana, ditentukan flowFor dan path.lan. Begitu berganti, yang baru mulai dari keadaan bersih.
	var flow *flowCtl
	var climb lanClimb
	able := true // pengontrolnya melaporkan nasib tiap paket
	pick := func(limit int) {
		if flow = pickFlow(flow, v, set, s.sessPath(set, able), limit); flow != nil {
			ctl.cur = flow.limit
		}
	}
	defer v.wire.stop()
	defer v.pace.stop()
	// cover memasang paket cadangan untuk detik berikutnya, dan memberitahu apakah gambarnya ditahan di pengontrol. Di mode Otomatis lewat
	// internet saja: selain itu tidak ada laporan per paket, jadi tidak terbukti ada tempatnya.
	sent := 0 // kbps gambarnya di detik yang terakhir dinilai
	cover := func(idle bool) (hold bool) {
		f, part, kbps := fecOf(s.ssrc), 0.0, 0
		in := fecIn{fate: pktFate{sent: s.net.seq.Load(), lost: uint32(s.net.lost.Load())}, idle: idle, fps: set.FPS}
		if flow != nil {
			in.fate, in.room, in.video = v.pace.fate(), flow.room(), float64(sent)/flow.ratio
			in.sure = v.pace.random()
		}
		part, kbps, hold = fec.observe(f != nil && flow != nil, in)
		if f.set(part, kbps); flow != nil {
			fec.excuse(flow)
		}
		return hold
	}
	// top = batas untuk encoder: ctl.cur, atau kurang bila cadangannya mengambil tempat dari gambarnya
	top := func() int {
		if flow == nil {
			return ctl.cur
		}
		return fec.video(ctl.cur)
	}
	begin := ctl.cur // flowBegin, dan sudah dipakai encoder
	if pick(0); flow != nil && begin > flow.start {
		flow.resume(begin)
		ctl.cur = flow.limit
		log.Printf("sesi %s: bitrate mulai dari %d kbps, yang terakhir kali muat di jalur ini", s.sid[:6], ctl.cur)
	}
	if loss := s.h.flows.hurts(s.path.known(), time.Now()); flow != nil && loss > 0 {
		log.Printf("sesi %s: jalur ini belakangan kehilangan %.1f%% paketnya", s.sid[:6], loss*100)
		fec.loss = loss
		v.pace.recall()
		cover(true) // sejak gambar pertama
	}
	crowded := false   // antreannya penuh di detik yang terakhir dinilai
	measuring := false // dengan perlakuan LAN di jaringan yang sama: lebar dan antrean jalurnya diukur wire, seperti flowCtl mengukurnya lewat internet
	// tune memasang cara mengirim yang sesuai dengan pengatur dan batas yang sekarang. Hanya di sini pacer, penomoran paket, dan jatah
	// kiriman ulang di luar flowCtl diatur.
	tune := func() {
		lan := flow == nil && !ctl.smooth && s.path.near()
		on := lan && s.path.sameNet() // di jalur dekat lain perkiraan browser (REMB) tetap dipakai, dan itu hanya datang tanpa nomor
		if on && !measuring {
			v.wire.start(false)
		} else if !on && measuring && flow == nil {
			v.wire.stop()
		}
		measuring = on
		v.flow.Store(on || flow != nil)
		switch near := s.path.near(); {
		case near && flow == nil:
			v.pace.set(lanPace(ctl.cur))
		case near:
			v.pace.set(fec.pace(nearPace(fec.load(ctl.cur)), flow))
		case flow != nil:
			v.pace.set(fec.pace(netPace(fec.load(ctl.cur)), flow))
		default:
			v.pace.set(netPace(ctl.cur))
		}
		if flow == nil { // flowCtl menjatahnya sendiri
			v.wire.budget(ctl.cur, resendSpare(ctl.cur, on), false, !crowded && !lan)
		}
	}
	tune()
	told := false // pengontrol sudah diberi tahu jalur dan batasnya (kanal ctrl bisa belum terbuka saat mulai)
	net := func() map[string]any {
		mx := ctl.max
		if flow != nil {
			mx = flow.ceil
		}
		return s.netMsg(map[string]any{"kbps": ctl.cur, "max": mx, "smooth": ctl.smooth})
	}
	lastBytes, lastFrames, lastAt := s.media.bytes.Load(), s.media.frames.Load(), time.Now()
	idle := false
	// changed: batasnya baru saja diganti salah satu pengatur
	changed := func(was int, why string) {
		log.Printf("sesi %s: bitrate %d -> %d kbps (%s)", s.sid[:6], was, ctl.cur, why)
		if flow != nil && (ctl.cur > was || flow.undo != nil && flow.undo.drip) { // naik, atau hanya mencoba lebih rendah
			cover(true) // cadangannya ikut berubah: gambarnya langsung ke tingkat yang akhirnya dipakai
			s.media.EaseNetCap(s.sid, top(), fec.extra)
		} else {
			s.media.SetNetCap(s.sid, top(), fec.extra)
		}
		s.send(net())
		tune()
	}
	step := func() {
		if s.media.KeyframeDue() && v.wire.broken() { // encoder yang baru dimulai belum melayaninya: ditanyakan lagi sebentar lagi
			s.askKeyframe()
		}
		flow.sprint(v.pace.wide())
		flow.hungry(fec.part1())
		if flow.tick(idle) {
			was := ctl.cur
			flow.whole(was, fec.part1())
			ctl.cur = flow.limit
			changed(was, flow.why)
		}
	}
	quick := time.NewTicker(flowTick)
	defer quick.Stop()
	for {
		var now time.Time
		select {
		case <-quick.C: // jalur yang ambruk dijawab saat itu juga; yang lain cukup sedetik sekali
			if flow != nil {
				if note := v.pace.learn(v.wire); note != "" {
					log.Printf("sesi %s: %s", s.sid[:6], note)
				}
				if fec.due(v.pace.fate(), v.pace.random()) {
					cover(false)
				}
				step()
			}
			continue
		case now = <-t.C:
		}
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		s.media.JudgePace(now)
		if c := s.media.Settings(); c != set { // diganti dari menu sesi
			ctl, flow = s.repick(ctl, flow, v, set, c, able, now) // batas atas Otomatis juga mengikuti fps dan ukurannya
			set, told = c, false
		}
		if flow != nil { // layarnya berganti ukuran, atau PC-nya tidak sanggup bitrate setinggi itu
			p := s.sessPath(set, able)
			if _, ceil := flowLevels(set.BitrateKbps, p.top(set), p.relay); ceil != flow.ceil || flow.pad != p.pad(set) {
				pick(ctl.cur)
				told = false
			}
		}
		if was := ctl.cur; measuring && set.BitrateKbps == 0 && ctl.goalDown(s.sessPath(set, able).top(set)) {
			climb.from = 0 // langkah yang belum terbukti tidak ditarik ke atas batas yang baru
			changed(was, "sebanyak yang berguna untuk gambarnya")
		}
		if s.media.NetCap(s.sid) != top() { // biasanya sudah sama: Media.Apply menghitung batas yang sama begitu pilihannya datang
			s.media.EaseNetCap(s.sid, top(), fec.extra)
		}
		b, f := s.media.bytes.Load(), s.media.frames.Load()
		sent = int(float64(b-lastBytes) * 8 / 1000 / now.Sub(lastAt).Seconds())
		fps := int(float64(f-lastFrames)/now.Sub(lastAt).Seconds() + 0.5)
		lastBytes, lastFrames, lastAt = b, f, now
		idle = sent < rateIdleKbps
		// mode Mulus: buffer penerima mengikuti paket yang hilang dan RTT
		loss := float64(s.net.loss.Load()) / 256
		smooth := win.observe(now, s.net.seq.Load(), s.net.lost.Load())
		rtt := s.pathRTT()
		covered, hold := fec.on > 0, cover(idle)
		if covered != (fec.on > 0) {
			log.Printf("sesi %s: paket cadangan %v (hilang %.1f%%, gambarnya %d dari %d kbps)", s.sid[:6], fec.on > 0, fec.loss*100, top(), ctl.cur)
		}
		switch {
		case flow != nil: // salinan dan kiriman ulangnya dijatah wire
			loss = smooth
			if idle {
				loss = 0
			}
			v.dup.Store(false)
			mn, mx := dly.observe(now, loss, rtt)
			if !hold || s.path.near() { // dekat, tetapi bukan jaringan yang sama: tanpa buffer, seperti perlakuan LAN
				mn, mx = 0, 0
			}
			v.setDelay(mn, mx)
		case ctl.smooth:
			was := dup.on
			loss = smooth
			if idle {
				// satu paket hilang baru ketahuan saat frame berikutnya datang, yaitu sedetik kemudian: ketikan akan telat
				// selama itu. Datanya sedikit, jadi selalu dikirim dua kali.
				dup.idle(now)
				loss = 0
			} else if dup.observe(now, smooth, rtt, ctl.cur); dup.on != was {
				log.Printf("sesi %s: paket ganda %v (hilang %.1f%%)", s.sid[:6], dup.on, smooth*100)
			}
			v.dup.Store(dup.on || idle)
			if !idle && dup.on && loss < dupFull {
				loss = 0.03 // jalurnya tetap kehilangan paket, hanya tertutup salinan: bitrate jangan naik, buffer jangan mengecil
			}
			v.setDelay(dly.observe(now, loss, rtt))
		case s.path.near():
			v.dup.Store(false)
			v.setDelay(0, 0)
		case hold:
			v.dup.Store(false)
			v.setDelay(0, playoutNetDelay)
		default:
			v.dup.Store(false)
			v.setDelay(0, 0)
		}
		loss, full := s.path.queueLoss(ctl, rtt, sent, loss)
		lower := ctl.canLower(sent, s.path.judge.full)
		l, r := s.path.l, s.path.r
		if repathed, treat := s.judgePath(now, pathLoss(smooth, idle, ctl.smooth && dup.on), lower); repathed {
			ctl, flow = s.repath(ctl, flow, v, set, able, l != s.path.l || r != s.path.r, now)
			if treat {
				win = lossWindow{} // kehilangan dari perlakuan sebelumnya bukan bukti untuk yang baru
				if !ctl.smooth {
					dup, dly = dupCtl{}, delayCtl{}
				}
			}
			climb, told = lanClimb{}, false
			log.Printf("sesi %s: jalur berubah: %s", s.sid[:6], &s.path)
		}
		if flow != nil && v.wire.silent() {
			log.Printf("sesi %s: pengontrol tidak melaporkan nasib paketnya, bitrate memakai pengatur mode Mulus", s.sid[:6])
			able, s.path.reports = false, false
			s.media.NoReports(s.sid)
			ctl = s.newCtl(now)
			pick(0)
			s.media.SetNetCap(s.sid, top(), fec.extra)
			told = false
		}
		if !told && s.ctrl != nil && s.ctrl.ReadyState() == webrtc.DataChannelStateOpen {
			told = true
			s.send(net())
		}
		if told { // untuk statistik: dibandingkan dengan yang sampai, kelihatan macetnya di PC ini atau di jalan
			src := s.media.SrcMsg(s.sid, fps)
			src["loss"], src["dup"] = int(smooth*1000+0.5), v.dupOn()
			s.send(src)
		}
		crowded = full
		tune()
		was, slow := ctl.cur, s.viewSlow.Swap(false)
		if flow != nil {
			if slow && flow.weak() {
				ctl.cur = flow.limit
				changed(was, flow.why)
				continue
			}
			step()
			if was := ctl.cur; fec.pardon(flow) {
				ctl.cur = flow.limit
				changed(was, flow.why)
			}
			s.h.flows.keep(s.path.known(), flow, now)
			s.h.flows.hurt(s.path.known(), fec.loss, now)
			continue
		}
		full = full || s.path.ctlFull(loss, lower)
		jam := 0
		if measuring {
			jam = v.wire.jammed(loss)
		}
		climbing := measuring && set.BitrateKbps == 0
		if !climbing {
			climb = lanClimb{}
		} else {
			in := climbIn{sent: sent, loss: loss, full: full || jam > 0, line: v.wire.width(), top: s.sessPath(set, able).top(set)}
			if why := s.climb(&climb, ctl, now, in, slow); why != "" {
				changed(was, why)
				continue
			}
		}
		ctl.jam = jam
		if kbps, ok := ctl.observe(now, int(s.net.remb.Load()/1000), sent, loss, full); ok {
			if climbing && was > autoLANKbps && kbps < was {
				climb.lowered(now, ctl)
			}
			changed(was, fmt.Sprintf("jaringan: terima %d kbps, hilang %d%%, antrean %v", s.net.remb.Load()/1000, int(loss*100), jam > 0))
		}
	}
}

func (s *Session) setAnswer(sdp, mac string) {
	if s.ke != nil && !sdpMACOK(s.ke, "answer", sdp, mac) {
		// fingerprint DTLS diganti di tengah jalan: ada pihak (hub) yang mencoba menyelipkan diri
		log.Printf("sesi %s: MAC answer tidak cocok", s.sid[:6])
		closeSoon(s, "tampered", true)
		return
	}
	if err := s.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}); err != nil {
		log.Printf("answer ditolak: %s", logText(err.Error())) // pion mengutip baris kandidat pengontrol apa adanya
		closeSoon(s, "answer tidak valid", true)
		return
	}
	s.mu.Lock()
	s.remote = true
	q := s.queued
	s.queued = nil
	s.mu.Unlock()
	s.gate.answered()
	for _, c := range q {
		s.gate.remoteCand(c)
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
	s.mu.Unlock()
	s.gate.remoteCand(c)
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
	h := s.h
	may := s.term == nil && (s.up.once.Load() || s.cred.back != "") // Terminal tidak menyambung ulang sendiri
	end := sessEnd{
		hangUp: func() {
			// lewat jalur langsung juga: pesan hub tidak sampai bila hub sedang putus, dan tanpa kabar ini pengontrol
			// mengira jaringannya putus lalu menyambung ulang sendiri
			if notify && s.ctrl != nil && s.ctrl.ReadyState() == webrtc.DataChannelStateOpen {
				time.AfterFunc(byeFlush, func() { s.pc.Close() })
				s.send(map[string]any{"t": "bye", "reason": reason})
			} else {
				go s.pc.Close()
			}
		},
		release: s.release,
		leave: func() {
			h.ends().closed(s.sid, mayReturn(reason), may, lockAfter, func() int {
				h.mu.Lock()
				if s.file != nil {
					if h.discarding == nil {
						h.discarding = map[*fileRecv]bool{}
					}
					h.discarding[s.file] = true
				}
				if h.sessions[s.sid] == s {
					delete(h.sessions, s.sid)
				}
				left := len(h.sessions)
				h.mu.Unlock()
				awake.close(s.sid)
				return left
			})
			// Layar privasinya ditahan sebentar bila pengontrolnya mungkin menyambung ulang. Sesudah closed: di sana kunci PC-nya diputuskan,
			// dan sejak ini orang di depan PC bisa membuka layarnya dengan menyentuhnya.
			go h.priv.ended(s.sid, reason)
		},
		rest: func() {
			log.Printf("sesi %s ditutup: %s", s.sid[:6], reason)
			if s.term != nil {
				s.term.close()
			}
			s.view.end(func() {
				s.media.RemoveUser()
				s.media.EndSession(s.sid) // jalur dan batas jaringan sesi ini tidak lagi membatasi penonton lain
				s.dropStream()
				if s.audio != nil {
					s.audio.RemoveUser()
				}
			})
			if muted { // sesi putus tanpa mematikan bisu: kembalikan kecuali pengguna memilih membiarkan bisu
				h.mutes.off(restore)
			}
		},
	}
	if notify {
		end.tellHub = func() { s.sig.send(Msg{T: "bye", SID: s.sid, Reason: reason}) }
	}
	if s.file != nil {
		end.discard = func() {
			s.file.abort()
			h.mu.Lock()
			delete(h.discarding, s.file)
			h.mu.Unlock()
		}
	}
	end.run()
	h.reportStatus()
}

// ends = yang dikerjakan sesudah sesi terakhir (sessafter.go).
func (h *Host) ends() *sessAfter {
	h.sessEndOnce.Do(func() { h.sessEnds = newSessAfter(h.sessionCount, h.oneTimePw, h.lockAfter, h.renewPw) })
	return h.sessEnds
}

// oneTimePw = password PC ini bila diganti setiap sesi selesai; host SYSTEM tidak pernah menggantinya.
func (h *Host) oneTimePw() string {
	if systemMode || !h.rotatePw.Load() {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Password
}

// lockAfter mengunci PC sesudah sesi terakhir (sessAfter.lock).
func (h *Host) lockAfter(asked bool) bool {
	if !asked && !h.lockOnDC.Load() {
		return false
	}
	if h.priv.holdLock() {
		log.Printf("PC baru dikunci waktu layar privasinya dibuka atau sesi berikutnya mulai")
		return true
	}
	if err := lockWorkstation(); err != nil {
		log.Printf("PC tidak bisa dikunci setelah sesi terakhir: %v", err)
		return false
	}
	return true
}

// lockFirst (privOwners.open): kunci PC yang masih menunggu dikerjakan, dan layar kuncinya ditunggu sebentar.
func (h *Host) lockFirst() {
	locked := h.ends().lockNow()
	if h.priv.payLock() || !locked {
		return
	}
	waitLockScreen(privLockWait)
}

func waitLockScreen(wait time.Duration) {
	for end := time.Now().Add(wait); !onSecureDesktop() && time.Now().Before(end); {
		time.Sleep(privLockPoll)
	}
}

// lockPC (privOwners.lock) mengunci PC ini dan menunggu sampai layar kuncinya sungguh tampil: Windows menguncinya di belakang.
func lockPC() {
	if err := lockWorkstation(); err != nil {
		log.Printf("PC tidak bisa dikunci sebelum layar privasinya dibuka: %v", err)
		return
	}
	waitLockScreen(2 * time.Second)
}

// renewPw mengganti password sesudah sesi terakhir (sessAfter.renew).
func (h *Host) renewPw(was string) {
	if pw := h.oneTimePw(); pw == "" || was != "" && pw != was { // sudah diganti orang di PC ini selagi pengontrolnya ditunggu
		return
	}
	h.mu.Lock()
	h.cfg.Password = randPassword(8)
	h.saveCfg()
	h.mu.Unlock()
	log.Printf("password diganti karena sesi terakhir selesai")
}

// sayQuit: orang di PC ini menutup FarGrip, jadi semua sesinya diakhiri, dan jendela pengontrolnya langsung tertutup. Prosesnya harus masih
// jalan sampai ini kembali. Tanpa kabar ini pengontrolnya mengira jaringannya putus: ia mencoba menyambung ulang, dan di PC yang layanannya
// terpasang ia masuk lagi lewat host SYSTEM. Proses yang segera jalan lagi (mulai ulang, update) atau diganti yang lain tidak
// memanggilnya: di sana pengontrolnya memang harus menyambung ulang sendiri.
func (h *Host) sayQuit() {
	h.quit.Store(true)
	if n := h.closeSessions(byeQuit, func(*Session) bool { return true }); n > 0 {
		time.Sleep(suspendFlush) // supaya kabarnya sempat keluar lewat jalur langsung
		log.Printf("FarGrip ditutup, %d sesi diakhiri", n)
	}
}

// sayOff: Windows di PC ini dimatikan, jadi semua sesinya diakhiri dan jendela pengontrolnya langsung tertutup.
func (h *Host) sayOff() {
	if n := h.closeSessions(byeOff, func(*Session) bool { return true }); n > 0 {
		time.Sleep(suspendFlush) // supaya kabarnya sempat keluar lewat jalur langsung
		log.Printf("Windows dimatikan, %d sesi diakhiri", n)
	}
}

// windowsEnds dipanggil saat Windows mengakhiri semua program pengguna ini, dengan lParam WM_ENDSESSION. Windows hanya menunggu 5 detik,
// termasuk interruptFiles sesudah ini.
func (h *Host) windowsEnds(why uintptr) {
	const logoff, closeApp = 0x80000000, 1 // pengguna keluar; pemasang program lain meminta FarGrip ditutup
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer guard("Windows berakhir")
		var wg sync.WaitGroup
		wg.Go(func() { monitors.finish(closeWait) }) // Windows bisa menghentikan pemegangnya lebih dulu
		if why&(logoff|closeApp) == 0 && !windowsRestarts() {
			h.sayOff()
		}
		wg.Wait()
	}()
	waitClosed(done, closeWait)
}

// finishEnds dipanggil saat proses ini akan berhenti: yang masih menunggu pengontrol yang putus dikerjakan sekarang, dan password
// barunya dikirim ke layanan dulu, karena host SYSTEM yang mengambil alih memakai password dari sana.
func (h *Host) finishEnds() {
	defer guard("sesudah sesi")
	ended := h.ends().drop(nil) || h.quit.Load()
	h.priv.payLock()                           // jendela layar privasinya ikut hilang bersama proses ini
	if systemMode || !h.flushCfg() && !ended { // yang belum tersimpan dicoba sekali lagi
		return
	}
	if c, err := h.syncConfig(); err == nil {
		if _, err := syncToService(&c); err != nil {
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
		s.h.mutes.on()
	default:
		s.h.mutes.off(true)
	}
}

func (s *Session) send(v any) {
	if s.sendFn != nil {
		s.sendFn(v)
		return
	}
	if s.ctrl == nil || s.ctrl.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	b, _ := json.Marshal(v)
	s.ctrl.SendText(string(b))
}

func (s *Session) sendInfo() {
	mons := listMonitors()
	type mon struct {
		W, H    int32
		Primary bool
	}
	ml := []mon{}
	for _, m := range mons {
		ml = append(ml, mon{m.W, m.H, m.Primary})
	}
	name, _ := os.Hostname()
	info := map[string]any{
		"t": "info", "host": name, "encoder": s.media.Encoder(), "monitors": ml,
		"settings": s.media.Settings(), "audio": s.audio != nil,
		"caps": hostCaps(), "system": systemMode, "viewOnly": s.input.viewOnly.Load(),
		"lockscreen": lockScreenState(), // pengontrol memperingatkan sebelum mengunci PC yang layar kuncinya tak terjangkau
		"version":    version,           // ikut laporan bug dari jendela sesi
		"hid":        s.h.selfID(),      // ID PC ini; hanya dipakai pengontrol versi lama (reverse.go)
		"viewers":    s.h.viewersBut(s), // setelan gambar yang diingat pengontrol tidak mengubah gambar penonton lain
	}
	s.h.priv.tell(info)
	s.send(info)
	if secureNow.Load() {
		s.send(secureMsg(true, agentUsable()))
	}
}

// selfID = ID FarGrip PC ini.
func (h *Host) selfID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.ID
}

// hostCaps = fitur yang dikenal host ini (client menyembunyikan tombol yang tidak ada). laju500 = bitrate sampai 500 Mbps; host
// SYSTEM tetap paling tinggi 100 (agentPicks).
func hostCaps() []string {
	if systemMode {
		return []string{"secure", "early"}
	}
	return []string{"privacy", "privkeep", "privtouch", "hostmute", "lockafter", "secure", "fetch", "clipimg", "dropto", "pastefiles", "fs", "laju500", "mickam", "early"}
}

func (s *Session) onCtrl(data []byte) {
	if isLend(data) {
		s.onLend(data)
		return
	}
	var m struct {
		T       string        `json:"t"`
		S       VideoSettings `json:"settings"`
		Keys    []string      `json:"keys"`
		Action  string        `json:"action"`
		Target  string        `json:"target"`
		On      bool          `json:"on"`
		Restore bool          `json:"restore"`
		Spec    overlaySpec   `json:"spec"`
		Owner   string        `json:"owner"` // privacy: pemiliknya, sama setelah menyambung ulang (privKey)
		Again   bool          `json:"again"` // privacy: dipasang lagi, bukan diminta orangnya sekarang; bye: pengontrol sedang menyambung ulang
		End     bool          `json:"end"`   // privacy: pengontrolnya sedang mengakhiri sesinya, bukan memilih "Tidak ada"
		ID      string        `json:"id"`    // clipimg: potongan gambar clipboard
		I       int           `json:"i"`
		N       int           `json:"n"`
		D       string        `json:"d"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	h := s.h
	switch m.T {
	case "bye": // pengontrol mengakhiri sesi (juga dikirim lewat hub, tapi hub bisa sedang putus)
		if m.Again { // hanya sambungan ini yang ditinggalkannya: ia sedang menyambung ulang
			s.Close(byeAgain, false)
			return
		}
		s.Close("client keluar", false)
	case "settings":
		if s.input.viewOnly.Load() {
			return // penonton "lihat saja" tidak boleh mengubah gambar untuk semua penonton
		}
		s.media.Apply(m.S)
		h.broadcastInfo()
	case "slow": // pengontrol membuang gambar karena tidak sanggup mendekodenya
		s.viewSlow.Store(true)
	case "phone": // pengontrolnya HP: bitrate Otomatis menghemat kuotanya
		s.media.Phone(s.sid)
	case "keyframe":
		s.askKeyframe()
	case "clipsync": // Pusat Kontrol › Sinkronkan clipboard (bawaan menyala)
		s.noClip.Store(!m.On)
	case "combo":
		if len(m.Keys) > 0 && len(m.Keys) <= 4 {
			s.input.Combo(m.Keys)
		}
	case "lockafter": // Keamanan: kunci PC setelah sesi ini berakhir
		if s.term == nil && s.input.viewOnly.Load() {
			return // yang hanya diizinkan melihat tidak boleh mengunci PC ini
		}
		s.mu.Lock()
		s.lockAfter = m.On
		s.mu.Unlock()
	case "privacy": // Keamanan: overlay privasi di PC ini (tidak ikut tertangkap saat remote)
		if systemMode || s.input.viewOnly.Load() {
			s.send(map[string]any{"t": "privacy", "ok": false, "on": false, "err": "Tidak tersedia di sesi ini"})
			return
		}
		if m.End && !m.On {
			s.leavePrivacy(privKey(m.Owner, s.sid))
			return
		}
		s.setPrivacy(m.On, m.Spec, privKey(m.Owner, s.sid), m.Again)
	case "privsetup": // layar virtual, supaya "Matikan layar" juga mematikan monitor yang tidak menuruti perintahnya sendiri (virtscreen.go)
		if !systemMode && !s.input.viewOnly.Load() {
			go s.setupVirt()
		}
	case "hostmute": // Keamanan: bisukan speaker PC ini selama sesi
		if systemMode || s.input.viewOnly.Load() {
			return
		}
		s.setMute(m.On, m.Restore)
	case "power":
		if s.input.viewOnly.Load() {
			return
		}
		if sessionPower[m.Action] {
			log.Printf("aksi daya dari client: %s", m.Action)
			h.power(m.Action)
		}
	case "launch": // Peluncur Cepat: buka aplikasi/file/URL di PC ini
		if systemMode || s.input.viewOnly.Load() {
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
	case "clipimg": // gambar dari clipboard PC pengontrol; pengontrol menekan Ctrl+V setelah "clipimg-ok"
		s.onClipImage(m.ID, m.I, m.N, m.D)
	}
}

var procSetSuspendState = windows.NewLazySystemDLL("powrprof.dll").NewProc("SetSuspendState")

// power menjalankan aksi daya dari pengontrol. Begitu Windows menerima perintah matinya, semua sesi diakhiri, juga milik pengontrol lain.
func (h *Host) power(a string) {
	if doPower(a) && a == "shutdown" {
		go func() { // yang memintanya salah satu sesi itu
			defer guard("PC dimatikan")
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
		lockWorkstation()
	case "sleep":
		if err := sleepPC(); err != nil {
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

// enableShutdownPrivilege menyalakan SeShutdownPrivilege di token proses (syarat SetSuspendState).
func enableShutdownPrivilege() {
	var tok windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok) != nil {
		return
	}
	defer tok.Close()
	var luid windows.LUID
	name, _ := windows.UTF16PtrFromString("SeShutdownPrivilege")
	if windows.LookupPrivilegeValue(nil, name, &luid) != nil {
		return
	}
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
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

// launchTarget membuka program, file, folder atau URL lewat ShellExecute (seperti Win+R).
func launchTarget(t string) {
	file, args := t, ""
	if strings.HasPrefix(t, `"`) {
		if i := strings.Index(t[1:], `"`); i >= 0 {
			file, args = t[1:i+1], strings.TrimSpace(t[i+2:])
		}
	} else if !fileExists(t) {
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
		if err == nil && fileExists(v) {
			out = append(out, v)
		}
	}
	if d, err := os.UserConfigDir(); err == nil {
		p := filepath.Join(d, "Microsoft", "Windows", "Themes", "TranscodedWallpaper")
		if fileExists(p) {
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
		b, err = wallThumb(p, 800, 120_000)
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
	defer guard("wallpaper")
	if systemMode {
		return // host SYSTEM tidak punya wallpaper pengguna
	}
	b := hostWallThumb()
	if len(b) == 0 {
		return
	}
	parts := wallChunks(base64.StdEncoding.EncodeToString(b), 48_000)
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
	h.each(func(s *Session) {
		if !s.gone.Load() {
			list = append(list, s)
		}
	})
	sort.Slice(list, func(i, j int) bool { return list[i].since.Before(list[j].since) })
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		out = append(out, map[string]any{"sid": s.sid, "from": s.from, "view": s.term == nil && s.input.viewOnly.Load(),
			"term": s.term != nil, "since": s.since.UnixMilli()})
	}
	return out
}

func (h *Host) each(f func(*Session)) {
	h.mu.Lock()
	list := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		list = append(list, s)
	}
	h.mu.Unlock()
	for _, s := range list {
		f(s)
	}
}

// closeSessions menutup semua sesi yang dipilih which bersamaan dan menunggunya paling lama closeWait. Hasil = berapa sesi. Yang
// sedang putus dan ditunggu kembali (sessafter.go) tidak ditunggu lagi.
func (h *Host) closeSessions(reason string, which func(*Session) bool) int {
	var list []closer
	h.each(func(s *Session) {
		if which(s) {
			list = append(list, s)
		}
	})
	mine := func(s any) bool { return which(s.(*Session)) }
	h.ends().kick(mine, reason)
	done := closeAll(list, reason)
	h.ends().drop(mine)
	waitClosed(done, closeWait)
	return len(list)
}

func (h *Host) broadcastInfo() { h.eachScreen(func(s *Session) { s.sendInfo() }) }

// screensChanged: monitor PC ini bertambah, berkurang, atau berganti ukuran. Begitu tenang, perekam layar memakai monitor yang ada sekarang, dan
// pengontrolnya mendapat daftar yang baru.
func (h *Host) screensChanged() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.screensSoon != nil {
		h.screensSoon.Stop()
	}
	h.screensSoon = time.AfterFunc(500*time.Millisecond, func() {
		defer guard("monitor berubah")
		forgetMonitors()
		h.mu.Lock()
		m := h.media
		h.mu.Unlock()
		if m != nil {
			m.screensChanged()
		}
		h.broadcastInfo()
	})
}

// viewersBut = banyaknya pengontrol lain yang sedang melihat layar PC ini. Sambungan lama pengontrol yang sama tidak dihitung.
func (h *Host) viewersBut(s *Session) (n int) {
	who := h.ends().whose(s.sid)
	h.eachScreen(func(o *Session) {
		if o != s && o.up.once.Load() && h.ends().whose(o.sid) != who {
			n++
		}
	})
	return n
}

// eachScreen = each, hanya sesi layar: kabar kursor, clipboard, layar aman, dan info monitor tidak berarti (dan tidak
// dikirim) untuk sesi terminal.
func (h *Host) eachScreen(f func(*Session)) {
	h.each(func(s *Session) {
		if s.term == nil {
			f(s)
		}
	})
}

// eachClip = sesi layar yang menyinkronkan clipboard: isi clipboard PC ini hanya dikirim ke sana. Yang hanya diizinkan melihat tidak
// mendapatnya: yang disalin orang di PC ini, mis. password, tidak ada di layarnya (KAM-30).
func (h *Host) eachClip(f func(*Session)) {
	h.eachScreen(func(s *Session) {
		if !s.noClip.Load() && !s.input.viewOnly.Load() {
			f(s)
		}
	})
}

func (h *Host) setClipboard(text string) {
	if len(text) > 4<<20 {
		return
	}
	h.clipMu.Lock()
	defer h.clipMu.Unlock()
	h.clipGen.Add(1)
	if err := clipboard.WriteAll(text); err != nil {
		log.Printf("clipboard: %v", err)
	}
	r, _, _ := procClipSeq.Call()
	h.clipSeq.Store(uint32(r))
}

// setClipboardImage mengisi clipboard PC ini dengan gambar PNG dari pengontrol (tidak dikirim balik ke penonton).
func (h *Host) setClipboardImage(p []byte) error {
	h.clipMu.Lock()
	defer h.clipMu.Unlock()
	h.clipGen.Add(1) // kiriman gambar clipboard lama ke penonton berhenti
	err := writeClipboardImage(p)
	r, _, _ := procClipSeq.Call()
	h.clipSeq.Store(uint32(r))
	return err
}

// setClipboardFiles mengisi clipboard PC ini dengan daftar file dari pengontrol (seperti Ctrl+C di File Explorer).
func (h *Host) setClipboardFiles(paths []string) error {
	h.clipMu.Lock()
	defer h.clipMu.Unlock()
	h.clipGen.Add(1)
	err := writeClipboardFiles(paths)
	r, _, _ := procClipSeq.Call()
	h.clipSeq.Store(uint32(r))
	return err
}

// onClipImage menerima satu potongan gambar clipboard dari pengontrol. Setelah lengkap gambar dimasukkan ke
// clipboard PC ini lalu dijawab "clipimg-ok", baru pengontrol menekan Ctrl+V di sini.
func (s *Session) onClipImage(id string, i, n int, d string) {
	fail := func(msg string) { s.send(map[string]any{"t": "clipimg-err", "id": id, "err": msg}) }
	if systemMode || s.input.viewOnly.Load() {
		if i == 0 {
			fail("Tidak tersedia di sesi ini")
		}
		return
	}
	p, done, err := s.clipIn.add(id, i, n, d)
	if err != nil {
		log.Printf("gambar clipboard dari client: %v", err)
		fail(err.Error())
		return
	}
	if !done {
		return
	}
	if err := s.h.setClipboardImage(p); err != nil {
		log.Printf("gambar clipboard dari client: %v", err)
		fail("Gambar tidak bisa dimasukkan ke clipboard PC itu")
		return
	}
	s.send(map[string]any{"t": "clipimg-ok", "id": id})
}

// sendClipImage mengirim gambar di clipboard PC ini (Win+Shift+S, Print Screen, salin gambar) ke semua penonton,
// supaya bisa langsung ditempel di PC mereka. gen = nomor isi clipboard; kiriman berhenti bila isinya berganti.
func (h *Host) sendClipImage(gen uint64) {
	defer guard("clipimg")
	p, err := readClipboardImage()
	if err != nil {
		if !errors.Is(err, errClipboardNoImage) {
			log.Printf("gambar clipboard: %v", err)
		}
		return
	}
	if h.clipGen.Load() != gen {
		return
	}
	if len(p) > clipImgMax {
		log.Printf("gambar clipboard %d KB terlalu besar untuk dikirim (maks %d MB)", len(p)>>10, clipImgMax>>20)
		h.eachClip(func(s *Session) { s.send(map[string]any{"t": "clipimg-big", "size": len(p)}) })
		return
	}
	msgs := clipChunks(strconv.FormatUint(gen, 10), p)
	h.eachClip(func(s *Session) { go s.sendClipChunks(msgs, gen) })
}

// sendClipChunks mengirim potongan gambar sedikit demi sedikit, supaya pesan lain di kanal ctrl (kursor, info)
// tidak tertahan lama di belakang gambar besar.
func (s *Session) sendClipChunks(msgs []map[string]any, gen uint64) {
	defer guard("clipimg")
	stop := func() bool { return s.gone.Load() || s.noClip.Load() || s.h.clipGen.Load() != gen }
	for _, m := range msgs {
		for s.ctrl.BufferedAmount() > 256<<10 {
			if stop() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if stop() {
			return
		}
		s.send(m)
	}
}

// watchers: pantau bentuk kursor & clipboard host lalu kirim ke client.
func (h *Host) watchers() {
	t := time.NewTicker(30 * time.Millisecond)
	defer t.Stop()
	cur := newCursorWatch()
	tick := 0
	for range t.C {
		tick++
		h.mu.Lock()
		n := len(h.sessions)
		h.mu.Unlock()
		if n == 0 {
			continue
		}
		if shape := cur.poll(time.Now()); shape != nil {
			h.cursorMu.Lock()
			h.cursor = shape
			h.cursorMu.Unlock()
			h.eachScreen(func(s *Session) { s.send(shape) })
		}
		if tick%17 == 0 {
			h.clipMu.Lock()
			r, _, _ := procClipSeq.Call()
			seq := uint32(r)
			old := h.clipSeq.Swap(seq)
			h.clipMu.Unlock()
			if old != 0 && old != seq {
				gen := h.clipGen.Add(1)
				if text, err := clipboard.ReadAll(); err == nil && text != "" {
					if len(text) < 1<<20 {
						msg := map[string]string{"t": "clip", "text": text}
						h.eachClip(func(s *Session) { s.send(msg) })
					}
				} else {
					go h.sendClipImage(gen) // bukan teks: mungkin gambar (dibaca di luar loop ini, kursor tetap lancar)
				}
			}
		}
	}
}

// fileRecv menerima file dari client ke folder file kiriman (bawaan Downloads\FarGrip, bisa diganti di Pengaturan).
type fileRecv struct {
	dc *webrtc.DataChannel
	h  *Host
	in *Input // izin lihat saja dari host juga menolak kirim / ambil file
	mu sync.Mutex

	sending atomic.Bool // sedang mengirim file PC ini ke client (unduh)
	dlStop  atomic.Bool // client membatalkan unduhan
	cur     *incoming   // file yang sedang diterima
	ended   bool        // sesi sudah ditutup: pesan yang masih di jalan diabaikan

	// tujuan file (filedest.go): batch = id kiriman yang tujuannya sudah ditentukan, batchTo "drop" (folder di titik
	// lepas) atau "clip" (folder tempel, lalu clipboard); clipPaths = file tempel yang sudah lengkap
	batch, batchTo, batchDir string
	curClip                  bool
	clipPaths                []string

	replyFn func([]byte) // tes: tangkap jawaban (biasanya dikirim lewat dc)
}

var unduhan lateDir // letak downloadsDir untuk halaman Pengaturan

var downloadsDir = func() string { // var: tes menirukan folder yang tidak menjawab
	p, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	if err != nil {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, "Downloads")
	}
	return filepath.Join(p, appName)
}

// diskFree = sisa ruang disk (byte) di folder dir; -1 bila tidak terbaca.
func diskFree(dir string) int64 {
	var free uint64
	if windows.GetDiskFreeSpaceEx(utf16(dir), &free, nil, nil) != nil {
		return -1
	}
	return int64(free)
}

func (fr *fileRecv) reply(v any) {
	b, _ := json.Marshal(v)
	if fr.replyFn != nil {
		fr.replyFn(b)
		return
	}
	fr.dc.SendText(string(b))
}

// denied = kalimat penolakan untuk permintaan file dari pengontrol (filedest.go); "" bila boleh.
func (fr *fileRecv) denied(t denyText) string {
	return t.why(systemMode, fr.in.viewOnly.Load(), fr.h.noFiles.Load())
}

// sendList menjawab "ls": isi folder p (atau drive & folder umum bila p kosong), per halaman.
func (fr *fileRecv) sendList(id, p string) {
	defer guard("ls")
	if p == "" {
		fr.reply(map[string]any{"t": "ls", "id": id, "path": "", "roots": fsRoots(), "last": true})
		return
	}
	dir, err := absDir(p)
	if err != nil {
		fr.reply(map[string]any{"t": "ls", "id": id, "path": p, "err": err.Error()})
		return
	}
	ents, more, err := listDir(dir)
	if err != nil {
		fr.reply(map[string]any{"t": "ls", "id": id, "path": dir, "err": fsErrText(err)})
		return
	}
	for i := 0; i < len(ents) || i == 0; i += fsPage {
		end := min(len(ents), i+fsPage)
		fr.reply(map[string]any{"t": "ls", "id": id, "path": dir, "parent": fsParent(dir), "entries": ents[i:end],
			"more": more, "last": end == len(ents)})
	}
}

// sendWalk menjawab "walk": isi folder p beserta subfolder (untuk diambil utuh), per halaman.
func (fr *fileRecv) sendWalk(id, p string) {
	defer guard("walk")
	if !filepath.IsAbs(p) {
		fr.reply(map[string]any{"t": "walk", "id": id, "err": "folder tidak valid"})
		return
	}
	files, size, skipped, err := walkFiles(filepath.Clean(p))
	if err != nil {
		fr.reply(map[string]any{"t": "walk", "id": id, "err": fsErrText(err)})
		return
	}
	for i := 0; i < len(files); i += fsPage {
		end := min(len(files), i+fsPage)
		fr.reply(map[string]any{"t": "walk", "id": id, "files": files[i:end], "size": size, "skipped": skipped,
			"last": end == len(files)})
	}
}

func (fr *fileRecv) handle(msg webrtc.DataChannelMessage) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.ended {
		return
	}
	if !msg.IsString {
		if fr.cur == nil {
			return
		}
		if err := fr.cur.write(msg.Data); err != nil {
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
		if why := fr.denied(denyPick); why != "" {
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
		if why := fr.denied(denyOpen); why != "" {
			fr.reply(map[string]any{"t": "ls", "id": m.ID, "path": m.Path, "err": why})
			return
		}
		go fr.sendList(m.ID, m.Path)
	case "walk": // isi folder beserta subfolder, untuk diambil utuh
		if why := fr.denied(denyOpen); why != "" {
			fr.reply(map[string]any{"t": "walk", "id": m.ID, "err": why})
			return
		}
		go fr.sendWalk(m.ID, m.Path)
	case "get": // ambil satu file PC ini ke pengontrol
		fail := func(text string) { fr.reply(map[string]any{"t": "dl-error", "id": m.ID, "text": text}) }
		if why := fr.denied(denyOpen); why != "" {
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
			defer guard("ambil file")
			defer fr.sending.Store(false)
			fr.sendPath(p, filepath.Base(p), false, m.ID, m.Big)
		}()
	case "mkdir": // folder baru (tombol Folder baru, atau folder kosong saat folder dikirim utuh)
		fail := func(text string) { fr.reply(map[string]any{"t": "mkdir", "id": m.ID, "err": text}) }
		if why := fr.denied(denyOpen); why != "" {
			fail(why)
			return
		}
		dir, err := absDir(m.Dir)
		if err != nil {
			fail(err.Error())
			return
		}
		p, err := makeFolder(dir, m.Rel)
		if err != nil {
			fail(fsErrText(err))
			return
		}
		fr.reply(map[string]any{"t": "mkdir", "id": m.ID, "path": p})
	case "begin":
		fr.dropLocked() // kiriman sebelumnya yang belum selesai
		fail := func(text string) { fr.reply(map[string]any{"t": "error", "text": text}) }
		if why := fr.denied(denyRecv); why != "" {
			fail(why)
			return
		}
		if m.Size < 0 {
			fail("ukuran file tidak valid")
			return
		}
		var dir string
		var err error
		rel := safeName(m.Name)
		if m.To == "dir" { // jendela Transfer file: folder yang sedang dibuka di panel PC ini
			dir, err = absDir(m.Dir)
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
		if free := diskFree(dir); free >= 0 && m.Size > free-(512<<20) { // sisakan 512 MB
			fail("ruang disk PC tujuan tidak cukup")
			return
		}
		if fr.cur, err = createUnique(dir, rel, m.Size); err != nil {
			text := fsErrText(err)
			if m.To != "dir" && dir == fr.h.fileDir() { // bukan pilihan pengirimnya, jadi sebutkan di mana menggantinya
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
		if !f.close(true) {
			fr.reply(map[string]any{"t": "error", "text": "ukuran file tidak cocok"})
			return
		}
		log.Printf("file diterima: %s", f.path)
		if fr.curClip {
			fr.clipPaths = append(fr.clipPaths, f.path)
		}
		fr.reply(map[string]any{"t": "saved", "name": filepath.Base(f.path), "path": f.path})
	case "abort":
		fr.dropLocked()
	case "clipfiles": // semua file tempel sudah sampai: masukkan ke clipboard PC ini, pengontrol lalu menekan Ctrl+V
		fail := func(text string) { fr.reply(map[string]any{"t": "clipfiles-err", "batch": m.Batch, "text": text}) }
		if why := fr.denied(denyRecv); why != "" {
			fail(why)
			return
		}
		if m.Batch == "" || m.Batch != fr.batch || fr.batchTo != "clip" || len(fr.clipPaths) == 0 {
			fail("file yang akan ditempel tidak ditemukan")
			return
		}
		if err := fr.h.setClipboardFiles(fr.clipPaths); err != nil {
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
func (fr *fileRecv) destDir(to, batch string, x, y float64) (string, error) {
	if to == "" {
		return fr.h.fileDir(), nil
	}
	if !batchRe.MatchString(batch) {
		return "", errors.New("kiriman tidak valid")
	}
	if batch == fr.batch && to == fr.batchTo {
		return fr.batchDir, nil
	}
	dir := fr.h.fileDir()
	switch to {
	case "clip":
		dir = pasteRoot()
		cleanPasteDirs(dir, batch, pasteKeep)
		fr.clipPaths = nil
	case "drop":
		if px, py, ok := fr.in.screenPoint(x, y); ok {
			if d, err := folderAtPoint(px, py); err != nil {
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
func (fr *fileRecv) sendPicked() {
	defer guard("unduh file")
	defer fr.sending.Store(false)
	p := pickFileForRemote()
	if p == "" {
		fr.reply(map[string]any{"t": "dl-none"})
		return
	}
	fr.sendPath(p, filepath.Base(p), false, "", false)
}

// sendPath mengirim isi berkas p ke client sebagai name. push=true: dikirim atas inisiatif PC ini. id = permintaan
// jendela Transfer file (diulang di setiap jawaban); big = pengontrol menulis langsung ke disk, tanpa batas 2 GB.
func (fr *fileRecv) sendPath(p, name string, push bool, id string, big bool) {
	msg := func(v map[string]any) map[string]any {
		if id != "" {
			v["id"] = id
		}
		return v
	}
	f, err := os.Open(p)
	if err != nil {
		fr.reply(msg(map[string]any{"t": "dl-error", "text": fsErrText(err)}))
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
func (fr *fileRecv) dropLocked() {
	if fr.cur != nil {
		fr.cur.close(false)
		fr.cur = nil
	}
}

// abort dipanggil saat sesi ditutup.
func (fr *fileRecv) abort() {
	fr.dlStop.Store(true)
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fr.ended = true
	fr.dropLocked()
}

// interrupt membuang kiriman yang sedang jalan di sesi yang masih hidup. Pengirimnya diberi tahu, karena ia menunggu jawaban
// sebelum mengirim file berikutnya.
func (fr *fileRecv) interrupt() {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.cur != nil {
		fr.dropLocked()
		fr.reply(map[string]any{"t": "error", "text": "Windows di PC tujuan meminta FarGrip ditutup, jadi kiriman ini dihentikan. Coba kirim lagi"})
	}
}

// quitWait = paling lama file yang belum selesai ditunggu sampai terbuang. Windows yang sedang dimatikan hanya menunggu 5 detik.
const quitWait = 3 * time.Second

// abortFiles dipanggil saat aplikasi keluar, sesudah sayQuit; bila akan dimulai ulang, tanpa menutup sesinya. Semua file yang belum
// selesai dibuang di sini, dan sesudah itu tidak ada yang dibuka lagi.
func (h *Host) abortFiles(wait time.Duration) {
	var wg sync.WaitGroup
	wg.Go(func() { h.lend.stop(wait) })
	h.endFiles((*fileRecv).abort, (*fsLocal).abort, wait)
	wg.Wait()
}

// interruptFiles dipanggil saat Windows meminta aplikasi berhenti. Prosesnya biasanya langsung dihentikan, tapi bisa juga tetap
// jalan, jadi file berikutnya dilayani seperti biasa.
func (h *Host) interruptFiles(wait time.Duration) {
	h.endFiles((*fileRecv).interrupt, (*fsLocal).drop, wait)
}

// endFiles menjalankan recv untuk kanal file setiap sesi dan local untuk unduhan jendela Transfer file, semuanya bersamaan.
// Password baru dan kunci PC yang masih menunggu (finishEnds) dikerjakan juga. Yang belum selesai sesudah wait ditinggal: disk
// jaringan yang macet tidak boleh menahan aplikasi, juga tidak file di disk lain.
func (h *Host) endFiles(recv func(*fileRecv), local func(*fsLocal), wait time.Duration) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Go(h.finishEnds)
		h.mu.Lock()
		for _, s := range h.sessions {
			if s.file != nil { // sesi terminal tidak punya kanal file
				wg.Go(func() { recv(s.file) })
			}
		}
		for fr := range h.discarding { // sesinya sudah ditutup, filenya belum tentu sudah terbuang
			wg.Go(func() { recv(fr) })
		}
		h.mu.Unlock()
		if h.fs != nil {
			wg.Go(func() { local(h.fs) })
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(wait):
	}
}
