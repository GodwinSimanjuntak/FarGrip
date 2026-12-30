package main

// Folder data layanan, C:\ProgramData\FarGrip: log, berkas crash, dan hasil pemasangan. Ditulis proses SYSTEM /
// Administrator, dibaca aplikasi. Di sini aturannya, supaya dites juga di Linux; Win32-nya di svcdir_windows.go.
//
// Siapa pun di PC boleh membuat folder di ProgramData, jadi folder dengan nama itu bisa saja buatan pengguna biasa atau
// tautan ke tempat lain. Setiap proses berhak tinggi memeriksanya lewat handle, memperbaikinya bila perlu, lalu hanya
// bekerja lewat handle yang sudah diperiksa itu:
//
//	milik SYSTEM / Administrators, izinnya utuh             dipakai
//	milik SYSTEM / Administrators, izinnya longgar (mis.    izinnya dipasang lagi di tempat, isinya tetap
//	peninggalan versi lama) atau menolak layanan
//	tautan, milik orang lain, izinnya bisa ia ubah, atau    disingkirkan, lalu dibuat baru
//	terenkripsi
//
// Folder milik orang lain tidak pernah diambil alih di tempat: lewat handle lamanya, pemiliknya masih bisa melonggarkan
// izinnya lagi.
//
// Kalau foldernya tidak bisa diperbaiki (mis. sedang ditahan program pengguna), folder itu tidak dipakai sama sekali,
// sebabnya ditulis ke Event Log Windows, dan layanan tetap jalan. Menolak jalan berarti pengguna biasa bisa mematikan akses
// layar kunci hanya dengan membuat satu folder, sedangkan layanan tanpa log tidak berbahaya. Sesudah PC dimulai ulang,
// layanan memperbaikinya sebelum ada yang masuk ke Windows. Karena alasan yang sama, menyiapkan folder dan berkasnya punya satu
// batas waktu untuk semuanya (prepare).
//
// Proses tanpa hak Administrator hanya membaca folder ini. Log dan kabar pemasangannya ada di folder data penggunanya.

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync/atomic"
	"time"
)

// svcDirSDDL = pemilik dan izin folder data layanan: SYSTEM dan Administrators penuh, Users hanya membaca. Izinnya
// diwariskan ke isinya, dan tidak ikut berubah menurut ProgramData (P).
const svcDirSDDL = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"

const sidUsers = "S-1-5-32-545" // grup Users

// hak berkas / folder dan tanda ACE (winnt.h)
const (
	aclRead        = 0x1200A9 // FILE_GENERIC_READ | FILE_GENERIC_EXECUTE
	aclAdd         = 0x116    // FILE_ADD_FILE | FILE_ADD_SUBDIRECTORY | FILE_WRITE_EA | FILE_WRITE_ATTRIBUTES
	aclFull        = 0x1F01FF // FILE_ALL_ACCESS
	aceAllow       = 0x0      // ACCESS_ALLOWED_ACE_TYPE
	aceDeny        = 0x1      // ACCESS_DENIED_ACE_TYPE
	aceToKids      = 0x3      // OBJECT_INHERIT_ACE | CONTAINER_INHERIT_ACE
	aceInheritOnly = 0x8      // INHERIT_ONLY_ACE: hanya untuk isinya, bukan untuk folder itu sendiri
)

var (
	// errHeld: berkas atau foldernya sedang dibuka program lain
	errHeld = errors.New("sedang dipakai program lain")
	// errStuck: begitu juga, tapi baru ketahuan sesudah ditunggu, jadi menunggunya sekali lagi tidak menolong
	errStuck = fmt.Errorf("%w dan tidak kunjung dilepas", errHeld)
)

var (
	// svcPrep = paling lama proses layanan menunggu program lain sebelum mulai melayani. Windows menganggap layanan gagal mulai bila
	// dalam 30 detik belum melapor.
	svcPrep = 5 * time.Second
	prepEnd atomic.Pointer[time.Time] // kapan persiapan yang sedang jalan harus selesai; nil = tidak sedang bersiap
)

// prepare memulai persiapan proses ini, yaitu semua yang dibuka sebelum ia melayani apa pun; panggil done sesudahnya. Selama itu
// semua yang menunggu program lain berbagi satu batas waktu (waitLimit). Batas untuk tiap operasi saja tidak cukup: pengguna yang
// melepas berkasnya sesaat sebelum batas itu, berkali-kali atau di banyak berkas, menumpuk waktu tunggunya.
func prepare() (done func()) {
	end := time.Now().Add(svcPrep)
	if !prepEnd.CompareAndSwap(nil, &end) {
		return func() {} // bagian dari persiapan yang sudah jalan
	}
	return func() { prepEnd.Store(nil) }
}

// waitLimit = sampai kapan menunggu sesuatu yang biasanya ditunggu paling lama limit.
func waitLimit(limit time.Duration) time.Time {
	end := time.Now().Add(limit)
	if p := prepEnd.Load(); p != nil && p.Before(end) {
		return *p
	}
	return end
}

