package main

import (
	"crypto/rand"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const appName = "FarGrip"

// version diisi saat build: go build -ldflags "-X main.version=1.2.3"
var version = "dev"

func main() {
	log.SetFlags(log.Ltime)
	pickPlace()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "server": // hub signaling saja (VPS)
			runServer(os.Args[2:])
			return
		case "penjaga": // perangkat kecil yang hanya membangunkan PC di rumah (Linux)
			runPenjaga(os.Args[2:])
			return
		case "service": // layanan SYSTEM untuk layar kunci / UAC (Windows)
			runService(os.Args[2:])
			return
		case "agent": // proses agen yang dijalankan layanan
			runAgent(os.Args[2:])
			return
		case "host": // host tanpa jendela
			runHost(os.Args[2:])
			return
		case "release": // alat pembuat rilis: kunci & tanda tangan update
			runRelease(os.Args[2:])
			return
		case "setup": // langkah installer (Windows, Administrator)
			runSetup(os.Args[2:])
			return
		case "suara": // pemutar suara pengontrol yang dijalankan aplikasi (voicepipe.go)
			runVoice(os.Args[2:])
			return
		case "monitor": // pemegang monitor yang dijalankan aplikasi selama "Matikan layar" (monoff.go)
			runMonitors(os.Args[2:])
			return
		case "version", "-version", "--version":
			fmt.Println(appName, version)
			return
		}
	}
	runDefault(os.Args[1:]) // Windows: aplikasi desktop
}

// runServer menjalankan hub signaling saja (untuk VPS), tanpa berbagi layar.
func runServer(args []string) {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	listen := fs.String("listen", ":8780", "alamat listen HTTP/WebSocket")
	turn := fs.String("turn", "", `TURN untuk client, mis. "turn:1.2.3.4:3478|user|pass" (tanpa |user|pass bila memakai -turn-secret)`)
	turnSecret := fs.String("turn-secret", "", "rahasia bersama coturn (static-auth-secret): kredensial TURN sementara per client")
	relayListen := fs.String("relay", ":3478", `relay TURN bawaan (UDP+TCP) untuk PC yang tidak bisa tersambung langsung; "off" = mati`)
	relayIP := fs.String("relay-ip", "", "IP publik VPS yang diumumkan relay (kosong = dari kartu jaringan; wajib bila VPS di balik NAT)")
	relayPorts := fs.String("relay-ports", "50000-50999", "rentang port UDP relay (buka di firewall bersama port -relay)")
	relayTotal := fs.Int("relay-mbps", relayMbps, "lalu lintas paling banyak lewat relay, dalam Mbps, semua sesi bersama")
	data := fs.String("data", "fargrip-accounts.json", "berkas data akun (daftar/masuk)")
	var proxy proxyFlag
	fs.Var(&proxy, "trust-proxy", "percayai X-Forwarded-For dari proxy di mesin/jaringan privat ini (Caddy, nginx, cloudflared); -trust-proxy=cf bila proxy itu hanya bisa dicapai lewat Cloudflare")
	latest := fs.String("latest", "", `versi aplikasi terbaru untuk "Cek update": "1.4.0|https://domain.com/FarGrip.exe|<sha256>|<tanda tangan>" (cetak dengan: release sign)`)
	smtpSpec := fs.String("smtp", "", `SMTP untuk kode lupa password, mis. "smtp.domain.com:465|user|pass|FarGrip <noreply@domain.com>|bantuan@domain.com" (yang terakhir, alamat untuk membalas, boleh tidak ada); lebih baik lewat env BD_SMTP, supaya password-nya tidak tampil di daftar proses`)
	distDir := fs.String("dist", "", "folder rilis untuk update aplikasi: berkasnya diunduh dari /dl/, versi terbaru dari latest.txt (dibaca ulang tanpa restart; diisi build.sh lewat BD_PUBLISH_DIR)")
	admins := fs.String("admin", "", `email akun hub yang boleh membuka halaman /admin (laporan bug / saran, data diagnostik); pisahkan dengan koma`)
	reportsDir := fs.String("reports", "", `folder laporan & data diagnostik dari aplikasi (kosong = fargrip-laporan di samping -data; "off" = tidak menerima)`)
	fs.Parse(args)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["relay"] && listenIsLoopback(*listen) {
		// hub uji di mesin sendiri: relay TURN tidak perlu dan jangan membuka port 3478 di semua kartu jaringan
		*relayListen = "off"
		log.Printf("hub hanya di %s: relay TURN mati (nyalakan dengan -relay :3478)", *listen)
	}
	*data = hubDataFile(*data)
	if abs, err := filepath.Abs(*data); err == nil {
		log.Printf("data akun: %s (ubah dengan -data)", abs)
	}
	if *turnSecret == "" {
		*turnSecret = os.Getenv("BD_TURN_SECRET")
	}
	if *smtpSpec == "" {
		*smtpSpec = os.Getenv("BD_SMTP")
	}
	mailer, err := parseMailer(*smtpSpec)
	if err != nil {
		log.Fatalf("-smtp: %v", err)
	}
	hub := NewHub(parseICE(*turn))
	hub.trustProxy, hub.trustCF = proxy.on, proxy.cf
	hub.turnSecret = *turnSecret
	if *relayListen != "" && *relayListen != "off" {
		r, err := startRelay(relayConfig{Listen: *relayListen, IP: *relayIP, Ports: *relayPorts, Mbps: max(1, *relayTotal), alive: hub.sessionAlive})
		if err != nil {
			log.Printf("relay bawaan tidak jalan: %v. PC yang tidak bisa tersambung langsung akan gagal tersambung.", err)
		} else {
			hub.relay = r
			log.Printf("relay bawaan aktif di %s (UDP+TCP), IP %s, port relay UDP %s, paling banyak %d Mbps. Buka semuanya di firewall VPS.",
				*relayListen, r.ip, *relayPorts, max(1, *relayTotal))
		}
	}
	if *latest == "" {
		*latest = os.Getenv("BD_LATEST")
	}
	if hub.release, err = parseRelease(*latest); err != nil {
		log.Fatalf("-latest: %v", err)
	}
	if *distDir != "" {
		if st, err := os.Stat(*distDir); err != nil || !st.IsDir() {
			log.Fatalf("-dist %s: folder tidak ada", *distDir)
		}
		hub.dist = &distStore{dir: *distDir}
		log.Printf("rilis aplikasi dari %s (unduhan /dl/, versi dari latest.txt)", *distDir)
		if hub.release != nil {
			log.Printf("-latest diisi, jadi latest.txt di %s tidak dipakai", *distDir)
		}
	}
	keys, err := openHostKeys(oldFile(filepath.Dir(*data), "fargrip-hosts.json", "bebasdesk-hosts.json")) // nama lama
	if err != nil {
		log.Fatalf("data kepemilikan ID tidak bisa dibuka: %v", err)
	}
	hub.keys = keys
	if err := hub.EnableAccounts(*data, mailer); err != nil {
		log.Fatalf("data akun tidak bisa dibuka (%s): %v", *data, err)
	}
	log.Printf("akun aktif, data di %s (email lupa password: %v)", *data, mailer != nil)
	if *admins == "" {
		*admins = os.Getenv("BD_ADMIN")
	}
	if *reportsDir != "off" {
		if *reportsDir == "" {
			*reportsDir = oldFile(filepath.Dir(*data), "fargrip-laporan", "bebasdesk-laporan") // nama lama
		}
		if err := hub.EnableReports(*reportsDir, strings.Split(*admins, ",")); err != nil {
			log.Fatalf("folder laporan tidak bisa dibuka (%s): %v", *reportsDir, err)
		}
		if *admins == "" {
			log.Printf("laporan & data diagnostik disimpan di %s; halaman /admin belum bisa dibuka (isi -admin dengan email akunmu)", *reportsDir)
		} else {
			log.Printf("laporan & data diagnostik disimpan di %s; halaman /admin untuk %s", *reportsDir, *admins)
			for email := range hub.reports.admins {
				if !hub.accts.has(email) {
					log.Printf("akun pengelola %s belum ada: pilih \"Lupa password?\" di aplikasi, lalu pakai kode yang ditulis di log ini", email)
				}
			}
		}
	}
	log.Printf("%s %s hub berjalan di %s", appName, version, *listen)
	srv := &http.Server{Addr: *listen, Handler: hub.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		keys.flush()
		os.Exit(0)
	}()
	log.Fatal(srv.ListenAndServe())
}

