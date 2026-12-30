package media

import (
	"time"
)

// pcmTimeline menjaga aliran PCM ke encoder audio tetap rata (audio_windows.go):
//   - data dari WASAPI loopback ditulis apa adanya dan tidak pernah dibuang; jam perangkat audio yang sedikit lebih
//     cepat atau lambat dari jam PC ditangani penerima (NetEQ), bukan dengan membuang/menyisipkan sampel;
//   - hening (loopback tidak mengirim apa pun saat tidak ada suara diputar) diisi nol mengikuti jam dinding, supaya
//     encoder tetap mengeluarkan paket dan cap waktu RTP tetap sejalan dengan waktu;
//   - keterlambatan membaca (CPU sibuk, mis. encoder video libx264) BUKAN hening: datanya masih di buffer WASAPI dan
//     akan terbaca. Dulu telat 30 ms saja sudah disisipi nol di tengah suara, jadi suara terdengar putus-putus.
type pcmTimeline struct {
	rate  int           // sampel per detik (per kanal)
	quiet time.Duration // tanpa data selama ini = hening sungguhan
	slack time.Duration // isi nol sampai sedikit di belakang jam dinding

	written   int64     // sampel yang sudah ditulis ke encoder (data + nol)
	anchorAt  time.Time // saat data terakhir diterima (atau awal)
	anchorPos int64     // posisi (sampel) pada saat itu
}

func newPCMTimeline(rate int) *pcmTimeline {
	return &pcmTimeline{rate: rate, quiet: 120 * time.Millisecond, slack: 10 * time.Millisecond}
}

// data dicatat setelah frames sampel dari perangkat ditulis ke encoder.
func (t *pcmTimeline) data(now time.Time, frames int) {
	if frames <= 0 {
		return
	}
	t.written += int64(frames)
	t.anchorAt, t.anchorPos = now, t.written
}

// silence = jumlah sampel nol yang harus ditulis sekarang (dicatat sebagai sudah ditulis). 0 selama masih ada suara
// atau belum lama sepi.
func (t *pcmTimeline) silence(now time.Time) int64 {
	if t.anchorAt.IsZero() { // awal: hitung dari sekarang
		t.anchorAt, t.anchorPos = now, t.written
		return 0
	}
	idle := now.Sub(t.anchorAt)
	if idle < t.quiet {
		return 0
	}
	want := t.anchorPos + int64((idle-t.slack).Seconds()*float64(t.rate))
	if want <= t.written {
		return 0
	}
	n := want - t.written
	t.written = want
	return n
}

const RecCheck = time.Second // speaker utama Windows diperiksa sesering ini

// RecWatch menentukan kapan rekaman suara PC ini harus dibuka ulang: speaker utamanya diganti, mis. headset dicolokkan di tengah sesi,
// atau proses yang dilewati berganti (OwnVoice di lendvoice_windows.go).
type RecWatch struct {
	End  string // speaker yang sedang direkam; "" = semua suara PC ini, jadi tidak bergantung pada speaker mana pun
	Skip uint32 // yang diminta dilewati saat membukanya
	Next time.Time
}

// Moved: speaker menjawab speaker utama yang sekarang; "" = tidak ada atau tidak terbaca, dan yang lama diteruskan.
func (w *RecWatch) Moved(now time.Time, skip uint32, speaker func() string) bool {
	if skip != w.Skip {
		return true
	}
	if w.End == "" || now.Before(w.Next) {
		return false
	}
	w.Next = now.Add(RecCheck)
	id := speaker()
	return id != "" && id != w.End
}

const (
	recOverlap = 100 * time.Millisecond // rekaman yang melewati satu proses selalu mulai dengan sekitar 30 ms sunyi
	recTail    = 500 * time.Millisecond // kabel virtual menahan suara yang lewat; VB-CABLE Pack 46 sekitar 150 ms, dan bisa disetel lebih
)

// RecTurn: perekam lama (melewati from) dan penggantinya (melewati to) sudah jalan berdampingan selama since, dan yang diminta sekarang
// melewati want. swap = pakai penggantinya; drop = buang penggantinya, permintaannya berubah lagi. lost: yang lama tidak bisa diteruskan.
func RecTurn(from, to, want uint32, since time.Duration, lost bool) (swap, drop bool) {
	switch {
	case lost:
		return true, false
	case to != want:
		return false, true
	case from != 0 && to == 0: // suara pengontrol yang terakhir masih di dalam kabelnya
		return since >= recTail, false
	}
	return since >= recOverlap, false
}
