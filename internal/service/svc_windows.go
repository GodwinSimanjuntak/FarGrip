package service

// Layanan SYSTEM "FarGripHelper": supaya layar kunci, UAC, dan layar login bisa dilihat dan dikendalikan.
//
//	FarGrip.exe service install    (Administrator) salin exe + ffmpeg ke Program Files, catat pemilik akses tanpa
//	                                 pengawasan (owner.go; -owner DOMAIN\nama menentukannya), buat & jalankan layanan
//	FarGrip.exe service uninstall  (Administrator)
//	FarGrip.exe service run        (dijalankan Windows sebagai layanan)
//
// Layanan menjaga satu proses "agen" (FarGrip.exe agent) tetap hidup sebagai SYSTEM di sesi layar aktif.
// Layanan dan agen HARUS berjalan dari Program Files (hanya Administrator yang bisa menulis di sana); kalau tidak,
// pengguna biasa bisa mengganti exe-nya dan ikut menjalankan kode sebagai SYSTEM.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/diag"
	"fargrip/internal/install"
	"fargrip/internal/lend"
	"fargrip/internal/media"
	"fargrip/internal/migrate"
	"fargrip/internal/privacy"
	"fargrip/internal/update"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

// Var karena tes menggantinya: di mesin tes layanan ini tidak terpasang, sesi layarnya tidak berganti, dan hanya SYSTEM
// yang bisa menjalankan agen.
var (
	StartInSession = runInSession
	SysHostPause   = 2 * time.Second // jeda sesudah menjalankan host SYSTEM; berlipat selama ia terus berhenti
)

const hostGlance = 150 * time.Millisecond // jarak antara dua kali melihat apakah aplikasinya sudah dibuka

var (
	svcLogFile *os.File
	svcLogErr  error // kenapa log tidak bisa dibuka, selama belum dilaporkan
)

// svcLog = openSvcLog; bila gagal, sebabnya dilaporkan dan proses ini jalan tanpa log.
func svcLog(name string) {
	svcLogErr = openSvcLog(name)
	reportSvcLog()
}

// SvcStart (layanan, agen, host SYSTEM) menyiapkan log dan berkas crash proses ini sebelum ia melayani apa pun, dengan satu batas
// waktu untuk semuanya. collected ditutup sesudah crash lama dikumpulkan.
func SvcStart(role string) (collected <-chan struct{}) {
	defer config.Prepare()()
	svcLog(role + ".log")
	return diag.SetupCrashOutput(config.SvcData, role)
}

// reportSvcLog menampilkan kenapa log tidak bisa dibuka dan menulisnya ke Event Log, sekali saja.
func reportSvcLog() {
	if svcLogErr == nil {
		return
	}
	msg := config.SvcLogMsg(svcLogErr)
	svcLogErr = nil
	fmt.Println(msg)
	if e, err := eventlog.Open(config.SvcName); err == nil {
		e.Warning(1, msg)
		e.Close()
	}
}

