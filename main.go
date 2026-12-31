package main

import (
	"cmp"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"fargrip/internal/app"
	"fargrip/internal/common"
	"fargrip/internal/helper"
	"fargrip/internal/host"
	hubpkg "fargrip/internal/hub"
	"fargrip/internal/lend"
	"fargrip/internal/migrate"
	"fargrip/internal/privacy"
	"fargrip/internal/relay"
	"fargrip/internal/release"
	"fargrip/internal/service"
)

func main() {
	log.SetFlags(log.Ltime)
	migrate.PickPlace()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "server": // hub signaling saja (VPS)
			runServer(os.Args[2:])
			return
		case "penjaga": // perangkat kecil yang hanya membangunkan PC di rumah (Linux)
			helper.RunPenjaga(os.Args[2:])
			return
		case "service": // layanan SYSTEM untuk layar kunci / UAC (Windows)
			service.RunService(os.Args[2:])
			return
		case "agent": // proses agen yang dijalankan layanan
			service.RunAgent(os.Args[2:])
			return
		case "host": // host tanpa jendela
			host.RunHost(os.Args[2:])
			return
		case "release": // alat pembuat rilis: kunci & tanda tangan update
			release.RunRelease(os.Args[2:])
			return
		case "setup": // langkah installer (Windows, Administrator)
			service.RunSetup(os.Args[2:])
			return
		case "suara": // pemutar suara pengontrol yang dijalankan aplikasi (voicepipe.go)
			lend.RunVoice(os.Args[2:])
			return
		case "monitor": // pemegang monitor yang dijalankan aplikasi selama "Matikan layar" (monoff.go)
			privacy.RunMonitors(os.Args[2:])
			return
		case "version", "-version", "--version":
			fmt.Println(common.AppName, common.Version)
			return
		}
	}
	app.RunDefault(os.Args[1:]) // Windows: aplikasi desktop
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
	relayTotal := fs.Int("relay-mbps", relay.RelayMbps, "lalu lintas paling banyak lewat relay, dalam Mbps, semua sesi bersama")
	data := fs.String("data", "fargrip-accounts.json", "berkas data akun (daftar/masuk)")
	var proxy hubpkg.ProxyFlag
	fs.Var(&proxy, "trust-proxy", "percayai X-Forwarded-For dari proxy di mesin/jaringan privat ini (Caddy, nginx, cloudflared); -trust-proxy=cf bila proxy itu hanya bisa dicapai lewat Cloudflare")
	latest := fs.String("latest", "", `versi aplikasi terbaru untuk "Cek update": "1.4.0|https://domain.com/FarGrip.exe|<sha256>|<tanda tangan>" (cetak dengan: release sign)`)
	smtpSpec := fs.String("smtp", "", `SMTP untuk kode lupa password, mis. "smtp.domain.com:465|user|pass|FarGrip <noreply@domain.com>|bantuan@domain.com" (yang terakhir, alamat untuk membalas, boleh tidak ada); lebih baik lewat env BD_SMTP, supaya password-nya tidak tampil di daftar proses`)
	distDir := fs.String("dist", "", "folder rilis untuk update aplikasi: berkasnya diunduh dari /dl/, versi terbaru dari latest.txt (dibaca ulang tanpa restart; diisi build.sh lewat BD_PUBLISH_DIR)")
	admins := fs.String("admin", "", `email akun hub yang boleh membuka halaman /admin (laporan bug / saran, data diagnostik); pisahkan dengan koma`)
	site := fs.String("site", "", `alamat umum hub ini, mis. "https://desk.domainmu.com", untuk mesin pencari dan untuk masuk dengan Google (env BD_GOOGLE_ID dan BD_GOOGLE_SECRET); alamat baliknya yang didaftarkan di Google: alamat itu + "/api/account/google/callback". Alamat lain hub ini yang masih dipakai aplikasi, mis. yang lama, ditulis di belakangnya, dipisah koma`)
	reportsDir := fs.String("reports", "", `folder laporan & data diagnostik dari aplikasi (kosong = fargrip-laporan di samping -data; "off" = tidak menerima)`)
	fs.Parse(args)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["relay"] && hubpkg.ListenIsLoopback(*listen) {
		// hub uji di mesin sendiri: relay TURN tidak perlu dan jangan membuka port 3478 di semua kartu jaringan
		*relayListen = "off"
		log.Printf("hub hanya di %s: relay TURN mati (nyalakan dengan -relay :3478)", *listen)
	}
	*data = migrate.HubDataFile(*data)
	if abs, err := filepath.Abs(*data); err == nil {
		log.Printf("data akun: %s (ubah dengan -data)", abs)
	}
	if *turnSecret == "" {
		*turnSecret = os.Getenv("BD_TURN_SECRET")
	}
	if *smtpSpec == "" {
		*smtpSpec = os.Getenv("BD_SMTP")
	}
	mailer, err := hubpkg.ParseMailer(*smtpSpec)
	if err != nil {
		log.Fatalf("-smtp: %v", err)
	}
	hub := hubpkg.NewHub(hubpkg.ParseICE(*turn))
	hub.TrustProxy, hub.TrustCF = proxy.On, proxy.Cf
	hub.TurnSecret = *turnSecret
	if *relayListen != "" && *relayListen != "off" {
		r, err := relay.StartRelay(relay.RelayConfig{Listen: *relayListen, IP: *relayIP, Ports: *relayPorts, Mbps: max(1, *relayTotal), Alive: hub.SessionAlive})
		if err != nil {
			log.Printf("relay bawaan tidak jalan: %v. PC yang tidak bisa tersambung langsung akan gagal tersambung.", err)
		} else {
			hub.Relay = r
			log.Printf("relay bawaan aktif di %s (UDP+TCP), IP %s, port relay UDP %s, paling banyak %d Mbps. Buka semuanya di firewall VPS.",
				*relayListen, r.Ip, *relayPorts, max(1, *relayTotal))
		}
	}
	if *latest == "" {
		*latest = os.Getenv("BD_LATEST")
	}
	if hub.Release, err = release.ParseRelease(*latest); err != nil {
		log.Fatalf("-latest: %v", err)
	}
	if *distDir != "" {
		if st, err := os.Stat(*distDir); err != nil || !st.IsDir() {
			log.Fatalf("-dist %s: folder tidak ada", *distDir)
		}
		hub.Dist = &hubpkg.DistStore{Dir: *distDir}
		log.Printf("rilis aplikasi dari %s (unduhan /dl/, versi dari latest.txt)", *distDir)
		if hub.Release != nil {
			log.Printf("-latest diisi, jadi latest.txt di %s tidak dipakai", *distDir)
		}
	}
	keys, err := hubpkg.OpenHostKeys(common.OldFile(filepath.Dir(*data), "fargrip-hosts.json", "bebasdesk-hosts.json")) // nama lama
	if err != nil {
		log.Fatalf("data kepemilikan ID tidak bisa dibuka: %v", err)
	}
	hub.Keys = keys
	sites := cmp.Or(*site, os.Getenv("BD_SITE"), common.DefaultHub)
	hub.Site = hubpkg.SiteName(sites)
	if err := hub.EnableAccounts(*data, mailer); err != nil {
		log.Fatalf("data akun tidak bisa dibuka (%s): %v", *data, err)
	}
	log.Printf("akun aktif, data di %s (email lupa password: %v)", *data, mailer != nil)
	if id, secret := os.Getenv("BD_GOOGLE_ID"), os.Getenv("BD_GOOGLE_SECRET"); id != "" || secret != "" {
		// setelan yang salah tidak menghentikan hub: tombol Google-nya tidak tampil, dan yang lain tetap jalan
		if err := hub.EnableGoogle(id, secret, sites); err != nil {
			log.Printf("masuk dengan Google mati: %v", err)
		} else {
			log.Printf("masuk dengan Google aktif; alamat balik yang harus terdaftar di Google: %s%s", hub.Google.Site, hubpkg.GoogleBack)
		}
	}
	if *admins == "" {
		*admins = os.Getenv("BD_ADMIN")
	}
	if *reportsDir != "off" {
		if *reportsDir == "" {
			*reportsDir = common.OldFile(filepath.Dir(*data), "fargrip-laporan", "bebasdesk-laporan") // nama lama
		}
		if err := hub.EnableReports(*reportsDir, strings.Split(*admins, ",")); err != nil {
			log.Fatalf("folder laporan tidak bisa dibuka (%s): %v", *reportsDir, err)
		}
		if *admins == "" {
			log.Printf("laporan & data diagnostik disimpan di %s; halaman /admin belum bisa dibuka (isi -admin dengan email akunmu)", *reportsDir)
		} else {
			log.Printf("laporan & data diagnostik disimpan di %s; halaman /admin untuk %s", *reportsDir, *admins)
			for email := range hub.Reports.Admins {
				if !hub.Accts.Has(email) {
					log.Printf("akun pengelola %s belum ada: pilih \"Lupa password?\" di aplikasi, lalu pakai kode yang ditulis di log ini", email)
				}
			}
		}
	}
	log.Printf("%s %s hub berjalan di %s", common.AppName, common.Version, *listen)
	srv := &http.Server{Addr: *listen, Handler: hub.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		keys.Flush()
		os.Exit(0)
	}()
	log.Fatal(srv.ListenAndServe())
}
