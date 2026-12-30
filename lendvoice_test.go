package main

import (
	"encoding/binary"
	"math"
	"math/rand"
	"slices"
	"testing"
)

func voicePacket(num uint16, at int, f func(i int) float64) []byte {
	b := make([]byte, voiceMsg)
	binary.LittleEndian.PutUint16(b, num)
	for i := range voicePkt {
		binary.LittleEndian.PutUint16(b[2+2*i:], uint16(int16(math.Round(f(at+i)*32767))))
	}
	return b
}

// voiceRun menjalankan pengirim dan kartu suara dengan jamnya masing-masing selama secs detik: ppm = selisih jam pengirim, delay = tunda
// tiap paket (ms; negatif = hilang). Hasilnya suara yang keluar dan isi penyangga (ms) di tiap detik.
func voiceRun(b *voiceBuf, secs int, ppm float64, first uint16, f func(i int) float64, delay func(k int) float64) (out []int16, depth []float64) {
	type arrival struct {
		ms  float64
		msg []byte
	}
	var line []arrival
	for k := range secs*50 + 50 { // jam pengirim bisa lebih cepat
		if d := delay(k); d >= 0 {
			line = append(line, arrival{float64(k+1)*20*(1-ppm/1e6) + d, voicePacket(first+uint16(k), k*voicePkt, f)})
		}
	}
	slices.SortStableFunc(line, func(a, b arrival) int { return int(math.Round((a.ms - b.ms) * 1000)) })
	chunk := make([]int16, 10*voiceMs) // kartu suara mengambil tiap 10 ms
	for ms := 0; ms < secs*1000; ms += 10 {
		for len(line) > 0 && line[0].ms <= float64(ms) {
			b.push(line[0].msg)
			line = line[1:]
		}
		b.pull(chunk)
		out = append(out, chunk...)
		if ms%1000 == 990 {
			depth = append(depth, b.depth/voiceMs)
		}
	}
	return out, depth
}

func tone(hz float64) func(int) float64 {
	return func(i int) float64 { return 0.5 * math.Sin(2*math.Pi*hz*float64(i)/voiceRate) }
}

// clicks menghitung patahan pada nada hz: dua turunan berturut-turut jauh lebih besar daripada yang mungkin pada nada itu. gaps = potongan
// sunyi sedikitnya 5 ms sesudah suaranya mulai.
func clicks(out []int16, hz float64) (n, gaps int) {
	w := 2 * math.Pi * hz / voiceRate
	limit := 0.5*32767*w*w*3 + 40
	quiet, started := 0, false
	for i := 2; i < len(out); i++ {
		if d := float64(out[i]) - 2*float64(out[i-1]) + float64(out[i-2]); math.Abs(d) > limit {
			n++
		}
		if out[i] == 0 {
			if quiet++; quiet == 5*voiceMs && started {
				gaps++
			}
		} else {
			quiet, started = 0, true
		}
	}
	return n, gaps
}

// pitch = frekuensi rata-rata menurut jumlah pergantian tanda ke atas; 0 = belum satu gelombang pun.
func pitch(out []int16) float64 {
	n, first, last := 0, -1, 0
	for i := 1; i < len(out); i++ {
		if out[i-1] < 0 && out[i] >= 0 {
			if first < 0 {
				first = i
			} else {
				n++
			}
			last = i
		}
	}
	if n == 0 {
		return 0
	}
	return float64(n) * voiceRate / float64(last-first)
}

func TestPitch(t *testing.T) { // bukan angka tidak bisa menjadi JSON (lendbridge_test.go), dan lolos dari setiap batas
	for _, c := range []struct {
		out  []int16
		want float64
	}{{nil, 0}, {[]int16{0, 0, 0}, 0}, {[]int16{-5, 5, 5}, 0}, {[]int16{-5, 5, -5, 5}, voiceRate / 2}} {
		if got := pitch(c.out); got != c.want {
			t.Errorf("%v: %v, seharusnya %v", c.out, got, c.want)
		}
	}
}

// level = kekuatan nada hz (0..1) di x, rata-rata dari potongan 100 ms.
func level(x []float64, rate int, hz float64) (sum float64) {
	w := rate / 10
	n := len(x) / w
	for k := range n {
		var a, b float64
		for i, v := range x[k*w : (k+1)*w] {
			s, c := math.Sincos(2 * math.Pi * hz * float64(i) / float64(rate))
			a += v * s
			b += v * c
		}
		sum += 2 * math.Hypot(a, b) / float64(w)
	}
	return sum / float64(n)
}

