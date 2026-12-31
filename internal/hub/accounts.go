package hub

// Akun FarGrip di hub (VPS): daftar, masuk, keluar, cek sesi.
// Password disimpan sebagai hash PBKDF2-SHA256 dengan salt acak; token sesi acak 256-bit,
// yang disimpan di server hanya hash SHA-256-nya. Data ada di satu berkas JSON (-data).

import (
	"cmp"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/proto"
)

const (
	pwIter = 600_000

	maxTokens   = 64 // token per akun; yang dibuang lebih dulu: accttoken.go
	maxAccounts = 100_000
	acctRetry   = 5 * time.Second // jeda mencoba lagi menyimpan berkas akun yang gagal ditulis (retrySave)

	devsMax   = 50                   // PC per akun; yang berikutnya tidak masuk daftarnya
	devKeep   = 400 * 24 * time.Hour // PC yang tidak terlihat selama ini keluar dari daftar akunnya
	maxWalls  = 2 << 30              // byte semua wallpaper
	wallCheck = time.Minute          // seberapa sering foldernya dihitung lagi
)

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

type AcctUser struct {
	Email   string `json:"email"`
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
	Iter    int    `json:"iter"`
	Created int64  `json:"created"`
	// Auth: password-nya diketahui sampai ke hub dalam bentuk turunan (AcctSecrets), jadi kunci akun di PC berganti bersamanya.
	// Kosong = belum diketahui: akun lama menyimpan password aslinya, dan pindah ke bentuk turunan tidak mengganti kuncinya.
	Auth bool `json:"auth,omitempty"`
	// Google = nomor akun Google yang tersambung (google.go); kosong = tidak ada
	Google string `json:"google,omitempty"`
	NoPw   bool   `json:"noPw,omitempty"` // dibuat lewat Google dan belum punya password akun; Hash-nya acak
}

// derivedPw: pw berbentuk turunan dari password (AcctSecrets), bukan password yang diketik.
func derivedPw(pw string) bool {
	b, err := hex.DecodeString(pw)
	return err == nil && len(b) == 32
}

type acctToken struct {
	Email string `json:"email"`
	Exp   int64  `json:"exp"`
	PC    string `json:"pc,omitempty"`    // ID PC pemiliknya; hanya PC itu yang memperpanjangnya (accttoken.go)
	Claim int64  `json:"claim,omitempty"` // sampai kapan PC yang mendaftar bisa menjadi pemiliknya; 0 = tidak (lagi)
	Out   string `json:"out,omitempty"`   // hash rahasia keluarnya (LogoutSecret di acctleft.go); kosong = belum dipakai sejak hub diperbarui

	Google bool `json:"google,omitempty"` // didapat lewat Google saja (BareToken): ikut berakhir bila Google diputus dari akunnya
}

// AcctDev = satu mesin milik akun; Last = terakhir terlihat online (unix detik).
type AcctDev struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Last int64  `json:"last"`
	Tok  string `json:"tok,omitempty"` // hash token yang terakhir dipakai mesin ini mendaftar
	// Toks = semua token yang pernah dipakai mesin ini mendaftar dan masih berlaku, termasuk Tok; data lama hanya punya
	// Tok. Semuanya dicabut saat mesin dihapus (accttoken.go).
	Toks []string `json:"toks,omitempty"`
	Pub  string   `json:"pub,omitempty"` // kunci identitas mesin ini (pakeid.go); kosong = FarGrip versi lama
	// Key = kunci perangkat akun (acctkey.go) yang dipegang mesin ini: keyNow dari password akun yang sekarang, keyOld dari
	// yang sudah diganti, jadi tidak membuka PC lain lagi; kosong = tidak diketahui. Kuncinya diturunkan dari password, jadi
	// password yang dipakai lagi menghidupkannya lagi: keyOld hanya dicatat bila itu pasti tidak terjadi (setPassword).
	Key string `json:"key,omitempty"`
	// NoKey = mesin ini masuk lewat Google tanpa password akun, jadi pasti tidak memegang kunci akun: hanya bisa dibuka dengan password-nya
	NoKey bool `json:"noKey,omitempty"`
	// Ended = mesin ini keluar dari akun karena password akun diganti, dan belum ada yang masuk lagi di sana
	Ended bool `json:"ended,omitempty"`
	// MAC kartu jaringan untuk Wake-on-LAN (hanya bila "Izinkan menyalakan PC ini dari jauh" aktif di mesin itu)
	Macs []string `json:"macs,omitempty"`
	Net  string   `json:"net,omitempty"` // tanda jaringan terakhir mesin ini; tidak terbaca di hub (wol.go)
	Sig  string   `json:"sig,omitempty"` // tanda tangan mesin ini atas MAC-nya, diteruskan ke penjaga
	// Mates = ID penjaga (PC atau bukan) yang pernah terlihat di jaringan Net itu, yang terakhir di depan (noteMates di wolhub.go)
	Mates []string `json:"mates,omitempty"`
}

const keyNow, keyOld = "now", "old" // AcctDev.Key

// signedIn: mesin ini masuk akun dengan token tok.
func (d *AcctDev) signedIn(tok string) {
	d.Key, d.NoKey, d.Ended = keyNow, proto.BareToken(tok), false
	if d.NoKey {
		d.Key = ""
	}
}

// acctReset = lupa password yang sedang berjalan: kode dari email, lalu tiket penggantinya begitu kode itu dimasukkan dengan benar
// (openReset). Hanya di memori, jadi hub yang dimulai ulang membatalkannya. Berkas akunnya tidak ikut ditulis: itu hanya terjadi untuk
// alamat yang terdaftar, dan terlihat dari lamanya jawaban.
type acctReset struct {
	Code  string // kosong = sudah ditukar dengan tiket
	Exp   int64
	Tries int
	Pass  string // tiketnya; kosong = belum ada, atau sedang dipakai (takeReset)
	Until int64
}

// acctData = isi berkas akun.
type acctData struct {
	Users  map[string]*AcctUser `json:"users"`
	Tokens map[string]acctToken `json:"tokens"`  // kunci = hash SHA-256 token
	Devs   map[string][]AcctDev `json:"devices"` // mesin milik tiap akun (kunci = email)
	Resets map[string]acctReset `json:"-"`
	Wakers map[string]waker     `json:"wakers,omitempty"`      // HP dan penjaga yang hanya bisa membangunkan PC (bangun.go); kunci = ID
	Owned  bool                 `json:"tokensOwned,omitempty"` // pemilik token dari hub versi lama sudah diisi (ownTokens)
}

type AccountStore struct {
	Mu   sync.Mutex `json:"-"`
	Path string     `json:"-"`
	acctData
	dummy []byte              // hash palsu: login email tak dikenal memakan waktu sama
	Mail  *Mailer             `json:"-"` // pengirim email (kode lupa password); nil = belum diatur
	Now   func() time.Time    `json:"-"` // jam; diganti di tes
	live  map[string]int      // hash token -> jumlah koneksi host yang sedang memakainya (accttoken.go)
	pairs map[string]wakePair // hash kode sekali pakai -> pemasangan yang ditunggu (bangun.go)

	// keep: akun pengelola hub (-admin), yang tidak pernah dibuang karena lama tidak dipakai; nil = tidak ada
	keep     func(email string) bool
	walls    int64 // byte wallpaper sejak wallsAt
	wallsAt  time.Time
	mailing  chan struct{} // email yang sedang dikirim
	maxDevs  int           // devsMax; diganti di tes
	unsaved  bool          // penyimpanan terakhir gagal: isi berkas tertinggal dari memori
	retrying bool          // retrySave sedang jalan
	retry    time.Duration // acctRetry; diganti di tes
	logged   time.Time     // kapan kegagalan menyimpan terakhir ditulis di log
}

