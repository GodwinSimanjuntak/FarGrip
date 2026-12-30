package common

import (
	"crypto/rand"
	"encoding/hex"
	"math/big"
	"regexp"
)

func FormatID(id string) string {
	out := ""
	for i, r := range id {
		if i > 0 && i%3 == 0 {
			out += " "
		}
		out += string(r)
	}
	return out
}

func RandDigits(n int) string {
	b := make([]byte, n)
	for i := range b {
		lo := int64(0)
		if i == 0 {
			lo = 1
		}
		v, _ := rand.Int(rand.Reader, big.NewInt(10-lo))
		b[i] = byte('0' + lo + v.Int64())
	}
	return string(b)
}

func RandPassword(n int) string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	for i := range b {
		v, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b[i] = alphabet[v.Int64()]
	}
	return string(b)
}

func RandHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

var IdRe = regexp.MustCompile(`^[0-9]{6,12}$`)

// NormID = ID FarGrip tanpa spasi; "" bila bukan ID (mis. alamat LAN / IP, atau isian asal).
func NormID(s string) string {
	b := make([]byte, 0, 16)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			b = append(b, c)
		case c == ' ' || c == '-':
		default:
			return ""
		}
		if len(b) > 16 {
			return ""
		}
	}
	if len(b) < 6 {
		return ""
	}
	return string(b)
}
