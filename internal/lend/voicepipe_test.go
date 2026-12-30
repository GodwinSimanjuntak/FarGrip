package lend

import (
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/media"
)

// pipeVoice = FarGrip dan pemutarnya, lewat pipa yang menunggu seperti di antara dua proses.
func pipeVoice(t *testing.T, pull func([]int16)) (a *voiceAsker, opened *sync.WaitGroup, ended chan error, hangUp func()) {
	ask, asked := io.Pipe()
	data, pcm := io.Pipe()
	opened, ended = &sync.WaitGroup{}, make(chan error, 1)
	opened.Add(1)
	go func() { ended <- serveVoice(ask, pcm, pull, opened.Done) }()
	t.Cleanup(func() { asked.Close(); pcm.Close() })
	return newVoiceAsker(data, asked), opened, ended, func() { pcm.Close() }
}

// Yang diminta kartu suara di proses lain sampai utuh dan berurutan, berapa pun banyaknya, dan sebab berhentinya kembali ke FarGrip.
func TestVoicePipe(t *testing.T) {
	next := int16(0)
	a, opened, ended, _ := pipeVoice(t, func(out []int16) {
		for i := range out {
			out[i] = next
			next += 7 // juga nilai negatif
		}
	})
	got := make([]int16, 0, 20000)
	first := make([]int16, 720) // diminta sebelum perangkatnya dinyatakan terbuka, seperti voiceOut
	a.pull(first)
	got = append(got, first...)
	a.opened()
	opened.Wait()
	for _, n := range []int{1, 240, 241, voicePipeMax, 2*voicePipeMax + 3, 479} {
		out := make([]int16, n)
		a.pull(out)
		got = append(got, out...)
	}
	want := int16(0)
	for i, v := range got {
		if v != want {
			t.Fatalf("sampel ke-%d = %d, seharusnya %d", i, v, want)
		}
		want += 7
	}
	a.ended(errors.New("perangkatnya dicabut"))
	a.w.(io.Closer).Close()
	select {
	case err := <-ended:
		if err == nil || err.Error() != "perangkatnya dicabut" {
			t.Errorf("sebab berhentinya: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FarGrip tidak tahu pemutarnya berhenti")
	}
}

// Pipa yang ditutup FarGrip menghentikan pemutarnya, dan yang terdengar sesudahnya hanya sunyi. Pemutar yang mati mendadak, atau yang
// meminta tidak masuk akal, menghentikan pelayanannya.
func TestVoicePipeEnds(t *testing.T) {
	a, _, ended, hangUp := pipeVoice(t, func(out []int16) {
		for i := range out {
			out[i] = 1000
		}
	})
	out := make([]int16, 480)
	a.pull(out)
	if out[479] != 1000 {
		t.Fatal("suaranya tidak sampai")
	}
	hangUp()
	a.pull(out)
	select {
	case <-a.quit:
	case <-time.After(5 * time.Second):
		t.Fatal("pemutarnya tidak berhenti")
	}
	if slices.ContainsFunc(out, func(v int16) bool { return v != 0 }) {
		t.Error("yang diputar sesudah pipanya ditutup bukan sunyi")
	}
	a.pull(out) // utas audionya masih bisa meminta sekali lagi
	if err := <-ended; err == nil {
		t.Error("tidak ada sebab")
	}

	for name, said := range map[string]string{"mati mendadak": "\xf0\x00", "di tengah angka": "\xf0", "terlalu banyak": "\xfe\xff"} {
		n := 0
		err := serveVoice(strings.NewReader(said), io.Discard, func([]int16) { n++ }, func() {})
		if err == nil || name != "mati mendadak" && n != 0 {
			t.Errorf("%s: %v, dilayani %d kali", name, err, n)
		}
	}
}

// Rekaman sesi dibuka ulang bila speaker utama Windows diganti, atau bila proses yang dilewati berganti; tidak karena hal lain.
func TestRecTurn(t *testing.T) {
	const voice, again = 100, 200 // proses pemutar, dan penggantinya
	for _, c := range []struct {
		what           string
		from, to, want uint32
		ms             int
		lost           bool
		out            string
	}{
		{"mikrofon dinyalakan, awalnya sunyi", 0, voice, voice, 90, false, "tunggu"},
		{"mikrofon dinyalakan", 0, voice, voice, 100, false, "pakai"},
		{"speaker utamanya diganti", 0, 0, 0, 100, false, "pakai"},
		{"mikrofon dimatikan, suaranya masih di dalam kabel", voice, 0, 0, 400, false, "tunggu"},
		{"mikrofon dimatikan", voice, 0, 0, 500, false, "pakai"},
		{"dinyalakan lagi selagi berpindah", voice, 0, again, 50, false, "buang"},
		{"pemutarnya berganti", voice, again, again, 100, false, "pakai"},
		{"speakernya dicabut", 0, 0, 0, 0, true, "pakai"},
		{"speakernya dicabut selagi mikrofonnya dinyalakan", 0, 0, voice, 0, true, "pakai"},
	} {
		out := "tunggu"
		if swap, drop := media.RecTurn(c.from, c.to, c.want, time.Duration(c.ms)*time.Millisecond, c.lost); swap {
			out = "pakai"
		} else if drop {
			out = "buang"
		}
		if out != c.out {
			t.Errorf("%s: %s, seharusnya %s", c.what, out, c.out)
		}
	}
}

func TestRecWatch(t *testing.T) {
	at := time.Now()
	asked := 0
	id := "speaker"
	now := func(w *media.RecWatch, after time.Duration, skip uint32) bool {
		return w.Moved(at.Add(after), skip, func() string { asked++; return id })
	}
	w := &media.RecWatch{End: "speaker"}
	if now(w, 0, 0) || now(w, media.RecCheck/2, 0) || asked != 1 {
		t.Errorf("speakernya sama, ditanyakan %d kali dalam setengah detik", asked)
	}
	id = ""
	if now(w, media.RecCheck, 0) {
		t.Error("tidak ada speaker sama sekali: yang lama diteruskan")
	}
	id = "headset"
	if now(w, media.RecCheck*3/2, 0) || !now(w, 2*media.RecCheck, 0) {
		t.Error("speaker utama yang diganti tidak diikuti, atau ditanyakan terlalu sering")
	}
	if !now(&media.RecWatch{End: "speaker", Next: at.Add(time.Hour)}, 0, 77) {
		t.Error("suara pengontrol yang baru diputar tidak langsung dilewati")
	}
	all := &media.RecWatch{Skip: 77}
	if asked = 0; now(all, time.Hour, 77) || asked != 0 {
		t.Error("rekaman semua suara tidak bergantung pada speaker utama")
	}
	if !now(all, time.Hour, 0) {
		t.Error("suara pengontrolnya selesai, tapi rekamannya tidak kembali ke speaker utama")
	}
}