// Config disimpan di %APPDATA%\FarGrip\config.json (membaca dan menulisnya: configfile.go).
type Config struct {
	ID       string `json:"id"`
	Password string `json:"password"`
	Key      string `json:"key"`
	Hub      string `json:"hub,omitempty"` // hub publik (opsional)
	// akun FarGrip di hub (diisi saat masuk)
	AcctEmail string `json:"accountEmail,omitempty"`
	AcctToken string `json:"accountToken,omitempty"`
	AcctKey   string `json:"accountKey,omitempty"` // kunci perangkat akun (hex); lihat acctkey.go
	WakeKeys  string `json:"wakeKeys,omitempty"`   // kunci bangun, acak, dipisah spasi; yang pertama dipakai menandatangani (wolkey.go)
	Turn      string `json:"turn,omitempty"`       // TURN (opsional)
	// diatur dari halaman Pengaturan aplikasi
	LockOnDC  bool   `json:"lockOnDisconnect,omitempty"` // kunci PC saat sesi terakhir putus
	KeepAwake bool   `json:"keepAwake,omitempty"`        // cegah PC tidur selama FarGrip jalan
	PrivInput bool   `json:"privacyInput,omitempty"`     // mode privasi tidak memblokir keyboard & mouse PC ini
	CloseQuit bool   `json:"closeQuit,omitempty"`        // tombol × = keluar, bukan sembunyi ke tray
	NoRemote  bool   `json:"noRemote,omitempty"`         // tolak semua koneksi remote yang masuk
	NoAcct    bool   `json:"noAccountAccess,omitempty"`  // tolak sambungan tanpa password dari akun yang sama
	NoFiles   bool   `json:"noFiles,omitempty"`          // tolak file kiriman PC yang meremote
	RotatePw  bool   `json:"rotatePassword,omitempty"`   // password baru setiap sesi terakhir selesai
	FileDir   string `json:"fileDir,omitempty"`          // folder file kiriman; kosong = Downloads\FarGrip
	// Verify = cara memverifikasi sambungan masuk: "" = ID + password, "pw+ask" = password lalu minta izin
	// di PC ini, "ask" = cukup disetujui di PC ini (tanpa password), "acct" = hanya perangkat yang masuk ke akun
	// yang sama (ID + password dan minta izin ditolak; lihat connauth.go)
	Verify string `json:"verify,omitempty"`
	// Proxy untuk hub / akun / unduhan: "", http://host:port atau socks5://host:port (berlaku setelah mulai ulang)
	Proxy      string `json:"proxy,omitempty"`
	WakeLAN    bool   `json:"wakeOnLan,omitempty"`  // umumkan MAC ke hub akun supaya PC ini bisa dinyalakan dari jauh
	NoWolRelay bool   `json:"noWolRelay,omitempty"` // jangan bantu menyalakan PC akun lain di jaringan ini (wol.go)
	AutoUpdate bool   `json:"autoUpdate,omitempty"` // pasang update sendiri saat PC tidak dipakai
	DropZone   bool   `json:"dropZone,omitempty"`   // area lepas file di jendela FarGrip saat diremote
	ClipInvite bool   `json:"clipInvite,omitempty"` // kenali "ID: ... Password: ..." yang disalin
	// Diag = izin mengirim data diagnostik otomatis ke hub (crash, sambungan gagal, kualitas sesi; diag.go):
	// "" = belum ditanya (dasbor bertanya sekali), "on", "off". DiagID = ID instalasi acak, bukan ID FarGrip.
	Diag   string `json:"diag,omitempty"`
	DiagID string `json:"diagId,omitempty"`

	// layar tetap dijaga menyala walau sesinya ditinggal, jadi PC ini bisa tidak mengunci diri selama sesi (awake.go)
	HoldScreen bool `json:"holdScreen,omitempty"`

	AcctLeft []acctLeft `json:"accountLeft,omitempty"` // pesan keluar akun yang belum sampai ke hub (acctleft.go)
	// StayHub: akun PC ini dicabut dari tempat lain, jadi PC ini tetap di hub bawaan tanpa akun (activeHub di acctrevoke.go).
	// Berlaku untuk aplikasi, "FarGrip.exe host", dan host SYSTEM (disalin ke host.json). Berakhir saat akunnya masuk atau
	// keluar di PC ini, "Lepas dari hub" dipilih, atau alamat hub di Pengaturan diubah. Namanya di berkas dari build uji yang
	// memakainya untuk host tanpa jendela saja; artinya sama, jadi berkas dari build itu tetap berlaku.
	StayHub bool `json:"headlessStaysOnHub,omitempty"`
	// AcctGone = sebab akunnya berakhir menurut hub (acctExpired, acctEnded; "" = tidak diketahui), selama StayHub; untuk dasbor
	AcctGone string `json:"accountGone,omitempty"`
	// AcctHub = hub yang memberi akun ini (builtinHub = hub bawaan), dicatat saat alamat hub di Pengaturan diubah selagi masuk
	// akun (setHub di acctrevoke.go); "" = belum pernah diubah sejak masuk.
	AcctHub string `json:"accountHub,omitempty"`
	// NewIDAt = kapan (detik Unix) PC ini mendapat ID baru karena config.json rusak dan cadangannya tidak ada (loadConfig).
	NewIDAt int64 `json:"newIdAt,omitempty"`
}