// clone = salinan yang bisa diubah tanpa mengubah aslinya. Isi *AcctUser, dan daftar di dalam AcctDev, tetap dipakai
// bersama: yang mengubahnya harus menggantinya dengan nilai baru.
func (d acctData) clone() acctData {
	d.Users, d.Tokens, d.Devs, d.Resets, d.Wakers = maps.Clone(d.Users), maps.Clone(d.Tokens), maps.Clone(d.Devs), maps.Clone(d.Resets), maps.Clone(d.Wakers)
	for email, list := range d.Devs {
		d.Devs[email] = slices.Clone(list)
	}
	return d
}

func openAccounts(path string) (*AccountStore, error) {
	s := &AccountStore{Path: path, Now: time.Now, live: map[string]int{}, pairs: map[string]wakePair{}, retry: acctRetry, maxDevs: devsMax, mailing: make(chan struct{}, 4),
		acctData: acctData{Users: map[string]*AcctUser{}, Tokens: map[string]acctToken{}, Devs: map[string][]AcctDev{}, Resets: map[string]acctReset{}, Wakers: map[string]waker{}}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, s); err != nil {
			return nil, err
		}
		if s.Users == nil {
			s.Users = map[string]*AcctUser{}
		}
		if s.Tokens == nil {
			s.Tokens = map[string]acctToken{}
		}
		if s.Devs == nil {
			s.Devs = map[string][]AcctDev{}
		}
		if s.Wakers == nil {
			s.Wakers = map[string]waker{}
		}
		for id, w := range s.Wakers { // akunnya dihapus dari berkas dengan tangan: yang mendaftar lagi tidak mewarisinya
			if s.Users[w.Email] == nil {
				delete(s.Wakers, id)
			}
		}
		for _, u := range s.Users {
			u.googleAgain()
		}
		if !s.Owned {
			s.ownTokens()
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	s.Owned = true
	s.dummy, _ = pbkdf2.Key(sha256.New, "dummy", []byte("bebasdesk-dummy-salt"), pwIter, 32)
	return s, nil
}

// save menulis berkas akun; dipanggil dengan s.mu terkunci. Yang gagal ditulis di log, paling sering sekali semenit, lalu
// dicoba lagi sendiri sampai berhasil (retrySave). Pemanggil yang menjawab gagal harus mengembalikan memorinya dulu: isi
// memori saat itulah yang nanti sampai ke berkas.
func (s *AccountStore) save() error {
	err := s.write()
	if err == nil {
		if s.unsaved {
			log.Printf("akun: berkas akun tersimpan lagi")
		}
		s.unsaved = false
		return nil
	}
	if time.Since(s.logged) >= time.Minute {
		s.logged = time.Now()
		log.Printf("akun: gagal menyimpan berkas akun, dicoba lagi sendiri sampai berhasil: %v", err)
	}
	s.unsaved = true
	if !s.retrying {
		s.retrying = true
		go s.retrySave(s.retry)
	}
	return err
}

// retrySave mengulang penyimpanan yang gagal, sampai berhasil di sini atau di pemanggil save yang lain.
func (s *AccountStore) retrySave(every time.Duration) {
	for {
		time.Sleep(every)
		s.Mu.Lock()
		if !s.unsaved || s.save() == nil {
			s.retrying = false
			s.Mu.Unlock()
			return
		}
		s.Mu.Unlock()
	}
}

// write menulis isi memori ke berkas secara atomik (s.mu dipegang). Berkas lama baru diganti sesudah isi barunya benar-benar
// ada di disk, jadi disk yang penuh atau listrik yang mati tidak meninggalkan berkas akun yang kosong atau setengah jadi.
func (s *AccountStore) write() error {
	now := s.Now().Unix()
	for k, t := range s.Tokens {
		if t.Exp < now {
			delete(s.Tokens, k)
		}
	}
	for k, r := range s.Resets {
		if r.Exp < now && r.Until < now {
			delete(s.Resets, k)
		}
	}
	for id, w := range s.Wakers {
		if w.Exp < now && !w.Again {
			delete(s.Wakers, id)
		}
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp, s.Path)
	}
	if err != nil {
		os.Remove(tmp) // jangan ikut memenuhi disk
	}
	return err
}

func hashPw(pw string, salt []byte, iter int) []byte {
	h, _ := pbkdf2.Key(sha256.New, pw, salt, iter, 32)
	return h
}

// Issue membuat token baru untuk email; dipanggil dengan s.mu terkunci.
func (s *AccountStore) Issue(email string) string { return s.issueTok(email, common.RandHex(32)) }

func (s *AccountStore) issueTok(email, tok string) string {
	s.Tokens[proto.TokenKey(tok)] = acctToken{Email: email, Exp: s.Now().Add(proto.TokenTTL).Unix(), Claim: s.Now().Add(tokenClaim).Unix(),
		Out: proto.TokenKey(proto.LogoutSecret(tok)), Google: proto.BareToken(tok)}
	s.trimTokens(email, proto.TokenKey(tok))
	return tok
}

// minAcctPw: password akun membuka semua PC akun itu dan kunci perangkatnya diturunkan darinya, jadi lebih panjang
// dari password PC. Akun lama dengan password lebih pendek tetap bisa masuk; aturan ini untuk password baru.
const minAcctPw = 12

// commonPw = password yang paling sering dipakai / ditebak duluan (dibandingkan tanpa huruf besar-kecil).
var commonPw = map[string]bool{"123456789012": true, "1234567890ab": true, "qwertyuiopas": true, "passwordpassword": true,
	"password1234": true, "password12345": true, "passwordnya123": true, "iloveyou1234": true, "sayangku1234": true,
	"bismillah123": true, "bismillah1234": true, "indonesia123": true, "indonesia1234": true, "admin1234567": true,
	"qwerty123456": true, "1q2w3e4r5t6y": true, "aaaaaaaaaaaa": true, "000000000000": true, "111111111111": true}

func checkNewPw(pw string) *proto.AcctErr {
	if len(pw) < minAcctPw {
		return &proto.AcctErr{Code: 400, Msg: "Password akun minimal 12 karakter (password ini membuka semua PC di akun kamu)"}
	}
	if commonPw[strings.ToLower(pw)] {
		return &proto.AcctErr{Code: 400, Msg: "Password ini terlalu umum dan mudah ditebak. Pakai kalimat atau gabungan kata lain"}
	}
	if len(pw) > 128 {
		return &proto.AcctErr{Code: 400, Msg: "Password maksimal 128 karakter"}
	}
	return nil
}

