package proto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Sign menandatangani "PC id di jaringan net boleh dibangunkan lewat macs". exp nol = berlaku terus (dibuat PC tujuan saat
// mendaftar, karena sesudah itu PC-nya mati); selain itu dibuat pengirim untuk satu perintah.
func (k WakeKey) Sign(id, net string, macs []string, exp time.Time) string {
	return k.SignLater(id, net, macs, 0, exp)
}

// SignLater = sign untuk perintah yang baru dijalankan penjaga sesudah delay detik; 0 = sign biasa.
func (k WakeKey) SignLater(id, net string, macs []string, delay int, exp time.Time) string {
	e := "0"
	if !exp.IsZero() {
		e = strconv.FormatInt(exp.Unix(), 10)
	}
	return k.Kid + "." + e + "." + hex.EncodeToString(ed25519.Sign(k.Sig, WolLaterText(id, net, macs, delay, e)))
}

const (
	WakeKeyMax = 64 // sebanyak token satu akun: tiap PC membuat paling banyak satu
)

// WakeKey = satu kunci bangun. Yang disimpan hanya benihnya (64 hex).
type WakeKey struct {
	Kid string // pengenal yang boleh dilihat hub: sidik jari kunci publiknya
	Sig ed25519.PrivateKey
	Pub ed25519.PublicKey
	Net []byte // kunci tanda jaringan
}

func Derive(secret []byte, label string) []byte {
	b, err := hkdf.Key(sha256.New, secret, nil, label, 32)
	if err != nil {
		panic(err)
	}
	return b
}

// Sealer = AES-GCM dengan kunci turunan ke (kunci sesi PAKE) khusus untuk label itu.
func Sealer(ke []byte, label string) cipher.AEAD {
	b, _ := aes.NewCipher(Derive(ke, label))
	g, _ := cipher.NewGCM(b)
	return g
}

func ParseWakeKey(s string) (k WakeKey, ok bool) {
	seed, err := hex.DecodeString(s)
	if err != nil || len(seed) != 32 || hex.EncodeToString(seed) != s { // satu kunci, satu tulisan
		return k, false
	}
	k.Sig = ed25519.NewKeyFromSeed(Derive(seed, "bebasdesk-bangun-tanda-tangan"))
	k.Pub = k.Sig.Public().(ed25519.PublicKey)
	k.Net = Derive(seed, "bebasdesk-bangun-jaringan")
	k.Kid = WakeKid(k.Pub)
	return k, true
}

// WolText = yang ditandatangani, sebagai JSON: batas antarisian tidak bisa digeser hub. Tanpa jeda bentuknya tetap seperti
// sebelum ada jeda, jadi PC versi itu dan versi ini saling mengenali tanda tangannya.
func WolText(id, net string, macs []string, e string) []byte {
	b, _ := json.Marshal([]any{"bebasdesk-bangun-v2", id, net, macs, e})
	return b
}

func WolLaterText(id, net string, macs []string, delay int, e string) []byte {
	if delay == 0 {
		return WolText(id, net, macs, e)
	}
	b, _ := json.Marshal([]any{"bebasdesk-bangun-v2-jeda", id, net, macs, e, delay})
	return b
}

// Paruh pemeriksa sebuah kunci bangun = kunci publiknya dan kunci tanda jaringannya (128 hex). Hanya ini yang didapat penjaga
// yang bukan PC (bangun.go): cukup untuk menghitung tanda jaringannya sendiri dan memeriksa perintah bangun, tidak untuk
// menandatangani, dan benihnya tidak bisa dihitung darinya.
func (k WakeKey) Half() string { return hex.EncodeToString(k.Pub) + hex.EncodeToString(k.Net) }

func WakeKid(pub ed25519.PublicKey) string {
	id := sha256.Sum256(pub)
	return hex.EncodeToString(id[:8])
}

// AddKeys menambahkan kunci yang belum ada di belakang; yang sudah ada tidak pernah digeser atau dibuang.
func AddKeys(have, got string) string {
	out := strings.Fields(have)
	for _, s := range strings.Fields(got) {
		if _, ok := ParseWakeKey(s); ok && !slices.Contains(out, s) && len(out) < WakeKeyMax {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// Tag = "<kid>.<tanda jaringan home>"; sesudah titik kosong bila jaringannya tidak dikenal.
func (k WakeKey) Tag(home string) string {
	if home == "" {
		return k.Kid + "."
	}
	m := hmac.New(sha256.New, k.Net)
	m.Write([]byte(home))
	return k.Kid + "." + hex.EncodeToString(m.Sum(nil)[:16])
}