// aceFacts = satu baris izin.
type aceFacts struct {
	Type, Flags uint8
	Mask        uint32
	SID         string
}

// aclFacts = daftar izin (DACL) yang tersimpan pada satu berkas / folder.
type aclFacts struct {
	Open      bool // tanpa DACL: siapa pun boleh apa pun
	Protected bool // tidak ikut berubah menurut folder induknya
	ACEs      []aceFacts
}

// others = hak pihak selain SYSTEM / Administrators: self pada berkas / folder itu sendiri, kids pada isi yang dibuat
// di dalamnya nanti.
func (a aclFacts) others() (self, kids uint32) {
	if a.Open {
		return aclFull, aclFull
	}
	for _, e := range a.ACEs {
		m := fileRights(e.Mask)
		switch {
		case e.Type == aceDeny || e.Type == aceAllow && sidPrivileged(e.SID):
			continue
		case e.Type != aceAllow:
			m = aclFull // jenis lain (mis. bersyarat) tidak diartikan
		}
		if e.Flags&aceInheritOnly == 0 {
			self |= m
		}
		if e.Flags&aceToKids != 0 {
			kids |= m
		}
	}
	return self, kids
}

// gives: sid mendapat semua hak want pada berkas / folder itu sendiri, dan bila kids juga pada isinya nanti.
func (a aclFacts) gives(sid string, want uint32, kids bool) bool {
	return slices.ContainsFunc(a.ACEs, func(e aceFacts) bool {
		return e.Type == aceAllow && e.SID == sid && fileRights(e.Mask)&want == want && e.Flags&aceInheritOnly == 0 &&
			(!kids || e.Flags&aceToKids == aceToKids)
	})
}

// serves: SYSTEM dan Administrators sama-sama boleh apa pun. Larangan untuk siapa pun membatalkannya, karena grup yang
// dilarang bisa memuat mereka juga.
func (a aclFacts) serves(kids bool) bool {
	return a.gives(sidSystem, aclFull, kids) && a.gives(sidAdmins, aclFull, kids) &&
		!slices.ContainsFunc(a.ACEs, func(e aceFacts) bool { return e.Type == aceDeny })
}

// fileRights mengganti hak generik (GENERIC_READ, …) dengan hak berkas yang diwakilinya.
func fileRights(m uint32) uint32 {
	for _, g := range [...]struct{ generic, rights uint32 }{
		{1 << 31, 0x120089}, {1 << 30, 0x120116}, {1 << 29, 0x1200A0}, {1 << 28, aclFull},
	} {
		if m&g.generic != 0 {
			m = m&^g.generic | g.rights
		}
	}
	return m
}

// distrustPrivileged = distrust untuk berkas di folder data layanan: izinnya juga harus seperti berkas buatan layanan.
// Pemiliknya saja belum cukup, karena pengguna biasa bisa memindahkan berkas milik Administrators yang boleh ia ubah ke
// folder peninggalan versi lama. Kalau izinnya ia rapikan dulu, berkas itu tidak bisa dibedakan lagi dari buatan layanan,
// jadi isinya tetap tidak boleh dianggap pasti benar.
func (f fileFacts) distrustPrivileged(acl aclFacts) error {
	if err := f.distrust(); err != nil {
		return err
	}
	if f.Encrypted {
		return errors.New("terenkripsi")
	}
	if self, _ := acl.others(); self&^aclRead != 0 {
		return errors.New("bisa diubah pengguna biasa")
	}
	if !acl.serves(false) {
		return errors.New("izinnya menolak SYSTEM atau Administrators")
	}
	return nil
}

// trustedDir: folder biasa milik SYSTEM / Administrators.
func (f fileFacts) trustedDir() bool { return f.Dir && !f.Reparse && sidPrivileged(f.Owner) }

// svcDirFacts = keadaan folder data layanan atau berkas di dalamnya, dibaca dari handle-nya. Encrypted di sini hanya bila folder
// induknya sendiri tidak terenkripsi: selain itu penggantinya pun akan terenkripsi, jadi menyingkirkannya tidak menolong.
type svcDirFacts struct {
	fileFacts
	ACL aclFacts
}

type svcDirAct int

const (
	svcDirUse     svcDirAct = iota // dipakai apa adanya
	svcDirTighten                  // izinnya diganti svcDirSDDL di tempat
	svcDirReplace                  // disingkirkan, lalu dibuat baru
)

