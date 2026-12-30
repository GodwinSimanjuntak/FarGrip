package main

// Pencabutan akses akun di sisi host. Dulu host baru tahu tokennya dicabut bila dasbornya bertanya ke hub, padahal host
// SYSTEM (akses tanpa pengawasan) dan "FarGrip.exe host" tidak punya dasbor: kunci akun lama terus diterima setelah
// password akun diganti. Sekarang host tahu sendiri lewat dua jalan:
//   - hub mengirim "acct-revoked": saat host mendaftar dengan token yang tidak berlaku, dan langsung ke host yang sedang
//     tersambung saat tokennya dicabut (accounts.go). Host lama mengabaikan pesan yang tidak dikenalnya;
//   - host bertanya ke /api/account/me tiap tersambung ke hub dan tiap acctCheckEvery (hub lama tidak mengirim pesan itu).
// Keduanya berujung di acctLocal.drop, lalu Host.acctEdit (account_windows.go) menyimpan dan memutus sesinya.
//
// Dicabut dari tempat lain bukan berarti ada yang menekan Keluar di PC ini: PC tanpa alamat hub di Pengaturan tetap terdaftar
// di hub bawaan tanpa akun (Config.StayHub), supaya ID + password tetap bisa dipakai lewat internet. Dulu aplikasi ikut
// lepas dari hub itu, jadi mengganti password akun memutus pemiliknya dari semua PC yang tidak ada orangnya.

