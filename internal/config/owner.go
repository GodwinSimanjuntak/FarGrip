package config

// Pemilik akses tanpa pengawasan: siapa yang dilayani host SYSTEM, siapa yang boleh mengisi identitasnya, dan siapa yang
// dicatat saat layanan dipasang. Aturannya di sini supaya dites juga di Linux; pembacaan Win32-nya di owner_windows.go, dan
// host.json di disk di unattended_windows.go.
//
// Host SYSTEM memakai ID dan password pemiliknya, sedangkan yang tampil di layar milik siapa pun yang sedang masuk ke Windows
// di PC itu. Jadi ia hanya melayani layar login (belum ada yang masuk) dan sesi Windows pemiliknya sendiri. Sesi orang lain
// tertutup, juga selama terkunci: orang itu bisa saja Administrator, sedangkan pemiliknya pengguna biasa.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/winapi"
)

// ConsoleUser = siapa yang sedang masuk ke Windows di layar PC ini. Nilai kosongnya "tidak terbaca", bukan layar login: yang tidak
// diketahui tidak dilayani.
type ConsoleUser struct {
	Nobody bool // layar login: belum ada yang masuk
	SID    string
	Locked bool  // terkunci, atau tidak diketahui
	Err    error // tidak terbaca; isian lain tidak berarti
}

// Alasan penolakan host SYSTEM untuk pengontrol; kalimatnya di REASONS (web/app.js).
const (
	DenyOther  = "other-user" // yang sedang masuk ke Windows bukan pemilik, atau pemiliknya belum tercatat
	DenyNoUser = "no-user"    // hanya Terminal: belum ada yang masuk
	DenyLocked = "locked"     // hanya Terminal
	DenyUnread = "internal"   // yang sedang masuk tidak terbaca; pengontrol boleh mencoba lagi
)

// TermDenied = kalimat yang sama untuk jendela terminal yang sudah terbuka: di sana host sendiri yang mengirim kalimatnya.
var TermDenied = map[string]string{
	DenyOther:  "Yang sedang masuk ke Windows di PC itu bukan pemilik FarGrip di sana, jadi PC itu belum bisa diremote. Coba lagi setelah orang itu keluar dari Windows.",
	DenyNoUser: "Belum ada yang login di PC itu, jadi terminal belum bisa dibuka. Sambungkan Remote untuk login dulu.",
	DenyLocked: "PC itu sedang terkunci, jadi terminal belum bisa dibuka. Sambungkan Remote, buka kuncinya, lalu coba lagi.",
	DenyUnread: "PC itu gagal memulai sesi. Coba lagi; kalau terus terjadi, buka ulang FarGrip di PC itu.",
}

// Deny = alasan host SYSTEM milik owner tidak melayani PC ini sekarang; "" = boleh.
func (c ConsoleUser) Deny(owner string) string {
	switch {
	case c.Err != nil || !c.Nobody && c.SID == "":
		return DenyUnread
	case c.Nobody || c.SID == owner:
		return ""
	}
	return DenyOther
}

// DenyTerm = deny untuk Terminal, yang menjalankan perintah sebagai orang yang sedang masuk (term_windows.go).
func (c ConsoleUser) DenyTerm(owner string) string {
	switch why := c.Deny(owner); {
	case why != "":
		return why
	case c.Nobody:
		return DenyNoUser
	case c.Locked:
		return DenyLocked
	}
	return ""
}

// SysHostWhy = kenapa layanan tidak menjalankan host SYSTEM sekarang (untuk log); "" = dijalankan. identity = kenapa
// host.json belum bisa dipakai, nil bila bisa.
func SysHostWhy(app bool, identity error, owner string, console func() ConsoleUser) string {
	if app {
		return "aplikasi FarGrip milik pengguna sedang jalan"
	}
	if identity != nil {
		return identity.Error()
	}
	c := console()
	switch why := c.Deny(owner); {
	case why == "":
		return ""
	case why == DenyUnread:
		return fmt.Sprintf("siapa yang sedang masuk ke Windows tidak terbaca: %v", c.Err)
	case owner == "":
		return fmt.Sprintf("yang sedang masuk ke Windows %s, sedangkan pemiliknya belum tercatat", c.SID)
	}
	return fmt.Sprintf("yang sedang masuk ke Windows %s, bukan pemiliknya (%s)", c.SID, owner)
}

