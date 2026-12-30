package config

// Folder data layanan (aturannya di svcdir.go) dan folder data aplikasi, dibuka sekali lalu dipakai lewat handle-nya. Path
// folder layanan hanya dipakai di berkas ini, untuk membukanya; semua yang lain bekerja lewat SafeDir.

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

	"fargrip/internal/common"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

func DataDirAll() string { return filepath.Join(os.Getenv("ProgramData"), InstName) }

// SafeDir = satu folder yang terbuka. Berkas di dalamnya dibuka relatif ke handle-nya, tautan tidak diikuti, dan yang
// tidak dipercaya ditolak: apa pun yang kemudian terjadi pada path folder itu, yang disentuh tetap folder ini. nil =
// foldernya tidak bisa dipakai: semua operasinya gagal tanpa menyentuh apa pun.
type SafeDir struct {
	H     windows.Handle
	svc   bool   // folder data layanan: berkasnya juga tidak boleh bisa diubah selain oleh SYSTEM / Administrators
	enc   bool   // folder data layanan yang terenkripsi: berkas buatan layanan di dalamnya juga
	owner string // folder pengguna: pemilik berkas yang juga diterima selain SYSTEM / Administrators
}

// OpenFolder membuka folder p. Tautan di path-nya diikuti seperti biasa: ProgramData dan folder data pengguna memang bisa
// dipindah pemiliknya ke disk lain.
func OpenFolder(p string, access uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, access, winapi.ShareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// OpenDataParent membuka ProgramData sebagai pangkal untuk membuka folder data layanan. Tanpa meminta hak apa pun: yang
// meminta hak baca bisa ditolak, atau harus menunggu, selama pengguna lain membuka ProgramData tanpa berbagi.
func OpenDataParent() (windows.Handle, error) {
	p := filepath.Dir(DataDirAll())
	h, err := OpenFolder(p, 0)
	if err != nil {
		return 0, fmt.Errorf("folder %s tidak bisa dibuka: %w", p, err)
	}
	return h, nil
}

// Oplock = permintaan untuk diberi tahu sebelum berkasnya dibuka, diganti namanya, atau dihapus pihak lain, dan Windows
// menunggu jawabannya: selamanya di Windows Server 2022, 10 detik tiap kali di Windows Server 2025. Pengguna yang hanya boleh
// membaca pun bisa memintanya lalu diam. Ini batas untuk tiap operasi; selagi bersiap, batas bersamanya (prepare) juga berlaku.
const (
	SvcHold = time.Second     // program yang baik (mis. antivirus) melepasnya dalam hitungan milidetik
	SvcWork = 3 * time.Second // disk yang sibuk saat PC baru menyala sendiri sudah bisa butuh lebih dari sedetik
)

// OpenNow = OpenAt yang tidak menunggu oplock lebih lama dari SvcHold.
func OpenNow(dir windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	return openWithin(SvcHold, dir, name, access, share, disposition, options, sd)
}

// openWithin = OpenAt yang menunggu oplock paling lama hold.
func openWithin(hold time.Duration, dir windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	for end := waitLimit(hold); ; time.Sleep(hold / 20) {
		h, err := winapi.OpenAt(dir, name, access, share, disposition, options|windows.FILE_COMPLETE_IF_OPLOCKED, sd)
		switch {
		case errors.Is(err, windows.ERROR_SHARING_VIOLATION):
			return 0, ErrHeld
		case !errors.Is(err, windows.ERROR_OPLOCK_BREAK_IN_PROGRESS):
			return h, err
		case !time.Now().Before(end):
			return 0, ErrStuck
		}
	}
}

// Finish menghapus h, atau mengganti namanya di dalam folder dir (op), lalu menutup h, dan menunggunya paling lama SvcWork.
// Kedua hal itu menunggu oplock walau h terbuka tanpa hambatan, dan bila h folder juga oplock pada berkas di dalamnya. Yang
// belum selesai ditinggal di thread-nya sendiri dan selesai begitu pemegangnya pergi. Karena itu op memakai salinan handle dir:
// yang asli bisa sudah ditutup pemanggilnya.
func Finish(h, dir windows.Handle, op func(h, dir windows.Handle) error) error {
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
			return ErrHeld // hak menghapusnya sudah ada di h, jadi yang menghalangi pembuka lain: h, isinya, atau dir
		}
		return err
	case <-time.After(time.Until(waitLimit(SvcWork))):
		return ErrStuck
	}
}

