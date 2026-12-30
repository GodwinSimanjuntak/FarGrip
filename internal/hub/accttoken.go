package hub

// Umur dan pemilik token akun di hub. Token berlaku TokenTTL sejak masuk akun. Token yang dipakai sebuah PC mendaftar ke
// hub diperpanjang sendiri, supaya PC tanpa pengawasan tidak keluar dari akunnya hanya karena waktu lewat: tiap host kini
// menghapus akunnya begitu hub menjawab 401 (acctrevoke.go). Yang memperpanjang hanya dua hal: pendaftaran host, yang
// membuktikan kunci ID PC itu (hostkeys.go), dan koneksi host itu selama masih tersambung. Itu pun hanya untuk PC pemilik
// token itu (acctToken.PC): ID baru boleh didaftarkan siapa saja, jadi ID karangan pencuri token tidak membuktikan apa pun.
// Permintaan yang hanya membawa token (mis. /api/account/me) tidak pernah memperpanjang. Token yang dicuri jadi hanya
// hidup selama PC pemiliknya masih memakainya. Nilai tokennya tidak berubah.
//
// Pemiliknya PC yang disebut aplikasi saat masuk akun (forPC). Aplikasi versi lama tidak menyebutnya: pemilik tokennya PC
// pertama yang mendaftar dalam tokenClaim sejak token dibuat (acctToken.Claim); biasanya itu hitungan detik setelah masuk
// akun. Sesudah batas itu, dan sejak token dipakai di halaman /admin, token tanpa pemilik tidak pernah mendapat pemilik:
// habis 90 hari sejak masuk, tidak diperpanjang, dan dihitung tidak terpakai oleh revokeUnheld dan trimTokens.

