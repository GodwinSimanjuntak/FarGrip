package common

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"
)

const rareLogGap = 10 * time.Minute

// RareLines mengingat baris log yang baru ditulis.
type RareLines struct {
	Mu sync.Mutex
	At map[string]time.Time
}

var RareLog = RareLines{At: map[string]time.Time{}}

// Due: baris dengan isi ini belum ditulis dalam rareLogGap terakhir.
func (r *RareLines) Due(line string, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if t, ok := r.At[line]; ok && now.Sub(t) < rareLogGap {
		return false
	}
	if len(r.At) >= 100 { // isi yang selalu berbeda tidak menumpuk di memori
		clear(r.At)
	}
	r.At[line] = now
	return true
}

// LogText membuang karakter kontrol (baris baru, tab, ESC, juga C1), pemisah baris dan paragraf Unicode (U+2028, U+2029),
// dan pengatur arah tulisan (misalnya U+202E) dari teks yang bisa diisi pihak lain, supaya teks itu tidak bisa memalsukan
// baris log atau mengirim perintah ke terminal yang menampilkannya.
func LogText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control) {
			return -1
		}
		return r
	}, s)
}

// LogRare = log.Printf untuk percobaan ulang yang gagal tiap beberapa detik dengan sebab yang sama.
func LogRare(format string, a ...any) {
	if line := fmt.Sprintf(format, a...); RareLog.Due(line, time.Now()) {
		log.Print(line)
	}
}
