package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

// ActiveHub = hub publik tempat PC ini mendaftar: alamat dari Pengaturan; kalau kosong, hub bawaan (def) selama masuk akun
// atau sejak akunnya dicabut dari tempat lain (StayHub). PC lain yang tanpa akun tetap hanya terlihat di jaringan sendiri.
//
// Commit 37830b0 sempat menulis alamat hub bawaan ke Hub untuk itu. Isian seperti itu tidak bisa dibedakan dari alamat yang
// diketik pengguna supaya PC tanpa akunnya terjangkau lewat internet, jadi tetap dihormati: menghapusnya bisa memutus PC
// yang jauh dari pemiliknya. Alamatnya terlihat dan bisa dikosongkan di Pengaturan, dan tidak ditulis lagi sesudah itu.
func (c *Config) ActiveHub(def string) string {
	if hub := strings.TrimRight(c.Hub, "/"); hub != "" {
		return hub
	}
	if c.AcctToken != "" || c.StayHub {
		return def
	}
	return ""
}

// SetHub mengganti alamat hub dari Pengaturan (def = hub bawaan) dan mencatat asal akunnya bila akunnya ikut dibawa.
func (c *Config) SetHub(hub, def string) {
	if c.AcctToken != "" && c.AcctHub == "" {
		if c.AcctHub = c.ActiveHub(def); c.AcctHub == def {
			c.AcctHub = common.BuiltinHub
		}
	}
	c.Hub = hub
}

// StayOnHub dipanggil saat akun PC ini dicabut dari tempat lain, sebelum SetAcct menghapusnya. why = sebabnya menurut hub.
func (c *Config) StayOnHub(why string) {
	c.StayHub, c.AcctGone = common.StaysOnHub(c.Hub, c.AcctHub), ""
	if c.StayHub && (why == proto.AcctExpired || why == proto.AcctEnded) {
		c.AcctGone = why
	}
}

// OnHubNoAcct: PC ini di hub bawaan (def) tanpa akun, karena akunnya dicabut dari tempat lain. Ditampilkan di dasbor.
func (c *Config) OnHubNoAcct(def string) bool {
	return c.StayHub && c.Hub == "" && c.AcctToken == "" && def != ""
}

// EditAcct menjalankan f atas akun di c. Akun yang berganti atau hilang mengakhiri StayHub, kecuali f sendiri yang
// menyalakannya lewat StayOnHub (AcctLocal.drop).
func (c *Config) EditAcct(f func(*proto.AcctSess) bool) (old, now proto.AcctSess, changed bool) {
	old = proto.AcctSess{Email: c.AcctEmail, Token: c.AcctToken, Key: c.AcctKey}
	now = old
	stay := c.StayHub
	c.StayHub = false
	if changed = f(&now); changed {
		if c.SetAcct(now); !c.StayHub {
			c.AcctGone = ""
		}
	} else {
		c.StayHub = stay
	}
	return old, now, changed
}

// acctFrom menyalin akun dari o beserta alamat hubnya dan semua yang hanya berlaku bersamanya.
func (c *Config) acctFrom(o *Config) {
	c.AcctEmail, c.AcctToken, c.AcctKey, c.WakeKeys = o.AcctEmail, o.AcctToken, o.AcctKey, o.WakeKeys
	c.hubFrom(o)
}

func (c *Config) hubFrom(o *Config) { c.Hub, c.AcctHub, c.StayHub = o.Hub, o.AcctHub, o.StayHub }

func (c *Config) Acct() proto.AcctSess {
	return proto.AcctSess{Email: c.AcctEmail, Token: c.AcctToken, Key: c.AcctKey}
}

func (c *Config) sameHub(o *Config) bool {
	return c.Hub == o.Hub && c.AcctHub == o.AcctHub && c.StayHub == o.StayHub
}