func (s *AccountStore) Register(email, pw string) (string, *proto.AcctErr) {
	email, ok := cleanEmail(email)
	if !ok {
		return "", &proto.AcctErr{Code: 400, Msg: "Alamat email tidak valid"}
	}
	if e := checkNewPw(pw); e != nil {
		return "", e
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash := hashPw(pw, salt, pwIter) // dihitung di luar kunci
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if _, ok := s.Users[email]; ok {
		return "", &proto.AcctErr{Code: 409, Msg: "Email ini sudah terdaftar. Silakan masuk."}
	}
	if len(s.Users) >= maxAccounts && !s.makeRoom() {
		return "", &proto.AcctErr{Code: 503, Msg: "Pendaftaran sedang penuh"}
	}
	s.Users[email] = &AcctUser{Email: email, Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(hash), Iter: pwIter, Created: s.Now().Unix(), Auth: derivedPw(pw)}
	tok := s.Issue(email)
	if err := s.save(); err != nil {
		delete(s.Users, email)
		delete(s.Tokens, proto.TokenKey(tok))
		return "", &proto.AcctErr{Code: 500, Msg: "Server gagal menyimpan akun"}
	}
	return tok, nil
}

// CheckPw: true bila pw cocok dengan password akun email (waktu sama untuk email yang tidak ada).
func (s *AccountStore) CheckPw(email, pw string) bool {
	_, ok := s.matchPw(email, pw)
	return ok
}

// matchPw seperti CheckPw, dan mengembalikan hash yang dibandingkan. s.mu tidak dipegang selama menghitung, jadi sesudahnya
// password akunnya bisa sudah berganti: yang bergantung padanya membandingkan hash itu lagi di dalam kunci.
func (s *AccountStore) matchPw(email, pw string) (hash string, ok bool) {
	if len(email) > 254 || len(pw) > 128 {
		return "", false
	}
	s.Mu.Lock()
	u := s.Users[email]
	var salt, want []byte
	iter := pwIter
	if u != nil {
		salt, _ = hex.DecodeString(u.Salt)
		want, _ = hex.DecodeString(u.Hash)
		iter, hash = u.Iter, u.Hash
	}
	s.Mu.Unlock()
	if u == nil {
		hashPw(pw, []byte("bebasdesk-dummy-salt"), pwIter) // samakan waktu dengan akun yang ada
		return "", false
	}
	if subtle.ConstantTimeCompare(hashPw(pw, salt, iter), want) != 1 {
		return hash, false
	}
	if derivedPw(pw) {
		s.Mu.Lock()
		if v := s.Users[email]; v != nil && v.Hash == hash && !v.Auth {
			n := *v
			n.Auth = true
			s.Users[email] = &n // ikut tersimpan bersama perubahan berikutnya
		}
		s.Mu.Unlock()
	}
	return hash, true
}

func (s *AccountStore) Login(email, pw string) (string, string, *proto.AcctErr) {
	return s.loginWith(email, pw, "")
}

// loginWith seperti login; sub = akun Google yang disambungkan ke akun itu begitu password-nya terbukti benar, kosong = tidak ada.
func (s *AccountStore) loginWith(email, pw, sub string) (string, string, *proto.AcctErr) {
	email = strings.ToLower(strings.TrimSpace(email))
	hash, ok := s.matchPw(email, pw)
	wrong := &proto.AcctErr{Code: 401, Msg: "Email atau password salah"}
	if !ok {
		return "", "", wrong
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	u := s.Users[email]
	if u == nil || u.Hash != hash { // password-nya diganti selagi diperiksa
		return "", "", wrong
	}
	if by := s.googleOf(sub); by != "" && by != email { // sementara itu tersambung ke akun lain
		return "", "", proto.GoogleSays[proto.GoogleOther]
	}
	old := s.acctData
	s.acctData = old.clone()
	if sub != "" {
		n := *u
		n.Google = sub
		s.Users[email] = &n
	}
	tok := s.Issue(email) // bisa membuang token terlama (trimTokens)
	if err := s.save(); err != nil {
		s.acctData = old
		return "", "", &proto.AcctErr{Code: 500, Msg: "Server gagal menyimpan sesi"}
	}
	return tok, email, nil
}

// Who mengembalikan email pemilik token, atau "" bila tidak valid / kedaluwarsa.
func (s *AccountStore) Who(tok string) string {
	if tok == "" {
		return ""
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	t, ok := s.Tokens[proto.TokenKey(tok)]
	if !ok || t.Exp < s.Now().Unix() {
		return ""
	}
	if t.Out == "" { // dari hub versi lama: hanya di sini hub melihat tokennya, jadi rahasia keluarnya dicatat sekarang, sekali
		t.Out = proto.TokenKey(proto.LogoutSecret(tok))
		s.Tokens[proto.TokenKey(tok)] = t
		s.save()
	}
	return t.Email // tidak memperpanjang tokennya: token yang dicuri tidak boleh hidup terus (accttoken.go)
}

func (s *AccountStore) Logout(tok string) { s.logoutKey(proto.TokenKey(tok)) }

// logoutKey mencabut token yang hash-nya key. Hash itu ada di berkas akun dan cadangannya, jadi bukan bukti apa pun:
// pemanggil memeriksa haknya dulu (tokennya sendiri, atau rahasia keluarnya di revokeLeft).
//
// Token yang sudah berakhir lebih dulu, mis. karena password akun diganti selagi PC itu tidak tersambung: orang di sana tetap
// menekan Keluar, jadi MAC-nya tidak tinggal di akun itu (signedOut). PC yang sementara itu masuk lagi sudah memakai token lain.
func (s *AccountStore) logoutKey(key string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	t, ok := s.Tokens[key]
	if !ok {
		changed := false
		for _, list := range s.Devs {
			for i := range list {
				if d := &list[i]; d.Tok == key && (clearWake(d) || d.Ended) {
					d.Ended, changed = false, true
				}
			}
		}
		if changed {
			s.save()
		}
		return
	}
	for i := range s.Devs[t.Email] { // PC yang keluar tidak meninggalkan MAC-nya
		if d := &s.Devs[t.Email][i]; d.Tok == key {
			clearWake(d)
		}
	}
	delete(s.Tokens, key)
	s.save()
}

// setPassword mengganti password email, mencabut SEMUA token lama, lalu memberi token baru. Bila berkasnya gagal ditulis,
// tidak ada yang berubah: password, token semua PC, kredensial HP dan penjaga, dan kode lupa password tetap seperti semula.
func (s *AccountStore) setPassword(email, pw string) (string, *proto.AcctErr) {
	return s.changePw(email, pw, func(*AcctUser) {})
}

// changePw = setPassword; also mengubah sekalian isian lain akunnya, dalam simpanan yang sama.
func (s *AccountStore) changePw(email, pw string, also func(*AcctUser)) (string, *proto.AcctErr) {
	if e := checkNewPw(pw); e != nil {
		return "", e
	}
	was, same := s.matchPw(email, pw) // diganti dengan password yang sama: kunci di semua PC tetap berlaku
	salt := make([]byte, 16)
	rand.Read(salt)
	hash := hashPw(pw, salt, pwIter)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	u := s.Users[email]
	if u == nil {
		return "", &proto.AcctErr{Code: 404, Msg: "Akun tidak ditemukan"}
	}
	old := s.acctData
	s.acctData = old.clone()
	n := *u
	n.Salt, n.Hash, n.Iter, n.Auth, n.NoPw = hex.EncodeToString(salt), hex.EncodeToString(hash), pwIter, derivedPw(pw), false
	also(&n)
	s.Users[email] = &n
	for k, t := range s.Tokens {
		if t.Email == email {
			delete(s.Tokens, k)
		}
	}
	delete(s.Resets, email)
	s.staleTags(email)
	for i := range s.Devs[email] { // termasuk PC peminta, sampai ia memakai token barunya (forPC, TouchDevice)
		s.Devs[email][i].Ended = true
		switch d := &s.Devs[email][i]; {
		case same && u.Hash == was && d.Key == keyNow:
		case !same && u.Hash == was && u.Auth && d.Key == keyNow:
			d.Key = keyOld
		default: // diganti dari tempat lain pada saat yang sama, akun lama yang baru pindah ke bentuk turunan, atau kuncinya dari
			// password yang lebih lama lagi, yang bisa saja sama dengan yang baru ini
			d.Key = ""
		}
	}
	s.staleWakers(email)
	tok := s.Issue(email)
	if err := s.save(); err != nil {
		s.acctData = old
		return "", &proto.AcctErr{Code: 500, Msg: "Server gagal menyimpan password"}
	}
	return tok, nil
}

// deleteAccount menghapus akun beserta token, daftar mesin, dan wallpaper mesinnya; mengembalikan ID mesinnya.
func (s *AccountStore) deleteAccount(email string) []string {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	var ids []string
	for _, d := range s.Devs[email] {
		ids = append(ids, d.ID)
		os.Remove(s.wallpaperFile(d.ID))
	}
	delete(s.Users, email)
	delete(s.Devs, email)
	delete(s.Resets, email)
	for k, t := range s.Tokens {
		if t.Email == email {
			delete(s.Tokens, k)
		}
	}
	for id, w := range s.Wakers {
		if w.Email == email {
			delete(s.Wakers, id)
		}
	}
	s.save()
	return ids
}

// startReset membuat kode 6 angka untuk lupa password (berlaku 15 menit) dan mengirimnya lewat email. Alamat yang tidak punya akun
// dijawab sama, dan sama cepatnya karena emailnya menyusul: jawabannya tidak bisa dipakai mencari siapa yang terdaftar.
//
// Alamat di -admin yang belum punya akun juga lewat sini: yang mendaftarkannya menjadi admin hub ini, jadi kodenya ditulis di log hub,
// yang hanya bisa dibaca pengelolanya (KAM-19).
func (s *AccountStore) startReset(email string) *proto.AcctErr {
	s.Mu.Lock()
	_, ok := s.Users[email]
	first := !ok && s.kept(email)
	if s.Mail == nil && !first {
		s.Mu.Unlock()
		return &proto.AcctErr{Code: 501, Msg: "Server ini belum bisa mengirim email. Hubungi pengelola server."}
	}
	code := common.RandDigits(6)
	if ok || first {
		r := s.Resets[email] // tiketnya tetap: orang lain yang meminta kode tidak memutus pemiliknya di langkah terakhir
		r.Code, r.Exp, r.Tries = code, s.Now().Add(15*time.Minute).Unix(), 0
		s.Resets[email] = r
	}
	s.Mu.Unlock()
	if first {
		log.Printf("akun pengelola %s belum ada. Kode untuk membuatnya, berlaku 15 menit: %s", email, code)
	}
	if s.Mail != nil && (ok || first) {
		go s.mailCode(s.Mail, email, code)
	}
	return nil
}

// mailCode mengirim kode lupa password, dan mencobanya lagi bila servernya sedang tidak bisa.
func (s *AccountStore) mailCode(m *Mailer, email, code string) {
	defer common.Guard("email kode")
	s.mailing <- struct{}{}
	defer func() { <-s.mailing }()
	body := "Your code for changing your FarGrip account password: " + code + "\r\n\r\n" +
		"Enter this code in FarGrip first. After that you choose the new password.\r\n\r\n" +
		"The code is valid for 15 minutes. Ignore this email if you didn't ask to change your password.\r\n\r\n" +
		"---\r\n\r\n" +
		"Kode untuk mengganti password akun FarGrip Anda: " + code + "\r\n\r\n" +
		"Masukkan dulu kode ini di FarGrip. Sesudah itu Anda membuat password barunya.\r\n\r\n" +
		"Kode berlaku 15 menit. Abaikan email ini kalau Anda tidak meminta penggantian password."
	for _, wait := range []time.Duration{0, 3 * time.Second, 20 * time.Second} {
		time.Sleep(wait)
		err := m.send(email, "FarGrip password code / Kode ganti password FarGrip", body)
		if err == nil {
			return
		}
		log.Printf("akun: kode lupa password tidak terkirim: %v", strings.ReplaceAll(err.Error(), email, "…"))
	}
}

const resetFor = 10 * time.Minute // dari kode yang benar sampai password barunya tersimpan

var (
	badCode   = &proto.AcctErr{Code: 400, Msg: "Kode salah atau sudah kedaluwarsa"}
	lateReset = &proto.AcctErr{Code: 410, Msg: "Sudah terlalu lama sejak kodenya dimasukkan. Minta kode baru, lalu coba lagi."}
)

// rightCode: code adalah kode yang berlaku untuk akun ini. Yang salah dihitung, paling banyak 5 untuk tiap kode, lewat jalan mana pun
// kode itu diperiksa (s.Mu dipegang).
func (s *AccountStore) rightCode(email, code string) bool {
	r := s.Resets[email]
	if r.Code == "" || r.Exp < s.Now().Unix() || r.Tries >= 5 {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.Code), []byte(strings.TrimSpace(code))) == 1 {
		return true
	}
	r.Tries++
	s.Resets[email] = r
	return false
}

// openReset menukar kode yang benar dengan tiket untuk menyimpan password barunya: sekali pakai, selama resetFor, dan hanya untuk akun
// itu. Kodenya habis.
func (s *AccountStore) openReset(email, code string) (pass string, e *proto.AcctErr) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if !s.rightCode(email, code) {
		return "", badCode
	}
	pass = common.RandHex(32)
	s.Resets[email] = acctReset{Pass: pass, Until: s.Now().Add(resetFor).Unix()}
	return pass, nil
}

// takeReset mengambil tiketnya untuk dipakai; put mengembalikannya bila password barunya belum jadi tersimpan.
func (s *AccountStore) takeReset(email, pass string) (put func(), ok bool) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	r := s.Resets[email]
	if r.Pass == "" || r.Until < s.Now().Unix() || subtle.ConstantTimeCompare([]byte(r.Pass), []byte(pass)) != 1 {
		return nil, false
	}
	until := r.Until
	r.Pass = ""
	s.Resets[email] = r
	return func() {
		s.Mu.Lock()
		defer s.Mu.Unlock()
		if r := s.Resets[email]; r.Pass == "" { // selain itu sudah ada tiket yang lebih baru
			r.Pass, r.Until = pass, until
			s.Resets[email] = r
		}
	}, true
}