// judge memutuskan apa yang harus dilakukan pada folder yang sudah ada, dan kenapa. Izin yang kurang sama buruknya dengan
// yang longgar: tanpa hak penuh untuk layanan atau hak baca untuk aplikasi, log dan kabar pemasangan hilang untuk seterusnya.
func (f svcDirFacts) judge() (svcDirAct, error) {
	self, kids := f.ACL.others()
	switch {
	case f.Reparse:
		return svcDirReplace, errors.New("berupa tautan (junction / symlink)")
	case !f.Dir:
		return svcDirReplace, errors.New("bukan folder")
	case !f.trustedDir():
		return svcDirReplace, fmt.Errorf("pemiliknya %s, bukan SYSTEM atau Administrators", f.Owner)
	case self&^(aclRead|aclAdd) != 0:
		return svcDirReplace, errors.New("bisa dihapus atau diubah izinnya oleh pengguna biasa")
	case f.Encrypted: // siapa pun yang boleh menambah berkas di folder versi lama bisa menyetelnya, dan itu tidak hilang bersama izinnya
		return svcDirReplace, errors.New("terenkripsi, jadi isinya hanya terbaca akun yang membuatnya")
	case !f.ACL.Protected || (self|kids)&^aclRead != 0 || !f.ACL.serves(true) || !f.ACL.gives(sidUsers, aclRead, true):
		return svcDirTighten, errors.New("izinnya bukan izin yang dipasang layanan")
	}
	return svcDirUse, nil
}

// svcDirOps = tindakan ensureSvcDir di disk (svcdir_windows.go; tes memakai tiruan). Selain look dan create, semuanya
// mengenai folder yang terakhir dilihat.
type svcDirOps interface {
	// look melihat apa pun yang memakai nama itu, tautannya tidak diikuti; fs.ErrNotExist bila belum ada. Galat lain =
	// keadaannya tidak terbaca, jadi belum tentu ada yang salah dengannya.
	look() (svcDirFacts, error)
	create() error  // folder baru dengan svcDirSDDL; fs.ErrExist bila namanya sudah dipakai
	migrate()       // pindahkan catatan versi lama yang masih berlaku ke tempat barunya
	tighten() error // pasang izin svcDirSDDL di tempat, dan pastikan foldernya tidak kosong
	remove() error  // tautan dihapus, selain itu diganti namanya
}

const svcDirTries = 10

// svcDirPause = jeda sebelum mencoba lagi: handle proses yang baru dihentikan bisa belum tertutup.
var svcDirPause = 300 * time.Millisecond

// ensureSvcDir memastikan folder data layanan ada dan aman; folder yang terakhir dilihat boleh dipakai hanya bila err nil.
// note = apa yang diperbaiki, "" bila tidak ada.
func ensureSvcDir(o svcDirOps) (note string, err error) {
	migrated := false
	for i := 0; ; i++ {
		f, unseen := o.look()
		if unseen == nil {
			// berkas SYSTEM di folder milik orang lain tidak dipakai: izin warisan folder itu bisa memberi pemiliknya hak mengubah isinya
			if f.trustedDir() && !migrated {
				o.migrate()
				migrated = true
			}
			if act, _ := f.judge(); act == svcDirUse {
				return note, nil
			}
		}
		if i == svcDirTries { // baru sesudah dilihat: perbaikan yang terakhir pun bisa berhasil
			if err == nil {
				err = errors.New("terus diubah program lain")
			}
			return "", err
		}
		switch {
		case errors.Is(unseen, fs.ErrNotExist):
			err = o.create()
		case unseen != nil:
			err = unseen
		default:
			var fixed string
			if fixed, err = fixSvcDir(o, f); fixed != "" {
				note = fixed
			}
		}
		switch {
		case errors.Is(err, fs.ErrExist): // orang lain mendahului: dilihat lagi seperti folder lain
			err = nil
		case errors.Is(err, errStuck):
			return "", err
		case err != nil:
			time.Sleep(time.Until(waitLimit(svcDirPause)))
		}
	}
}

// fixSvcDir memperbaiki folder yang baru dilihat dan tidak bisa dipakai apa adanya. note = apa yang diperbaiki.
func fixSvcDir(o svcDirOps, f svcDirFacts) (note string, err error) {
	act, why := f.judge()
	if act == svcDirTighten {
		if err = o.tighten(); err == nil {
			return "izinnya diperbaiki", nil
		}
		why = fmt.Errorf("izinnya tidak bisa diperbaiki: %w", err)
	}
	if err = o.remove(); err != nil {
		return "", fmt.Errorf("%w, dan tidak bisa disingkirkan: %w", why, err)
	}
	return "dibuat baru, yang lama " + why.Error(), o.create()
}

// svcLogMsg = kabar bahwa log tidak bisa dibuka. Mulai ulang PC disarankan hanya bila ada program yang menahannya: sebab
// lain tidak selesai dengan itu.
func svcLogMsg(err error) string {
	hint := ""
	if errors.Is(err, errHeld) {
		hint = " Dicoba lagi setiap kali layanan mulai; kalau tetap begitu, mulai ulang PC ini."
	}
	return fmt.Sprintf("Log tidak bisa ditulis, jadi FarGrip jalan tanpa log.%s Sebabnya: %v", hint, err)
}
