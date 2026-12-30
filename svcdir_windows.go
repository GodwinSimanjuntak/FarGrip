package main

// Folder data layanan (aturannya di svcdir.go) dan folder data aplikasi, dibuka sekali lalu dipakai lewat handle-nya. Path
// folder layanan hanya dipakai di berkas ini, untuk membukanya; semua yang lain bekerja lewat safeDir.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func dataDirAll() string { return filepath.Join(os.Getenv("ProgramData"), instName) }

// safeDir = satu folder yang terbuka. Berkas di dalamnya dibuka relatif ke handle-nya, tautan tidak diikuti, dan yang
// tidak dipercaya ditolak: apa pun yang kemudian terjadi pada path folder itu, yang disentuh tetap folder ini. nil =
// foldernya tidak bisa dipakai: semua operasinya gagal tanpa menyentuh apa pun.
type safeDir struct {
	h     windows.Handle
	svc   bool   // folder data layanan: berkasnya juga tidak boleh bisa diubah selain oleh SYSTEM / Administrators
	enc   bool   // folder data layanan yang terenkripsi: berkas buatan layanan di dalamnya juga
	owner string // folder pengguna: pemilik berkas yang juga diterima selain SYSTEM / Administrators
}

// openFolder membuka folder p. Tautan di path-nya diikuti seperti biasa: ProgramData dan folder data pengguna memang bisa
// dipindah pemiliknya ke disk lain.
func openFolder(p string, access uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, access, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// openDataParent membuka ProgramData sebagai pangkal untuk membuka folder data layanan. Tanpa meminta hak apa pun: yang
// meminta hak baca bisa ditolak, atau harus menunggu, selama pengguna lain membuka ProgramData tanpa berbagi.
func openDataParent() (windows.Handle, error) {
	p := filepath.Dir(dataDirAll())
	h, err := openFolder(p, 0)
	if err != nil {
		return 0, fmt.Errorf("folder %s tidak bisa dibuka: %w", p, err)
	}
	return h, nil
}

// Oplock = permintaan untuk diberi tahu sebelum berkasnya dibuka, diganti namanya, atau dihapus pihak lain, dan Windows
// menunggu jawabannya: selamanya di Windows Server 2022, 10 detik tiap kali di Windows Server 2025. Pengguna yang hanya boleh
// membaca pun bisa memintanya lalu diam. Ini batas untuk tiap operasi; selagi bersiap, batas bersamanya (prepare) juga berlaku.
const (
	svcHold = time.Second     // program yang baik (mis. antivirus) melepasnya dalam hitungan milidetik
	svcWork = 3 * time.Second // disk yang sibuk saat PC baru menyala sendiri sudah bisa butuh lebih dari sedetik
)

// openNow = openAt yang tidak menunggu oplock lebih lama dari svcHold.
func openNow(dir windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	return openWithin(svcHold, dir, name, access, share, disposition, options, sd)
}

// openWithin = openAt yang menunggu oplock paling lama hold.
func openWithin(hold time.Duration, dir windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	for end := waitLimit(hold); ; time.Sleep(hold / 20) {
		h, err := openAt(dir, name, access, share, disposition, options|windows.FILE_COMPLETE_IF_OPLOCKED, sd)
		switch {
		case errors.Is(err, windows.ERROR_SHARING_VIOLATION):
			return 0, errHeld
		case !errors.Is(err, windows.ERROR_OPLOCK_BREAK_IN_PROGRESS):
			return h, err
		case !time.Now().Before(end):
			return 0, errStuck
		}
	}
}

// finish menghapus h, atau mengganti namanya di dalam folder dir (op), lalu menutup h, dan menunggunya paling lama svcWork.
// Kedua hal itu menunggu oplock walau h terbuka tanpa hambatan, dan bila h folder juga oplock pada berkas di dalamnya. Yang
// belum selesai ditinggal di thread-nya sendiri dan selesai begitu pemegangnya pergi. Karena itu op memakai salinan handle dir:
// yang asli bisa sudah ditutup pemanggilnya.
func finish(h, dir windows.Handle, op func(h, dir windows.Handle) error) error {
	dir, err := dupHandle(dir)
	if err != nil {
		windows.CloseHandle(h)
		return err
	}
	done := make(chan error, 1)
	go func() {
		err := op(h, dir)
		windows.CloseHandle(dir)
		windows.CloseHandle(h)
		done <- err
	}()
	select {
	case err := <-done:
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return errHeld // hak menghapusnya sudah ada di h, jadi yang menghalangi pembuka lain: h, isinya, atau dir
		}
		return err
	case <-time.After(time.Until(waitLimit(svcWork))):
		return errStuck
	}
}

