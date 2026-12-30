package common

import (
	"unicode/utf8"
)

// TruncUTF8 memotong s menjadi paling banyak n byte tanpa memotong karakter.
func TruncUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func YaTidak(b bool) string {
	if b {
		return "ya"
	}
	return "tidak"
}
