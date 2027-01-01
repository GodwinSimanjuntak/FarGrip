//go:build windows

package config

// Akses tanpa pengawasan: setelah PC restart / logout, aplikasi FarGrip milik pengguna belum (atau tidak) jalan,
// jadi tidak ada yang mendaftar ke hub. Layanan FarGripHelper lalu menjalankan "FarGrip.exe host -system" sebagai
// SYSTEM di sesi konsol: memakai ID & password yang sama, gambar dan input lewat agen SYSTEM. Begitu aplikasi pengguna
// jalan lagi, host SYSTEM dihentikan. Selalu aktif bila layanan terpasang, tanpa setelan (dulu
// sakelar "Akses tanpa pengawasan" di Pengaturan).
//
// Identitas (ID, key, password, hub, akun) disinkronkan aplikasi -> agen SYSTEM lewat pipa, lalu agen menulisnya ke
// Program Files\FarGrip\host\host.json. Folder "host" itu hanya bisa dibuka SYSTEM & Administrators. Satu-satunya yang ditulis
// host SYSTEM sendiri: menghapus akun yang aksesnya dicabut (DropHostJSONAcct).
//
// Pemilik: satu pengguna Windows, dicatat di host.json saat layanan dipasang Administrator (owner.go). Hanya dia yang bisa
// mengisi identitas host SYSTEM, dan hanya layar login dan sesinya sendiri yang dilayani. Selama belum ada pemilik, tidak
// ada yang bisa mengisinya: kalau pengirim pertama yang menjadi pemilik, tamu yang mendahului bisa meremote PC ini dengan ID
// dan password-nya sendiri. Pindah pemilik: "service install -owner", atau hapus layanan lalu pasang lagi.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

func HostJSONPath() string { return filepath.Join(InstallDir(), HostDirName, HostJSON) }

// SyncedConfig = bagian Config yang dipakai host SYSTEM, dengan kunci JSON yang sama: host SYSTEM membaca host.json sebagai Config
// (WaitHostJSON).
type SyncedConfig struct {
	ID         string `json:"id"`
	Password   string `json:"password"`
	Key        string `json:"key"`
	Hub        string `json:"hub,omitempty"`
	Turn       string `json:"turn,omitempty"`
	AcctEmail  string `json:"accountEmail,omitempty"`
	AcctToken  string `json:"accountToken,omitempty"`
	AcctKey    string `json:"accountKey,omitempty"`
	WakeKeys   string `json:"wakeKeys,omitempty"`
	NoRemote   bool   `json:"noRemote,omitempty"`
	NoAcct     bool   `json:"noAccountAccess,omitempty"`
	NoFiles    bool   `json:"noFiles,omitempty"`
	Unattended bool   `json:"unattended,omitempty"`
	Verify     string `json:"verify,omitempty"`
	// Wake-on-LAN: tanpa ini host SYSTEM mendaftar tanpa MAC dan menghapusnya dari akun setiap aplikasi ditutup
	WakeLAN    bool   `json:"wakeOnLan,omitempty"`
	NoWolRelay bool   `json:"noWolRelay,omitempty"`
	KeepAwake  bool   `json:"keepAwake,omitempty"`          // PC dijaga tidak tidur, juga di layar login dan sesudah aplikasinya ditutup
	HoldScreen bool   `json:"holdScreen,omitempty"`         // layar dijaga walau sesinya ditinggal (awake.go)
	PrivInput  bool   `json:"privacyInput,omitempty"`       // keyboard dan mouse PC ini tidak boleh diblokir dari jauh
	English    bool   `json:"english,omitempty"`            // Config.English
	StayHub    bool   `json:"headlessStaysOnHub,omitempty"` // Config.StayHub; juga ditulis host SYSTEM sendiri (DropHostJSONAcct)
	AcctHub    string `json:"accountHub,omitempty"`         // Config.AcctHub
	Owner      string `json:"owner,omitempty"`              // SID pengguna Windows pemilik; diisi agen, bukan aplikasi
}

