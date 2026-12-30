package proto

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Password akun tidak pernah dikirim ke hub. Dari email + password, aplikasi menurunkan dua nilai:
//   - auth: dikirim ke hub sebagai "password" saat daftar/masuk/ganti password (hub meng-hash lagi);
//   - kunci perangkat: hanya disimpan di PC yang masuk ke akun itu. Dari kunci inilah PC-PC satu akun
//     saling membuktikan diri lewat PAKE (pake.go) di jalur mana pun, tanpa bertanya ke hub.
//
// Hub yang jahat hanya tahu auth; tanpa password ia tidak bisa menghitung kunci perangkat.
const acctKDFIter = 200_000

// Label "bebasdesk-…" di sini, dan di semua kunci, tanda tangan, MAC, dan pesan lain, memang nama lama: label itu ikut dihitung di
// kedua ujung sambungan dan tersimpan di akun yang sudah ada, jadi tidak ikut berganti nama. Menggantinya memutus semuanya.
func AcctSecrets(email, pw string) (auth, devKey string) {
	email = strings.ToLower(strings.TrimSpace(email))
	a, _ := pbkdf2.Key(sha256.New, pw, []byte("bebasdesk-auth-v1|"+email), acctKDFIter, 32)
	d, _ := pbkdf2.Key(sha256.New, pw, []byte("bebasdesk-device-v1|"+email), acctKDFIter, 32)
	return hex.EncodeToString(a), hex.EncodeToString(d)
}

// AcctPwRule = aturan password akun; dicek di aplikasi karena hub hanya melihat auth (selalu 64 karakter).
func AcctPwRule(pw string) string {
	switch {
	case len(pw) < 8:
		return "Password minimal 8 karakter"
	case len(pw) > 128:
		return "Password maksimal 128 karakter"
	}
	return ""
}
