package proto

// Bukti identitas PC di mode akun. Semua PC satu akun memegang kunci akun yang sama, jadi lolos PAKE hanya berarti "salah
// satu PC akun ini, sekarang atau dulu": perangkat yang sudah dikeluarkan dari akun masih bisa menjawab atas nama PC lain
// di jaringan lokal (penemuan LAN tidak diverifikasi). Yang membedakan tiap PC adalah kunci ID-nya (Config.Key), yang
// dicocokkan hub saat pendaftaran (hostkeys.go). Dari kunci itu tiap PC menurunkan satu pasangan kunci P-256:
//
//	host -> hub     register  {pub: S}         S = s*G, disimpan hub bersama PC itu dan dibagikan di daftar mesin akun
//	host -> client  pake      {.., idp}        idp = HMAC(SHA-256(label + s*X), transkrip), X = x*G milik client
//
// Client menghitung titik yang sama dari x*S. Tanpa s, titik itu tidak bisa dihitung, dan transkripnya memuat titik acak
// kedua pihak dan rahasia bersamanya, jadi idp dari sambungan lain tidak bisa dipakai ulang.
//
// Versi lama: host lama tidak mengirim pub maupun idp, dan pengendali lama mengabaikan idp. Pengendali sekarang yang tidak
// punya S untuk PC tujuan (host atau hub lama) menyambung lewat hub, karena hub hanya menerima ID itu dari pemegang
// kuncinya; kalau hub tidak bisa memastikannya, password PC itu diminta (acctBase di web/app.js).

import (
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"strings"
)

const pakeIDLabel = "bebasdesk-id-v1\n"

// hostScalar = kunci rahasia identitas (s) yang diturunkan dari kunci ID host.
func hostScalar(key string) *big.Int {
	a := sha256.Sum256([]byte("bebasdesk-id-s0\n" + key))
	b := sha256.Sum256([]byte("bebasdesk-id-s1\n" + key))
	s := new(big.Int).SetBytes(append(a[:], b[:]...))
	s.Mod(s, pakeCurve.Params().N)
	if s.Sign() == 0 {
		s.SetInt64(1)
	}
	return s
}

// HostPub = kunci identitas umum (S) PC dengan kunci ID host ini: SEC1 tak terkompresi, hex.
func HostPub(key string) string {
	x, y := pakeCurve.ScalarBaseMult(pakeScalarBytes(hostScalar(key)))
	return hex.EncodeToString(elliptic.Marshal(pakeCurve, x, y))
}

// CleanPub: kunci identitas dari pendaftaran; "" bila bukan titik P-256.
func CleanPub(pub string) string {
	b, err := hex.DecodeString(pub)
	if err != nil {
		return ""
	}
	if x, _ := elliptic.Unmarshal(pakeCurve, b); x == nil {
		return ""
	}
	return strings.ToLower(pub)
}

func pakeIDProof(zx, zy *big.Int, tt []byte) []byte {
	k := sha256.Sum256(append([]byte(pakeIDLabel), elliptic.Marshal(pakeCurve, zx, zy)...))
	m := hmac.New(sha256.New, k[:])
	m.Write(tt)
	return m.Sum(nil)
}

// Identity = idp untuk percobaan ini. PA yang rusak dijawab acak, seperti cB, supaya bentuk balasannya sama.
func (p *PakeHost) Identity(key string, w *big.Int, pAhex string) string {
	out := make([]byte, 32)
	rand.Read(out)
	if pA, err := hex.DecodeString(pAhex); p.valid && err == nil {
		if x, y, err := pakeUnmask(w, pA, pakeMx, pakeMy); err == nil {
			zx, zy := pakeCurve.ScalarMult(x, y, pakeScalarBytes(hostScalar(key)))
			out = pakeIDProof(zx, zy, p.Keys.tt)
		}
	}
	return hex.EncodeToString(out)
}

// proved: yang menjawab memegang kunci identitas pub. keys = hasil finish. Aplikasi memakai web/pake.js.
func (c *pakeClient) proved(keys PakeKeys, pub, idp string) bool {
	b, err := hex.DecodeString(pub)
	if err != nil {
		return false
	}
	x, y := elliptic.Unmarshal(pakeCurve, b)
	got, err := hex.DecodeString(idp)
	if x == nil || err != nil {
		return false
	}
	zx, zy := pakeCurve.ScalarMult(x, y, pakeScalarBytes(c.x))
	return hmac.Equal(got, pakeIDProof(zx, zy, keys.tt))
}