// finishReset = kode dan password baru sekaligus, seperti yang dikirim aplikasi sebelum 0.3.2. Kodenya baru habis bila password barunya
// tersimpan (setPassword).
func (s *AccountStore) finishReset(email, code, pw string) (string, *proto.AcctErr) {
	return s.finishResetWith(email, code, pw, "")
}

func (s *AccountStore) finishResetWith(email, code, pw, sub string) (string, *proto.AcctErr) {
	s.Mu.Lock()
	ok := s.rightCode(email, code)
	s.Mu.Unlock()
	if !ok {
		return "", badCode
	}
	return s.resetPw(email, pw, sub)
}

// resetPw menyimpan password baru dari orang yang terbukti memegang email itu sekarang, dengan kode atau tiketnya. Akun Google yang dulu
// tersambung bisa milik pemegang yang lama, jadi ikut dilepas, kecuali sub: akun Google dengan email itu, yang pemiliknya baru saja
// dipastikan dalam permintaan yang sama.
func (s *AccountStore) resetPw(email, pw, sub string) (string, *proto.AcctErr) {
	if e := checkNewPw(pw); e != nil {
		return "", e
	}
	s.Mu.Lock()
	_, ok := s.Users[email]
	if !ok {
		delete(s.Resets, email)
	}
	s.Mu.Unlock()
	if !ok { // akun pengelola yang pertama kali dibuat (startReset)
		return s.Register(email, pw)
	}
	return s.changePw(email, pw, func(n *AcctUser) {
		if by := s.googleOf(sub); by == "" || by == email { // selain itu sementara ini sudah tersambung ke akun lain
			n.Google = sub
		} else {
			n.Google = ""
		}
	})
}

// resetOpen: ada kode lupa password yang masih berlaku untuk akun ini.
func (s *AccountStore) resetOpen(email string) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	r := s.Resets[email]
	return r.Code != "" && r.Exp >= s.Now().Unix()
}

// crowded: akun ini sudah berisi PC sebanyak batasnya, dan id belum termasuk.
func (s *AccountStore) crowded(email, id string) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	l := s.Devs[email]
	return common.IdRe.MatchString(id) && len(l) >= s.maxDevs && !slices.ContainsFunc(l, func(d AcctDev) bool { return d.ID == id })
}

