package media

import (
	"testing"
	"time"
)

// simulasi loop perekam audio: tiap 10 ms membaca data (bila ada) lalu mengisi hening.
// deliver(i) = jumlah sampel yang terbaca pada tick ke-i (0 = tidak ada data).
func runTimeline(ticks int, deliver func(i int) int) (data, zeros int64, zeroAt []int) {
	start := time.Unix(1000, 0)
	tl := newPCMTimeline(48000)
	for i := 0; i < ticks; i++ {
		now := start.Add(time.Duration(i) * 10 * time.Millisecond)
		if n := deliver(i); n > 0 {
			tl.data(now, n)
			data += int64(n)
		}
		if z := tl.silence(now); z > 0 {
			zeros += z
			zeroAt = append(zeroAt, i)
		}
	}
	return
}

func TestPCMTimelineStallIsNotSilence(t *testing.T) {
	// suara terus diputar (480 sampel tiap 10 ms), tapi loop perekam telat 90 ms beberapa kali (CPU sibuk): setelah
	// telat, data yang tertunda terbaca sekaligus. Tidak boleh ada nol yang disisipkan di tengah suara.
	stalled := map[int]bool{}
	for _, s := range []int{50, 120, 300} {
		for k := 0; k < 9; k++ {
			stalled[s+k] = true
		}
	}
	data, zeros, at := runTimeline(500, func(i int) int {
		if stalled[i] {
			return 0
		}
		if stalled[i-1] { // tertunda 9 tick: semuanya terbaca sekarang
			return 480 * 10
		}
		return 480
	})
	if zeros != 0 {
		t.Fatalf("nol disisipkan di tengah suara: %d sampel (tick %v)", zeros, at)
	}
	if data != 500*480 {
		t.Fatalf("data hilang: %d dari %d", data, 500*480)
	}
}

func TestPCMTimelineFillsRealSilence(t *testing.T) {
	// 200 ms suara, 1 detik tidak ada yang diputar, lalu suara lagi
	data, zeros, at := runTimeline(200, func(i int) int {
		if i < 20 || i >= 120 {
			return 480
		}
		return 0
	})
	// hening 1 detik (tick 20..119) diisi kurang lebih 1 detik nol: tidak kurang dari 980 ms, tidak lebih dari 1 detik
	if zeros < 48000*98/100 || zeros > 48000 {
		t.Fatalf("hening 1 detik diisi %d sampel nol", zeros)
	}
	// pengisian baru mulai setelah sepi >= 120 ms, dan berhenti begitu suara kembali
	if at[0] < 19+12 || at[len(at)-1] >= 120 {
		t.Fatalf("pengisian nol pada tick %v", at)
	}
	if data != 100*480 {
		t.Fatalf("data: %d", data)
	}
}

func TestPCMTimelineStartsSilent(t *testing.T) {
	// aplikasi baru dibuka, belum ada suara: encoder tetap mendapat nol mengikuti waktu
	_, zeros, _ := runTimeline(51, func(int) int { return 0 })
	if zeros < 48000*45/100 || zeros > 48000/2 {
		t.Fatalf("500 ms hening awal diisi %d sampel", zeros)
	}
}

func TestPCMTimelineClockDrift(t *testing.T) {
	// jam perangkat audio 1% lebih lambat / lebih cepat dari jam PC selama 60 detik: tidak ada nol yang disisipkan,
	// dan tidak ada data yang dibuang (dulu: nol tiap kali tertinggal 30 ms, data dibuang tiap kali maju 100 ms)
	for _, per := range []int{475, 485} {
		data, zeros, _ := runTimeline(6000, func(int) int { return per })
		if zeros != 0 || data != int64(6000*per) {
			t.Fatalf("%d sampel/10 ms: nol %d, data %d", per, zeros, data)
		}
	}
}