func dupHandle(h windows.Handle) (dup windows.Handle, err error) {
	err = windows.DuplicateHandle(windows.CurrentProcess(), h, windows.CurrentProcess(), &dup, 0, false, windows.DUPLICATE_SAME_ACCESS)
	return dup, err
}

// openSvcDir (proses berhak tinggi) memastikan folder data layanan aman, lalu membukanya untuk proses yang log-nya logName.
// note = apa yang diperbaiki. Catatan kebijakan Ctrl+Alt+Del dari versi lama di sana dipindahkan ke sas.
func openSvcDir(logName string, sas sasStore) (d *safeDir, note string, err error) {
	parent, err := openDataParent()
	if err != nil {
		return nil, "", err
	}
	defer windows.CloseHandle(parent)
	o := &svcDirWin{parent: parent, name: filepath.Base(dataDirAll()), logName: logName, sas: sas}
	withBackupRights(func() { note, err = ensureSvcDir(o) })
	if err != nil {
		o.dir.close()
		return nil, "", fmt.Errorf("folder %s tidak bisa dipakai: %w", dataDirAll(), err)
	}
	if note != "" {
		note = fmt.Sprintf("folder %s: %s", dataDirAll(), note)
	}
	return o.dir, note, nil
}

// readSvcDir membuka folder data layanan untuk dibaca aplikasi; nil bila tidak ada atau bukan milik layanan.
func readSvcDir() *safeDir { return openTrustedData(filepath.Base(dataDirAll())) }

// openTrustedData = readSvcDir untuk folder name di ProgramData.
func openTrustedData(name string) *safeDir {
	parent, err := openDataParent()
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(parent)
	h, err := openNow(parent, name, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL, shareAll,
		windows.FILE_OPEN, 0, nil)
	if err != nil {
		return nil
	}
	f, err := factsOf(h)
	if err != nil || !f.trustedDir() {
		windows.CloseHandle(h)
		return nil
	}
	return &safeDir{h: h, svc: true, enc: f.Encrypted}
}

func dataDirExists(name string) bool {
	return pathExists(filepath.Join(filepath.Dir(dataDirAll()), name))
}

// dropDataDir menghapus folder name di ProgramData, bekas layanan dengan nama lain. Folder berisi berkas only dibiarkan bila folder
// atau berkas itu tidak dipercaya: isinya tidak pernah disalin (copyOldData), jadi itu satu-satunya salinan.
func dropDataDir(name, only string) error {
	p := filepath.Join(filepath.Dir(dataDirAll()), name)
	d := openTrustedData(name)
	_, err := d.read(only, 1)
	d.close()
	if (d == nil || errors.As(err, new(notTrusted))) && fileExists(filepath.Join(p, only)) {
		log.Printf("%s dibiarkan: izinnya bukan milik layanan, jadi %s di dalamnya tidak dipakai", p, only)
		return nil
	}
	return os.RemoveAll(p)
}

// openUserDir membuka folder data aplikasi pengguna ini, dibuat bila belum ada; nil bila tidak bisa.
func openUserDir() *safeDir {
	me, err := tokenSID(windows.GetCurrentProcessToken())
	if err != nil {
		return nil
	}
	os.MkdirAll(appDataDir(), 0o755)
	h, err := openFolder(appDataDir(), windows.FILE_LIST_DIRECTORY)
	if err != nil {
		return nil
	}
	return &safeDir{h: h, owner: me}
}