func dupHandle(h windows.Handle) (dup windows.Handle, err error) {
	err = windows.DuplicateHandle(windows.CurrentProcess(), h, windows.CurrentProcess(), &dup, 0, false, windows.DUPLICATE_SAME_ACCESS)
	return dup, err
}

// OpenSvcDir (proses berhak tinggi) memastikan folder data layanan aman, lalu membukanya untuk proses yang log-nya logName.
// note = apa yang diperbaiki. Catatan kebijakan Ctrl+Alt+Del dari versi lama di sana dipindahkan ke sas.
func OpenSvcDir(logName string, sas sasStore) (d *SafeDir, note string, err error) {
	parent, err := OpenDataParent()
	if err != nil {
		return nil, "", err
	}
	defer windows.CloseHandle(parent)
	o := &SvcDirWin{Parent: parent, Name: filepath.Base(DataDirAll()), logName: logName, sas: sas}
	WithBackupRights(func() { note, err = ensureSvcDir(o) })
	if err != nil {
		o.Dir.Close()
		return nil, "", fmt.Errorf("folder %s tidak bisa dipakai: %w", DataDirAll(), err)
	}
	if note != "" {
		note = fmt.Sprintf("folder %s: %s", DataDirAll(), note)
	}
	return o.Dir, note, nil
}

// ReadSvcDir membuka folder data layanan untuk dibaca aplikasi; nil bila tidak ada atau bukan milik layanan.
func ReadSvcDir() *SafeDir { return OpenTrustedData(filepath.Base(DataDirAll())) }

// OpenTrustedData = ReadSvcDir untuk folder name di ProgramData.
func OpenTrustedData(name string) *SafeDir {
	parent, err := OpenDataParent()
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(parent)
	h, err := OpenNow(parent, name, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL, winapi.ShareAll,
		windows.FILE_OPEN, 0, nil)
	if err != nil {
		return nil
	}
	f, err := winapi.FactsOf(h)
	if err != nil || !f.TrustedDir() {
		windows.CloseHandle(h)
		return nil
	}
	return &SafeDir{H: h, svc: true, enc: f.Encrypted}
}

func DataDirExists(name string) bool {
	return common.PathExists(filepath.Join(filepath.Dir(DataDirAll()), name))
}

// DropDataDir menghapus folder name di ProgramData, bekas layanan dengan nama lain. Folder berisi berkas only dibiarkan bila folder
// atau berkas itu tidak dipercaya: isinya tidak pernah disalin (CopyOldData), jadi itu satu-satunya salinan.
func DropDataDir(name, only string) error {
	p := filepath.Join(filepath.Dir(DataDirAll()), name)
	d := OpenTrustedData(name)
	_, err := d.Read(only, 1)
	d.Close()
	if (d == nil || errors.As(err, new(NotTrusted))) && common.FileExists(filepath.Join(p, only)) {
		log.Printf("%s dibiarkan: izinnya bukan milik layanan, jadi %s di dalamnya tidak dipakai", p, only)
		return nil
	}
	return os.RemoveAll(p)
}

// OpenUserDir membuka folder data aplikasi pengguna ini, dibuat bila belum ada; nil bila tidak bisa.
func OpenUserDir() *SafeDir {
	me, err := winapi.TokenSID(windows.GetCurrentProcessToken())
	if err != nil {
		return nil
	}
	os.MkdirAll(AppDataDir(), 0o755)
	h, err := OpenFolder(AppDataDir(), windows.FILE_LIST_DIRECTORY)
	if err != nil {
		return nil
	}
	return &SafeDir{H: h, owner: me}
}

