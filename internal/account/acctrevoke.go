package account

// Pencabutan akses akun di sisi host. Dulu host baru tahu tokennya dicabut bila dasbornya bertanya ke hub, padahal host
// SYSTEM (akses tanpa pengawasan) dan "FarGrip.exe host" tidak punya dasbor: kunci akun lama terus diterima setelah
// password akun diganti. Sekarang host tahu sendiri lewat dua jalan:
//   - hub mengirim "acct-revoked": saat host mendaftar dengan token yang tidak berlaku, dan langsung ke host yang sedang
//     tersambung saat tokennya dicabut (accounts.go). Host lama mengabaikan pesan yang tidak dikenalnya;
//   - host bertanya ke /api/account/me tiap tersambung ke hub dan tiap AcctCheckEvery (hub lama tidak mengirim pesan itu).
// Keduanya berujung di AcctLocal.drop, lalu Host.acctEdit (account_windows.go) menyimpan dan memutus sesinya.
//
// Dicabut dari tempat lain bukan berarti ada yang menekan Keluar di PC ini: PC tanpa alamat hub di Pengaturan tetap terdaftar
// di hub bawaan tanpa akun (Config.StayHub), supaya ID + password tetap bisa dipakai lewat internet. Dulu aplikasi ikut
// lepas dari hub itu, jadi mengganti password akun memutus pemiliknya dari semua PC yang tidak ada orangnya.

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/proto"
)

// Sebab token sebuah PC tidak berlaku lagi menurut hub (Msg.Reason pada AcctRevoked, "why" di jawaban 401, Config.AcctGone).
// Kosong = tidak diketahui, juga dari hub versi lama.

// AcctCheckEvery + batas waktu AcctClient (15 detik) = paling lama 1 menit kunci lama masih diterima, juga bila hub lama
// tidak mengabari dan koneksi host ke hub tidak pernah putus.
const AcctCheckEvery = 45 * time.Second

// ConfigForgetWait = jeda ForgetConfigAcct, cukup lama untuk aplikasi di PC yang sama menyimpan token barunya.
const ConfigForgetWait = 2 * time.Second

// Verify menanyakan token yang tersimpan ke hub dan mengeluarkan PC ini dari akun hanya bila hub menjawab 401; hub yang
// tak terjangkau = tetap masuk.
func (a AcctLocal) Verify() {
	tok := a.Get().Token
	if tok == "" {
		return
	}
	hub, msg := a.Hub()
	if msg != "" {
		return
	}
	rep, code, err := acctCall(hub, "me", acctBody{}, tok)
	switch {
	case err == nil && code == http.StatusUnauthorized:
		a.Drop(tok, hub, rep.Why)
	case err == nil && code == http.StatusOK && rep.Email != "":
		a.G.learn(tok, rep.Google, rep.NoPw)
	}
}

// Watch menjalankan verify sekarang, tiap ada isi di now (host tersambung ke hub), dan tiap every; berhenti bila now
// ditutup.
func (a AcctLocal) Watch(now <-chan struct{}, every time.Duration) {
	for {
		a.Verify()
		select {
		case _, ok := <-now:
			if !ok {
				return
			}
		case <-time.After(every):
		}
	}
}

// ReadConfig membaca config.json apa adanya. Beda dari LoadConfig: berkas yang hilang atau rusak (mis. aplikasi sedang
// menulisnya) = galat, tidak pernah diganti dengan ID dan password baru.
func ReadConfig() (raw []byte, c config.Config, err error) {
	if raw, err = config.ConfigRead(config.ConfigPath()); err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return raw, c, err
}

// DropConfigAcct (dijalankan "FarGrip.exe host") menghapus akun bertoken tok dari config.json. Berkas itu dipakai bersama
// aplikasi di PC yang sama, jadi yang diubah hanya akun dan StayHub, dan berkas yang akunnya sudah diganti aplikasi (token
// lain) dibiarkan. Begitu juga bila aplikasi sudah mengganti alamat hubnya: at = alamat hub di Pengaturan saat token itu ditolak, dan
// penolakan satu hub tidak berarti apa pun bagi hub lain. Hasil = akun, alamat hub dari Pengaturan, dan StayHub yang berlaku
// sekarang; galat = belum terhapus. why = sebabnya menurut hub (StayOnHub).
func DropConfigAcct(tok, at, why string) (s proto.AcctSess, hub string, stay bool, err error) {
	if _, err := os.Stat(config.ConfigPath()); err != nil {
		return proto.AcctSess{}, "", false, err
	}
	unlock, err := config.LockConfig(time.Now().Add(config.ConfigSaveWait))
	if err != nil {
		return proto.AcctSess{}, "", false, err
	}
	defer unlock()
	_, c, err := ReadConfig()
	if err != nil {
		return proto.AcctSess{}, "", false, err
	}
	if c.AcctToken != tok || strings.TrimRight(c.Hub, "/") != strings.TrimRight(at, "/") {
		return proto.AcctSess{Email: c.AcctEmail, Token: c.AcctToken, Key: c.AcctKey}, c.Hub, c.StayHub, nil
	}
	c.StayOnHub(why)
	c.SetAcct(proto.AcctSess{})
	backup, err := config.WriteConfig(c, time.Now().Add(config.ConfigSaveWait))
	if err != nil {
		return proto.AcctSess{}, "", false, err
	}
	if backup != nil {
		log.Printf("cadangan config.json tidak bisa ditulis: %v", backup)
	}
	if f := config.OnConfigSaved; f != nil {
		go f(&c)
	}
	return proto.AcctSess{}, c.Hub, c.StayHub, nil
}

// ForgetConfigAcct = DropConfigAcct yang diulang sampai berhasil, dengan jeda wait juga sebelum yang pertama:
// saat password akun diganti di aplikasi PC ini, kabar hub datang bersamaan dengan aplikasi menyimpan token barunya.
// Menunggu sebentar aman, karena kuncinya sudah hilang dari memori. Tanpa config.json tidak ada yang perlu dihapus, dan hub
// (alamat hub di memori) tetap berlaku.
func ForgetConfigAcct(tok, hub, why string, wait time.Duration) (proto.AcctSess, string, bool) {
	for first := true; ; first = false {
		time.Sleep(wait)
		s, now, stay, err := DropConfigAcct(tok, hub, why)
		if err == nil {
			return s, now, stay
		}
		if config.ConfigMissing(err) {
			return s, hub, hub == ""
		}
		if first {
			log.Printf("config.json: akun yang dicabut belum terhapus, dicoba lagi: %v", err)
		}
	}
}