func (d *safeDir) close() {
	if d != nil {
		windows.CloseHandle(d.h)
	}
}

// dup = folder yang sama dengan handle sendiri, untuk goroutine yang masih memakainya sesudah pemilik d menutupnya.
func (d *safeDir) dup() crashDir {
	if d == nil {
		return d
	}
	c := *d
	var err error
	if c.h, err = dupHandle(d.h); err != nil {
		return (*safeDir)(nil)
	}
	return &c
}

// names = nama semua isi folder. Tidak dibatasi: pengguna bisa membanjiri folder lama dengan nama yang urutannya di depan, sampai
// berkas layanan tidak pernah terlihat.
func (d *safeDir) names() []string {
	if d == nil {
		return nil
	}
	dup, err := dupHandle(d.h)
	if err != nil {
		return nil
	}
	f := os.NewFile(uintptr(dup), "")
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	return names
}

// check memeriksa berkas di h. why = kenapa berkas itu tidak dipercaya. err = keadaannya tidak terbaca, jadi belum tentu ada
// yang salah dengannya: tidak dipakai, tapi juga tidak disingkirkan.
func (d *safeDir) check(h windows.Handle) (f svcDirFacts, why, err error) {
	if f, err = stateOf(h); err != nil {
		return f, nil, err
	}
	if d.svc {
		f.Encrypted = f.Encrypted && !d.enc
		return f, f.distrustPrivileged(f.ACL), nil
	}
	return f, f.distrust(d.owner), nil
}

// notTrusted = berkas yang ditolak karena pemilik atau izinnya (check), bukan karena galat dari Windows.
type notTrusted struct{ error }

// open membuka berkas name (disposition seperti openAt), dan menolaknya bila tidak dipercaya. hold = paling lama menunggu oplock.
func (d *safeDir) open(name string, access, share, disposition uint32, hold time.Duration) (windows.Handle, fileFacts, error) {
	if d == nil {
		return 0, fileFacts{}, errors.New("foldernya tidak bisa dipakai")
	}
	var sd *windows.SECURITY_DESCRIPTOR
	if d.svc && disposition == windows.FILE_OPEN_IF {
		// pemilik berkas baru disebut karena pemilik bawaan bisa disetel ke akun Administrator-nya; izinnya tetap warisan folder
		sd, _ = windows.SecurityDescriptorFromString("O:BA")
	}
	h, err := openWithin(hold, d.h, name, access|windows.READ_CONTROL, share, disposition, windows.FILE_NON_DIRECTORY_FILE, sd)
	if err != nil {
		return 0, fileFacts{}, err
	}
	f, why, err := d.check(h)
	if err == nil && why != nil {
		err = notTrusted{why}
	}
	if err != nil {
		windows.CloseHandle(h)
		return 0, fileFacts{}, err
	}
	return h, f.fileFacts, nil
}

// openWrite membuka berkas name untuk ditulis, atau membuatnya. Yang tidak dipercaya disingkirkan dulu, begitu juga yang
// menolak ditulisi walau izinnya benar (mis. ditandai hanya-baca). Yang sehat tapi sedang ditahan program lain dibiarkan.
// Isinya belum diapa-apakan.
func (d *safeDir) openWrite(name string, access, share uint32) (h windows.Handle, err error) {
	// Program yang sebentar lagi menutupnya (mis. antivirus) ditunggu juga bila ia tidak berbagi: tanpa itu proses ini jalan tanpa
	// berkasnya sampai berhenti.
	for end := waitLimit(svcHold); ; time.Sleep(svcHold / 20) {
		h, _, err = d.open(name, access, share, windows.FILE_OPEN_IF, svcHold)
		if err != errHeld || !time.Now().Before(end) {
			break
		}
	}
	if err == nil || errors.Is(err, errStuck) {
		return h, err
	}
	free, kept := d.discard(name, errors.Is(err, windows.ERROR_ACCESS_DENIED))
	if free {
		h, _, err = d.open(name, access, share, windows.FILE_OPEN_IF, svcHold)
	} else if kept != nil && !errors.Is(err, errHeld) {
		err = fmt.Errorf("%w, dan tidak bisa disingkirkan: %w", err, kept)
	}
	return h, err
}

