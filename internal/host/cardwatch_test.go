package host

import (
	"testing"
	"time"
)

// Kartu yang baru menyala dilaporkan sesudah daftarnya tetap beberapa detik; kartu yang hidup-mati terus makin jarang.
func TestCardWatch(t *testing.T) {
	const wifi, cable = "02:00:00:00:00:01", "02:00:00:00:00:02"
	at := time.Unix(1000, 0)
	// run melihat daftarnya tiap cardLook selama d; hasilnya detik ke berapa saja PC mendaftar ulang
	run := func(w *cardWatch, d time.Duration, cards func(sec int) []string) (again []int) {
		for el := time.Duration(0); el < d; el += cardLook {
			c := cards(int(el / time.Second))
			if w.due(at.Add(el), c) {
				w.again(at.Add(el))
				w.register(c)
				again = append(again, int(el/time.Second))
			}
		}
		at = at.Add(d)
		return again
	}
	always := func(c ...string) func(int) []string { return func(int) []string { return c } }

	w := &cardWatch{}
	w.register([]string{cable, wifi})
	if got := run(w, time.Minute, always(wifi, cable)); len(got) != 0 { // urutan lain, kartu sama
		t.Errorf("tidak ada yang berubah: mendaftar ulang di detik %v", got)
	}
	w.register([]string{wifi})
	if got := run(w, time.Minute, always(cable, wifi)); len(got) != 1 || got[0] != 10 {
		t.Errorf("kabel dicolokkan: mendaftar ulang di detik %v, harusnya 10", got)
	}
	if got := run(w, time.Minute, func(s int) []string {
		if s < 5 {
			return []string{wifi} // kabel goyah sebentar
		}
		return []string{wifi, cable}
	}); len(got) != 0 {
		t.Errorf("kabel goyah sebentar: %v", got)
	}
	if got := run(w, time.Minute, always()); len(got) != 0 {
		t.Errorf("tanpa jaringan: %v", got)
	}

	// kabel hidup-mati tiap 30 detik selama satu jam
	at = at.Add(time.Hour)
	if got := run(w, time.Hour, func(s int) []string {
		if s/30%2 == 0 {
			return []string{wifi}
		}
		return []string{wifi, cable}
	}); len(got) == 0 || len(got) > 4 {
		t.Errorf("kabel yang hidup-mati: mendaftar ulang di detik %v", got)
	}
	// begitu tetap, yang terakhir dilaporkan juga
	w.register([]string{wifi})
	if got := run(w, 20*time.Minute, always(wifi, cable)); len(got) != 1 {
		t.Errorf("sesudah tetap: %v", got)
	}
}