// take mengambil isi berkas now ke c. true = ada yang berbeda. ID dan kuncinya tidak: program yang sedang jalan sudah terdaftar
// dengan keduanya, dan keduanya dibaca tanpa penguncian.
func (c *Config) take(now Config) (took bool) {
	was, to := reflect.ValueOf(c).Elem(), reflect.ValueOf(now)
	for i := range was.NumField() {
		switch was.Type().Field(i).Name {
		case "ID", "Key":
			continue
		case "AcctLeft":
			if slices.EqualFunc(c.AcctLeft, now.AcctLeft, proto.AcctLeft.Same) {
				c.AcctLeft = now.AcctLeft
				continue
			}
		}
		if !reflect.DeepEqual(was.Field(i).Interface(), to.Field(i).Interface()) {
			was.Field(i).Set(to.Field(i))
			took = true
		}
	}
	return took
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
	PrivInput bool   `json:"privacyInput,omitempty"`     // keyboard dan mouse PC ini tidak boleh diblokir dari jauh, juga selama mode privasi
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

	// bahasa yang dipilih di aplikasi, untuk tulisan host SYSTEM di layar PC ini; diisi syncOnce, tidak ada di config.json (lang.go)
	English bool `json:"english,omitempty"`

	AcctLeft []proto.AcctLeft `json:"accountLeft,omitempty"` // pesan keluar akun yang belum sampai ke hub (acctleft.go)
	// StayHub: akun PC ini dicabut dari tempat lain, jadi PC ini tetap di hub bawaan tanpa akun (ActiveHub di acctrevoke.go).
	// Berlaku untuk aplikasi, "FarGrip.exe host", dan host SYSTEM (disalin ke host.json). Berakhir saat akunnya masuk atau
	// keluar di PC ini, "Lepas dari hub" dipilih, atau alamat hub di Pengaturan diubah. Namanya di berkas dari build uji yang
	// memakainya untuk host tanpa jendela saja; artinya sama, jadi berkas dari build itu tetap berlaku.
	StayHub bool `json:"headlessStaysOnHub,omitempty"`
	// AcctGone = sebab akunnya berakhir menurut hub (AcctExpired, AcctEnded; "" = tidak diketahui), selama StayHub; untuk dasbor
	AcctGone string `json:"accountGone,omitempty"`
	// AcctHub = hub yang memberi akun ini (BuiltinHub = hub bawaan), dicatat saat alamat hub di Pengaturan diubah selagi masuk
	// akun (SetHub di acctrevoke.go); "" = belum pernah diubah sejak masuk.
	AcctHub string `json:"accountHub,omitempty"`
	// NewIDAt = kapan (detik Unix) PC ini mendapat ID baru karena config.json rusak dan cadangannya tidak ada (LoadConfig).
	NewIDAt int64 `json:"newIdAt,omitempty"`
}

func ConfigPath() string {
	if ConfigPathOverride != "" {
		return ConfigPathOverride
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, common.RoamDir, "config.json")
}

// ConfigPathOverride disetel host SYSTEM (akses tanpa pengawasan) supaya ConfigDisk.save tidak menulis apa pun; pengaturannya sendiri dibaca
// WaitHostJSON.
var ConfigPathOverride string

// OnConfigSaved dipanggil setelah config disimpan (aplikasi: sinkron ke layanan SYSTEM).
var OnConfigSaved func(*Config)

// VerifyModes = nilai Config.Verify yang dikenal.
var VerifyModes = map[string]bool{"": true, "pw+ask": true, "ask": true, "acct": true}

// SetAcct mengganti akun PC ini. Kunci bangun hanya berlaku bersama kunci akun yang dipakai mendapatkannya, jadi ikut hilang
// di simpanan yang sama begitu kunci akunnya berganti atau hilang. Semua jalan yang mengubah akun lewat sini.
func (c *Config) SetAcct(s proto.AcctSess) {
	if s.Key != c.AcctKey || s.Key == "" {
		c.WakeKeys = ""
	}
	c.AcctEmail, c.AcctToken, c.AcctKey, c.AcctHub = s.Email, s.Token, s.Key, ""
}

// LearnWakeKeys menyimpan kunci bangun yang didapat selagi kunci akunnya acctKey. false = tidak ada yang berubah: tidak ada
// yang baru, atau akunnya sudah berganti sejak itu.
func (c *Config) LearnWakeKeys(acctKey, keys string) bool {
	now := proto.AddKeys(c.WakeKeys, keys)
	if acctKey == "" || acctKey != c.AcctKey || len(now) <= len(c.WakeKeys) {
		return false
	}
	c.WakeKeys = now
	return true
}