// discard menyingkirkan name bila tidak dipercaya, atau bila refused. free = namanya bebas lagi; err = kenapa tidak bisa
// disingkirkan, nil bila memang dibiarkan. Yang terhapus nama itu sendiri: sasaran tautan tidak disentuh. Folder berisi tidak
// bisa dihapus, jadi diganti namanya.
func (d *safeDir) discard(name string, refused bool) (free bool, err error) {
	if d == nil {
		return false, nil
	}
	withBackupRights(func() {
		var h windows.Handle
		if h, err = openNow(d.h, name, windows.DELETE|windows.READ_CONTROL, shareAll, windows.FILE_OPEN, 0, nil); err != nil {
			free = errors.Is(err, fs.ErrNotExist) // proses layanan lain sudah menyingkirkannya
			return
		}
		if _, why, unread := d.check(h); unread != nil || why == nil && !refused {
			windows.CloseHandle(h)
			return
		}
		err = finish(h, d.h, func(h, dir windows.Handle) error {
			if deleteHandle(h) == nil {
				return nil
			}
			return renameHandle(h, dir, oldName(name), false)
		})
		free = err == nil
	})
	return free, err
}

// oldName = nama baru untuk sesuatu yang disingkirkan.
func oldName(name string) string { return name + ".usang-" + randHex(4) }

// overwrite mengganti seluruh isi berkas name. Berkasnya tidak dihapus dulu supaya program yang sedang membacanya tidak
// menghalangi.
func (d *safeDir) overwrite(name, body string) error {
	h, err := d.openWrite(name, windows.FILE_WRITE_DATA, shareAll)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), name)
	defer f.Close()
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.WriteString(body)
	return err
}

// replace mengganti berkas name dengan body lewat berkas baru yang isinya sudah sampai ke disk: listrik yang padam meninggalkan
// isi yang lama atau yang baru, tidak pernah separuh. Izinnya warisan folder, seperti berkas layanan yang lain.
func (d *safeDir) replace(name, body string) error {
	tmp := name + ".baru"
	h, err := d.openWrite(tmp, windows.FILE_WRITE_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), tmp)
	if err = f.Truncate(0); err == nil {
		_, err = f.WriteString(body)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	for range 20 { // program yang membuka berkas lamanya sebentar (mis. antivirus) bisa menghalangi
		if h, _, err = d.open(tmp, windows.DELETE, shareAll, windows.FILE_OPEN, svcHold); err != nil {
			return err
		}
		if err = finish(h, d.h, func(h, dir windows.Handle) error { return renameHandle(h, dir, name, true) }); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// openLog membuka log name; yang ditulis selalu masuk di akhir berkas, juga bila beberapa proses menulis ke sana.
func (d *safeDir) openLog(name string) (windows.Handle, error) {
	return d.openWrite(name, windows.FILE_APPEND_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
}

// childLog = log name untuk keluaran proses anak: satu-satunya handle di sini yang diwariskan. 0 bila tidak bisa dibuka.
func (d *safeDir) childLog(name string) windows.Handle {
	h, err := d.openLog(name)
	if err != nil {
		return 0
	}
	windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT)
	return h
}

// openCrash membuat berkas crash proses ini. Tanpa FILE_SHARE_DELETE: selama proses ini jalan, berkasnya tidak bisa
// dipindah atau dihapus, dan begitulah collectCrashFiles mengenali proses yang masih hidup.
func (d *safeDir) openCrash(role string) (*os.File, error) {
	name := fmt.Sprintf("crash-%s-%d.txt", role, os.Getpid())
	h, err := d.openWrite(name, windows.FILE_WRITE_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), name)
	if err := f.Truncate(0); err != nil { // sisa proses lain yang nomornya kebetulan sama
		f.Close()
		return nil, err
	}
	return f, nil
}

// size = ukuran berkas name. Yang sedang ditahan oplock tidak ditunggu, supaya berkas titipan tidak menunda pengumpulan crash yang
// asli.
func (d *safeDir) size(name string) (int64, error) {
	h, f, err := d.open(name, 0, shareAll, windows.FILE_OPEN, 0)
	if err != nil {
		return 0, err
	}
	windows.CloseHandle(h)
	return f.Size, nil
}

func (d *safeDir) openRead(name string) (*os.File, error) {
	h, _, err := d.open(name, windows.FILE_READ_DATA, shareAll, windows.FILE_OPEN, svcHold)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), name), nil
}

