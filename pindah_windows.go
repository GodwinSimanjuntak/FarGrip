package main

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

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

// instName = pemasangan yang dilayani proses ini (placeName): appName, atau oldAppName sesudah BebasDesk diperbarui dari dalam
// aplikasinya, sampai installer FarGrip dijalankan.
var instName = appName

// pickPlace dijalankan sekali di awal tiap proses, sebelum ada yang memakai nama layanan, folder, atau kunci registry-nya.
func pickPlace() {
	remove := len(os.Args) > 2 && os.Args[1] == "service" && os.Args[2] == "uninstall"
	if name := placeName(exeDir(), programDir, serviceExists, remove); name != appName {
		usePlace(name)
	}
}

func usePlace(name string) {
	instName, svcName, svcDisp, fwRule, uninstallKey = name, svcOf(name), svcDispOf(name), fwRuleOf(name), uninstallKeyOf(name)
	sasHKLM.origKey = serviceKey(name)
	fwHKLM.key = sasHKLM.origKey
}

// serviceKey = kunci milik layanan di HKLM.
func serviceKey(name string) string { return `SOFTWARE\` + name + `\` + svcOf(name) }

// serviceExists: juga true bila keadaannya tidak terbaca karena sebab lain.
func serviceExists(name string) bool {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(m)
	s, err := windows.OpenService(m, utf16(name), windows.SERVICE_QUERY_STATUS)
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
	oldAppMutex     = `Local\BebasDeskApp`
	oldUserAppMutex = `Global\BebasDeskUserApp`
)

// ourOldMutex = penanda bahwa oldAppMutex dipegang FarGrip, bukan BebasDesk.
const ourOldMutex = `Local\FarGripPegangNamaLama`

const appMutex = `Local\FarGripApp`

func mutexExists(name string) bool {
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, utf16(name))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED) // milik program yang jalan sebagai Administrator
	}
	windows.CloseHandle(h)
	return true
}

// holdMutex memegang name sampai proses ini berakhir.
func holdMutex(name string) { windows.CreateMutex(nil, false, utf16(name)) }

// procMark = penanda bahwa proses pid sudah versi FarGrip, apa pun nama exe-nya: sesudah update dari dalam aplikasi namanya tetap
// BebasDesk.exe.
func procMark(pid uint32) string { return fmt.Sprintf(`Global\FarGripProses-%d`, pid) }

// moveNotes = kabar pemindahan data, ditulis ke log begitu log-nya terbuka (logMove).
var moveNotes []string

func logMove() {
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

// moveUserData dijalankan aplikasi dan "host" milik pengguna sebelum yang lain: menunggu BebasDesk pengguna ini berhenti, lalu
// memindahkan datanya (takeOver). wait menampilkan kabar selama menunggu (oldStillOpen); dipanggil sekali, dengan folder
// %LOCALAPPDATA% lamanya.
func moveUserData(wait func(local string)) {
	holdMutex(procMark(windows.GetCurrentProcessId()))
	fillUserDirs()
	u := userMove{mover: mover{rename: os.Rename}}
	var err error
	if u.roam, err = os.UserConfigDir(); err != nil {
		u.roam = "." // seperti configPath
	}
	if u.local, err = os.UserCacheDir(); err != nil {
		u.local = os.TempDir() // seperti appDataDir
	}
	me, _ := tokenSID(windows.GetCurrentProcessToken())
	// satu pemindahan sekaligus: aplikasi dan host tanpa jendela bisa dimulai bersamaan, juga di sesi Windows yang lain
	runtime.LockOSThread() // mutex Windows milik thread, bukan proses
	defer runtime.UnlockOSThread()
	if turn, _ := windows.CreateMutex(nil, false, utf16(`Global\FarGripPindah-`+me)); turn != 0 {
		windows.WaitForSingleObject(turn, windows.INFINITE)
		defer windows.CloseHandle(turn)
		defer windows.ReleaseMutex(turn)
	}
	from, _ := u.pair(u.local)
	var notes []string
	roamDir, localDir, notes = u.takeOver(winMove{me: me, wait: func() { wait(from) }})
	moveNotes = append(moveNotes, notes...)
	diagQ = newDiagQueue(filepath.Join(appDataDir(), "diag-queue.jsonl"))
}

// winMove = moveSystem di Windows, untuk pengguna dengan SID me.
type winMove struct {
	me   string
	wait func()
}

func (w winMove) oldRuns() bool         { return oldStillRuns() || !claimOldApp() }
func (w winMove) tell()                 { w.wait() }
func (w winMove) pause()                { time.Sleep(500 * time.Millisecond) }
func (w winMove) autostart()            { moveAutostart() }
func (w winMove) held(kind string) bool { return mutexExists(w.mark(kind)) }
func (w winMove) hold(kind string)      { holdMutex(w.mark(kind)) }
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
	ours := mutexExists(ourOldMutex)
	h, err := windows.CreateMutex(nil, false, utf16(oldAppMutex))
	if err != nil && !ours { // sudah ada, atau milik program yang jalan sebagai Administrator
		if h != 0 {
			windows.CloseHandle(h)
		}
		return false
	}
	holdMutex(ourOldMutex)
	oldAppClaimed = true
	return true
}

// oldStillRuns: BebasDesk (aplikasi, atau "BebasDesk.exe host") pengguna ini sedang jalan.
func oldStillRuns() bool {
	if mutexExists(oldAppMutex) && !mutexExists(ourOldMutex) {
		return true
	}
	me, err := tokenSID(windows.GetCurrentProcessToken())
	if err != nil {
		return false
	}
	found := false
	eachProcess(func(pid uint32, name string) bool {
		if n := strings.ToLower(name); pid == windows.GetCurrentProcessId() || !strings.HasPrefix(n, strings.ToLower(oldAppName)) ||
			strings.Contains(n, "setup") || mutexExists(procMark(pid)) {
			return true
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			return true
		}
		defer windows.CloseHandle(h)
		p, err := readProc(h, "")
		// argumennya tidak terbaca: penanda BebasDesk menjawab apakah ada yang memakai ID itu
		found = p.sid == me && (err == nil && oldHostArgs(p.args) || err != nil && mutexExists(oldUserAppMutex))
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

// autostartName = nama nilai Run aplikasi ini. Salinan yang masih di folder lama memakai nama lama, yang juga dihapus
// uninstaller-nya.
func autostartName() string {
	if instName == oldAppName && installedCopy() {
		return oldAppName
	}
	return appName
}

// moveAutostart mengganti nilai Run BebasDesk pengguna ini: tanpa itu BebasDesk terbuka lagi saat ia masuk ke Windows, dan membuat
// ID baru karena datanya sudah pindah.
func moveAutostart() {
	if autostartName() == oldAppName {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if err := renameRunValue(registry.CURRENT_USER, "", func(string) (string, bool) { return autostartCmd(exe), true }); err != nil {
		moveNotes = append(moveNotes, fmt.Sprintf("jalan otomatis BebasDesk belum bisa diganti: %v", err))
	}
}

const runApprovedPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`

// renameRunValue mengganti nilai Run lama di hive root\prefix dengan yang baru, beserta keadaannya di Task Manager. now = isi
// barunya; false = dibiarkan. Yang baru ditulis lebih dulu, dan yang sudah ada tidak ditimpa.
func renameRunValue(root registry.Key, prefix string, now func(v string) (string, bool)) error {
	k, err := registry.OpenKey(root, prefix+runKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	_, _, err = k.GetStringValue(appName)
	has := err == nil
	v, _, err := k.GetStringValue(oldAppName)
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
		if err := k.SetStringValue(appName, to); err != nil {
			return err
		}
	}
	return k.DeleteValue(oldAppName)
}

// moveRunState memindahkan keadaan jalan otomatis di Task Manager: yang dimatikan pengguna tetap mati dengan nama barunya.
func moveRunState(root registry.Key, prefix string) {
	a, err := registry.OpenKey(root, prefix+runApprovedPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer a.Close()
	b, _, err := a.GetBinaryValue(oldAppName)
	if err != nil {
		return
	}
	if _, _, err := a.GetBinaryValue(appName); errors.Is(err, registry.ErrNotExist) {
		if a.SetBinaryValue(appName, b) != nil {
			return
		}
	}
	a.DeleteValue(oldAppName)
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
				return runValue(v, programDir(oldAppName), exeIn(programDir(appName)))
			}))
		}
	}
	return err
}