// verifyModes = nilai Config.Verify yang dikenal.
var verifyModes = map[string]bool{"": true, "pw+ask": true, "ask": true, "acct": true}

// configPathOverride disetel host SYSTEM (akses tanpa pengawasan) supaya configDisk.save tidak menulis apa pun; pengaturannya sendiri dibaca
// waitHostJSON.
var configPathOverride string

// onConfigSaved dipanggil setelah config disimpan (aplikasi: sinkron ke layanan SYSTEM).
var onConfigSaved func(*Config)

func configPath() string {
	if configPathOverride != "" {
		return configPathOverride
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, roamDir, "config.json")
}

func randDigits(n int) string {
	b := make([]byte, n)
	for i := range b {
		lo := int64(0)
		if i == 0 {
			lo = 1
		}
		v, _ := rand.Int(rand.Reader, big.NewInt(10-lo))
		b[i] = byte('0' + lo + v.Int64())
	}
	return string(b)
}

func randPassword(n int) string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	for i := range b {
		v, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b[i] = alphabet[v.Int64()]
	}
	return string(b)
}

func formatID(id string) string {
	out := ""
	for i, r := range id {
		if i > 0 && i%3 == 0 {
			out += " "
		}
		out += string(r)
	}
	return out
}

// listenIsLoopback: true bila alamat -listen hanya di mesin ini (127.0.0.1, ::1, localhost).
func listenIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