// read = isi berkas name, paling banyak max byte pertama.
func (d *safeDir) read(name string, max int64) ([]byte, error) {
	f, err := d.openRead(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

// tail = tailText untuk log name.
func (d *safeDir) tail(name string, max int64) string {
	f, err := d.openRead(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	return tailFile(f, max)
}

func (d *safeDir) remove(name string) error {
	h, _, err := d.open(name, windows.DELETE, shareAll, windows.FILE_OPEN, svcHold)
	if err != nil {
		return err
	}
	return finish(h, d.h, func(h, _ windows.Handle) error { return deleteHandle(h) })
}

func (d *safeDir) rename(from, to string) error {
	h, _, err := d.open(from, windows.DELETE, shareAll, windows.FILE_OPEN, svcHold)
	if err != nil {
		return err
	}
	return finish(h, d.h, func(h, dir windows.Handle) error { return renameHandle(h, dir, to, false) })
}

// svcDirWin = svcDirOps di disk; dir = folder yang terakhir dilihat, logName = log proses ini.
type svcDirWin struct {
	parent        windows.Handle
	name, logName string
	dir           *safeDir
	sas           sasStore
}

func (o *svcDirWin) look() (svcDirFacts, error) {
	o.dir.close()
	o.dir = nil
	h, err := openNow(o.parent, o.name, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL|windows.WRITE_DAC, shareAll,
		windows.FILE_OPEN, 0, nil)
	if err != nil {
		return svcDirFacts{}, err
	}
	o.dir = &safeDir{h: h, svc: true}
	f, err := stateOf(h)
	o.dir.enc = f.Encrypted
	if up, err := factsOf(o.parent); err != nil || up.Encrypted {
		f.Encrypted = false // lihat svcDirFacts
	}
	return f, err
}

func (o *svcDirWin) create() error {
	sd, err := windows.SecurityDescriptorFromString(svcDirSDDL)
	if err != nil {
		return err
	}
	// tanpa openNow: yang baru dibuat belum bisa ditahan siapa pun
	h, err := openAt(o.parent, o.name, windows.READ_CONTROL, shareAll, windows.FILE_CREATE, windows.FILE_DIRECTORY_FILE, sd)
	if err == nil {
		windows.CloseHandle(h)
	}
	return err
}

func (o *svcDirWin) migrate() { migrateSASFile(o.dir, o.sas) }

func (o *svcDirWin) tighten() error {
	sd, err := windows.SecurityDescriptorFromString(svcDirSDDL)
	if err != nil {
		return err
	}
	if err := setHandleDACL(o.dir.h, sd); err != nil {
		return err
	}
	// Folder kosong masih bisa dijadikan junction lewat handle yang dibuka pengguna sebelum izinnya diganti; folder berisi tidak,
	// dan log ini tidak bisa ia hapus. Kalau ia sempat mendahului, membuatnya gagal, dan junction-nya terlihat di look berikutnya.
	if h, err := o.dir.openLog(o.logName); err == nil {
		windows.CloseHandle(h)
	}
	return nil
}

func (o *svcDirWin) remove() error {
	h, err := openNow(o.parent, o.name, windows.DELETE, shareAll, windows.FILE_OPEN, 0, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f, err := factsOf(h)
	if err != nil || !sameFile(h, o.dir.h) { // tidak sama = sudah diganti proses lain sejak dilihat
		windows.CloseHandle(h)
		return err
	}
	return finish(h, o.parent, func(h, dir windows.Handle) error {
		if f.link() {
			return deleteHandle(h)
		}
		return renameHandle(h, dir, oldName(o.name), false)
	})
}

// sameFile: kedua handle membuka berkas / folder yang sama.
func sameFile(a, b windows.Handle) bool {
	var x, y windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(a, &x) == nil && windows.GetFileInformationByHandle(b, &y) == nil &&
		x.VolumeSerialNumber == y.VolumeSerialNumber && x.FileIndexHigh == y.FileIndexHigh && x.FileIndexLow == y.FileIndexLow
}

var procGetKernelObjectSecurity = windows.NewLazySystemDLL("advapi32.dll").NewProc("GetKernelObjectSecurity")

// stateOf membaca keadaan berkas / folder di h (dibuka dengan READ_CONTROL) beserta pemilik dan izinnya.
func stateOf(h windows.Handle) (svcDirFacts, error) {
	f, err := factsOf(h)
	if err == nil && f.Owner == "" {
		err = errors.New("pemiliknya tidak terbaca")
	}
	if err != nil {
		return svcDirFacts{}, err
	}
	acl, err := aclOf(h)
	if err != nil {
		return svcDirFacts{}, fmt.Errorf("izinnya tidak terbaca: %w", err)
	}
	return svcDirFacts{f, acl}, nil
}

// aclOf membaca izin yang tersimpan pada h. GetSecurityInfo tidak dipakai karena ia menghitung ulang tanda warisan dan
// perlindungannya dari folder induk.
func aclOf(h windows.Handle) (aclFacts, error) {
	buf := make([]uint64, 8200) // rata 8 byte; satu DACL paling besar 64 KB
	var n uint32
	if r, _, err := procGetKernelObjectSecurity.Call(uintptr(h), windows.DACL_SECURITY_INFORMATION, uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*8), uintptr(unsafe.Pointer(&n))); r == 0 {
		return aclFacts{}, err
	}
	sd := (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&buf[0]))
	ctl, _, err := sd.Control()
	if err != nil {
		return aclFacts{}, err
	}
	dacl, _, err := sd.DACL()
	if err == windows.ERROR_OBJECT_NOT_FOUND || err == nil && dacl == nil {
		return aclFacts{Open: true}, nil
	}
	if err != nil {
		return aclFacts{}, err
	}
	a := aclFacts{Protected: ctl&windows.SE_DACL_PROTECTED != 0}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return aclFacts{}, err
		}
		e := aceFacts{Type: ace.Header.AceType, Flags: ace.Header.AceFlags}
		if e.Type == aceAllow || e.Type == aceDeny { // jenis lain bentuknya beda
			e.Mask, e.SID = uint32(ace.Mask), (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		}
		a.ACEs = append(a.ACEs, e)
	}
	runtime.KeepAlive(buf)
	return a, nil
}

// withBackupRights menjalankan fn dengan hak cadangkan dan pulihkan dinyalakan di thread ini saja. Pemilik folder atau berkas
// bisa memasang izin yang menolak SYSTEM dan Administrators; tanpa hak ini yang seperti itu tidak bisa diperiksa maupun
// disingkirkan.
func withBackupRights(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var t windows.Token
	if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &t) == nil {
		t.Close() // sudah di dalam withBackupRights lain: RevertToSelf di sini mencabut hak pemanggil luarnya
	} else if windows.ImpersonateSelf(windows.SecurityImpersonation) == nil {
		defer windows.RevertToSelf()
		if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, false, &t) == nil {
			for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
				tp := windows.Tokenprivileges{PrivilegeCount: 1}
				tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
				if windows.LookupPrivilegeValue(nil, utf16(name), &tp.Privileges[0].Luid) == nil {
					windows.AdjustTokenPrivileges(t, false, &tp, 0, nil, nil)
				}
			}
			t.Close()
		}
	}
	fn()
}
