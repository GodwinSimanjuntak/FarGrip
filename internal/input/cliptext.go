package input

import (
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

// Teks di clipboard yang disalin antar PC. Yang pendek satu pesan: ["c", teks] ke PC yang diremote, {t:"clip", text} ke
// pengontrolnya. Browser menolak pesan di atas 256 KB, jadi yang panjang dipotong seperti gambar: {t:"cliptext", id, i, n, d}.

const (
	ClipTextMax = 8 << 20   // teks terpanjang (UTF-8) yang dikirim dan diterima
	ClipOneMax  = 200 << 10 // pesan terbesar yang masih dikirim utuh
	ClipOldMax  = 255 << 10 // sama, untuk pengontrol yang tidak mengenal potongannya: sampai batas satu pesan di browser
)

var (
	ErrClipboardBusy   = errors.New("clipboard sedang dipakai aplikasi lain")
	ErrClipboardNoText = errors.New("tidak ada teks di clipboard")
	ErrClipboardBig    = errors.New("teks clipboard terlalu panjang")
)

// SameClipText: teks yang sama, juga bila akhir barisnya ditulis lain (browser dan HP memakai \n, Windows \r\n).
func SameClipText(a, b string) bool {
	return a == b || strings.ReplaceAll(a, "\r\n", "\n") == strings.ReplaceAll(b, "\r\n", "\n")
}

// ClipParts memotong isi clipboard menjadi pesan kanal ctrl.
func ClipParts(t, id string, p []byte) []map[string]any {
	n := (len(p) + clipChunk - 1) / clipChunk
	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		end := min(len(p), (i+1)*clipChunk)
		out = append(out, map[string]any{"t": t, "id": id, "i": i, "n": n,
			"d": base64.StdEncoding.EncodeToString(p[i*clipChunk : end])})
	}
	return out
}

// ClipWatch memutuskan kapan isi baru di clipboard dibaca, dari nomor urutnya. Program menulis beberapa format berturut-turut dan
// nomornya naik di tiap format; yang membaca di tengahnya menahan clipboard yang masih dipakai program itu. Jadi ditunggu tenang dulu.
type ClipWatch struct {
	seq   uint32    // yang sudah ditangani, atau ditulis FarGrip sendiri
	next  uint32    // yang baru dan belum tenang; 0 = tidak ada
	at    time.Time // sejak kapan nomornya next
	begin time.Time // sejak kapan ada yang baru
}

const (
	clipQuiet = 90 * time.Millisecond
	clipLate  = 600 * time.Millisecond // nomornya tidak kunjung tenang: tetap dibaca
)

// Skip: isi dengan nomor ini bukan berita, karena sudah ada sebelum sesinya atau ditulis FarGrip sendiri.
func (w *ClipWatch) Skip(seq uint32) { w.seq, w.next = seq, 0 }

// Again: isi yang barusan dilaporkan siap ternyata belum terbaca, jadi sebentar lagi dilaporkan sekali lagi.
func (w *ClipWatch) Again(now time.Time) { w.seq, w.next, w.at, w.begin = 0, w.seq, now, now }

// Knows: isi dengan nomor ini sudah ditangani.
func (w *ClipWatch) Knows(seq uint32) bool { return seq != 0 && w.seq == seq }

// Look dipanggil berkala dengan nomor yang sekarang. fresh = ada yang baru disalin (sekali), ready = isinya sudah bisa dibaca.
func (w *ClipWatch) Look(seq uint32, now time.Time) (fresh, ready bool) {
	switch {
	case seq == 0 || seq == w.seq: // 0 = Windows tidak mengizinkan clipboard dilihat
		w.next = 0
		return false, false
	case w.next == 0:
		w.next, w.at, w.begin = seq, now, now
		return true, false
	case w.next != seq:
		w.next, w.at = seq, now
	}
	if now.Sub(w.at) < clipQuiet && now.Sub(w.begin) < clipLate {
		return false, false
	}
	w.Skip(seq)
	return false, true
}