func SyncedFrom(c *Config) SyncedConfig {
	return SyncedConfig{ID: c.ID, Password: c.Password, Key: c.Key, Hub: c.Hub, Turn: c.Turn, AcctEmail: c.AcctEmail,
		AcctToken: c.AcctToken, AcctKey: c.AcctKey, WakeKeys: c.WakeKeys, NoRemote: c.NoRemote, NoAcct: c.NoAcct, NoFiles: c.NoFiles, Unattended: true, Verify: c.Verify,
		WakeLAN: c.WakeLAN, NoWolRelay: c.NoWolRelay, KeepAwake: c.KeepAwake, HoldScreen: c.HoldScreen, PrivInput: c.PrivInput, English: c.English, StayHub: c.StayHub, AcctHub: c.AcctHub}
}

func (s SyncedConfig) Valid() error {
	switch {
	case !common.IdRe.MatchString(s.ID):
		return errors.New("ID tidak valid")
	case len(s.Key) < 16 || len(s.Key) > 256:
		return errors.New("key tidak valid")
	case s.Password == "" || len(s.Password) > 128:
		return errors.New("password tidak valid")
	case len(s.Hub) > 512 || len(s.AcctHub) > 512 || len(s.Turn) > 2048 || len(s.AcctToken) > 256 || len(s.AcctEmail) > 254 || len(s.AcctKey) > 128 || len(s.WakeKeys) > proto.WakeKeyMax*65 || len(s.Owner) > 256:
		return errors.New("isian terlalu panjang")
	case !VerifyModes[s.Verify]:
		return errors.New("metode verifikasi tidak dikenal")
	}
	return nil
}

// ---------- host.json di disk ----------
//
// Izin berkasnya sendiri tidak cukup. Di folder yang isinya boleh didaftar siapa pun, pengguna Windows lain boleh melihat atribut
// host.json, dan itu cukup untuk memasang oplock lalu diam. Yang membuka berkas itu lalu menunggunya: 10 detik tiap kali di Windows
// Server 2025, tanpa batas di Windows Server 2022. Jadi host.json ada di subfoldernya sendiri, yang tidak bisa dibuka pengguna biasa.
//
// Versi lama menaruhnya langsung di folder aplikasi. Yang pertama memakainya sesudah naik versi memindahkannya (takeOldHost). Selama
// berkas lama itu ditahan, pemiliknya tidak diketahui (ErrHostUnread): tidak ada yang ditimpa, dan semuanya mencoba terus. Sesudah PC
// dimulai ulang, layanan memindahkannya sebelum ada yang masuk ke Windows.
//
// Karena pemindahan itu, dan karena program Administrator (mis. antivirus) juga bisa sedang memegang berkasnya, semuanya di sini
// mengantre di goroutine-nya sendiri.

// HostWait = paling lama agen dan pemasang menunggu host.json, karena ada yang menunggu jawabannya, dan paling lama host SYSTEM
// menunggunya tiap kali mencoba menghapus akun yang dicabut. Var karena tes memendekkannya.
var HostWait = 30 * time.Second

// ErrHostStuck: ada yang menahan host.json lebih lama dari yang mau ditunggu.
var ErrHostStuck = fmt.Errorf("host.json %w; mulai ulang PC ini supaya dilepas", ErrStuck)

// hostTurn: satu operasi host.json sekaligus di proses ini, juga sesudah pemanggilnya berhenti menunggu. Dua sinkron tidak memeriksa
// pemilik dan menulis berselang-seling, dan penulisan yang terlambat tidak menimpa yang lebih baru.
var hostTurn = make(chan struct{}, 1)

// HostOp menjalankan op pada folder host.json dan menunggunya sampai limit (nil = sampai selesai). Yang belum selesai saat itu
// ditinggal, dan hasilnya tidak boleh dipakai.
func HostOp(limit <-chan time.Time, op func(dir windows.Handle) error) error {
	select {
	case hostTurn <- struct{}{}:
	case <-limit:
		return ErrHostStuck
	}
	p, done := InstallDir(), make(chan error, 1)
	go func() {
		err := InHostDir(p, op)
		<-hostTurn
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-limit:
		return ErrHostStuck
	}
}