func (d *SafeDir) Close() {
	if d != nil {
		windows.CloseHandle(d.H)
	}
}

// Dup = folder yang sama dengan handle sendiri, untuk goroutine yang masih memakainya sesudah pemilik d menutupnya.
func (d *SafeDir) Dup() common.CrashDir {
	if d == nil {
		return d
	}
	c := *d
	var err error
	if c.H, err = dupHandle(d.H); err != nil {
		return (*SafeDir)(nil)
	}
	return &c
}

// Names = nama semua isi folder. Tidak dibatasi: pengguna bisa membanjiri folder lama dengan nama yang urutannya di depan, sampai
// berkas layanan tidak pernah terlihat.
func (d *SafeDir) Names() []string {
	if d == nil {
		return nil
	}
	dup, err := dupHandle(d.H)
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
func (d *SafeDir) check(h windows.Handle) (f svcDirFacts, why, err error) {
	if f, err = stateOf(h); err != nil {
		return f, nil, err
	}
	if d.svc {
		f.Encrypted = f.Encrypted && !d.enc
		return f, f.DistrustPrivileged(f.ACL), nil
	}
	return f, f.Distrust(d.owner), nil
}

// NotTrusted = berkas yang ditolak karena pemilik atau izinnya (check), bukan karena galat dari Windows.
type NotTrusted struct{ error }

// open membuka berkas name (disposition seperti OpenAt), dan menolaknya bila tidak dipercaya. hold = paling lama menunggu oplock.
func (d *SafeDir) open(name string, access, share, disposition uint32, hold time.Duration) (windows.Handle, winapi.FileFacts, error) {
	if d == nil {
		return 0, winapi.FileFacts{}, errors.New("foldernya tidak bisa dipakai")
	}
	var sd *windows.SECURITY_DESCRIPTOR
	if d.svc && disposition == windows.FILE_OPEN_IF {
		// pemilik berkas baru disebut karena pemilik bawaan bisa disetel ke akun Administrator-nya; izinnya tetap warisan folder
		sd, _ = windows.SecurityDescriptorFromString("O:BA")
	}
	h, err := openWithin(hold, d.H, name, access|windows.READ_CONTROL, share, disposition, windows.FILE_NON_DIRECTORY_FILE, sd)
	if err != nil {
		return 0, winapi.FileFacts{}, err
	}
	f, why, err := d.check(h)
	if err == nil && why != nil {
		err = NotTrusted{why}
	}
	if err != nil {
		windows.CloseHandle(h)
		return 0, winapi.FileFacts{}, err
	}
	return h, f.FileFacts, nil
}

// OpenWrite membuka berkas name untuk ditulis, atau membuatnya. Yang tidak dipercaya disingkirkan dulu, begitu juga yang
// menolak ditulisi walau izinnya benar (mis. ditandai hanya-baca). Yang sehat tapi sedang ditahan program lain dibiarkan.
// Isinya belum diapa-apakan.
func (d *SafeDir) OpenWrite(name string, access, share uint32) (h windows.Handle, err error) {
	// Program yang sebentar lagi menutupnya (mis. antivirus) ditunggu juga bila ia tidak berbagi: tanpa itu proses ini jalan tanpa
	// berkasnya sampai berhenti.
	for end := waitLimit(SvcHold); ; time.Sleep(SvcHold / 20) {
		h, _, err = d.open(name, access, share, windows.FILE_OPEN_IF, SvcHold)
		if err != ErrHeld || !time.Now().Before(end) {
			break
		}
	}
	if err == nil || errors.Is(err, ErrStuck) {
		return h, err
	}
	free, kept := d.Discard(name, errors.Is(err, windows.ERROR_ACCESS_DENIED))
	if free {
		h, _, err = d.open(name, access, share, windows.FILE_OPEN_IF, SvcHold)
	} else if kept != nil && !errors.Is(err, ErrHeld) {
		err = fmt.Errorf("%w, dan tidak bisa disingkirkan: %w", err, kept)
	}
	return h, err
}

// Discard menyingkirkan name bila tidak dipercaya, atau bila refused. free = namanya bebas lagi; err = kenapa tidak bisa
// disingkirkan, nil bila memang dibiarkan. Yang terhapus nama itu sendiri: sasaran tautan tidak disentuh. Folder berisi tidak
// bisa dihapus, jadi diganti namanya.
func (d *SafeDir) Discard(name string, refused bool) (free bool, err error) {
	if d == nil {
		return false, nil
	}
	WithBackupRights(func() {
		var h windows.Handle
		if h, err = OpenNow(d.H, name, windows.DELETE|windows.READ_CONTROL, winapi.ShareAll, windows.FILE_OPEN, 0, nil); err != nil {
			free = errors.Is(err, fs.ErrNotExist) // proses layanan lain sudah menyingkirkannya
			return
		}
		if _, why, unread := d.check(h); unread != nil || why == nil && !refused {
			windows.CloseHandle(h)
			return
		}
		err = Finish(h, d.H, func(h, dir windows.Handle) error {
			if winapi.DeleteHandle(h) == nil {
				return nil
			}
			return winapi.RenameHandle(h, dir, oldName(name), false)
		})
		free = err == nil
	})
	return free, err
}

// oldName = nama baru untuk sesuatu yang disingkirkan.
func oldName(name string) string { return name + ".usang-" + common.RandHex(4) }

// Overwrite mengganti seluruh isi berkas name. Berkasnya tidak dihapus dulu supaya program yang sedang membacanya tidak
// menghalangi.
func (d *SafeDir) Overwrite(name, body string) error {
	h, err := d.OpenWrite(name, windows.FILE_WRITE_DATA, winapi.ShareAll)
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

// Replace mengganti berkas name dengan body lewat berkas baru yang isinya sudah sampai ke disk: listrik yang padam meninggalkan
// isi yang lama atau yang baru, tidak pernah separuh. Izinnya warisan folder, seperti berkas layanan yang lain.
func (d *SafeDir) Replace(name, body string) error {
	tmp := name + ".baru"
	h, err := d.OpenWrite(tmp, windows.FILE_WRITE_DATA, windows.FILE_SHARE_READ)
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
		if h, _, err = d.open(tmp, windows.DELETE, winapi.ShareAll, windows.FILE_OPEN, SvcHold); err != nil {
			return err
		}
		if err = Finish(h, d.H, func(h, dir windows.Handle) error { return winapi.RenameHandle(h, dir, name, true) }); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// OpenLog membuka log name; yang ditulis selalu masuk di akhir berkas, juga bila beberapa proses menulis ke sana.
func (d *SafeDir) OpenLog(name string) (windows.Handle, error) {
	return d.OpenWrite(name, windows.FILE_APPEND_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
}

// ChildLog = log name untuk keluaran proses anak: satu-satunya handle di sini yang diwariskan. 0 bila tidak bisa dibuka.
func (d *SafeDir) ChildLog(name string) windows.Handle {
	h, err := d.OpenLog(name)
	if err != nil {
		return 0
	}
	windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT)
	return h
}

// OpenCrash membuat berkas crash proses ini. Tanpa FILE_SHARE_DELETE: selama proses ini jalan, berkasnya tidak bisa
// dipindah atau dihapus, dan begitulah collectCrashFiles mengenali proses yang masih hidup.
func (d *SafeDir) OpenCrash(role string) (*os.File, error) {
	name := fmt.Sprintf("crash-%s-%d.txt", role, os.Getpid())
	h, err := d.OpenWrite(name, windows.FILE_WRITE_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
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

// Size = ukuran berkas name. Yang sedang ditahan oplock tidak ditunggu, supaya berkas titipan tidak menunda pengumpulan crash yang
// asli.
func (d *SafeDir) Size(name string) (int64, error) {
	h, f, err := d.open(name, 0, winapi.ShareAll, windows.FILE_OPEN, 0)
	if err != nil {
		return 0, err
	}
	windows.CloseHandle(h)
	return f.Size, nil
}

func (d *SafeDir) openRead(name string) (*os.File, error) {
	h, _, err := d.open(name, windows.FILE_READ_DATA, winapi.ShareAll, windows.FILE_OPEN, SvcHold)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), name), nil
}

// Read = isi berkas name, paling banyak max byte pertama.
func (d *SafeDir) Read(name string, max int64) ([]byte, error) {
	f, err := d.openRead(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

// Tail = tailText untuk log name.
func (d *SafeDir) Tail(name string, max int64) string {
	f, err := d.openRead(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	return common.TailFile(f, max)
}

func (d *SafeDir) Remove(name string) error {
	h, _, err := d.open(name, windows.DELETE, winapi.ShareAll, windows.FILE_OPEN, SvcHold)
	if err != nil {
		return err
	}
	return Finish(h, d.H, func(h, _ windows.Handle) error { return winapi.DeleteHandle(h) })
}

func (d *SafeDir) Rename(from, to string) error {
	h, _, err := d.open(from, windows.DELETE, winapi.ShareAll, windows.FILE_OPEN, SvcHold)
	if err != nil {
		return err
	}
	return Finish(h, d.H, func(h, dir windows.Handle) error { return winapi.RenameHandle(h, dir, to, false) })
}

// SvcDirWin = svcDirOps di disk; dir = folder yang terakhir dilihat, logName = log proses ini.
type SvcDirWin struct {
	Parent        windows.Handle
	Name, logName string
	Dir           *SafeDir
	sas           sasStore
}

func (o *SvcDirWin) Look() (svcDirFacts, error) {
	o.Dir.Close()
	o.Dir = nil
	h, err := OpenNow(o.Parent, o.Name, windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL|windows.WRITE_DAC, winapi.ShareAll,
		windows.FILE_OPEN, 0, nil)
	if err != nil {
		return svcDirFacts{}, err
	}
	o.Dir = &SafeDir{H: h, svc: true}
	f, err := stateOf(h)
	o.Dir.enc = f.Encrypted
	if up, err := winapi.FactsOf(o.Parent); err != nil || up.Encrypted {
		f.Encrypted = false // lihat svcDirFacts
	}
	return f, err
}

func (o *SvcDirWin) create() error {
	sd, err := windows.SecurityDescriptorFromString(SvcDirSDDL)
	if err != nil {
		return err
	}
	// tanpa OpenNow: yang baru dibuat belum bisa ditahan siapa pun
	h, err := winapi.OpenAt(o.Parent, o.Name, windows.READ_CONTROL, winapi.ShareAll, windows.FILE_CREATE, windows.FILE_DIRECTORY_FILE, sd)
	if err == nil {
		windows.CloseHandle(h)
	}
	return err
}

func (o *SvcDirWin) migrate() { MigrateSASFile(o.Dir, o.sas) }

func (o *SvcDirWin) tighten() error {
	sd, err := windows.SecurityDescriptorFromString(SvcDirSDDL)
	if err != nil {
		return err
	}
	if err := winapi.SetHandleDACL(o.Dir.H, sd); err != nil {
		return err
	}
	// Folder kosong masih bisa dijadikan junction lewat handle yang dibuka pengguna sebelum izinnya diganti; folder berisi tidak,
	// dan log ini tidak bisa ia hapus. Kalau ia sempat mendahului, membuatnya gagal, dan junction-nya terlihat di look berikutnya.
	if h, err := o.Dir.OpenLog(o.logName); err == nil {
		windows.CloseHandle(h)
	}
	return nil
}

func (o *SvcDirWin) Remove() error {
	h, err := OpenNow(o.Parent, o.Name, windows.DELETE, winapi.ShareAll, windows.FILE_OPEN, 0, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f, err := winapi.FactsOf(h)
	if err != nil || !SameFile(h, o.Dir.H) { // tidak sama = sudah diganti proses lain sejak dilihat
		windows.CloseHandle(h)
		return err
	}
	return Finish(h, o.Parent, func(h, dir windows.Handle) error {
		if f.Link() {
			return winapi.DeleteHandle(h)
		}
		return winapi.RenameHandle(h, dir, oldName(o.Name), false)
	})
}

// SameFile: kedua handle membuka berkas / folder yang sama.
func SameFile(a, b windows.Handle) bool {
	var x, y windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(a, &x) == nil && windows.GetFileInformationByHandle(b, &y) == nil &&
		x.VolumeSerialNumber == y.VolumeSerialNumber && x.FileIndexHigh == y.FileIndexHigh && x.FileIndexLow == y.FileIndexLow
}

var procGetKernelObjectSecurity = windows.NewLazySystemDLL("advapi32.dll").NewProc("GetKernelObjectSecurity")

// stateOf membaca keadaan berkas / folder di h (dibuka dengan READ_CONTROL) beserta pemilik dan izinnya.
func stateOf(h windows.Handle) (svcDirFacts, error) {
	f, err := winapi.FactsOf(h)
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
func aclOf(h windows.Handle) (winapi.AclFacts, error) {
	buf := make([]uint64, 8200) // rata 8 byte; satu DACL paling besar 64 KB
	var n uint32
	if r, _, err := procGetKernelObjectSecurity.Call(uintptr(h), windows.DACL_SECURITY_INFORMATION, uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*8), uintptr(unsafe.Pointer(&n))); r == 0 {
		return winapi.AclFacts{}, err
	}
	sd := (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&buf[0]))
	ctl, _, err := sd.Control()
	if err != nil {
		return winapi.AclFacts{}, err
	}
	dacl, _, err := sd.DACL()
	if err == windows.ERROR_OBJECT_NOT_FOUND || err == nil && dacl == nil {
		return winapi.AclFacts{Open: true}, nil
	}
	if err != nil {
		return winapi.AclFacts{}, err
	}
	a := winapi.AclFacts{Protected: ctl&windows.SE_DACL_PROTECTED != 0}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return winapi.AclFacts{}, err
		}
		e := winapi.AceFacts{Type: ace.Header.AceType, Flags: ace.Header.AceFlags}
		if e.Type == winapi.AceAllow || e.Type == winapi.AceDeny { // jenis lain bentuknya beda
			e.Mask, e.SID = uint32(ace.Mask), (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		}
		a.ACEs = append(a.ACEs, e)
	}
	runtime.KeepAlive(buf)
	return a, nil
}

// WithBackupRights menjalankan fn dengan hak cadangkan dan pulihkan dinyalakan di thread ini saja. Pemilik folder atau berkas
// bisa memasang izin yang menolak SYSTEM dan Administrators; tanpa hak ini yang seperti itu tidak bisa diperiksa maupun
// disingkirkan.
func WithBackupRights(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var t windows.Token
	if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &t) == nil {
		t.Close() // sudah di dalam WithBackupRights lain: RevertToSelf di sini mencabut hak pemanggil luarnya
	} else if windows.ImpersonateSelf(windows.SecurityImpersonation) == nil {
		defer windows.RevertToSelf()
		if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, false, &t) == nil {
			for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
				tp := windows.Tokenprivileges{PrivilegeCount: 1}
				tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
				if windows.LookupPrivilegeValue(nil, winapi.Utf16(name), &tp.Privileges[0].Luid) == nil {
					windows.AdjustTokenPrivileges(t, false, &tp, 0, nil, nil)
				}
			}
			t.Close()
		}
	}
	fn()
}