// ---------- host.json: identitas host SYSTEM dan pemiliknya ----------

const (
	HostJSON    = "host.json"
	hostTmp     = HostJSON + ".tmp"  // yang belum selesai ditulis
	hostLock    = HostJSON + ".lock" // berkas giliran satu versi lama; di sini hanya dihapus
	HostDirName = "host"             // subfolder tempat keduanya di folder aplikasi; versi lama menaruhnya langsung di folder aplikasi

	// pemilik dan izin subfolder itu, dan berkas di dalamnya: hanya SYSTEM dan Administrators
	hostDirSDDL  = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	hostFileSDDL = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"
)

// ErrHostUnread: host.json ada, tapi sekarang tidak bisa dibaca (mis. ditahan program lain). Berbeda dengan yang tidak ada atau
// rusak, isinya bisa masih utuh, jadi berkasnya tidak ditimpa.
var ErrHostUnread = errors.New("host.json tidak bisa dibaca")

// hostOwner = pemilik menurut isi host.json b; err = galat membacanya. "" = belum ada: berkasnya tidak ada, atau buatan versi yang belum
// mengenal pemilik. Yang tidak terbaca (ErrHostUnread) dan yang rusak (ErrSyncDamaged) tidak sama dengan itu: pemiliknya mungkin ada,
// jadi tidak ada identitas yang diterima. Bedanya, yang tidak terbaca bisa masih utuh, sedangkan yang rusak hanya bisa ditimpa.
func hostOwner(b []byte, err error) (string, error) {
	switch {
	case errors.Is(err, ErrHostUnread):
		return "", err
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("%w: %w", ErrHostUnread, err)
	}
	var s struct {
		Owner string `json:"owner"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("%w: %w", ErrSyncDamaged, err)
	}
	return s.Owner, nil
}

// closed memeriksa subfolder host.json atau berkas di dalamnya. loose = pemilik atau izinnya bukan hostDirSDDL (berkas: hostFileSDDL)
// dan harus dipasang lagi; galat = tautan, yang tidak disentuh.
func (f svcDirFacts) closed() (loose bool, err error) {
	if f.Reparse {
		return false, errors.New("berupa tautan (junction / symlink)")
	}
	self, kids := f.ACL.Others()
	return !winapi.SidPrivileged(f.Owner) || !f.ACL.Protected || self|kids != 0 || !f.ACL.Serves(f.Dir), nil
}

// hostPlaces = kedua tempat host.json di disk (unattended_windows.go; tes memakai tiruan).
type hostPlaces interface {
	exists() (bool, error)    // sudah ada di subfoldernya
	readOld() ([]byte, error) // isi berkas versi lama
	create(b []byte) error    // taruh b di subfoldernya, utuh atau tidak sama sekali; galat bila di sana sudah ada
	dropOld()                 // hapus berkas versi lama
}

// takeOldHost memindahkan host.json dari tempat versi lama. Yang sudah ada di subfoldernya berlaku. Beberapa proses bisa
// melakukannya bersamaan, dan PC bisa mati kapan saja: yang lama baru dihapus sesudah salinannya utuh di disk, dan salinan yang
// terlambat tidak menimpa apa pun. Isinya disalin ke berkas baru, bukan berkasnya yang dipindah: siapa pun yang sudah membuka
// berkas lama itu tetap memegangnya, di mana pun letaknya.
func takeOldHost(p hostPlaces) error {
	found, err := p.exists()
	if err != nil {
		return err
	}
	if !found {
		b, err := p.readOld()
		if errors.Is(err, fs.ErrNotExist) { // belum pernah ada, atau baru saja dipindahkan proses lain
			return nil
		}
		if err == nil {
			err = p.create(b)
		}
		if err != nil { // mungkin karena proses lain lebih dulu, dan berkas lamanya sedang dihapusnya
			if found, _ := p.exists(); !found {
				return err
			}
		}
	}
	p.dropOld()
	return nil
}

// HostGlance = paling lama pengawas layanan menunggu host.json terbaca tiap putaran.
const HostGlance = 200 * time.Millisecond

// hostState = isi host.json yang dipakai pengawas layanan.
type hostState struct {
	owner string
	err   error // kenapa identitasnya belum bisa dipakai host SYSTEM; nil = bisa
}

// HostMemo = host.json menurut pengawas layanan. Dibaca di latar, satu pembacaan sekaligus, dan hanya ditunggu sebentar: program
// lain bisa menahan berkas itu lama, sedangkan pengawas juga menjaga agen layar kunci. Selama belum terbaca lagi isi terakhirnya
// tetap berlaku, jadi menahannya tidak menghentikan host SYSTEM.
type HostMemo struct {
	last  hostState
	known bool           // last sungguh isi berkasnya
	reads chan hostState // pembacaan yang belum selesai; nil = tidak ada
}

// Look = isi yang terakhir terbaca read. Yang belum selesai dalam wait dipakai pada pemanggilan berikutnya.
func (m *HostMemo) Look(read func() (owner string, err error), wait time.Duration) (owner string, err error) {
	if m.reads == nil {
		m.reads = make(chan hostState, 1)
		go func(done chan<- hostState) {
			owner, err := read()
			done <- hostState{owner, err}
		}(m.reads)
	}
	select {
	case s := <-m.reads:
		m.reads = nil
		if unread := errors.Is(s.err, ErrHostUnread); !unread || !m.known {
			m.last, m.known = s, !unread
		}
	case <-time.After(wait):
		if !m.known {
			return "", fmt.Errorf("%w: sedang ditahan program lain", ErrHostUnread)
		}
	}
	return m.last.owner, m.last.err
}

// ---------- agen: siapa yang boleh mengisi identitas host SYSTEM ----------

// Isi penolakan agen untuk sinkron identitas, dikenali aplikasi. Tidak satu pun pulih sendiri: layanannya harus dipasang ulang.
var (
	ErrSyncNotOwner = errors.New("akses tanpa pengawasan PC ini dipegang pengguna Windows lain")
	ErrSyncNoOwner  = errors.New("layanan belum punya pemilik; pasang ulang layanannya sebagai Administrator")
	ErrSyncDamaged  = errors.New("host.json rusak, jadi pemiliknya tidak diketahui; pasang ulang layanannya sebagai Administrator")
)

// RefusalIn = penolakan itu di jawaban agen s; nil = tidak ada.
func RefusalIn(s string) error {
	for _, why := range []error{ErrSyncNotOwner, ErrSyncNoOwner, ErrSyncDamaged} {
		if strings.Contains(s, why.Error()) {
			return why
		}
	}
	return nil
}

// syncAllowed: nil bila identitas dari aplikasi milik pengguna Windows sid boleh dipakai host SYSTEM milik owner. Selama belum
// ada pemilik semuanya ditolak: yang menentukan pemilik Administrator, bukan siapa yang aplikasinya lebih dulu mengirim.
func syncAllowed(owner, sid string) error {
	switch {
	case sid == "":
		return errors.New("pengguna Windows pengirim tidak dikenal")
	case owner == "":
		return ErrSyncNoOwner
	case owner != sid:
		return ErrSyncNotOwner
	}
	return nil
}

// SyncKey = yang diingat aplikasi (SyncMemo) sesudah layanan menjawab: identitasnya, dan nomor proses layanan yang menjawab.
// Layanan yang baru dipasang ulang bisa saja hanya punya pemilik, dan penolakan yang lama bisa sudah tidak berlaku, jadi
// proses yang berganti dikirimi lagi.
func SyncKey(identity []byte, svc uint32) string { return fmt.Sprintf("%s %d", identity, svc) }

// ---------- "service install": siapa yang dicatat sebagai pemilik ----------

// userSID: sid akun pengguna (lokal, domain, atau Microsoft Entra), bukan grup bawaan, SYSTEM, atau akun layanan.
func userSID(sid string) bool {
	return strings.HasPrefix(sid, "S-1-5-21-") || strings.HasPrefix(sid, "S-1-12-1-")
}

// Account = satu akun Windows; isian yang tidak didapat kosong.
type Account struct {
	Name string // DOMAIN\nama
	SID  string
}

// sessionAccount menyimpulkan siapa yang masuk di satu sesi Windows. user dan domain = namanya menurut Windows (err = tidak terbaca),
// find mencari SID dari DOMAIN\nama, dan desktop = pemilik tiap explorer.exe di sesi itu. someone = ada orangnya, atau tidak terbaca.
func sessionAccount(user, domain string, err error, find func(name string) string, desktop func() []string) (a Account, someone bool) {
	if err == nil && user == "" {
		return Account{}, false
	}
	if err == nil && domain != "" { // tanpa domainnya, nama yang sama bisa berarti akun lain
		a.Name = domain + `\` + user
		a.SID = find(a.Name)
	}
	if !userSID(a.SID) { // mis. akun domain selagi tidak ada jaringan
		a.SID = onlyOne(desktop())
	}
	return a, true
}

// winProcess = satu proses Windows; SID = pengguna yang menjalankannya, "" bila tidak terbaca.
type winProcess struct {
	Session   uint32
	Name, SID string
}

// desktopOwners = pemilik tiap desktop (explorer.exe) di sesi itu; "" = tidak terbaca.
func desktopOwners(procs []winProcess, session uint32) (sids []string) {
	for _, p := range procs {
		if p.Session == session && strings.EqualFold(p.Name, "explorer.exe") {
			sids = append(sids, p.SID)
		}
	}
	return sids
}

// onlyOne = orang yang sama di seluruh sids; "" bila tidak ada, lebih dari satu orang, atau ada yang tidak terbaca ("").
func onlyOne(sids []string) string {
	for _, sid := range sids {
		if sid != sids[0] {
			return ""
		}
	}
	if len(sids) == 0 {
		return ""
	}
	return sids[0]
}

// InstallFacts = yang diketahui "service install" tentang siapa pemakai PC ini.
type InstallFacts struct {
	Asked    string  // SID dari flag -owner
	Recorded string  // pemilik yang sudah tercatat di host.json
	Someone  bool    // ada yang masuk di sesi Windows tempat perintah ini dijalankan (atau tidak terbaca)
	Session  Account // orang itu
	Runner   Account // akun yang menjalankan perintah ini
}

// Owner memilih pemilik; "" = tidak diketahui. Pengguna sesi didahulukan atas akun yang menjalankan: pengguna biasa yang
// mengisi password Administrator di jendela UAC menjalankan perintah ini sebagai Administrator itu, sedangkan PC-nya milik
// pengguna itu. Orang yang tidak dikenali tidak ditebak.
func (f InstallFacts) Owner() string {
	switch {
	case f.Asked != "":
		return f.Asked
	case f.Recorded != "":
		return f.Recorded
	case f.Someone && userSID(f.Session.SID):
		return f.Session.SID
	case f.Someone && (f.Session.Name == "" || !strings.EqualFold(f.Session.Name, f.Runner.Name)):
		return ""
	case userSID(f.Runner.SID):
		return f.Runner.SID
	}
	return ""
}

// OwnerCmd = perintah yang mencatat name (SID atau DOMAIN\nama) sebagai pemilik; dir = folder aplikasinya. Path-nya lengkap karena
// folder itu tidak ada di PATH, dan namanya di antara tanda kutip karena bisa memuat spasi.
func OwnerCmd(dir, name string) string {
	return fmt.Sprintf(`"%s" service install -owner "%s"`, common.ExeIn(dir), name)
}

// howToOwn = petunjuk untuk Administrator yang belum tahu nama akunnya.
func howToOwn(dir string) string {
	return "di Command Prompt sebagai Administrator: " + OwnerCmd(dir, `NAMA-PC\nama`)
}

// errOwnerUnknown: tidak ada yang bisa dicatat sebagai pemilik.
var errOwnerUnknown = errors.New("tidak diketahui siapa pemakai PC ini")

// note = kabar untuk yang memasang; name = nama akun pemiliknya, how = howToOwn.
func (f InstallFacts) note(name, how string) string {
	const what = "Pemilik akses tanpa pengawasan PC ini"
	switch o := f.Owner(); {
	case o == "": // identitas dari versi yang belum mengenal pemilik tetap dipakai di layar login, tapi tidak bisa diperbarui lagi
		return fmt.Sprintf("%s belum tercatat, jadi selagi FarGrip tertutup PC ini tidak bisa diremote, atau layar login-nya masih menerima password yang lama: %v. Cara mencatatnya, %s", what, errOwnerUnknown, how)
	case o == f.Recorded:
		return what + ": " + name + " (sudah tercatat, tidak diubah). Menggantinya, " + how
	case f.Recorded != "":
		return what + " diganti menjadi " + name + ". ID dan password-nya dikirim begitu FarGrip dibuka di akun itu."
	default:
		return what + ": " + name + ". Menggantinya, " + how
	}
}
