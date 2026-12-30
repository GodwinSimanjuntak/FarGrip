package migrate

// Pindah dari BebasDesk di Windows (aturannya di pindah.go).

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/diag"
	"fargrip/internal/install"
	"fargrip/internal/update"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

// PickPlace dijalankan sekali di awal tiap proses, sebelum ada yang memakai nama layanan, folder, atau kunci registry-nya.
func PickPlace() {
	remove := len(os.Args) > 2 && os.Args[1] == "service" && os.Args[2] == "uninstall"
	if name := common.PlaceName(winapi.ExeDir(), config.ProgramDir, ServiceExists, remove); name != common.AppName {
		usePlace(name)
	}
}

func usePlace(name string) {
	config.InstName, config.SvcName, config.SvcDisp, install.FwRule, common.UninstallKey = name, common.SvcOf(name), common.SvcDispOf(name), common.FwRuleOf(name), common.UninstallKeyOf(name)
	config.SasHKLM.OrigKey = serviceKey(name)
	install.FwHKLM.Key = config.SasHKLM.OrigKey
}

// serviceKey = kunci milik layanan di HKLM.
func serviceKey(name string) string { return `SOFTWARE\` + name + `\` + common.SvcOf(name) }

// ServiceExists: juga true bila keadaannya tidak terbaca karena sebab lain.
func ServiceExists(name string) bool {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(m)
	s, err := windows.OpenService(m, winapi.Utf16(name), windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	windows.CloseServiceHandle(s)
	return true
}

// ---------------- aplikasi dan host milik pengguna ----------------

// Nama yang dipegang BebasDesk selama jalan. FarGrip memegangnya juga: BebasDesk yang dibuka lagi lalu mengira dirinya sudah jalan,
// dan layanan versi lama tidak menjalankan host SYSTEM dengan ID yang sama.
const (
	OldAppMutex     = `Local\BebasDeskApp`
	OldUserAppMutex = `Global\BebasDeskUserApp`
)

// OurOldMutex = penanda bahwa OldAppMutex dipegang FarGrip, bukan BebasDesk.
const OurOldMutex = `Local\FarGripPegangNamaLama`

const AppMutex = `Local\FarGripApp`

func MutexExists(name string) bool {
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, winapi.Utf16(name))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED) // milik program yang jalan sebagai Administrator
	}
	windows.CloseHandle(h)
	return true
}

// HoldMutex memegang name sampai proses ini berakhir.
func HoldMutex(name string) { windows.CreateMutex(nil, false, winapi.Utf16(name)) }

// procMark = penanda bahwa proses pid sudah versi FarGrip, apa pun nama exe-nya: sesudah update dari dalam aplikasi namanya tetap
// BebasDesk.exe.
func procMark(pid uint32) string { return fmt.Sprintf(`Global\FarGripProses-%d`, pid) }

// moveNotes = kabar pemindahan data, ditulis ke log begitu log-nya terbuka (LogMove).
var moveNotes []string

func LogMove() {
	for _, n := range moveNotes {
		log.Print(n)
	}
	moveNotes = nil
}

// knownFolder = folder pengguna ini menurut Windows. Var karena tes tidak boleh menyentuh folder sungguhan.
var knownFolder = func(id *windows.KNOWNFOLDERID) (string, error) { return windows.KnownFolderPath(id, 0) }

// fillUserDirs mengisi %APPDATA% dan %LOCALAPPDATA% bila Windows memulai proses ini tanpa keduanya. Tanpa itu pengaturan dicari di
// tempat lain, dan PC ini mendapat ID baru.
func fillUserDirs() {
	for env, id := range map[string]*windows.KNOWNFOLDERID{"AppData": windows.FOLDERID_RoamingAppData, "LocalAppData": windows.FOLDERID_LocalAppData} {
		if os.Getenv(env) != "" {
			continue
		}
		if p, err := knownFolder(id); err == nil {
			os.Setenv(env, p)
		} else {
			moveNotes = append(moveNotes, fmt.Sprintf("%%%s%% tidak diketahui: %v", env, err))
		}
	}
}

// MoveUserData dijalankan aplikasi dan "host" milik pengguna sebelum yang lain: menunggu BebasDesk pengguna ini berhenti, lalu
// memindahkan datanya (takeOver). wait menampilkan kabar selama menunggu (OldStillOpen); dipanggil sekali, dengan folder
// %LOCALAPPDATA% lamanya.
func MoveUserData(wait func(local string)) {
	HoldMutex(procMark(windows.GetCurrentProcessId()))
	fillUserDirs()
	u := userMove{mover: mover{rename: os.Rename}}
	var err error
	if u.roam, err = os.UserConfigDir(); err != nil {
		u.roam = "." // seperti ConfigPath
	}
	if u.local, err = os.UserCacheDir(); err != nil {
		u.local = os.TempDir() // seperti AppDataDir
	}
	me, _ := winapi.TokenSID(windows.GetCurrentProcessToken())
	// satu pemindahan sekaligus: aplikasi dan host tanpa jendela bisa dimulai bersamaan, juga di sesi Windows yang lain
	runtime.LockOSThread() // mutex Windows milik thread, bukan proses
	defer runtime.UnlockOSThread()
	if turn, _ := windows.CreateMutex(nil, false, winapi.Utf16(`Global\FarGripPindah-`+me)); turn != 0 {
		windows.WaitForSingleObject(turn, windows.INFINITE)
		defer windows.CloseHandle(turn)
		defer windows.ReleaseMutex(turn)
	}
	from, _ := u.pair(u.local)
	var notes []string
	common.RoamDir, common.LocalDir, notes = u.takeOver(winMove{me: me, wait: func() { wait(from) }})
	moveNotes = append(moveNotes, notes...)
	diag.DiagQ = diag.NewDiagQueue(filepath.Join(config.AppDataDir(), "diag-queue.jsonl"))
}

// winMove = moveSystem di Windows, untuk pengguna dengan SID me.
type winMove struct {
	me   string
	wait func()
}

func (w winMove) oldRuns() bool         { return OldStillRuns() || !claimOldApp() }
func (w winMove) tell()                 { w.wait() }
func (w winMove) pause()                { time.Sleep(500 * time.Millisecond) }
func (w winMove) autostart()            { moveAutostart() }
func (w winMove) held(kind string) bool { return MutexExists(w.mark(kind)) }
func (w winMove) hold(kind string)      { HoldMutex(w.mark(kind)) }
func (w winMove) mark(kind string) string {
	return `Global\FarGripFolderLama` + kind + `-` + w.me
}

func (w winMove) retry() func() bool {
	end := time.Now().Add(moveWait)
	return func() bool {
		time.Sleep(250 * time.Millisecond)
		return time.Now().Before(end)
	}
}

var oldAppClaimed bool

// claimOldApp memegang nama yang dicari BebasDesk saat dibuka: aplikasinya lalu menutup diri, juga bila dibuka di tengah pemindahan.
// false = nama itu masih dipegang BebasDesk yang jalan.
func claimOldApp() bool {
	if oldAppClaimed {
		return true
	}
	ours := MutexExists(OurOldMutex)
	h, err := windows.CreateMutex(nil, false, winapi.Utf16(OldAppMutex))
	if err != nil && !ours { // sudah ada, atau milik program yang jalan sebagai Administrator
		if h != 0 {
			windows.CloseHandle(h)
		}
		return false
	}
	HoldMutex(OurOldMutex)
	oldAppClaimed = true
	return true
}

// OldStillRuns: BebasDesk (aplikasi, atau "BebasDesk.exe host") pengguna ini sedang jalan.
func OldStillRuns() bool {
	if MutexExists(OldAppMutex) && !MutexExists(OurOldMutex) {
		return true
	}
	me, err := winapi.TokenSID(windows.GetCurrentProcessToken())
	if err != nil {
		return false
	}
	found := false
	eachProcess(func(pid uint32, name string) bool {
		if n := strings.ToLower(name); pid == windows.GetCurrentProcessId() || !strings.HasPrefix(n, strings.ToLower(common.OldAppName)) ||
			strings.Contains(n, "setup") || MutexExists(procMark(pid)) {
			return true
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			return true
		}
		defer windows.CloseHandle(h)
		p, err := install.ReadProc(h, "")
		// argumennya tidak terbaca: penanda BebasDesk menjawab apakah ada yang memakai ID itu
		found = p.Sid == me && (err == nil && oldHostArgs(p.Args) || err != nil && MutexExists(OldUserAppMutex))
		return !found
	})
	return found
}

// eachProcess menjalankan f untuk tiap proses Windows sampai f menjawab false.
func eachProcess(f func(pid uint32, name string) bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if !f(e.ProcessID, windows.UTF16ToString(e.ExeFile[:])) {
			return
		}
	}
}

// ---------------- jalan otomatis ----------------

// AutostartName = nama nilai Run aplikasi ini. Salinan yang masih di folder lama memakai nama lama, yang juga dihapus
// uninstaller-nya.
func AutostartName() string {
	if config.InstName == common.OldAppName && update.InstalledCopy() {
		return common.OldAppName
	}
	return common.AppName
}

// moveAutostart mengganti nilai Run BebasDesk pengguna ini: tanpa itu BebasDesk terbuka lagi saat ia masuk ke Windows, dan membuat
// ID baru karena datanya sudah pindah.
func moveAutostart() {
	if AutostartName() == common.OldAppName {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if err := renameRunValue(registry.CURRENT_USER, "", func(string) (string, bool) { return AutostartCmd(exe), true }); err != nil {
		moveNotes = append(moveNotes, fmt.Sprintf("jalan otomatis BebasDesk belum bisa diganti: %v", err))
	}
}

const runApprovedPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`

// renameRunValue mengganti nilai Run lama di hive root\prefix dengan yang baru, beserta keadaannya di Task Manager. now = isi
// barunya; false = dibiarkan. Yang baru ditulis lebih dulu, dan yang sudah ada tidak ditimpa.
func renameRunValue(root registry.Key, prefix string, now func(v string) (string, bool)) error {
	k, err := registry.OpenKey(root, prefix+winapi.RunKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	_, _, err = k.GetStringValue(common.AppName)
	has := err == nil
	v, _, err := k.GetStringValue(common.OldAppName)
	if errors.Is(err, registry.ErrNotExist) {
		if has { // nilainya sudah diganti installer, keadaannya belum
			moveRunState(root, prefix)
		}
		return nil
	}
	if err != nil {
		return err
	}
	to, ok := now(v)
	if !ok {
		return nil
	}
	moveRunState(root, prefix)
	if !has {
		if err := k.SetStringValue(common.AppName, to); err != nil {
			return err
		}
	}
	return k.DeleteValue(common.OldAppName)
}

// moveRunState memindahkan keadaan jalan otomatis di Task Manager: yang dimatikan pengguna tetap mati dengan nama barunya.
func moveRunState(root registry.Key, prefix string) {
	a, err := registry.OpenKey(root, prefix+runApprovedPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer a.Close()
	b, _, err := a.GetBinaryValue(common.OldAppName)
	if err != nil {
		return
	}
	if _, _, err := a.GetBinaryValue(common.AppName); errors.Is(err, registry.ErrNotExist) {
		if a.SetBinaryValue(common.AppName, b) != nil {
			return
		}
	}
	a.DeleteValue(common.OldAppName)
}

var userHiveRe = regexp.MustCompile(`^S-1-(5-21|12-1)-[\d-]+$`)

// moveRunValues (Administrator / SYSTEM) mengganti nilai Run yang menjalankan exe di folder pemasangan lama, untuk tiap pengguna
// yang sedang masuk ke Windows. Tanpa itu aplikasinya tidak jalan otomatis lagi sampai dibuka sendiri.
func moveRunValues() error {
	top, err := registry.OpenKey(registry.USERS, "", registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return err
	}
	defer top.Close()
	names, err := top.ReadSubKeyNames(-1)
	for _, n := range names {
		if userHiveRe.MatchString(n) {
			err = errors.Join(err, renameRunValue(registry.USERS, n+`\`, func(v string) (string, bool) {
				return runValue(v, config.ProgramDir(common.OldAppName), common.ExeIn(config.ProgramDir(common.AppName)))
			}))
		}
	}
	return err
}

// LateRunValues (layanan, saat sesi Windows berubah): pengguna yang belum masuk saat installernya jalan baru terlihat di sini.
func LateRunValues() {
	defer common.Guard("jalan otomatis BebasDesk")
	if config.InstName != common.AppName {
		return
	}
	if err := moveRunValues(); err != nil {
		common.LogRare("jalan otomatis BebasDesk belum bisa diganti: %v", err)
	}
}

// ---------------- pemasangan lama (Administrator / SYSTEM) ----------------

// OldInstall = bagian pemasangan BebasDesk di PC ini; nil bila tidak ada, atau bila pemasangan itulah yang dilayani proses ini.
// Folder data layanannya juga ada di PC yang hanya memakai BebasDesk portable, bila kartu jaringannya disiapkan untuk Wake-on-LAN.
func OldInstall() []oldPart {
	old, now := config.ProgramDir(common.OldAppName), config.InstallDir()
	if config.InstName != common.AppName || !ServiceExists(common.SvcOf(common.OldAppName)) && !common.PathExists(old) && !config.DataDirExists(common.OldAppName) {
		return nil
	}
	oldSAS := config.SasReg{Root: config.SasHKLM.Root, PolicyKey: config.SasHKLM.PolicyKey, OrigKey: serviceKey(common.OldAppName)}
	// Selama layanan yang baru belum terdaftar, pemasangan lama masih berubah: salinan dari percobaan yang gagal ditimpa.
	fresh := func() bool { return !ServiceExists(common.SvcOf(common.AppName)) }
	var hostCopied, dataCopied bool
	var dataBefore []byte // catatan kartu jaringan milik FarGrip sendiri sebelum disatukan; nil = belum ada
	return oldOps{
		stopService: stopOldService, dropService: deleteOldService,
		copyHost: func() (err error) {
			wrote, err := CopyHostJSON(old, fresh())
			hostCopied = hostCopied || wrote
			return err
		},
		undoHost: func() error {
			if !hostCopied {
				return nil
			}
			return os.Remove(filepath.Join(now, config.HostDirName, config.HostJSON))
		},
		copySAS: func() error { return CopySAS(oldSAS, config.SasHKLM) },
		dropSAS: func() error {
			install.FwReg{Root: oldSAS.Root, Key: oldSAS.OrigKey}.Clear()
			return oldSAS.ClearOrig()
		},
		copyData: func() error {
			before, _ := config.SvcData.Read(wake.WakeOldFile, wake.WakeStepMax)
			wrote, err := CopyOldData(fresh())
			if wrote && !dataCopied {
				dataCopied, dataBefore = true, before
			}
			return err
		},
		undoData: func() error {
			if !dataCopied {
				return nil
			}
			if dataBefore != nil {
				return config.SvcData.Replace(wake.WakeOldFile, string(dataBefore))
			}
			return config.SvcData.Remove(wake.WakeOldFile)
		},
		dropData:  func() error { return config.DropDataDir(common.OldAppName, wake.WakeOldFile) },
		linkVideo: func() error { return LinkFile(filepath.Join(old, "ffmpeg.exe"), filepath.Join(now, "ffmpeg.exe")) },
		dropFirewall: func() error {
			byName, byProgram := install.FwDelete(common.FwRuleOf(common.OldAppName), common.ExeIn(old))
			install.Netsh(byName) // gagal bila aturannya memang tidak ada
			install.Netsh(byProgram)
			return nil
		},
		moveRun:          moveRunValues,
		dropEntries:      dropOldEntries,
		dropProgramFiles: func() error { return os.RemoveAll(old) },
	}.parts()
}

// withOldService menjalankan f pada layanan lama; nil bila layanannya tidak ada.
func withOldService(f func(s *mgr.Service) error) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(common.SvcOf(common.OldAppName))
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	return f(s)
}

func stopOldService() error {
	err := withOldService(func(s *mgr.Service) error {
		_, err := install.StopService(install.ScmUnit{S: s}, time.Sleep)
		freeSvcDisp(s)
		return err
	})
	if err == nil {
		install.EndLeftoversIn(config.ProgramDir(common.OldAppName))
	}
	return err
}

// freeSvcDisp memberi layanan lama s nama tampilannya sendiri lagi. Build uji FarGrip sempat memberinya nama tampilan milik
// FarGripHelper, dan Windows lalu menolak membuat FarGripHelper.
func freeSvcDisp(s *mgr.Service) {
	const same = windows.SERVICE_NO_CHANGE
	if err := windows.ChangeServiceConfig(s.Handle, same, same, same, nil, nil, nil, nil, nil, nil, winapi.Utf16(common.SvcDispOf(common.OldAppName))); err != nil {
		log.Printf("nama tampilan layanan BebasDesk: %v", err)
	}
}

// StartOldService menjalankan lagi layanan lama, bila pemasangan yang baru gagal: exe dan datanya masih di tempatnya.
func StartOldService() {
	if err := withOldService(func(s *mgr.Service) error { return s.Start() }); err != nil {
		common.LogRare("layanan BebasDesk belum jalan lagi: %v", err)
	}
}

func deleteOldService() error {
	return withOldService(func(s *mgr.Service) error { return s.Delete() })
}

// CopyHostJSON menyalin host.json dari folder pemasangan lama old. Yang sudah ada di tempat baru hanya ditimpa bila over.
func CopyHostJSON(old string, over bool) (wrote bool, err error) {
	if !common.PathExists(old) {
		return false, nil
	}
	type result struct {
		b   []byte
		err error
	}
	got := make(chan result, 1)
	go func() { // seperti HostOp: program lain bisa menahan berkasnya
		var r result
		r.b, r.err = readOldHost(old)
		got <- r
	}()
	var r result
	select {
	case r = <-got:
	case <-time.After(config.HostWait):
		return false, config.ErrHostStuck
	}
	if errors.Is(r.err, fs.ErrNotExist) {
		return false, nil // layanannya belum pernah punya pemilik
	}
	if r.err != nil {
		return false, r.err
	}
	if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
		return false, err
	}
	err = config.HostOp(time.After(config.HostWait), func(dir windows.Handle) error { return config.PutHost(dir, r.b, over) })
	if !over && errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	return err == nil, err
}

// readOldHost membaca host.json pemasangan lama p tanpa memindahkannya: bila pemasangan yang baru gagal, layanan lama mencarinya di
// tempat yang sama. Versi sampai 21 Desember menaruhnya langsung di folder program, dan tidak mengenal subfoldernya.
func readOldHost(p string) ([]byte, error) {
	app, err := config.OpenFolder(p, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(app)
	dir, err := winapi.OpenAt(app, config.HostDirName, windows.READ_CONTROL, winapi.ShareAll, windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE, nil)
	if err == nil {
		defer windows.CloseHandle(dir)
		if b, err := config.ReadHost(dir); !errors.Is(err, fs.ErrNotExist) {
			return b, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return config.ReadHost(app)
}

// CopySAS menyalin catatan nilai semula kebijakan Ctrl+Alt+Del, juga yang masih di berkas versi sebelum registry.
func CopySAS(from, to config.SasReg) error {
	if d := config.OpenTrustedData(common.OldAppName); d != nil {
		config.MigrateSASFile(d, from)
		d.Close()
	}
	rec, err := from.Orig()
	if err != nil || rec == "" {
		return err
	}
	if have, err := to.Orig(); err != nil || have != "" {
		return err
	}
	return to.SetOrig(rec)
}

// CopyOldData menyalin nilai semula kartu jaringan (WakeOldFile) dari folder data layanan lama. Yang sudah ada di tempat baru hanya
// diubah bila over, dan lalu disatukan (mergeWakeOld). Folder yang tidak dipercaya tidak dibaca, seperti folder data layanan sendiri.
func CopyOldData(over bool) (wrote bool, err error) {
	d := config.OpenTrustedData(common.OldAppName)
	if d == nil {
		return false, nil
	}
	defer d.Close()
	b, err := d.Read(wake.WakeOldFile, wake.WakeStepMax)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if errors.As(err, new(config.NotTrusted)) { // seperti foldernya: tidak dibaca, dan dibiarkan di sana (DropDataDir)
		log.Printf("catatan nilai semula kartu jaringan milik BebasDesk tidak dipakai: %v", err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	have, err := config.SvcData.Read(wake.WakeOldFile, wake.WakeStepMax)
	if err == nil && !over {
		return false, nil
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if b, err = mergeWakeOld(have, b); err != nil { // tidak bisa dipakai lagi, dan tidak boleh menahan pembersihan yang lain
		log.Printf("catatan nilai semula kartu jaringan milik BebasDesk rusak, jadi tidak dipakai: %v", err)
		return false, nil
	}
	err = config.SvcData.Replace(wake.WakeOldFile, string(b))
	return err == nil, err
}

// LinkFile membuat to dari from bila belum ada, tanpa menyalin isinya bila disknya bisa. Yang tidak ada dibiarkan.
func LinkFile(from, to string) error {
	if common.PathExists(to) || !common.PathExists(from) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.Link(from, to)
}

// dropOldEntries menghapus shortcut untuk semua pengguna dan kunci uninstall BebasDesk.
func dropOldEntries() error {
	var errs []error
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_CommonPrograms, windows.FOLDERID_PublicDesktop} {
		if dir, err := windows.KnownFolderPath(id, 0); err == nil {
			if err := os.Remove(filepath.Join(dir, common.OldAppName+".lnk")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, common.UninstallKeyOf(common.OldAppName)); err != nil && !errors.Is(err, registry.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// FinishOldInstall (layanan yang baru, saat mulai) menyelesaikan pemindahan yang terputus. Yang ditunggu hanya salinannya; yang lama
// dihapus di latar, supaya PC ini bisa segera diremote.
func FinishOldInstall() {
	defer common.Guard("pindah dari BebasDesk")
	parts := OldInstall()
	if parts == nil {
		return
	}
	if err := copyOld(parts); err != nil {
		log.Print(err)
	}
	go func() {
		defer common.Guard("pindah dari BebasDesk")
		DropOldInstall(parts)
	}()
}

func DropOldInstall(parts []oldPart) {
	if parts == nil {
		return
	}
	if err := dropOld(parts); err != nil {
		log.Printf("sisa pemasangan BebasDesk belum bisa dihapus semua; dilanjutkan saat layanan ini mulai lagi: %v", err)
		return
	}
	log.Print("pemasangan BebasDesk sudah dipindah, dan yang lama dihapus")
}