// Perangkat yang lama terbuka: yang diputar paket terbaru dengan isi pas sebanyak target, bukan yang menumpuk selama itu.
func TestVoiceFresh(t *testing.T) {
	b := newVoiceBuf()
	num := func(i int) []byte {
		return voicePacket(uint16(i), 0, func(int) float64 { return float64(i%100) / 100 })
	}
	b.fresh()           // belum ada isinya
	for i := range 40 { // 800 ms
		b.push(num(i))
	}
	b.fresh()
	out := make([]int16, 10*voiceMs)
	if b.pull(out); slices.ContainsFunc(out, func(v int16) bool { return v != 0 }) {
		t.Error("yang lama masih diputar")
	}
	b.push(num(40))
	b.pull(out)
	b.pull(out) // lewat peralihannya
	if got := math.Round(float64(out[len(out)-1]) / 32767 * 100); got != 38 {
		t.Errorf("mulai dari paket ke-%.0f, padahal yang terbaru ke-40", got)
	}
	for i := 41; i < 291; i++ { // 5 detik
		b.push(num(i))
		b.pull(out)
		b.pull(out)
		if d := b.depth / voiceMs; d < 59 || d > 61 {
			t.Fatalf("isinya %.0f ms, seharusnya %d", d, voiceMin/voiceMs)
		}
	}
	if b.stat.Late+b.stat.Hidden+b.stat.Skips != 0 {
		t.Errorf("tidak mulus: %+v", b.stat)
	}
	for i := range 1000 { // kabelnya gagal dibuka, dan mikrofonnya tetap menyala
		b.push(num(291 + i))
	}
	if n := len(b.pkts); n > voiceAhead+1 {
		t.Errorf("%d paket disimpan, padahal tidak ada yang memutarnya", n)
	}
}

func TestVoiceClean(t *testing.T) {
	b := newVoiceBuf()
	out, depth := voiceRun(b, 20, 0, 65500, tone(440), func(int) float64 { return 20 }) // nomornya melewati 65535
	n, gaps := clicks(out, 440)
	if n != 0 || gaps != 0 || b.stat.Hidden != 0 || b.stat.Late != 0 || math.Abs(pitch(out[voiceRate:])-440) > 0.2 {
		t.Errorf("jalur bersih: %d patahan, %d celah, nada %.2f Hz, %+v", n, gaps, pitch(out[voiceRate:]), b.stat)
	}
	if d := depth[len(depth)-1]; d < 55 || d > 75 {
		t.Errorf("isi penyangga %.0f ms: tundanya tidak sekecil seharusnya", d)
	}
}

// Kartu suara dan pengirim yang jamnya berselisih: selama 10 menit tidak ada celah, patahan, atau tunda yang menumpuk.
func TestVoiceClockDrift(t *testing.T) {
	for _, ppm := range []float64{-300, 300} {
		b := newVoiceBuf()
		out, depth := voiceRun(b, 600, ppm, 0, tone(440), func(int) float64 { return 20 })
		n, gaps := clicks(out, 440)
		if n != 0 || gaps != 0 || b.stat.Hidden != 0 || b.stat.Skips != 0 {
			t.Errorf("%+.0f ppm: %d patahan, %d celah, %+v", ppm, n, gaps, b.stat)
		}
		if lo, hi := slices.Min(depth[10:]), slices.Max(depth[10:]); lo < 50 || hi > 80 {
			t.Errorf("%+.0f ppm: isi penyangga %.0f sampai %.0f ms", ppm, lo, hi)
		}
		if p := pitch(out[voiceRate:]); math.Abs(p-440*(1+ppm/1e6)) > 0.1 {
			t.Errorf("%+.0f ppm: nada %.3f Hz", ppm, p)
		}
	}
}