// openSvcLog mengarahkan log proses ini ke berkas name di folder data layanan, sesudah memastikan foldernya aman (svcdir.go).
// Proses tanpa hak Administrator memakai folder data penggunanya: yang ia buat di folder layanan akan jadi milik pengguna itu.
func openSvcLog(name string) error {
	defer config.Prepare()()
	if svcLogFile != nil { // folder yang berisi berkas terbuka tidak bisa disingkirkan
		log.SetOutput(os.Stderr)
		svcLogFile.Close()
		svcLogFile = nil
	}
	config.SvcData.Close()
	config.SvcData = nil
	var note string
	if winapi.IsElevated() {
		var err error
		if config.SvcData, note, err = config.OpenSvcDir(name, config.SasHKLM); err != nil {
			return err
		}
	} else {
		config.SvcData = config.OpenUserDir()
	}
	h, err := config.SvcData.OpenLog(name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	svcLogFile = os.NewFile(uintptr(h), name)
	log.SetOutput(svcLogFile)
	log.SetFlags(log.Ldate | log.Ltime)
	if note != "" {
		log.Print(note)
	}
	return nil
}

func RunService(args []string) {
	if len(args) == 0 {
		fmt.Println("pakai: FarGrip.exe service install | uninstall | run")
		return
	}
	switch args[0] {
	case "install":
		switch err := installService(args[1:]); { // installer dan skrip membaca kode keluar
		case errors.Is(err, errUsage):
			os.Exit(2)
		case err != nil:
			os.Exit(1)
		}
	case "uninstall":
		svcLog("service.log")
		serviceFlags(args[1:])
		err := svcUninstall()
		writeInstallResult(err)
		if err != nil {
			os.Exit(1)
		}
	case "restart": // dijalankan agen setelah memasang update: layanan & agen dimulai lagi dengan exe baru
		svcLog("service.log")
		// sampai proses ini berakhir: agen yang memasang exe ini dan menjaganya ikut berhenti bersama layanan yang lama
		install.KeepExe(config.InstalledExe())
		time.Sleep(time.Second) // beri waktu agen membalas aplikasi
		if err := svcRestart(); err != nil {
			log.Printf("mulai ulang layanan: %v", err)
			os.Exit(1)
		}
		log.Printf("layanan dimulai ulang (versi %s)", common.Version)
	case "run":
		SvcStart("service")
		go update.RemoveOldExes(config.InstallDir()) // exe lama dari update sebelumnya (sudah tidak dipakai)
		go install.ServiceFirewall()
		log.Printf("==== layanan mulai (%s, versi %s)", os.Args[0], common.Version)
		if err := svc.Run(config.SvcName, &svcHandler{}); err != nil {
			log.Printf("svc.Run: %v", err)
		}
	}
}

// errUsage: argumen perintahnya salah tulis. Perintahnya lalu tidak dijalankan sama sekali: "-owner" yang salah tidak boleh berarti
// pemiliknya dipilihkan, atau orang lain.
var errUsage = errors.New("argumennya salah")

// serviceFlags membaca argumen "service install" dan "service uninstall"; ffmpeg = lihat svcInstall.
func serviceFlags(args []string) (ffmpeg string, err error) {
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	fs.StringVar(&ffmpeg, "ffmpeg", "", "path ffmpeg.exe yang dipakai aplikasi (tidak disalin; lihat svcInstall)")
	fs.StringVar(&config.InstTok, "token", "", "penanda permintaan dari aplikasi: hasil & progres ditulis dengan penanda ini")
	fs.Func("owner", `pemilik akses tanpa pengawasan: SID atau DOMAIN\nama; mengganti yang sudah tercatat (hanya install)`, func(s string) error {
		if config.InstOwner = s; s == "" { // mis. variabel skrip yang tidak terisi
			return errors.New("nama akunnya kosong")
		}
		return nil
	})
	if err = fs.Parse(args); err == nil && fs.NArg() > 0 {
		err = fmt.Errorf("%q tidak dikenal; nama yang memuat spasi ditulis di antara tanda kutip", fs.Arg(0))
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", errUsage, err)
	}
	return ffmpeg, err
}

// installProgress memberi kabar tahap pemasangan: ke installer (stdout, tampil di jendela installer) dan ke
// aplikasi (berkas, dibaca halaman Pengaturan selagi menunggu).
func installProgress(msg string) {
	fmt.Println(msg)
	config.SvcData.Overwrite("install-progress.txt", config.InstTok+"\n"+msg)
}

// writeInstallResult menulis hasil ke berkas supaya aplikasi (yang meminta UAC) bisa membacanya.
func writeInstallResult(err error) {
	msg := "ok"
	if err != nil {
		msg = "gagal: " + err.Error()
		log.Printf("%s", msg)
		fmt.Println("Gagal:", err)
	} else {
		fmt.Println("Selesai.")
	}
	config.SvcData.Overwrite("install-result.txt", config.InstTok+"\n"+msg)
	config.SvcData.Remove("install-progress.txt")
}

// CopyFile memasang salinan exe src sebagai dst (InstallExe). dst yang lama tetap ada bila gagal.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return update.InstallExe(dst, func(out *os.File) error {
		_, err := io.Copy(out, in)
		return err
	})
}

// installService = "service install" dengan argumen args: svcInstall beserta log dan kabarnya. Folder log yang masih ditahan
// layanan lama dicoba lagi sesudah layanan itu berhenti (setupService); bila pemasangan gagal sebelum sampai ke situ, sebabnya
// dilaporkan di sini. Argumen dibaca sesudah log terbuka: exe rilis program GUI, jadi stdout-nya tidak tampil di Command Prompt.
func installService(args []string) error {
	svcLogErr = openSvcLog("service.log")
	ffPath, err := serviceFlags(args)
	if err == nil {
		err = svcInstall(ffPath)
	}
	reportSvcLog()
	writeInstallResult(err)
	return err
}