// TouchDevice mencatat mesin id milik email (online sekarang). Mesin yang masih tercatat di akun lain dipindah ke email
// (dulu ditolak diam-diam, jadi PC yang pernah masuk akun lain tidak pernah muncul di akun barunya): hanya mesin itu
// sendiri, pemegang kunci host ID itu (hostkeys.go, dicek hub sebelum ini), yang bisa mendaftar dengan ID itu, dan
// token akun baru yang dibawanya berarti pemiliknya masuk ke akun lain di mesin itu. Token mesin itu di akun lama
// dicabut. prev = akun lama ("" = tidak pindah). ok = false: akun itu sudah punya devsMax PC, jadi mesin ini tidak dicatat.
func (s *AccountStore) TouchDevice(email, id, name, tok string, macs []string) (prev string, ok bool) {
	if len(name) > 60 {
		name = name[:60]
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if !s.valid(email, proto.TokenKey(tok)) { // baru saja dicabut (mis. mesin ini dihapus): tidak dicatat lagi di akun itu
		return "", true
	}
	if l := s.Devs[email]; len(l) >= s.maxDevs && !slices.ContainsFunc(l, func(d AcctDev) bool { return d.ID == id }) {
		return "", false
	}
	for e, list := range s.Devs {
		if e == email {
			continue
		}
		for i, d := range list {
			if d.ID != id {
				continue
			}
			s.revokeHeld(e, d)
			s.Devs[e] = append(list[:i:i], list[i+1:]...)
			os.Remove(s.wallpaperFile(id)) // wallpaper diunggah lagi oleh mesin itu di akun barunya
			prev = e
			break
		}
	}
	list := s.Devs[email]
	found := false
	for i := range list {
		if list[i].ID == id {
			list[i].Name, list[i].Last, list[i].Macs, found = name, s.Now().Unix(), macs, true
			list[i].signedIn(tok)
			s.hold(email, &list[i], proto.TokenKey(tok))
		}
	}
	if !found {
		d := AcctDev{ID: id, Name: name, Last: s.Now().Unix(), Macs: macs}
		d.signedIn(tok)
		s.hold(email, &d, proto.TokenKey(tok))
		list = append(list, d)
	}
	s.Devs[email] = list
	if s.ownedBy(proto.TokenKey(tok), id) {
		s.renew(proto.TokenKey(tok))
	}
	s.save()
	return prev, true
}

// tidy membuang yang sudah sangat lama tidak dipakai, tiap jam (s.mu dipegang): PC yang tidak terlihat selama devKeep, dan akun
// tanpa PC, HP, atau penjaga yang tokennya sudah habis semua, jadi tidak ada yang masuk selama TokenTTL. true = ada yang dibuang.
func (s *AccountStore) tidy() (changed bool) {
	now := s.Now()
	for email, list := range s.Devs {
		keep := slices.DeleteFunc(slices.Clone(list), func(d AcctDev) bool {
			old := d.Last < now.Add(-devKeep).Unix()
			if old {
				os.Remove(s.wallpaperFile(d.ID))
			}
			return old
		})
		if len(keep) != len(list) {
			s.Devs[email], changed = keep, true
		}
	}
	used := map[string]bool{}
	for _, t := range s.Tokens {
		used[t.Email] = used[t.Email] || t.Exp >= now.Unix()
	}
	for _, w := range s.Wakers {
		used[w.Email] = true
	}
	for email, u := range s.Users {
		if len(s.Devs[email]) == 0 && !used[email] && u.Created < now.Add(-proto.TokenTTL).Unix() && !s.kept(email) {
			s.forgetUser(email)
			changed = true
		}
	}
	return changed
}

func (s *AccountStore) kept(email string) bool { return s.keep != nil && s.keep(email) }

// makeRoom membuang akun tertua yang tidak punya PC, HP, atau penjaga saat tabelnya penuh (s.mu dipegang).
func (s *AccountStore) makeRoom() bool {
	busy, oldest := map[string]bool{}, ""
	for _, w := range s.Wakers {
		busy[w.Email] = true
	}
	for email, u := range s.Users {
		if len(s.Devs[email]) == 0 && !busy[email] && !s.kept(email) && (oldest == "" || u.Created < s.Users[oldest].Created) {
			oldest = email
		}
	}
	if oldest != "" {
		s.forgetUser(oldest)
	}
	return oldest != ""
}

// forgetUser menghapus akun yang tidak punya PC (s.mu dipegang, tanpa menyimpan).
func (s *AccountStore) forgetUser(email string) {
	delete(s.Users, email)
	delete(s.Devs, email)
	delete(s.Resets, email)
	for k, t := range s.Tokens {
		if t.Email == email {
			delete(s.Tokens, k)
		}
	}
}

func (s *AccountStore) seenDevice(email, id string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for i := range s.Devs[email] {
		if s.Devs[email][i].ID == id {
			s.Devs[email][i].Last = s.Now().Unix()
		}
	}
	s.save()
}

func (s *AccountStore) Has(email string) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return s.Users[email] != nil
}

// wallpaperFile = berkas wallpaper terakhir mesin id (JPEG kecil dari mesin itu sendiri).
func (s *AccountStore) wallpaperFile(id string) string {
	return filepath.Join(filepath.Dir(s.Path), "wallpapers", id+".jpg")
}

// putWall menyimpan wallpaper mesin id. Kepemilikannya diperiksa saat berkasnya diganti, bukan saat unggahannya mulai: sementara itu
// mesinnya bisa pindah akun, dan gambar dari akun lama tidak boleh tampil di sana (KAM-55).
func (s *AccountStore) putWall(email, id string, b []byte) *proto.AcctErr {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if !slices.ContainsFunc(s.Devs[email], func(d AcctDev) bool { return d.ID == id }) {
		return &proto.AcctErr{Code: 403, Msg: "Mesin itu bukan milik akun ini"}
	}
	p, was := s.wallpaperFile(id), int64(0)
	if st, err := os.Stat(p); err == nil {
		was = st.Size()
	}
	if time.Since(s.wallsAt) >= wallCheck { // yang dihapus di tempat lain ikut terhitung di sini
		s.walls, s.wallsAt = 0, time.Now()
		ents, _ := os.ReadDir(filepath.Dir(p))
		for _, e := range ents {
			if i, err := e.Info(); err == nil {
				s.walls += i.Size()
			}
		}
	}
	if s.walls-was+int64(len(b)) > maxWalls {
		return &proto.AcctErr{Code: 507, Msg: "Server tidak punya ruang lagi untuk gambar"}
	}
	os.MkdirAll(filepath.Dir(p), 0o700)
	if os.WriteFile(p+".tmp", b, 0o600) != nil || os.Rename(p+".tmp", p) != nil {
		return &proto.AcctErr{Code: 500, Msg: "Server gagal menyimpan gambar"}
	}
	s.walls += int64(len(b)) - was
	return nil
}

func (s *AccountStore) Owns(email, id string) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for _, d := range s.Devs[email] {
		if d.ID == id {
			return true
		}
	}
	return false
}

// removeDevice mengeluarkan mesin dari akun dan mencabut semua token yang dipegang mesin itu, supaya mesin itu
// tidak otomatis masuk lagi ke akun saat tersambung ulang ke hub (di mesin itu akun jadi keluar). Hasil = hash token
// yang dicabut. Token yang tidak dipegang mesin lain ikut dicabut, kecuali tok (token peminta): bisa jadi itu token lain
// mesin itu yang tidak tercatat (dari hub versi lama, atau belum pernah dipakai mendaftar). Kunci perangkat akun
// (acctkey.go) sama di semua PC akun itu dan baru berganti bersama password akun, jadi aplikasi menyarankan ganti password
// sesudahnya.
func (s *AccountStore) removeDevice(email, id, tok string) (revoked []string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	var keep []AcctDev
	found := false
	for _, d := range s.Devs[email] {
		if d.ID != id {
			keep = append(keep, d)
			continue
		}
		found = true
		revoked = append(revoked, s.revokeHeld(email, d)...)
	}
	if !found {
		return nil
	}
	os.Remove(s.wallpaperFile(id))
	s.Devs[email] = keep
	revoked = append(revoked, s.revokeUnheld(email, proto.TokenKey(tok))...)
	s.save()
	return revoked
}