// Paket yang hilang acak ditutup tanpa patahan dan tanpa sunyi; yang hilang lama berakhir sunyi, lalu suaranya kembali.
func TestVoiceLoss(t *testing.T) {
	rnd := rand.New(rand.NewSource(3))
	b := newVoiceBuf()
	lost := 0
	out, _ := voiceRun(b, 60, 0, 0, tone(440), func(int) float64 {
		if rnd.Float64() < 0.05 {
			lost++
			return -1
		}
		return 20 + rnd.Float64()*15
	})
	n, gaps := clicks(out, 440)
	if lost < 100 || n != 0 || gaps != 0 {
		t.Errorf("%d paket hilang: %d patahan, %d celah, %+v", lost, n, gaps, b.stat)
	}

	// satu paket hilang: kerasnya tetap, bukan lubang
	b = newVoiceBuf()
	out, _ = voiceRun(b, 10, 0, 0, tone(440), func(k int) float64 {
		if k%10 == 5 {
			return -1
		}
		return 20
	})
	low := 1.0
	for i := voiceRate; i+10*voiceMs <= len(out); i += 10 * voiceMs {
		sum := 0.0
		for _, v := range out[i : i+10*voiceMs] {
			sum += float64(v) * float64(v)
		}
		low = min(low, math.Sqrt(sum/(10*voiceMs))/(0.5*32767/math.Sqrt2))
	}
	if low < 0.55 {
		t.Errorf("paket yang hilang satu-satu: kerasnya turun sampai %.0f%%", low*100)
	}

	b = newVoiceBuf()
	out, _ = voiceRun(b, 10, 0, 0, tone(440), func(k int) float64 {
		if k >= 200 && k < 250 {
			return -1
		}
		return 20
	})
	if n, gaps := clicks(out, 440); n != 0 || gaps != 1 {
		t.Errorf("satu detik hilang: %d patahan, %d celah", n, gaps)
	}
	quiet := 0
	for _, v := range out[4*voiceRate : 6*voiceRate] {
		if v == 0 {
			quiet++
		}
	}
	if ms := quiet / voiceMs; ms < 850 || ms > 1050 {
		t.Errorf("sunyi %d ms dari 1000 ms yang hilang", ms)
	}
}

// Jaringan yang tidak rata: penyangganya melebar secukupnya, lalu menyempit lagi sesudah tenang.
func TestVoiceJitter(t *testing.T) {
	rnd := rand.New(rand.NewSource(5))
	b := newVoiceBuf()
	_, depth := voiceRun(b, 240, 0, 0, tone(300), func(k int) float64 {
		if k < 60*50 {
			return 20 + rnd.Float64()*120
		}
		return 20
	})
	peak := slices.Max(depth[:60])
	if peak < 90 || peak > 230 {
		t.Errorf("isi terbanyak selama tidak rata: %.0f ms", peak)
	}
	if end := depth[len(depth)-1]; end > 80 {
		t.Errorf("tiga menit sesudah tenang isinya masih %.0f ms", end)
	}
	late := b.stat.Late
	if late > 40 {
		t.Errorf("%d paket terlambat: penyangganya tidak menyesuaikan diri", late)
	}
}

// Jalur yang berhenti sebentar lalu mengirim semuanya sekaligus tidak meninggalkan tunda.
func TestVoiceStall(t *testing.T) {
	b := newVoiceBuf()
	out, depth := voiceRun(b, 30, 0, 0, tone(440), func(k int) float64 {
		if k >= 500 && k < 525 {
			return 20 + float64(525-k)*20
		}
		return 20
	})
	if n, _ := clicks(out, 440); n != 0 || depth[len(depth)-1] > 160 {
		t.Errorf("sesudah macet setengah detik: %d patahan, isi %.0f ms", n, depth[len(depth)-1])
	}
}

// Mikrofon yang dimatikan lalu dinyalakan, dan sambungan baru yang menomori dari awal.
func TestVoiceRestart(t *testing.T) {
	b := newVoiceBuf()
	silent := make([]int16, voiceRate)
	b.pull(silent)
	for _, first := range []uint16{0, 7, 40000} {
		out, _ := voiceRun(b, 3, 0, first, tone(440), func(int) float64 { return 20 })
		if n, gaps := clicks(out[voiceRate/2:], 440); n != 0 || gaps != 0 {
			t.Errorf("mulai dari nomor %d: %d patahan, %d celah", first, n, gaps)
		}
		if first == 7 {
			b.pull(silent) // dimatikan lebih dulu
		} else {
			b.restart()
		}
	}
	b.push([]byte("pendek"))
	b.push(nil)
	if slices.Max(silent) != 0 && slices.Max(silent[voiceHide+voicePkt*6:]) != 0 {
		t.Error("tidak sunyi sesudah paketnya berhenti")
	}
}