func svcInstall(ffPath string) error {
	if !winapi.IsElevated() {
		return errors.New("perlu hak Administrator")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	_ = ffPath // ffmpeg pengguna TIDAK disalin: folder itu bisa ditulis program lain milik pengguna, padahal
	// salinannya nanti dijalankan sebagai SYSTEM. ffmpeg untuk layanan dibongkar dari exe ini sendiri (exe portable;
	// sama tepercayanya dengan exe yang disalin ke Program Files) atau diunduh sendiri oleh proses Administrator ini.
	owner := config.InstOwner
	if owner != "" { // diperiksa selagi layanan lama masih jalan: salah ketik tidak boleh mematikannya
		if owner, err = config.LookupOwner(owner); err != nil {
			return err
		}
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	var old install.SvcUnit
	s, err := m.OpenService(config.SvcName)
	if err == nil {
		old = install.ScmUnit{S: s}
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	from := migrate.OldInstall() // pemasangan dengan nama lama (pindah.go)
	err = install.InstallOver(old, func() (install.SvcUnit, error) {
		err = migrate.InstallFrom(from, func() error {
			s, err = setupService(m, s, self)
			return err
		}, func() bool { return migrate.ServiceExists(config.SvcName) }, migrate.StartOldService)
		return install.ScmUnit{S: s}, err
	}, func() error {
		err := config.RecordOwner(owner)
		migrate.DropOldInstall(from) // sebelum layanan yang baru jalan: ID-nya sama
		return err
	}, time.Sleep)
	if err == nil {
		log.Printf("layanan terpasang di %s", config.InstallDir())
	}
	return err
}

// setupService menyalin exe self dan ffmpeg ke Program Files, lalu mendaftarkan layanannya; s = layanan lama, nil bila belum
// terpasang. Dipanggil sesudah layanan itu berhenti: exe yang masih jalan tidak bisa diganti.
func setupService(m *mgr.Mgr, s *mgr.Service, self string) (*mgr.Service, error) {
	svcLog("service.log") // layanan lama sudah melepas foldernya, jadi yang tadi tertahan sekarang bisa diperbaiki
	dir := config.InstallDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return s, err
	}
	dstExe := config.InstalledExe()
	// dari installer / aplikasi terpasang, exe ini sudah di Program Files: tidak perlu (dan tidak bisa) disalin
	// ke dirinya sendiri
	if !winapi.SamePath(self, dstExe) {
		installProgress("Menyalin FarGrip ke Program Files…")
		if err := CopyFile(self, dstExe); err != nil {
			return s, fmt.Errorf("salin exe: %w", err)
		}
	}
	install.InstallFirewall()
	if !common.FileExists(filepath.Join(dir, "ffmpeg.exe")) && media.HasEmbeddedFFmpeg() {
		installProgress("Memasang komponen video (ffmpeg)…")
		if _, err := media.ExtractFFmpeg(media.FfmpegEmbedded, media.FfmpegEmbeddedSHA, dir); err != nil {
			log.Printf("ffmpeg bawaan exe untuk layanan: %v (unduh saja)", err)
		}
	}
	if !common.FileExists(filepath.Join(dir, "ffmpeg.exe")) {
		log.Printf("mengunduh ffmpeg untuk layanan ke %s", dir)
		last := -1
		installProgress("Mengunduh komponen video (ffmpeg, ±100 MB)… 0%")
		if err := media.DownloadFFmpeg(dir, func(p int) {
			if p/5 != last {
				last = p / 5
				installProgress(fmt.Sprintf("Mengunduh komponen video (ffmpeg, ±100 MB)… %d%%", p))
			}
		}); err != nil {
			return s, fmt.Errorf("unduh ffmpeg untuk layanan: %w", err)
		}
	}
	installProgress("Menjalankan layanan…")
	cfg := mgr.Config{DisplayName: config.SvcDisp, StartType: mgr.StartAutomatic,
		Description: "Membantu FarGrip menampilkan dan mengendalikan layar kunci, UAC, dan layar login."}
	if s == nil {
		var err error
		if s, err = m.CreateService(config.SvcName, dstExe, cfg, "service", "run"); err != nil {
			return nil, fmt.Errorf("buat layanan: %w", err)
		}
	} else {
		c, _ := s.Config()
		c.BinaryPathName = `"` + dstExe + `" service run`
		c.DisplayName, c.StartType, c.Description = cfg.DisplayName, cfg.StartType, cfg.Description
		if err := s.UpdateConfig(c); err != nil {
			return s, fmt.Errorf("ubah layanan: %w", err)
		}
	}
	s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}, {Type: mgr.ServiceRestart, Delay: 10 * time.Second}}, 86400)
	return s, nil
}

