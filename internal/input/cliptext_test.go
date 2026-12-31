package input

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Isi baru dikabarkan sekali saat itu juga, lalu dibaca sesudah nomornya tenang. Program menulis beberapa format berturut-turut, dan yang
// membaca di tengahnya menahan clipboard yang masih dipakainya.
func TestClipWatch(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	var w ClipWatch
	w.Skip(100)
	type step struct {
		ms           int
		seq          uint32
		fresh, ready bool
	}
	run := func(name string, list []step) {
		t.Helper()
		for i, s := range list {
			if fresh, ready := w.Look(s.seq, at(s.ms)); fresh != s.fresh || ready != s.ready {
				t.Fatalf("%s, langkah %d (%d ms, nomor %d): fresh %v ready %v", name, i, s.ms, s.seq, fresh, ready)
			}
		}
	}
	run("tidak ada yang baru", []step{{0, 100, false, false}, {40, 100, false, false}})
	run("satu kali ditulis", []step{{80, 103, true, false}, {120, 103, false, false}, {160, 103, false, false}, {200, 103, false, true}, {240, 103, false, false}})
	run("ditulis bertahap", []step{{1000, 105, true, false}, {1040, 107, false, false}, {1080, 109, false, false}, {1120, 109, false, false}, {1160, 109, false, false}, {1200, 109, false, true}, {1240, 109, false, false}})
	list := []step{{2000, 200, true, false}} // tidak kunjung tenang: tetap dibaca sesudah clipLate
	for ms := 2040; ms < 2600; ms += 40 {
		list = append(list, step{ms, uint32(200 + ms), false, false})
	}
	run("tidak kunjung tenang", append(list, step{2600, 9000, false, true}))
	run("clipboard tidak boleh dilihat", []step{{3000, 0, false, false}, {3040, 9000, false, false}})

	// ditulis FarGrip sendiri di tengah menunggu: bukan berita lagi
	run("mulai menunggu", []step{{4000, 9100, true, false}})
	w.Skip(9102)
	if !w.Knows(9102) || w.Knows(9100) || w.Knows(0) {
		t.Fatal("nomor yang ditulis sendiri tidak dicatat")
	}
	run("ditulis sendiri", []step{{4040, 9102, false, false}, {4200, 9102, false, false}})

	// siap, tetapi sedang dipegang program lain: dilaporkan sekali lagi tanpa dikabarkan ulang
	run("sebelum gagal dibaca", []step{{5000, 9200, true, false}, {5100, 9200, false, true}})
	w.Again(at(5100))
	run("dicoba lagi", []step{{5140, 9200, false, false}, {5200, 9200, false, true}, {5240, 9200, false, false}})
}

func TestSameClipText(t *testing.T) {
	for _, x := range []struct {
		a, b string
		same bool
	}{{"a\r\nb", "a\nb", true}, {"a\r\nb", "a\r\nb", true}, {"", "", true}, {"a", "b", false}, {"a\n", "a", false}, {"a\rb", "a\nb", false}} {
		if SameClipText(x.a, x.b) != x.same {
			t.Errorf("%q dan %q: %v", x.a, x.b, !x.same)
		}
	}
}

// Teks panjang dipotong dan disusun kembali, dan tiap pesannya jauh di bawah batas satu pesan di browser (256 KB).
func TestClipParts(t *testing.T) {
	want := []byte(strings.Repeat("baris é 😀\r\n", 60000))
	list := ClipParts("cliptext", "7", want)
	var a ClipAssembler
	for i, m := range list {
		if m["t"] != "cliptext" || len(m["d"].(string)) > 48<<10 {
			t.Fatalf("potongan %d: %v, %d byte", i, m["t"], len(m["d"].(string)))
		}
		got, done, err := a.Add(m["id"].(string), m["i"].(int), m["n"].(int), m["d"].(string))
		if err != nil || done != (i == len(list)-1) {
			t.Fatalf("potongan %d dari %d: selesai %v, %v", i, len(list), done, err)
		}
		if done && !bytes.Equal(got, want) {
			t.Fatal("isinya berubah")
		}
	}
}