func (s *AccountStore) Devices(email string) []AcctDev {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return append([]AcctDev(nil), s.Devs[email]...)
}

// acctIn = isi permintaan akun dari aplikasi. Password dan New disimpan sebagai hash apa adanya: dari aplikasi sekarang
// berupa nilai auth turunan (acctkey.go), dari aplikasi sebelum commit 94b4bc7 password asli. Hub tidak bisa membedakan
// keduanya. Aplikasi lama tetap dilayani, karena menolaknya di sini tidak melindungi siapa pun (password-nya sudah
// terkirim); yang menjamin password asli tidak dikirim adalah aplikasinya (acctclient.go). Akun lama berpindah ke bentuk
// turunan begitu password barunya dikirim aplikasi sekarang lewat lupa password.
type acctIn struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	New      string `json:"new"`
	Code     string `json:"code"`
	Reset    string `json:"reset"` // forgot: tiket dari forgot/check
	ID       string `json:"id"`    // wake: PC yang dinyalakan; masuk akun dan password baru: PC peminta (forPC)
	Sig      string `json:"sig"`   // wake: tanda tangan pengirim (wol.go)
	Delay    int    `json:"delay"` // wake: detik penjaga menunggu sebelum mengirim
	Guess    bool   `json:"guess"` // wake: lewat penjaga yang dulu satu jaringan (WakeHub.Guess); sig-nya tanpa tanda jaringan
	Kind     string `json:"kind"`  // pair, /api/bangun/pasang: WakerPhone / WakerGuard (bangun.go)
	Name     string `json:"name"`  // pair: nama HP atau penjaga; google/start: nama perangkat peminta

	// masuk dengan Google (google.go); Flow, Secret, dan Ticket juga menggantikan password akun untuk akun yang belum memilikinya
	Flow   string `json:"flow"`
	Secret string `json:"secret"`
	Ticket string `json:"ticket"`
	App    string `json:"app"`    // AskWeb, AskApp, askDroid
	Aim    string `json:"aim"`    // AimSure, atau kosong
	Port   string `json:"port"`   // AskApp: port aplikasinya di 127.0.0.1
	Hub    string `json:"hub"`    // AskApp: alamat hub ini seperti yang dipakai aplikasi itu
	Lang   string `json:"lang"`   // bahasa halaman /google: id atau en
	Create string `json:"create"` // bukan kosong = buat akunnya bila belum ada
}

// notifyAcct mengabari semua host akun-akun itu yang sedang online bahwa daftar mesin akunnya berubah (masuk, keluar,
// dihapus, pindah akun, jumlah sesi): dasbor di sana langsung memuat ulang daftarnya, tanpa menunggu cek berkala (No. 4).
// skip = koneksi host yang menyebabkan perubahan itu (tidak perlu dikabari).
func (h *Hub) notifyAcct(skip *proto.WsConn, emails ...string) {
	var to []*proto.WsConn
	h.Mu.Lock()
	for _, hh := range h.Hosts {
		if hh.ws == skip {
			continue
		}
		for _, e := range emails {
			if e != "" && hh.acct == e {
				to = append(to, hh.ws)
				break
			}
		}
	}
	h.Mu.Unlock()
	for _, ws := range to {
		ws.Send(proto.Msg{T: "acct-devs"})
	}
}

// dropAcctHosts mengabari host akun email yang sedang online (id kosong = semua mesin akun itu) bahwa tokennya dicabut,
// lalu memutusnya supaya mendaftar ulang; pemanggil sudah mencabut tokennya. Host yang tidak mendapat atau tidak mengenal
// kabarnya dinilai lagi saat mendaftar ulang. toks = hash token yang baru dicabut: host akun itu yang mendaftar dengan
// salah satunya ikut, walau ID-nya lain.
func (h *Hub) dropAcctHosts(email, id string, toks ...string) {
	h.Mu.Lock()
	var drop []*proto.WsConn
	for hid, hh := range h.Hosts {
		if hh.acct == email && (id == "" || hid == id || slices.Contains(toks, hh.tok)) {
			hh.acct = ""
			drop = append(drop, hh.ws)
		}
	}
	h.Mu.Unlock()
	if id == "" { // password baru, atau akunnya dihapus: kredensial penjaga ikut berakhir
		h.dropGuards(email, "")
	}
	for _, ws := range drop {
		go func() { // masing-masing sendiri: satu host yang macet tidak menunda kabar ke yang lain
			ws.Send(proto.Msg{T: proto.AcctRevoked, Reason: proto.AcctEnded})
			ws.Close()
		}()
	}
}

// Pesan yang sama di jalur password (EnableAccounts) dan jalur Google (googleRoutes).
var (
	acctBusy    = &proto.AcctErr{Code: 503, Msg: "Server sedang sibuk. Coba lagi sebentar lagi."}
	acctCrowded = &proto.AcctErr{Code: 409, Msg: "Akun ini sudah penuh. Masuk lewat browser atau PC lain, lalu hapus PC yang tidak dipakai lagi."}
	acctJoinErr = &proto.AcctErr{Code: 429, Msg: "Terlalu banyak akun baru dari jaringan ini. Coba lagi satu jam lagi."}
	acctKeptErr = &proto.AcctErr{Code: 403, Msg: "Alamat ini milik pengelola server. Pilih \"Lupa password?\": kodenya ditulis di log server."}
)

func Bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// EnableAccounts mengaktifkan /api/account/* di hub ini (hanya mode server/VPS).
func (h *Hub) EnableAccounts(path string, mail *Mailer) error {
	st, err := openAccounts(path)
	if err != nil {
		return err
	}
	st.Mail = mail
	h.Accts, h.acctLim = st, newAcctLimits()
	go st.renewLoop(cmp.Or(h.RenewEvery, tokenRenewEvery))
	lim := h.acctLim
	fail := func(w http.ResponseWriter, e *proto.AcctErr) {
		w.WriteHeader(e.Code)
		common.WriteJSON(w, map[string]string{"error": e.Msg})
	}
	// gone = 401 beserta sebab tokennya tidak berlaku lagi, untuk permintaan yang membuat PC keluar dari akun
	gone := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		common.WriteJSON(w, map[string]string{"error": "Sesi berakhir, silakan masuk lagi", "why": st.whyGone(Bearer(r))})
	}
	// post membungkus: hanya POST, JSON kecil, batas per IP.
	postAt := func(per **addrLimiter, f func(w http.ResponseWriter, r *http.Request, in acctIn)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				fail(w, &proto.AcctErr{Code: 405, Msg: "Metode tidak didukung"})
				return
			}
			if !(*per).allow(h.clientIP(r)) {
				fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan. Tunggu 1 menit."})
				return
			}
			var in acctIn
			if json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&in) != nil {
				fail(w, &proto.AcctErr{Code: 400, Msg: "Data tidak terbaca"})
				return
			}
			f(w, r, in)
		}
	}
	post := func(f func(w http.ResponseWriter, r *http.Request, in acctIn)) http.HandlerFunc {
		return postAt(&lim.ip, f)
	}
	busy := acctBusy
	h.mux.HandleFunc("/api/account/register", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email, _ := cleanEmail(in.Email)
		ip := h.clientIP(r)
		if st.kept(email) && !st.Has(email) { // yang mendaftarkannya menjadi admin hub ini (startReset)
			fail(w, acctKeptErr)
			return
		}
		if !lim.join.allow(ip) {
			fail(w, acctJoinErr)
			return
		}
		leave, ok := lim.hash.enter(r.Context(), access.LimitKey(ip), false)
		if !ok {
			lim.join.undo(ip)
			fail(w, busy)
			return
		}
		defer leave()
		tok, e := st.Register(email, in.Password)
		if e != nil {
			fail(w, e)
			return
		}
		lim.known.add(email, access.LimitKey(ip))
		st.forPC(tok, in.ID)
		log.Printf("akun baru") // tanpa alamatnya: log hub disimpan lebih lama daripada akunnya
		common.WriteJSON(w, map[string]string{"email": email, "token": tok})
	}))
	signIn := func(w http.ResponseWriter, r *http.Request, in acctIn, email, sub string) bool {
		src := access.LimitKey(h.clientIP(r))
		known := lim.known.has(email, src)
		undo, ok := lim.login.take(email, src, known) // dihitung salah dulu, juga yang masih diperiksa
		if !ok {
			fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan untuk akun ini. Coba lagi beberapa menit lagi."})
			return false
		}
		leave, ok := lim.hash.enter(r.Context(), src, known)
		if !ok {
			undo()
			fail(w, busy)
			return false
		}
		defer leave()
		tok, email, e := st.loginWith(email, in.Password, sub)
		if e != nil {
			fail(w, e)
			return false
		}
		undo()
		lim.login.forget(email, src)
		lim.known.add(email, src)
		if st.crowded(email, in.ID) {
			st.Logout(tok)
			fail(w, acctCrowded)
			return false
		}
		st.forPC(tok, in.ID)
		common.WriteJSON(w, map[string]string{"email": email, "token": tok})
		return true
	}
	h.mux.HandleFunc("/api/account/login", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email, ok := cleanEmail(in.Email)
		if !ok {
			fail(w, &proto.AcctErr{Code: 401, Msg: "Email atau password salah"})
			return
		}
		signIn(w, r, in, email, "")
	}))
	h.googleRoutes(func(f func(w http.ResponseWriter, r *http.Request, in acctIn)) http.HandlerFunc {
		return postAt(&lim.google, f)
	}, signIn)
	h.mux.HandleFunc("/api/account/me", func(w http.ResponseWriter, r *http.Request) {
		email := st.Who(Bearer(r))
		if email == "" {
			gone(w, r)
			return
		}
		out := map[string]any{"email": email}
		if google, noPw := st.ways(email); google { // akun tanpa Google dijawab seperti dulu
			out["google"], out["noPw"] = true, noPw
		}
		common.WriteJSON(w, out)
	})
	// daftar mesin milik akun + status online / jumlah sesi dari hub
	h.mux.HandleFunc("/api/account/devices", func(w http.ResponseWriter, r *http.Request) {
		email := st.Who(Bearer(r))
		if email == "" {
			gone(w, r)
			return
		}
		if r.Method == http.MethodPost { // hapus mesin dari akun: {"id": "..."}
			var in struct{ ID string }
			if json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in) != nil || !common.IdRe.MatchString(in.ID) {
				fail(w, &proto.AcctErr{Code: 400, Msg: "Data tidak terbaca"})
				return
			}
			h.dropAcctHosts(email, in.ID, st.removeDevice(email, in.ID, Bearer(r))...)
			h.notifyAcct(nil, email)
		}
		type dev struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Online bool   `json:"online"`
			Count  int    `json:"count"`
			Last   int64  `json:"last"`
			Wake   bool   `json:"wake"` // bisa dicoba dinyalakan lewat Wake-on-LAN
			Near   bool   `json:"near"` // mungkin satu jaringan dengan yang bertanya: situs hub memastikan browser tidak meremote PC-nya sendiri
			Pub    string `json:"pub,omitempty"`
			// Out = tersambung ke hub ini tanpa akun (mis. sesudah password akun diganti): masih bisa dibuka dengan password
			// PC itu. Online tetap false, supaya aplikasi lama tidak mencoba tanpa password. Selalu dikirim, juga false:
			// dari situ aplikasi tahu hub ini mengenalnya.
			Out bool `json:"out"`
			// KeyOld = password akun diganti sejak PC itu terakhir masuk akun: ia tidak bisa lagi mengendalikan PC lain di akun
			// ini, juga bila sedang mati. Tidak dikirim = belum diketahui (AcctDev.Key).
			KeyOld *bool `json:"keyOld,omitempty"`
			// NoKey = masuk lewat Google tanpa password akun: tidak bisa mengendalikan PC lain tanpa password PC itu, dan sebaliknya
			NoKey bool `json:"noKey,omitempty"`

			Kids []string `json:"kids,omitempty"` // kunci bangun yang dipegangnya (wolkey.go); hanya PC yang online
		}
		out, ip, devs := []dev{}, h.clientIP(r), st.Devices(email) // sebelum h.mu: berkas akun yang sedang disimpan tidak menahan seluruh hub
		lim.known.add(email, access.LimitKey(ip))
		h.Mu.Lock()
		for _, d := range devs {
			x := dev{ID: d.ID, Name: d.Name, Last: d.Last, Wake: len(d.Macs) > 0, Pub: d.Pub, NoKey: d.NoKey}
			if d.Key != "" {
				old := d.Key == keyOld
				x.KeyOld = &old
			}
			if hh := h.Hosts[d.ID]; hh != nil && hh.acct == email {
				x.Online, x.Count, x.Last, x.Kids = true, hh.count, time.Now().Unix(), hh.kids()
				x.Near = sameNet(ip, hh.ip)
			} else if hh != nil && hh.acct == "" { // di akun lain: tidak disebut
				x.Out = true
			}
			out = append(out, x)
		}
		h.Mu.Unlock()
		// daftar terpisah: aplikasi lama hanya membaca devices, jadi HP dan penjaga tidak tampil sebagai PC di sana
		common.WriteJSON(w, map[string]any{"devices": out, "guards": h.wakerList(email)})
	})
	// wallpaper mesin akun: POST (JPEG mentah, dari mesin itu) dan GET (untuk kartu perangkat)
	h.mux.HandleFunc("/api/account/wallpaper", func(w http.ResponseWriter, r *http.Request) {
		email := st.Who(Bearer(r))
		if email == "" {
			fail(w, &proto.AcctErr{Code: 401, Msg: "Sesi berakhir, silakan masuk lagi"})
			return
		}
		id := r.URL.Query().Get("id")
		if !common.IdRe.MatchString(id) || !st.Owns(email, id) {
			fail(w, &proto.AcctErr{Code: 403, Msg: "Mesin itu bukan milik akun ini"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			f, err := os.Open(st.wallpaperFile(id))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Cache-Control", "private, max-age=60")
			io.Copy(w, f)
		case http.MethodPost:
			b, err := io.ReadAll(io.LimitReader(r.Body, 400<<10+1))
			if err != nil || len(b) > 400<<10 || len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
				fail(w, &proto.AcctErr{Code: 400, Msg: "Gambar harus JPEG maksimal 400 KB"})
				return
			}
			if !lim.walls.Allow(id) {
				fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu sering"})
				return
			}
			if e := st.putWall(email, id, b); e != nil {
				fail(w, e)
				return
			}
			common.WriteJSON(w, map[string]bool{"ok": true})
		default:
			fail(w, &proto.AcctErr{Code: 405, Msg: "Metode tidak didukung"})
		}
	})
	// Wake-on-LAN (wolhub.go): paket ajaib dikirim mesin lain akun ini yang online di jaringan mesin yang mati, karena
	// paket broadcast tidak bisa menyeberang internet.
	h.mux.HandleFunc("/api/account/wake", h.serveWake(post))
	h.wakerRoutes(post)
	h.siteRoutes()
	// ganti password: {password (lama), new}; semua sesi lain ikut keluar. Akun tanpa password akun membuat yang pertama dengan bukti
	// dari Google: {flow, secret, ticket, new}; perangkat lain tetap masuk
	h.mux.HandleFunc("/api/account/password", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email := st.Who(Bearer(r))
		if email == "" {
			fail(w, &proto.AcctErr{Code: 401, Msg: "Sesi berakhir, silakan masuk lagi"})
			return
		}
		if !lim.mine.Allow(email) {
			fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan. Coba lagi beberapa menit lagi."})
			return
		}
		leave, ok := lim.hash.enter(r.Context(), access.LimitKey(h.clientIP(r)), true)
		if !ok {
			lim.mine.Undo(email)
			fail(w, busy)
			return
		}
		defer leave()
		if in.Flow != "" {
			put, e := h.proven(in, email)
			if e != nil {
				fail(w, e)
				return
			}
			tok, e := st.firstPassword(email, in.New, Bearer(r))
			if e != nil {
				put()
				fail(w, e)
				return
			}
			st.forPC(tok, in.ID)
			common.WriteJSON(w, map[string]string{"email": email, "token": tok})
			return
		}
		if !st.CheckPw(email, in.Password) {
			fail(w, &proto.AcctErr{Code: 403, Msg: "Password lama salah"})
			return
		}
		tok, e := st.setPassword(email, in.New)
		if e != nil {
			fail(w, e)
			return
		}
		lim.known.drop(email) // yang dulu masuk dengan password lama tidak dikenal lagi
		lim.known.add(email, access.LimitKey(h.clientIP(r)))
		st.forPC(tok, in.ID)
		h.dropAcctHosts(email, "")
		common.WriteJSON(w, map[string]string{"email": email, "token": tok})
	}))
	// hapus akun: {password}, atau bukti dari Google {flow, secret, ticket}
	h.mux.HandleFunc("/api/account/delete", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email := st.Who(Bearer(r))
		if email == "" {
			fail(w, &proto.AcctErr{Code: 401, Msg: "Sesi berakhir, silakan masuk lagi"})
			return
		}
		if !lim.mine.Allow(email) {
			fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan. Coba lagi beberapa menit lagi."})
			return
		}
		if st.kept(email) {
			fail(w, &proto.AcctErr{Code: 403, Msg: "Akun ini pengelola server. Lepas dulu dari -admin di servernya."})
			return
		}
		leave, ok := lim.hash.enter(r.Context(), access.LimitKey(h.clientIP(r)), true)
		if !ok {
			lim.mine.Undo(email)
			fail(w, busy)
			return
		}
		defer leave()
		if in.Flow != "" {
			if _, e := h.proven(in, email); e != nil {
				fail(w, e)
				return
			}
		} else if !st.CheckPw(email, in.Password) {
			fail(w, &proto.AcctErr{Code: 403, Msg: "Password salah"})
			return
		}
		st.deleteAccount(email)
		lim.known.drop(email)
		h.dropAcctHosts(email, "")
		log.Printf("akun dihapus")
		common.WriteJSON(w, map[string]bool{"ok": true})
	}))
	// Lupa password, tiga langkah: {email} -> kode dikirim lewat email; {email, code} ke /forgot/check -> {reset}, tiketnya; lalu
	// {email, reset, new} -> password baru. Aplikasi sebelum 0.3.2 mengirim {email, code, new} sekaligus.
	badMail := &proto.AcctErr{Code: 400, Msg: "Alamat email tidak valid"}
	tooMany := &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan untuk akun ini. Coba lagi beberapa menit lagi."}
	// failWhy = fail, dengan sebab yang dibaca halamannya: "code" = kodenya salah, "late" = tiketnya habis
	failWhy := func(w http.ResponseWriter, e *proto.AcctErr, why string) {
		w.WriteHeader(e.Code)
		common.WriteJSON(w, map[string]string{"error": e.Msg, "why": why})
	}
	// guess mencatat satu kode yang dicoba. Batasnya bersama untuk kedua jalan, dan sama untuk alamat yang tidak punya akun. nil = tidak
	// diperiksa, dan sebabnya sudah dijawab.
	guess := func(w http.ResponseWriter, email, src string, known bool) (undo func()) {
		// Belum ada yang meminta kode: tidak ada yang bisa ditebak, jadi tidak dihitung. Orang asing tidak bisa menghabiskan jatahnya
		// tanpa pemiliknya menerima email.
		if lim.asked.Free(email) && !st.resetOpen(email) {
			failWhy(w, badCode, "code")
			return nil
		}
		undo, ok := lim.codes.take(email, src, known)
		if !ok {
			fail(w, tooMany)
		}
		return undo
	}
	h.mux.HandleFunc("/api/account/forgot/check", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email, ok := cleanEmail(in.Email)
		if !ok {
			fail(w, badMail)
			return
		}
		src := access.LimitKey(h.clientIP(r))
		undo := guess(w, email, src, lim.known.has(email, src))
		if undo == nil {
			return
		}
		pass, e := st.openReset(email, in.Code)
		if e != nil {
			failWhy(w, e, "code")
			return
		}
		undo()
		lim.codes.forget(email, src)
		common.WriteJSON(w, map[string]string{"reset": pass})
	}))
	h.mux.HandleFunc("/api/account/forgot", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email, ok := cleanEmail(in.Email)
		if !ok {
			fail(w, badMail)
			return
		}
		src := access.LimitKey(h.clientIP(r))
		known := lim.known.has(email, src)
		if in.Code == "" && in.Reset == "" {
			undo, ok := lim.mails.take(email, src, known)
			if !ok {
				fail(w, tooMany)
				return
			}
			if e := st.startReset(email); e != nil {
				undo()
				fail(w, e)
				return
			}
			lim.asked.Forget(email)
			lim.asked.Allow(email)
			common.WriteJSON(w, map[string]bool{"sent": true})
			return
		}
		var undo func() // tiketnya masih bisa dipakai, atau kodenya tidak dihitung sebagai tebakan
		if in.Reset != "" {
			if undo, ok = st.takeReset(email, in.Reset); !ok {
				failWhy(w, lateReset, "late")
				return
			}
			known = true
		} else if undo = guess(w, email, src, known); undo == nil {
			return
		}
		leave, ok := lim.hash.enter(r.Context(), src, known)
		if !ok {
			undo()
			fail(w, busy)
			return
		}
		defer leave()
		sub, put := h.provenMail(in, email)
		was, _ := st.ways(email)
		var tok string
		var e *proto.AcctErr
		if in.Reset != "" {
			if tok, e = st.resetPw(email, in.New, sub); e != nil {
				undo()
			}
		} else if tok, e = st.finishResetWith(email, in.Code, in.New, sub); e == nil {
			undo()
			lim.codes.forget(email, src)
		}
		if e != nil {
			put()
			fail(w, e)
			return
		}
		lim.known.drop(email) // yang dulu masuk dengan password lama tidak dikenal lagi
		lim.known.add(email, src)
		st.forPC(tok, in.ID)
		h.dropAcctHosts(email, "")
		out := map[string]any{"email": email, "token": tok}
		if now, _ := st.ways(email); now {
			out["google"] = true
		} else if was {
			out["cut"] = true // Google-nya terputus: disambungkan lagi dengan password baru ini
		}
		common.WriteJSON(w, out)
	}))
	h.mux.HandleFunc("/api/account/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, &proto.AcctErr{Code: 405, Msg: "Metode tidak didukung"})
			return
		}
		if tok := Bearer(r); tok != "" {
			st.Logout(tok)
			common.WriteJSON(w, map[string]bool{"ok": true})
			return
		}
		if !lim.left.allow(h.clientIP(r)) { // tanpa token: pesan keluar yang tertunda (acctleft.go)
			fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan. Tunggu 1 menit."})
			return
		}
		st.serveLeft(w, r)
	})
	return nil
}