// svcRestart menghentikan lalu menjalankan lagi layanan (dipakai setelah update: exe barunya yang jalan).
func svcRestart() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(config.SvcName)
	if err != nil {
		return err
	}
	defer s.Close()
	return install.RestartService(install.ScmUnit{S: s}, time.Sleep)
}

// RunSetup: langkah installer (dijalankan installer sebagai Administrator; keluarannya tampil di jendela installer).
//
//	FarGrip.exe setup firewall aturan firewall untuk exe di Program Files (firewall.go); hasilnya kode keluar
//	FarGrip.exe setup webview  WebView2 Runtime bila belum ada (install/webview.go); hasilnya kode keluar
//	FarGrip.exe setup ffmpeg   unduh ffmpeg ke samping exe ini (Program Files), dengan progres
//	FarGrip.exe setup wake …   setelan kartu jaringan untuk Wake-on-LAN, diminta aplikasi (wakeprep_windows.go)
//	FarGrip.exe setup kamera   kamera virtual OBS untuk "Mikrofon & kamera" (camsetup.go); hasilnya kode keluar
//	FarGrip.exe setup layar    driver layar virtual untuk "Matikan layar" (virtscreen.go); hasilnya kode keluar
func RunSetup(args []string) {
	svcLog("setup.log")
	if len(args) > 0 && args[0] == "wake" {
		if wake.SetupWake(args[1:], wake.WakeHKLM) != nil {
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] == "firewall" {
		os.Exit(install.SetupFirewall())
	}
	if len(args) > 0 && args[0] == "webview" {
		os.Exit(install.SetupWebView())
	}
	if len(args) > 0 && args[0] == "kamera" {
		os.Exit(lend.SetupCamera(args[1:]))
	}
	if len(args) > 0 && args[0] == "layar" {
		os.Exit(privacy.SetupVirt(args[1:]))
	}
	if len(args) == 0 || args[0] != "ffmpeg" {
		fmt.Println("pakai: FarGrip.exe setup ffmpeg | firewall | webview | kamera | layar")
		os.Exit(2)
	}
	dir := winapi.ExeDir()
	migrate.LinkFile(filepath.Join(config.ProgramDir(common.OldAppName), "ffmpeg.exe"), filepath.Join(dir, "ffmpeg.exe")) // dari pemasangan dengan nama lama
	if common.FileExists(filepath.Join(dir, "ffmpeg.exe")) {
		fmt.Println("Komponen video (ffmpeg) sudah ada.")
		return
	}
	if media.HasEmbeddedFFmpeg() {
		_, err := media.ExtractFFmpeg(media.FfmpegEmbedded, media.FfmpegEmbeddedSHA, dir)
		if err == nil {
			fmt.Println("Komponen video terpasang.")
			return
		}
		log.Printf("ffmpeg bawaan exe: %v (unduh saja)", err)
	}
	fmt.Println("Mengunduh komponen video (ffmpeg, ±100 MB). Bisa beberapa menit…")
	last := -1
	err := media.DownloadFFmpeg(dir, func(p int) {
		if p/10 != last {
			last = p / 10
			fmt.Printf("  %d%%\n", p)
		}
	})
	if err != nil {
		log.Printf("unduh ffmpeg: %v", err)
		fmt.Println("Gagal mengunduh komponen video:", err)
		os.Exit(1)
	}
	fmt.Println("Komponen video terpasang.")
}

func svcUninstall() error {
	if !winapi.IsElevated() {
		return errors.New("perlu hak Administrator")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(config.SvcName)
	if err != nil {
		config.RestoreSASPolicy() // layanannya bisa dihapus dengan cara lain, tapi kebijakannya belum dikembalikan
		wake.RestoreWakeCards()   // aplikasi mengaturnya juga tanpa layanan
		install.RemoveFirewall()
		lend.RemoveCamera()
		privacy.RemoveVirt()
		return nil // sudah tidak ada
	}
	defer s.Close()
	s.Control(svc.Stop)
	for i := 0; i < 20; i++ {
		if st, err := s.Query(); err != nil || st.State == svc.Stopped {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	killAgents()
	if err := s.Delete(); err != nil {
		return err
	}
	config.RestoreSASPolicy()
	wake.RestoreWakeCards()
	install.RemoveFirewall()
	lend.RemoveCamera() // sebelum foldernya: pendaftarannya menunjuk ke sana
	privacy.RemoveVirt()
	os.RemoveAll(config.InstallDir())
	return nil
}

// ---------- layanan ----------

type svcHandler struct{}

func (h *svcHandler) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	s <- svc.Status{State: svc.StartPending}
	stop := make(chan struct{})
	poke := make(chan struct{}, 1)
	done := make(chan struct{})
	config.AllowSoftwareSAS() // Ctrl+Alt+Del dari jauh (sas_windows.go)
	go config.SasLoop(stop)
	go func() { migrate.FinishOldInstall(); SuperviseAgent(stop, poke); close(done) }()
	s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange}
	for c := range r {
		switch c.Cmd {
		case svc.Interrogate:
			s <- c.CurrentStatus
		case svc.SessionChange:
			go migrate.LateRunValues()
			select {
			case poke <- struct{}{}:
			default:
			}
		case svc.Stop, svc.Shutdown:
			s <- svc.Status{State: svc.StopPending}
			svcEnding.Store(c.Cmd == svc.Shutdown)
			close(stop)
			select { // tunggu pengawas berhenti supaya tidak ada proses baru yang dijalankan setelah ini
			case <-done:
			case <-time.After(5 * time.Second):
			}
			killAgents()
			killSysHost()
			return false, 0
		}
	}
	return false, 0
}

var (
	agentProc   windows.Handle
	sysHostProc windows.Handle // host SYSTEM (akses tanpa pengawasan)
	sysHostSID  uint32
	svcEnding   atomic.Bool // layanannya berhenti karena Windows berakhir
)

func ProcAlive(h windows.Handle) bool {
	if h == 0 {
		return false
	}
	ev, _ := windows.WaitForSingleObject(h, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

// SuperviseAgent menjaga agen tetap hidup di sesi konsol aktif (login, kunci, ganti pengguna), dan menjalankan
// host SYSTEM di sana selama SysHostWhy mengizinkan. Selama itu nama pipa lama dipegang juga (OldAgentPipePath), dan exe
// di folder layanan dijaga (KeepExe).
func SuperviseAgent(stop <-chan struct{}, poke <-chan struct{}) {
	install.EndLeftovers() // sebelum agen pertamanya ada
	// Oleh layanan, bukan agen: agen dimulai ulang tiap kali sesi berganti, dan program lain bisa merebut nama itu di
	// antaranya. Di latar, supaya nama yang sedang dipakai program lain tidak menunda agennya.
	old := agent.OldAgentPipePath
	go agent.HoldOldPipe(func() error { return occupyPipe(old, agent.OldAgentPipeDACL) }, func(d time.Duration) bool {
		select {
		case <-stop:
			return false
		case <-time.After(d):
			return true
		}
	})
	kept := map[string]windows.Handle{filepath.Base(config.InstalledExe()): 0, "ffmpeg.exe": 0} // exe yang dijaga (KeepExe); 0 = belum
	// Perekam yang dibawa exe ini, juga sesudah FarGrip.exe diganti update. Aplikasi pengguna ikut memakainya.
	if p, err := media.PlaceRekam(config.InstallDir()); err != nil {
		log.Printf("perekam untuk layanan: %v (pakai ffmpeg)", err)
	} else if p != "" {
		kept[filepath.Base(p)] = 0
	}
	defer func() {
		for _, h := range kept {
			windows.CloseHandle(h)
		}
	}()
	var pace install.AgentPace
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	defer killSysHost()
	var hostFails int
	var hostNext time.Time
	var hostFile config.HostMemo
	last := ""
	for {
		for name, h := range kept {
			if h == 0 {
				kept[name] = install.KeepExe(filepath.Join(config.InstallDir(), name))
			}
		}
		cur := config.ConsoleSession()
		if cur != 0xFFFFFFFF && pace.Due(cur, ProcAlive(agentProc), time.Now()) {
			killAgents()
			if h, err := StartInSession(cur, "agent -session "+fmt.Sprint(cur)); err != nil {
				log.Printf("agen gagal start (sesi %d): %v", cur, err)
			} else {
				agentProc = h
				log.Printf("agen jalan di sesi %d", cur)
			}
		}
		owner, err := hostFile.Look(config.HostIdentity, config.HostGlance)
		why := config.SysHostWhy(UserHostRunning(), err, owner, func() config.ConsoleUser { return config.ConsoleOf(cur) })
		alive := ProcAlive(sysHostProc)
		switch {
		case alive && why != "":
			log.Printf("host SYSTEM dihentikan: %s", why)
			killSysHost()
		case alive && cur != sysHostSID:
			log.Printf("host SYSTEM dihentikan: sesi Windows berganti")
			killSysHost()
		case !alive && why != "":
			if why != last {
				log.Printf("host SYSTEM tidak dijalankan: %s", why)
			}
		case !alive && time.Now().After(hostNext):
			killSysHost()
			if h, err := StartInSession(cur, "host -system"); err != nil {
				log.Printf("host SYSTEM gagal start: %v", err)
			} else {
				sysHostProc, sysHostSID = h, cur
				log.Printf("host SYSTEM jalan di sesi %d (akses tanpa pengawasan)", cur)
			}
			// jeda makin panjang bila host SYSTEM berhenti terus (mis. host.json rusak)
			hostFails = min(hostFails+1, 30)
			hostNext = time.Now().Add(time.Duration(hostFails) * SysHostPause)
		case alive:
			hostFails = 0
		}
		last = why
		if !hostRest(stop, poke, t.C) {
			return
		}
	}
}

// hostRest menunggu putaran SuperviseAgent berikutnya; false = layanannya berhenti. Selama host SYSTEM jalan, aplikasi yang baru dibuka
// dilihat jauh lebih cepat dari tick: aplikasi itu menunggu port dasbornya, yang masih dipegang host SYSTEM (openPort di paket host).
func hostRest(stop, poke <-chan struct{}, tick <-chan time.Time) bool {
	var app <-chan time.Time
	if sysHostProc != 0 {
		t := time.NewTicker(hostGlance)
		defer t.Stop()
		app = t.C
	}
	for {
		select {
		case <-stop:
			return false
		case <-poke:
			return true
		case <-tick:
			return true
		case <-app:
			if UserHostRunning() {
				return true
			}
		}
	}
}

func killAgents() {
	if h := agentProc; h != 0 {
		agentProc = 0
		install.EndProcess(h, "agen")
	}
}

func killSysHost() {
	if h := sysHostProc; h != 0 {
		sysHostProc = 0
		install.AskSysHostStop(h, svcEnding.Load())
		install.EndProcess(h, "host SYSTEM")
	}
}

// runInSession menjalankan "FarGrip.exe <args>" sebagai SYSTEM di sesi sid, pada desktop interaktif. Agennya mendapat UIAccess, supaya lapisan
// di atas layar privasi juga menutupi menu Start dan notifikasi (privacy.AgentCover).
func runInSession(sid uint32, args string) (windows.Handle, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		return 0, err
	}
	defer self.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification, windows.TokenPrimary, &dup); err != nil {
		return 0, err
	}
	defer dup.Close()
	if err := windows.SetTokenInformation(dup, windows.TokenSessionId, (*byte)(unsafe.Pointer(&sid)), 4); err != nil {
		return 0, err
	}
	if on := uint32(1); strings.HasPrefix(args, "agent ") {
		if err := windows.SetTokenInformation(dup, windows.TokenUIAccess, (*byte)(unsafe.Pointer(&on)), 4); err != nil {
			log.Printf("agen tanpa UIAccess: %v", err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	cmd := fmt.Sprintf(`"%s" %s`, exe, args)
	si := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{})), Desktop: winapi.Utf16(`winsta0\default`)}
	var pi windows.ProcessInformation
	// CREATE_NO_WINDOW | ABOVE_NORMAL_PRIORITY_CLASS: agen (input, layar kunci / UAC) tetap responsif saat CPU penuh
	if err := windows.CreateProcessAsUser(dup, nil, winapi.Utf16(cmd), nil, nil, false, 0x08000000|0x00008000, nil, nil, &si, &pi); err != nil {
		return 0, err
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, nil
}