// lateRunValues (layanan, saat sesi Windows berubah): pengguna yang belum masuk saat installernya jalan baru terlihat di sini.
func lateRunValues() {
	defer guard("jalan otomatis BebasDesk")
	if instName != appName {
		return
	}
	if err := moveRunValues(); err != nil {
		logRare("jalan otomatis BebasDesk belum bisa diganti: %v", err)
	}
}

// ---------------- pemasangan lama (Administrator / SYSTEM) ----------------

// oldInstall = bagian pemasangan BebasDesk di PC ini; nil bila tidak ada, atau bila pemasangan itulah yang dilayani proses ini.
// Folder data layanannya juga ada di PC yang hanya memakai BebasDesk portable, bila kartu jaringannya disiapkan untuk Wake-on-LAN.
func oldInstall() []oldPart {
	old, now := programDir(oldAppName), installDir()
	if instName != appName || !serviceExists(svcOf(oldAppName)) && !pathExists(old) && !dataDirExists(oldAppName) {
		return nil
	}
	oldSAS := sasReg{sasHKLM.root, sasHKLM.policyKey, serviceKey(oldAppName)}
	// Selama layanan yang baru belum terdaftar, pemasangan lama masih berubah: salinan dari percobaan yang gagal ditimpa.
	fresh := func() bool { return !serviceExists(svcOf(appName)) }
	var hostCopied, dataCopied bool
	var dataBefore []byte // catatan kartu jaringan milik FarGrip sendiri sebelum disatukan; nil = belum ada
	return oldOps{
		stopService: stopOldService, dropService: deleteOldService,
		copyHost: func() (err error) {
			wrote, err := copyHostJSON(old, fresh())
			hostCopied = hostCopied || wrote
			return err
		},
		undoHost: func() error {
			if !hostCopied {
				return nil
			}
			return os.Remove(filepath.Join(now, hostDirName, hostJSON))
		},
		copySAS: func() error { return copySAS(oldSAS, sasHKLM) },
		dropSAS: func() error {
			fwReg{oldSAS.root, oldSAS.origKey}.clear()
			return oldSAS.clearOrig()
		},
		copyData: func() error {
			before, _ := svcData.read(wakeOldFile, wakeStepMax)
			wrote, err := copyOldData(fresh())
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
				return svcData.replace(wakeOldFile, string(dataBefore))
			}
			return svcData.remove(wakeOldFile)
		},
		dropData:  func() error { return dropDataDir(oldAppName, wakeOldFile) },
		linkVideo: func() error { return linkFile(filepath.Join(old, "ffmpeg.exe"), filepath.Join(now, "ffmpeg.exe")) },
		dropFirewall: func() error {
			byName, byProgram := fwDelete(fwRuleOf(oldAppName), exeIn(old))
			netsh(byName) // gagal bila aturannya memang tidak ada
			netsh(byProgram)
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
	s, err := m.OpenService(svcOf(oldAppName))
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
		_, err := stopService(scmUnit{s}, time.Sleep)
		freeSvcDisp(s)
		return err
	})
	if err == nil {
		endLeftoversIn(programDir(oldAppName))
	}
	return err
}