// InHostDir menjalankan op pada folder host.json di folder aplikasi p, sesudah memindahkan host.json versi lama ke sana.
func InHostDir(p string, op func(dir windows.Handle) error) error {
	app, err := OpenFolder(p, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(app)
	dir, err := openHostDir(app)
	if err != nil {
		return fmt.Errorf("folder %s tidak bisa dipakai: %w", filepath.Join(p, HostDirName), err)
	}
	defer windows.CloseHandle(dir)
	if err := takeOldHost(hostDirs{app, dir}); err != nil {
		return fmt.Errorf("%w: %w", ErrHostUnread, err)
	}
	return op(dir)
}

// openHostDir membuka folder host.json di folder aplikasi app, dan membuatnya bila belum ada. Izinnya dan izin berkas di dalamnya
// dipasang lagi bila berbeda, mis. sesudah seorang Administrator membukanya di File Explorer: menurut Microsoft, Windows lalu
// menambahkan akun orang itu ke foldernya dan semua isinya, jadi program biasanya juga bisa masuk.
func openHostDir(app windows.Handle) (dir windows.Handle, err error) {
	sd, err := windows.SecurityDescriptorFromString(hostDirSDDL)
	if err != nil {
		return 0, err
	}
	dir, err = winapi.OpenAt(app, HostDirName, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, winapi.ShareAll, windows.FILE_OPEN_IF, windows.FILE_DIRECTORY_FILE, sd)
	if err != nil {
		return 0, err
	}
	p := filepath.Join(InstallDir(), HostDirName)
	if err := tightenHost(dir, "folder "+p, hostDirSDDL); err != nil {
		windows.CloseHandle(dir)
		return 0, err
	}
	// Folder yang tertutup tidak menutup berkasnya: izin folder yang hanya dilewati path lengkapnya biasanya tidak diperiksa Windows.
	// Yang gagal di sini tidak menghalangi pemakaiannya, dan diperiksa lagi pada pemakaian berikutnya.
	for _, name := range []string{HostJSON, hostTmp} {
		h, err := OpenNow(dir, name, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, winapi.ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = tightenHost(h, filepath.Join(p, name), hostFileSDDL)
			windows.CloseHandle(h)
		}
		if err != nil {
			common.LogRare("%s: izinnya belum bisa dipastikan: %v", filepath.Join(p, name), err)
		}
	}
	return dir, nil
}

// tightenHost memasang lagi pemilik dan izin sddl pada folder host.json, atau berkas di dalamnya, yang terbuka di h bila berbeda.
// what = namanya di log.
func tightenHost(h windows.Handle, what, sddl string) error {
	f, err := stateOf(h)
	if err != nil {
		return err
	}
	loose, err := f.closed()
	if !loose {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err == nil {
		err = windows.SetKernelObjectSecurity(h, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, sd)
	}
	if err == nil {
		common.LogRare("%s: izinnya diperbaiki", what)
	}
	return err
}

// hostDirs = hostPlaces di disk: dir = folder host.json, app = folder aplikasi, tempat versi lama menaruhnya.
type hostDirs struct{ app, dir windows.Handle }

func (d hostDirs) exists() (bool, error) {
	h, err := winapi.OpenAt(d.dir, HostJSON, 0, winapi.ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	windows.CloseHandle(h)
	return true, nil
}

func (d hostDirs) readOld() ([]byte, error) { return ReadHost(d.app) }

func (d hostDirs) create(b []byte) error {
	err := PutHost(d.dir, b, false)
	if err == nil {
		log.Printf("host.json versi lama dipindahkan ke folder %q", HostDirName)
	}
	return err
}

// hostDrops: satu penghapusan sekaligus untuk tiap berkas versi lama (dropOld), supaya yang terus ditahan tidak menumpuk goroutine.
var hostDrops = map[string]*sync.Mutex{HostJSON: {}, hostTmp: {}, hostLock: {}}

// dropOld menghapus juga sisa penulisan versi lama, yang isinya password dan kunci PC ini, dan berkas gilirannya. Di latar dan tanpa
// menunggu, karena pengguna Windows lain bisa menahannya; yang belum berhasil dicoba lagi pada pemakaian berikutnya.
func (d hostDirs) dropOld() {
	for name, busy := range hostDrops {
		if !busy.TryLock() {
			continue
		}
		h, err := winapi.OpenAt(d.app, name, windows.DELETE, winapi.ShareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_COMPLETE_IF_OPLOCKED, nil)
		if err != nil { // biasanya: sudah tidak ada
			busy.Unlock()
			continue
		}
		go func() {
			defer busy.Unlock()
			winapi.DeleteHandle(h)
			windows.CloseHandle(h)
		}()
	}
}

// openHost = OpenAt untuk berkas, yang juga menunggu program yang membukanya tanpa berbagi.
func openHost(dir windows.Handle, name string, access, share, disposition uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	for {
		h, err := winapi.OpenAt(dir, name, access, share, disposition, windows.FILE_NON_DIRECTORY_FILE, sd)
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return h, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ReadHost membaca host.json di folder dir.
func ReadHost(dir windows.Handle) ([]byte, error) {
	h, err := openHost(dir, HostJSON, windows.FILE_READ_DATA, winapi.ShareAll, windows.FILE_OPEN, nil)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), HostJSON)
	defer f.Close()
	return io.ReadAll(f)
}

// WriteHost mengganti seluruh isi host.json di folder dir dengan v.
func WriteHost(dir windows.Handle, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return PutHost(dir, b, true)
}

// PutHost menaruh b di host.json di folder dir. Isinya selalu utuh, juga bila PC mati di tengah jalan: host.json yang rusak berarti
// pemiliknya hilang. replace = yang sudah ada diganti; tanpa itu galatnya fs.ErrExist.
func PutHost(dir windows.Handle, b []byte, replace bool) error {
	h, err := openHostTmp(dir)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return fillHost(h, dir, b, replace)
}

// openHostTmp membuat berkas sementara penulisan host.json di folder dir. Tanpa berbagi, jadi proses lain yang juga menulis menunggu
// sampai h ditutup. Sisa proses yang berhenti sebelum selesai ditimpa.
func openHostTmp(dir windows.Handle) (h windows.Handle, err error) {
	// Pemilik bawaan berkas buatan pemasang bisa akun Administrator itu sendiri, dan pemilik berkas selalu boleh melonggarkan
	// izinnya, juga lewat program biasa.
	sd, err := windows.SecurityDescriptorFromString(hostFileSDDL)
	if err == nil {
		h, err = openHost(dir, hostTmp, windows.GENERIC_WRITE|windows.DELETE|windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, 0, windows.FILE_OVERWRITE_IF, sd)
	}
	if err == nil {
		// Menimpa sisa penulisan tidak mengganti izinnya, dan berkas ini yang menjadi host.json. Sisa yang ditahan bisa lolos dari
		// openHostDir, jadi dipastikan di sini, sebelum password-nya ditulis.
		if err = tightenHost(h, filepath.Join(InstallDir(), HostDirName, hostTmp), hostFileSDDL); err != nil {
			windows.CloseHandle(h)
		}
	}
	if err != nil {
		return 0, fmt.Errorf("host.json tidak bisa ditulis: %w", err)
	}
	return h, nil
}

// fillHost menulis b ke berkas sementara h (openHostTmp) lalu menjadikannya host.json di folder dir (replace: lihat PutHost).
func fillHost(h, dir windows.Handle, b []byte, replace bool) (err error) {
	var n uint32
	if err = windows.WriteFile(h, b, &n, nil); err == nil {
		err = windows.FlushFileBuffers(h)
	}
	if err == nil {
		err = renameToHost(h, dir, replace)
	}
	if err != nil {
		winapi.DeleteHandle(h) // isinya password dan kunci PC ini: jangan tertinggal
		return fmt.Errorf("host.json tidak bisa ditulis: %w", err)
	}
	return nil
}

// renameToHost menjadikan berkas di h (di dalam folder dir) host.json.
func renameToHost(h, dir windows.Handle, replace bool) (err error) {
	for range 20 { // program yang membuka host.json sebentar (mis. antivirus) bisa menghalangi penggantiannya
		if err = winapi.RenameHandle(h, dir, HostJSON, replace); err == nil || errors.Is(err, fs.ErrExist) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// WriteHostOwner (dijalankan pemasang) mencatat pemilik tanpa identitas; identitasnya dikirim aplikasi pemilik itu.
func WriteHostOwner(sid string) error {
	return HostOp(time.After(HostWait), func(dir windows.Handle) error { return WriteHost(dir, map[string]string{"owner": sid}) })
}

// DropHostJSONAcct (dijalankan host SYSTEM) menghapus akun bertoken tok dari host.json, supaya kunci akun yang dicabut
// tidak dipakai lagi setelah host ini dimulai ulang. Akun yang sementara itu disinkronkan aplikasi (token lain) dibiarkan.
//
// Berkas sementaranya dibuat sebelum membaca: agen atau pemasang yang menulis pada saat yang sama menunggu, atau tulisannya yang
// terbaca di sini. Kalau tidak, password baru atau pemilik baru bisa tertimpa isi yang lama.
func DropHostJSONAcct(tok string) error {
	return HostOp(time.After(HostWait), func(dir windows.Handle) error {
		h, err := openHostTmp(dir)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(h)
		b, err := ReadHost(dir)
		var s SyncedConfig
		json.Unmarshal(b, &s) // yang rusak tidak dipakai siapa pun, jadi dibiarkan
		if err != nil || s.AcctToken != tok {
			winapi.DeleteHandle(h)
			return err
		}
		s.AcctEmail, s.AcctToken, s.AcctKey, s.WakeKeys, s.AcctHub, s.StayHub = "", "", "", "", "", common.StaysOnHub(s.Hub, s.AcctHub)
		b, _ = json.MarshalIndent(s, "", "  ")
		return fillHost(h, dir, b, true)
	})
}

// ForgetHostJSONAcct menjalankan DropHostJSONAcct di latar sampai berhasil: host.json tidak bisa diganti selama program lain
// (mis. antivirus) membukanya, dan akun yang tertinggal di sana dipakai lagi setelah host ini dimulai ulang. Pemanggilnya tidak
// ikut menunggu, karena sesi yang masuk dengan akun itu harus diputus sekarang.
func ForgetHostJSONAcct(tok string) {
	go func() {
		for first := true; ; first = false {
			err := DropHostJSONAcct(tok)
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				log.Printf("host.json: akun yang dicabut sudah terhapus")
				return
			}
			if first {
				log.Printf("host.json: akun yang dicabut belum terhapus, dicoba lagi: %v", err)
			}
			time.Sleep(2 * time.Second)
		}
	}()
}

// ReadHostFile = isi host.json; galatnya ErrHostUnread, kecuali berkasnya memang tidak ada (fs.ErrNotExist). limit = lihat HostOp.
func ReadHostFile(limit <-chan time.Time) ([]byte, error) {
	var b []byte
	err := HostOp(limit, func(dir windows.Handle) (err error) { b, err = ReadHost(dir); return err })
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, ErrHostUnread):
		return nil, err
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("layanan belum punya pemilik: %w", err)
	}
	return nil, fmt.Errorf("%w: %w", ErrHostUnread, err)
}

// ReadHostJSON membaca identitas host SYSTEM, selama apa pun berkasnya ditahan. Hasilnya lihat parseHostJSON.
func ReadHostJSON() (*SyncedConfig, error) {
	b, err := ReadHostFile(nil)
	if err != nil {
		return nil, err
	}
	return parseHostJSON(b)
}

// parseHostJSON memeriksa isi host.json b. Isinya ikut dikembalikan bila terbaca tapi belum bisa dipakai, mis. baru berisi pemiliknya.
func parseHostJSON(b []byte) (*SyncedConfig, error) {
	var s SyncedConfig
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("host.json rusak: %w", err)
	}
	if s.ID == "" && s.Key == "" {
		return &s, errors.New("aplikasi pemiliknya belum mengirim identitas")
	}
	return &s, s.Valid()
}

// WaitHostJSON = pengaturan host SYSTEM yang baru mulai, dan pemiliknya. Selama host.json tidak bisa dibaca ia mencoba terus: kalau
// berhenti, PC ini tidak bisa diremote selama ada yang menahan berkas itu. Yang dipakai isi yang diperiksa itu juga: bacaan kedua yang
// gagal akan membuatnya jalan dengan ID dan password acak.
func WaitHostJSON() (cfg *Config, owner string, err error) {
	slow := time.AfterFunc(5*time.Second, func() { log.Print("host.json belum bisa dibaca, mungkin ditahan program lain; host ini menunggunya") })
	defer slow.Stop()
	var b []byte
	for {
		if b, err = ReadHostFile(nil); !errors.Is(err, ErrHostUnread) {
			break
		}
		common.LogRare("%v", err)
		time.Sleep(time.Second)
	}
	if err != nil {
		return nil, "", err
	}
	s, err := parseHostJSON(b)
	if err != nil {
		return nil, "", err
	}
	cfg = new(Config) // langsung dari isinya, supaya pengaturan yang ditambahkan belakangan tidak hilang di sini
	return cfg, s.Owner, json.Unmarshal(b, cfg)
}

// HostIdentity (dipakai layanan) = pemilik di host.json, dan kenapa identitasnya belum bisa dipakai host SYSTEM (nil = bisa).
func HostIdentity() (owner string, err error) {
	s, err := ReadHostJSON()
	if s != nil {
		owner = s.Owner
	}
	if err == nil && !s.Unattended { // aplikasi versi ini selalu mengirim true
		err = errors.New("host.json buatan versi lama belum diperbarui aplikasi pemiliknya")
	}
	return owner, err
}

// recordedOwner (dipakai pemasang) = pemilik yang tercatat di host.json; "" = belum ada, atau berkasnya rusak. Galat = berkasnya tidak
// terbaca, jadi tidak boleh ditimpa.
func recordedOwner() (string, error) {
	owner, err := hostOwner(ReadHostFile(time.After(HostWait)))
	if errors.Is(err, ErrSyncDamaged) {
		return "", nil
	}
	return owner, err
}

// refusedLine = penolakan sinkron yang terakhir ditulis ke log (dijaga hostTurn): aplikasi yang ditolak mencoba terus.
var refusedLine string

// AgentSync (dijalankan agen SYSTEM): menerima identitas dari aplikasi milik pengguna Windows sid lalu menulis host.json,
// hanya bila sid pemiliknya.
func AgentSync(br *bufio.Reader, out io.Writer, sid string) {
	line, err := br.ReadString('\n')
	if err != nil || len(line) > 16<<10 {
		return
	}
	var s SyncedConfig
	if err := json.Unmarshal([]byte(line), &s); err != nil {
		io.WriteString(out, "galat: data tidak terbaca\n")
		return
	}
	if err = s.Valid(); err == nil {
		err = storeIdentity(s, sid)
	}
	if err != nil {
		io.WriteString(out, "galat: "+err.Error()+"\n")
		return
	}
	io.WriteString(out, "ok\n")
}

// storeIdentity menulis identitas s dari aplikasi milik pengguna Windows sid ke host.json, bila sid pemiliknya. Diperiksa dan
// ditulis dalam satu giliran.
func storeIdentity(s SyncedConfig, sid string) error {
	err := HostOp(time.After(HostWait), func(dir windows.Handle) error {
		owner, err := hostOwner(ReadHost(dir))
		if errors.Is(err, ErrHostUnread) {
			return err
		}
		if err == nil {
			err = syncAllowed(owner, sid)
		}
		if err != nil {
			if line := fmt.Sprintf("sinkron identitas dari pengguna Windows %q ditolak (pemiliknya %q): %v", sid, owner, err); line != refusedLine {
				log.Print(line)
				refusedLine = line
			}
			return err
		}
		s.Owner = owner // isian owner dari aplikasi tidak dipercaya
		return WriteHost(dir, s)
	})
	if err != nil && RefusalIn(err.Error()) == nil {
		common.LogRare("sinkron identitas: %v", err)
	}
	return err
}