import (
	"slices"
	"sort"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

const (
	tokenRenewBelow = 60 * 24 * time.Hour // sisa kurang dari ini: diperpanjang menjadi TokenTTL sejak sekarang
	tokenRenewEvery = time.Hour           // seberapa sering token host yang tersambung diperiksa
	tokenClaim      = 10 * time.Minute    // selama ini sejak dibuat, token bisa menjadi milik PC yang mendaftar dengannya
)

// valid: token berhash k ada, milik email, dan belum habis (s.mu dipegang).
func (s *AccountStore) valid(email, k string) bool {
	t, ok := s.Tokens[k]
	return ok && t.Email == email && t.Exp >= s.Now().Unix()
}

// whyGone = sebab token tok tidak berlaku lagi: AcctExpired, AcctEnded, atau "" bila masih berlaku atau tidak bisa dipastikan.
// Token yang habis dibuang dari berkas, jadi sesudah itu dilihat dari PC yang terakhir memakainya: selama password akunnya tidak
// diganti sejak itu dan PC-nya sudah tidak terlihat selama token bisa bertahan tanpa diperpanjang, yang mengakhirinya umurnya.
// PC yang tidak ada di daftar mana pun bisa saja dikeluarkan, bisa juga tidak pernah mendaftar.
func (s *AccountStore) whyGone(tok string) string {
	k := proto.TokenKey(tok)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	now := s.Now()
	if t, ok := s.Tokens[k]; ok {
		if t.Exp < now.Unix() {
			return proto.AcctExpired
		}
		return ""
	}
	for _, list := range s.Devs {
		for _, d := range list {
			switch {
			case !slices.Contains(d.held(), k):
				continue
			case d.Ended:
				return proto.AcctEnded
			case d.Key == keyNow && d.Last < now.Add(-tokenRenewBelow).Unix():
				return proto.AcctExpired
			}
			return ""
		}
	}
	return ""
}

// ownedBy: token berhash k milik PC id; token yang baru dibuat dan belum punya pemilik menjadi miliknya (s.mu dipegang).
func (s *AccountStore) ownedBy(k, id string) bool {
	t, ok := s.Tokens[k]
	if ok && t.PC == "" && s.Now().Unix() < t.Claim {
		t.PC, t.Claim = id, 0
		s.Tokens[k] = t
	}
	return ok && t.PC == id
}

// forPC: token tok yang baru dibuat diminta aplikasi di PC id, jadi milik PC itu, kapan pun ia bisa mendaftar (hub bisa
// menundanya sendiri: ClaimLim). id kosong = aplikasi versi lama atau halaman /admin.
func (s *AccountStore) forPC(tok, id string) {
	if !common.IdRe.MatchString(id) {
		return
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if k := proto.TokenKey(tok); s.ownedBy(k, id) {
		list := s.Devs[s.Tokens[k].Email]
		for i := range list { // baru masuk akun, jadi memegang kunci yang sekarang walau belum mendaftar
			if list[i].ID == id {
				list[i].Key, list[i].Ended = keyNow, false
			}
		}
		s.save()
	}
}

// notPC: token tok dipakai di halaman /admin, jadi bukan token PC. Yang belum punya pemilik tidak akan pernah mendapatnya.
func (s *AccountStore) notPC(tok string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	k := proto.TokenKey(tok)
	if t, ok := s.Tokens[k]; ok && t.Claim != 0 {
		t.Claim = 0
		s.Tokens[k] = t
		s.save()
	}
}

// ownTokens mengisi pemilik token dari berkas hub versi lama, sekali saja (AccountStore.Owned): mesin pertama di daftar
// akun itu yang tercatat memakainya, supaya PC yang sedang masuk akun tetap diperpanjang. Token yang tidak tercatat dipakai
// PC mana pun (mis. halaman /admin) tetap tanpa pemilik.
func (s *AccountStore) ownTokens() {
	for email, list := range s.Devs {
		for _, d := range list {
			for _, k := range d.held() {
				if t := s.Tokens[k]; t.Email == email && t.PC == "" {
					t.PC = d.ID
					s.Tokens[k] = t
				}
			}
		}
	}
}

// renew memperpanjang token berhash k; token yang sudah dicabut atau habis tidak pernah dihidupkan lagi. true = berubah
// (s.mu dipegang).
func (s *AccountStore) renew(k string) bool {
	now := s.Now()
	t, ok := s.Tokens[k]
	if !ok || t.Exp < now.Unix() || t.Exp >= now.Add(tokenRenewBelow).Unix() {
		return false
	}
	t.Exp = now.Add(proto.TokenTTL).Unix()
	s.Tokens[k] = t
	return true
}

// held = hash semua token yang tercatat dipakai mesin ini mendaftar, juga yang bukan miliknya (lihat keeps).
func (d AcctDev) held() []string {
	if d.Tok == "" || slices.Contains(d.Toks, d.Tok) {
		return d.Toks
	}
	return append(slices.Clone(d.Toks), d.Tok) // data lama: hanya Tok
}

// keeps: token berhash k dipegang mesin d: miliknya, dan tercatat dipakainya mendaftar (s.mu dipegang).
func (s *AccountStore) keeps(d AcctDev, k string) bool {
	return s.Tokens[k].PC == d.ID && slices.Contains(d.held(), k)
}

// hold mencatat bahwa mesin d milik email sekarang memakai token berhash k; token lamanya yang masih berlaku tetap
// tercatat (s.mu dipegang).
func (s *AccountStore) hold(email string, d *AcctDev, k string) {
	var toks []string
	for _, x := range d.held() {
		if x != k && s.valid(email, x) {
			toks = append(toks, x)
		}
	}
	d.Tok, d.Toks = k, append(toks, k)
}

// revokeHeld mencabut semua token milik email yang pernah dipakai mesin d mendaftar; hasil = yang dicabut (s.mu dipegang).
func (s *AccountStore) revokeHeld(email string, d AcctDev) (gone []string) {
	for _, k := range d.held() {
		if t, ok := s.Tokens[k]; ok && t.Email == email {
			delete(s.Tokens, k)
			gone = append(gone, k)
		}
	}
	return gone
}

// revokeUnheld mencabut token milik email yang tidak dipegang mesin mana pun di daftarnya, kecuali keep (s.mu dipegang).
func (s *AccountStore) revokeUnheld(email, keep string) (gone []string) {
	for k, t := range s.Tokens {
		if t.Email == email && k != keep && !slices.ContainsFunc(s.Devs[email], func(d AcctDev) bool { return s.keeps(d, k) }) {
			delete(s.Tokens, k)
			gone = append(gone, k)
		}
	}
	return gone
}

// trimTokens membuang token email yang melebihi maxTokens, kecuali fresh (yang baru dibuat). Urutannya: yang tidak
// dipegang mesin mana pun, token lama sebuah mesin, token mesin yang sedang offline, baru token mesin yang tersambung; di
// tiap golongan yang paling cepat habis lebih dulu (s.mu dipegang).
func (s *AccountStore) trimTokens(email, fresh string) {
	rank := map[string]int{}
	for _, d := range s.Devs[email] {
		for _, k := range d.held() {
			if s.keeps(d, k) {
				rank[k] = 1
			}
		}
		if s.keeps(d, d.Tok) {
			rank[d.Tok] = 2
		}
	}
	var mine []string
	for k, t := range s.Tokens {
		switch {
		case t.Email != email || k == fresh:
			continue
		case !s.valid(email, k):
			delete(s.Tokens, k)
			continue
		case s.live[k] > 0:
			rank[k] = 3
		}
		mine = append(mine, k)
	}
	sort.Slice(mine, func(i, j int) bool {
		a, b := mine[i], mine[j]
		if rank[a] != rank[b] {
			return rank[a] < rank[b]
		}
		return s.Tokens[a].Exp < s.Tokens[b].Exp
	})
	for i := 0; i < len(mine)+1-maxTokens; i++ {
		delete(s.Tokens, mine[i])
	}
}

// hostOnline mencatat koneksi host id yang memakai token berhash k; fungsi hasilnya dipanggil saat koneksi itu putus.
// Koneksi ID yang bukan pemilik token itu tidak dihitung, jadi tidak memperpanjangnya.
func (s *AccountStore) hostOnline(k, id string) (offline func()) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if !s.ownedBy(k, id) {
		return func() {}
	}
	return s.track(k)
}

// track menghitung satu koneksi yang memakai k: hash token, atau ID penjaga (bangun.go). Fungsi hasilnya dipanggil saat
// koneksi itu putus (s.mu dipegang).
func (s *AccountStore) track(k string) (offline func()) {
	s.live[k]++
	return func() {
		s.Mu.Lock()
		defer s.Mu.Unlock()
		if s.live[k]--; s.live[k] <= 0 {
			delete(s.live, k)
		}
	}
}

// renewLoop memperpanjang token host, dan kredensial penjaga (bangun.go), yang sedang tersambung: satu koneksi bisa dipakai
// berbulan-bulan tanpa mendaftar ulang.
func (s *AccountStore) renewLoop(every time.Duration) {
	for range time.Tick(every) {
		s.Mu.Lock()
		changed := false
		for k := range s.live {
			changed = s.renew(k) || s.touchWaker(k) || changed
		}
		if s.tidy() || changed {
			s.save()
		}
		s.Mu.Unlock()
	}
}

// setPub menyimpan kunci identitas mesin id (pakeid.go) dari pendaftarannya; kosong = versi lama, tidak bisa membuktikannya.
func (s *AccountStore) setPub(email, id, pub string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for i := range s.Devs[email] {
		if d := &s.Devs[email][i]; d.ID == id && d.Pub != pub {
			d.Pub = pub
			s.save()
		}
	}
}