// freeSvcDisp memberi layanan lama s nama tampilannya sendiri lagi. Build uji FarGrip sempat memberinya nama tampilan milik
// FarGripHelper, dan Windows lalu menolak membuat FarGripHelper.
func freeSvcDisp(s *mgr.Service) {
	const same = windows.SERVICE_NO_CHANGE
	if err := windows.ChangeServiceConfig(s.Handle, same, same, same, nil, nil, nil, nil, nil, nil, utf16(svcDispOf(oldAppName))); err != nil {
		log.Printf("nama tampilan layanan BebasDesk: %v", err)
	}
}

// startOldService menjalankan lagi layanan lama, bila pemasangan yang baru gagal: exe dan datanya masih di tempatnya.
func startOldService() {
	if err := withOldService(func(s *mgr.Service) error { return s.Start() }); err != nil {
		logRare("layanan BebasDesk belum jalan lagi: %v", err)
	}
}

func deleteOldService() error {
	return withOldService(func(s *mgr.Service) error { return s.Delete() })
}

// copyHostJSON menyalin host.json dari folder pemasangan lama old. Yang sudah ada di tempat baru hanya ditimpa bila over.
func copyHostJSON(old string, over bool) (wrote bool, err error) {
	if !pathExists(old) {
		return false, nil
	}
	type result struct {
		b   []byte
		err error
	}
	got := make(chan result, 1)
	go func() { // seperti hostOp: program lain bisa menahan berkasnya
		var r result
		r.b, r.err = readOldHost(old)
		got <- r
	}()
	var r result
	select {
	case r = <-got:
	case <-time.After(hostWait):
		return false, errHostStuck
	}
	if errors.Is(r.err, fs.ErrNotExist) {
		return false, nil // layanannya belum pernah punya pemilik
	}
	if r.err != nil {
		return false, r.err
	}
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		return false, err
	}
	err = hostOp(time.After(hostWait), func(dir windows.Handle) error { return putHost(dir, r.b, over) })
	if !over && errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	return err == nil, err
}

