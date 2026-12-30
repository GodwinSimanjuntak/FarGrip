package main

// Keluar dari akun selagi hub tidak terjangkau: tokennya tetap berlaku di hub, dan MAC, tanda jaringan, serta tanda
// tangan PC ini tinggal di akun itu (wolhub.go). Dengan hub bawaan, PC ini juga tidak pernah mendaftar lagi tanpa akun,
// jadi hub tidak akan tahu sendiri. Karena itu pesan keluarnya disimpan di config.json dan diulang sampai hub menjawab,
// atau sampai tokennya pasti sudah kedaluwarsa.
//
// Yang disimpan bukan tokennya, melainkan rahasia keluarnya (logoutSecret), yang hanya bisa mencabut token itu. Hub hanya
// menyimpan hash rahasia itu di sebelah tokennya (acctToken.Out), jadi nilai dari berkas akun hub atau cadangannya tidak
// diterima sebagai pesan keluar. Dulu pesannya berisi hash tokennya, padahal hash yang sama adalah kunci token di berkas itu.

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"time"
)

// acctLeftMax = pesan keluar terbanyak yang disimpan; yang paling lama dibuang.
const acctLeftMax = 5

// acctLeft = satu pesan keluar yang belum sampai. Alamat hub yang diatur saat keluar ikut disimpan, jadi
// mengganti alamatnya sesudah itu tidak membelokkan pesannya. Alamat yang diganti sebelum keluar tidak tertangani: hub asal
// token belum dicatat (KAM-27), jadi pesannya pergi ke hub yang baru dan data di hub lama tertinggal.
type acctLeft struct {
	Hub string `json:"hub"`
	Tok string `json:"tok"` // hash tokennya (tokenKey): menunjuk token di hub, tidak membuktikan apa pun
	Out string `json:"out"` // rahasia keluar token itu (logoutSecret)
	At  int64  `json:"at"`  // kapan keluar dari akun (detik Unix)

	Old  string `json:"accountToken,omitempty"` // bentuk sebelum cdbe2e4 menyimpan tokennya; dikosongkan settleLeft
	live string // token dari Old, hanya di memori sampai aplikasi ditutup
}

// same: pesan yang sama di berkas. live tidak pernah tersimpan.
func (l acctLeft) same(o acctLeft) bool {
	l.live, o.live = "", ""
	return l == o
}

// logoutSecret = rahasia keluar token tok. Labelnya memisahkannya dari tokenKey; dari hash token, rahasia ini tidak bisa
// dihitung, dan rahasia ini bukan token.
func logoutSecret(tok string) string { return tokenKey("logout\n" + tok) }

func newLeft(hub, tok string, at int64) acctLeft {
	return acctLeft{Hub: hub, Tok: tokenKey(tok), Out: logoutSecret(tok), At: at}
}

// settleLeft (loadConfig) mengubah pesan dari dua bentuk lama, yang hanya ada di build uji; true = config.json harus ditulis
// ulang. Yang berisi token menjadi bentuk sekarang, dan tokennya hilang dari berkas dalam tulisan yang sama. Selama aplikasi
// masih jalan pesannya tetap dikirim dengan token itu: hub yang diperbarui sesudah PC ini keluar tidak pernah melihat tokennya
// lagi, jadi tidak punya hash rahasianya. Yang hanya berisi hash token (cdbe2e4) tidak membuktikan apa pun bagi hub dan
// dibuang; tokennya habis sendiri di hub (tokenTTL).
func settleLeft(list []acctLeft) ([]acctLeft, bool) {
	var keep []acctLeft
	changed := false
	for _, l := range list {
		switch {
		case l.Old != "":
			tok := l.Old
			l, changed = newLeft(l.Hub, tok, l.At), true
			l.live = tok
		case l.Out == "":
			log.Printf("akun: pesan keluar yang tertunda dibuang: bentuk lamanya tidak lagi diterima hub")
			changed = true
			continue
		}
		keep = append(keep, l)
	}
	return keep, changed
}

// serveLeft (hub) melayani pesan keluar yang tertunda, {"tok": hash token, "out": rahasia keluarnya}. "left" di jawabannya =
// token itu tidak berlaku lagi. Isian lain, juga {"left": hash token} dari cdbe2e4, dijawab seperti hub lama: {ok:true}
// tanpa mencabut apa pun.
func (s *accountStore) serveLeft(w http.ResponseWriter, r *http.Request) {
	var in struct{ Tok, Out string }
	json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in)
	out := map[string]bool{"ok": true}
	if in.Tok != "" && in.Out != "" && s.revokeLeft(in.Tok, in.Out) {
		out["left"] = true
	}
	writeJSON(w, out)
}

// revokeLeft mencabut token berhash key bila secret memang rahasia keluarnya. true = token itu tidak ada (lagi). false juga
// untuk token dari hub versi lama yang belum dipakai sejak hub diperbarui (Out kosong): haknya tidak bisa diperiksa. Token yang
// sudah tidak ada tidak punya rahasia lagi; yang masih dikerjakan hanya menghapus MAC PC-nya (logoutKey).
func (s *accountStore) revokeLeft(key, secret string) bool {
	s.mu.Lock()
	t, ok := s.Tokens[key]
	s.mu.Unlock()
	if ok && subtle.ConstantTimeCompare([]byte(t.Out), []byte(tokenKey(secret))) != 1 {
		return false
	}
	s.logoutKey(key)
	return true
}

// send mengirim pesan keluar yang tersimpan. true = hub memastikannya dengan "left". Jawaban lain berarti pesannya belum
// sampai, juga 404 dan 405: hub yang memberi token ini pasti punya fitur akun, jadi itu jawaban proxy di depannya selagi hub
// mati, atau pengalihan ke alamat baru yang mengubah POST menjadi GET. {ok:true} saja datang dari hub versi lama; itu cukup
// hanya bila pesannya dikirim dengan tokennya sendiri (live), seperti keluar akun biasa.
func (l acctLeft) send() bool {
	var out struct{ OK, Left bool }
	code, err := acctDo(http.MethodPost, l.Hub, "logout", map[string]string{"tok": l.Tok, "out": l.Out}, l.live, &out)
	return err == nil && code == http.StatusOK && (out.Left || l.live != "" && out.OK)
}

// retry mengulang pesan keluar yang tersimpan. done bukan kosong = tidak perlu disimpan lagi, dan isinya untuk log. Hub
// yang tidak pernah kembali tidak ditanya selamanya: sesudah tokenTTL tokennya sudah kedaluwarsa sendiri di hub.
func (l acctLeft) retry(now time.Time) (done string) {
	switch {
	case l.send():
		return "sudah sampai ke hub"
	case now.Sub(time.Unix(l.At, 0)) > tokenTTL:
		return "dibuang: tokennya sudah kedaluwarsa"
	}
	return ""
}

func addLeft(list []acctLeft, l acctLeft) []acctLeft {
	list = append(slices.Clone(list), l)
	return list[max(0, len(list)-acctLeftMax):]
}

func dropLeft(list []acctLeft, l acctLeft) []acctLeft {
	return slices.DeleteFunc(slices.Clone(list), func(x acctLeft) bool { return x == l })
}