import (
	"crypto/sha256"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// acctRevoked = pesan hub -> host: token yang dipakai koneksi ini mendaftar tidak (lagi) berlaku.
const acctRevoked = "acct-revoked"

// Sebab token sebuah PC tidak berlaku lagi menurut hub (Msg.Reason pada acctRevoked, "why" di jawaban 401, Config.AcctGone).
// Kosong = tidak diketahui, juga dari hub versi lama.
const (
	acctExpired = "expired" // umurnya habis: PC itu terlalu lama tidak tersambung ke hub
	acctEnded   = "ended"   // diakhiri dari tempat lain: password akun diganti, akunnya dihapus, atau PC itu dikeluarkan
)

// acctCheckEvery + batas waktu acctClient (15 detik) = paling lama 1 menit kunci lama masih diterima, juga bila hub lama
// tidak mengabari dan koneksi host ke hub tidak pernah putus.
const acctCheckEvery = 45 * time.Second

// configForgetWait = jeda forgetConfigAcct, cukup lama untuk aplikasi di PC yang sama menyimpan token barunya.
const configForgetWait = 2 * time.Second

// verify menanyakan token yang tersimpan ke hub dan mengeluarkan PC ini dari akun hanya bila hub menjawab 401; hub yang
// tak terjangkau = tetap masuk.
func (a acctLocal) verify() {
	tok := a.get().Token
	if tok == "" {
		return
	}
	hub, msg := a.hub()
	if msg != "" {
		return
	}
	if rep, code, err := acctCall(hub, "me", acctBody{}, tok); err == nil && code == http.StatusUnauthorized {
		a.drop(tok, hub, rep.Why)
	}
}

// watch menjalankan verify sekarang, tiap ada isi di now (host tersambung ke hub), dan tiap every; berhenti bila now
// ditutup.
func (a acctLocal) watch(now <-chan struct{}, every time.Duration) {
	for {
		a.verify()
		select {
		case _, ok := <-now:
			if !ok {
				return
			}
		case <-time.After(every):
		}
	}
}

// activeHub = hub publik tempat PC ini mendaftar: alamat dari Pengaturan; kalau kosong, hub bawaan (def) selama masuk akun
// atau sejak akunnya dicabut dari tempat lain (StayHub). PC lain yang tanpa akun tetap hanya terlihat di jaringan sendiri.
//
// Commit 37830b0 sempat menulis alamat hub bawaan ke Hub untuk itu. Isian seperti itu tidak bisa dibedakan dari alamat yang
// diketik pengguna supaya PC tanpa akunnya terjangkau lewat internet, jadi tetap dihormati: menghapusnya bisa memutus PC
// yang jauh dari pemiliknya. Alamatnya terlihat dan bisa dikosongkan di Pengaturan, dan tidak ditulis lagi sesudah itu.
func (c *Config) activeHub(def string) string {
	if hub := strings.TrimRight(c.Hub, "/"); hub != "" {
		return hub
	}
	if c.AcctToken != "" || c.StayHub {
		return def
	}
	return ""
}

// builtinHub = isi Config.AcctHub untuk hub bawaan; alamatnya sendiri bisa berganti bersama build.
const builtinHub = "bawaan"

// setHub mengganti alamat hub dari Pengaturan (def = hub bawaan) dan mencatat asal akunnya bila akunnya ikut dibawa.
func (c *Config) setHub(hub, def string) {
	if c.AcctToken != "" && c.AcctHub == "" {
		if c.AcctHub = c.activeHub(def); c.AcctHub == def {
			c.AcctHub = builtinHub
		}
	}
	c.Hub = hub
}

// staysOnHub: akun yang ditolak hub berarti dicabut dari tempat lain dan PC ini tetap di hub bawaan, bila alamat hub di
// Pengaturan (hub) kosong dan akunnya memang dari hub bawaan. Akun dari hub lain (acctHub) ditolak karena hub bawaan tidak
// mengenalnya: orang di PC ini mengosongkan alamat hubnya, dan PC itu tidak boleh menjadi terjangkau lewat hub bawaan.
func staysOnHub(hub, acctHub string) bool {
	return hub == "" && (acctHub == "" || acctHub == builtinHub)
}

// stayOnHub dipanggil saat akun PC ini dicabut dari tempat lain, sebelum setAcct menghapusnya. why = sebabnya menurut hub.
func (c *Config) stayOnHub(why string) {
	c.StayHub, c.AcctGone = staysOnHub(c.Hub, c.AcctHub), ""
	if c.StayHub && (why == acctExpired || why == acctEnded) {
		c.AcctGone = why
	}
}

// onHubNoAcct: PC ini di hub bawaan (def) tanpa akun, karena akunnya dicabut dari tempat lain. Ditampilkan di dasbor.
func (c *Config) onHubNoAcct(def string) bool {
	return c.StayHub && c.Hub == "" && c.AcctToken == "" && def != ""
}

// editAcct menjalankan f atas akun di c. Akun yang berganti atau hilang mengakhiri StayHub, kecuali f sendiri yang
// menyalakannya lewat stayOnHub (acctLocal.drop).
func (c *Config) editAcct(f func(*acctSess) bool) (old, now acctSess, changed bool) {
	old = acctSess{c.AcctEmail, c.AcctToken, c.AcctKey}
	now = old
	stay := c.StayHub
	c.StayHub = false
	if changed = f(&now); changed {
		if c.setAcct(now); !c.StayHub {
			c.AcctGone = ""
		}
	} else {
		c.StayHub = stay
	}
	return old, now, changed
}

// readConfig membaca config.json apa adanya. Beda dari loadConfig: berkas yang hilang atau rusak (mis. aplikasi sedang
// menulisnya) = galat, tidak pernah diganti dengan ID dan password baru.
func readConfig() (raw []byte, c Config, err error) {
	if raw, err = configRead(configPath()); err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return raw, c, err
}

// dropConfigAcct (dijalankan "FarGrip.exe host") menghapus akun bertoken tok dari config.json. Berkas itu dipakai bersama
// aplikasi di PC yang sama, jadi yang diubah hanya akun dan StayHub, dan berkas yang akunnya sudah diganti aplikasi (token
// lain) dibiarkan. Begitu juga bila aplikasi sudah mengganti alamat hubnya: at = alamat hub di Pengaturan saat token itu ditolak, dan
// penolakan satu hub tidak berarti apa pun bagi hub lain. Hasil = akun, alamat hub dari Pengaturan, dan StayHub yang berlaku
// sekarang; galat = belum terhapus. why = sebabnya menurut hub (stayOnHub).
func dropConfigAcct(tok, at, why string) (s acctSess, hub string, stay bool, err error) {
	if _, err := os.Stat(configPath()); err != nil {
		return acctSess{}, "", false, err
	}
	unlock, err := lockConfig(time.Now().Add(configSaveWait))
	if err != nil {
		return acctSess{}, "", false, err
	}
	defer unlock()
	_, c, err := readConfig()
	if err != nil {
		return acctSess{}, "", false, err
	}
	if c.AcctToken != tok || strings.TrimRight(c.Hub, "/") != strings.TrimRight(at, "/") {
		return acctSess{c.AcctEmail, c.AcctToken, c.AcctKey}, c.Hub, c.StayHub, nil
	}
	c.stayOnHub(why)
	c.setAcct(acctSess{})
	backup, err := writeConfig(c, time.Now().Add(configSaveWait))
	if err != nil {
		return acctSess{}, "", false, err
	}
	if backup != nil {
		log.Printf("cadangan config.json tidak bisa ditulis: %v", backup)
	}
	if f := onConfigSaved; f != nil {
		go f(&c)
	}
	return acctSess{}, c.Hub, c.StayHub, nil
}

// forgetConfigAcct = dropConfigAcct yang diulang sampai berhasil, dengan jeda wait juga sebelum yang pertama:
// saat password akun diganti di aplikasi PC ini, kabar hub datang bersamaan dengan aplikasi menyimpan token barunya.
// Menunggu sebentar aman, karena kuncinya sudah hilang dari memori. Tanpa config.json tidak ada yang perlu dihapus, dan hub
// (alamat hub di memori) tetap berlaku.
func forgetConfigAcct(tok, hub, why string, wait time.Duration) (acctSess, string, bool) {
	for first := true; ; first = false {
		time.Sleep(wait)
		s, now, stay, err := dropConfigAcct(tok, hub, why)
		if err == nil {
			return s, now, stay
		}
		if configMissing(err) {
			return s, hub, hub == ""
		}
		if first {
			log.Printf("config.json: akun yang dicabut belum terhapus, dicoba lagi: %v", err)
		}
	}
}

// sessCred = dengan apa sebuah sambungan lolos verifikasi (authGate): mode "pw" | "acct" | "ask", dan untuk mode akun hash
// kunci akunnya. Sesi menyimpannya supaya bisa diputus saat kredensial itu dicabut.
type sessCred struct {
	mode string
	key  [sha256.Size]byte
	back string // SID sesi yang terbukti milik pengontrol yang sama: ini sambungan ulangnya (sessafter.go)
}

func newSessCred(mode, acctKey string) sessCred {
	c := sessCred{mode: mode}
	if mode == "acct" {
		c.key = sha256.Sum256([]byte(acctKey))
	}
	return c
}

// acctGone: masuk dengan kunci akun yang bukan lagi kunci akun PC ini (acctKey; "" = PC ini tidak masuk akun).
func (c sessCred) acctGone(acctKey string) bool {
	return c.mode == "acct" && (acctKey == "" || c.key != sha256.Sum256([]byte(acctKey)))
}