// readOldHost membaca host.json pemasangan lama p tanpa memindahkannya: bila pemasangan yang baru gagal, layanan lama mencarinya di
// tempat yang sama. Versi sampai 21 Desember menaruhnya langsung di folder program, dan tidak mengenal subfoldernya.
func readOldHost(p string) ([]byte, error) {
	app, err := openFolder(p, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(app)
	dir, err := openAt(app, hostDirName, windows.READ_CONTROL, shareAll, windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE, nil)
	if err == nil {
		defer windows.CloseHandle(dir)
		if b, err := readHost(dir); !errors.Is(err, fs.ErrNotExist) {
			return b, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return readHost(app)
}

// copySAS menyalin catatan nilai semula kebijakan Ctrl+Alt+Del, juga yang masih di berkas versi sebelum registry.
func copySAS(from, to sasReg) error {
	if d := openTrustedData(oldAppName); d != nil {
		migrateSASFile(d, from)
		d.close()
	}
	rec, err := from.orig()
	if err != nil || rec == "" {
		return err
	}
	if have, err := to.orig(); err != nil || have != "" {
		return err
	}
	return to.setOrig(rec)
}

// copyOldData menyalin nilai semula kartu jaringan (wakeOldFile) dari folder data layanan lama. Yang sudah ada di tempat baru hanya
// diubah bila over, dan lalu disatukan (mergeWakeOld). Folder yang tidak dipercaya tidak dibaca, seperti folder data layanan sendiri.
func copyOldData(over bool) (wrote bool, err error) {
	d := openTrustedData(oldAppName)
	if d == nil {
		return false, nil
	}
	defer d.close()
	b, err := d.read(wakeOldFile, wakeStepMax)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if errors.As(err, new(notTrusted)) { // seperti foldernya: tidak dibaca, dan dibiarkan di sana (dropDataDir)
		log.Printf("catatan nilai semula kartu jaringan milik BebasDesk tidak dipakai: %v", err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	have, err := svcData.read(wakeOldFile, wakeStepMax)
	if err == nil && !over {
		return false, nil
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if b, err = mergeWakeOld(have, b); err != nil { // tidak bisa dipakai lagi, dan tidak boleh menahan pembersihan yang lain
		log.Printf("catatan nilai semula kartu jaringan milik BebasDesk rusak, jadi tidak dipakai: %v", err)
		return false, nil
	}
	err = svcData.replace(wakeOldFile, string(b))
	return err == nil, err
}

// linkFile membuat to dari from bila belum ada, tanpa menyalin isinya bila disknya bisa. Yang tidak ada dibiarkan.
func linkFile(from, to string) error {
	if pathExists(to) || !pathExists(from) {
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
			if err := os.Remove(filepath.Join(dir, oldAppName+".lnk")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, uninstallKeyOf(oldAppName)); err != nil && !errors.Is(err, registry.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// finishOldInstall (layanan yang baru, saat mulai) menyelesaikan pemindahan yang terputus. Yang ditunggu hanya salinannya; yang lama
// dihapus di latar, supaya PC ini bisa segera diremote.
func finishOldInstall() {
	defer guard("pindah dari BebasDesk")
	parts := oldInstall()
	if parts == nil {
		return
	}
	if err := copyOld(parts); err != nil {
		log.Print(err)
	}
	go func() {
		defer guard("pindah dari BebasDesk")
		dropOldInstall(parts)
	}()
}

func dropOldInstall(parts []oldPart) {
	if parts == nil {
		return
	}
	if err := dropOld(parts); err != nil {
		log.Printf("sisa pemasangan BebasDesk belum bisa dihapus semua; dilanjutkan saat layanan ini mulai lagi: %v", err)
		return
	}
	log.Print("pemasangan BebasDesk sudah dipindah, dan yang lama dihapus")
}
