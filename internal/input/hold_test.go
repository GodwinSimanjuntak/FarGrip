package input

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeWin meniru Windows di sekitar BlockInput, seperti yang diukur di Windows Server 2025.
type fakeWin struct {
	h      *Holder
	now    time.Time
	on     bool // input fisik sedang ditahan
	secure bool // layar Ctrl+Alt+Del atau UAC sedang tampil
	locked bool
	refuse bool
	log    []string
}

func newFakeWin() *fakeWin {
	w := &fakeWin{now: time.Unix(1000, 0)}
	w.h = &Holder{
		Block: func(on bool) bool {
			if w.refuse || on == w.on {
				return false
			}
			w.on = on
			return true
		},
		Normal: func() bool { return !w.secure }, Locked: func() bool { return w.locked },
		Free: func() { w.log = append(w.log, "lepas tombol") },
		Tell: func(s HoldState) { w.log = append(w.log, strings.TrimSpace(fmt.Sprintf("menahan %v %s", s.On, s.Why))) },
		Now:  func() time.Time { return w.now },
	}
	return w
}

// run menjalankan jamnya selama d; alive = pemintanya masih mengulang permintaannya.
func (w *fakeWin) run(d time.Duration, alive bool) {
	for end, beat := w.now.Add(d), w.now; w.now.Before(end); {
		w.now = w.now.Add(HoldTick)
		if alive && w.now.Sub(beat) >= HoldBeat {
			beat = w.now
			w.h.Order(true)
		}
		w.h.Tick()
	}
}

// cad: layar Ctrl+Alt+Del muncul, dan Windows melepas tahanannya.
func (w *fakeWin) cad() { w.secure, w.on = true, false }

func (w *fakeWin) check(t *testing.T, on bool, log string) {
	t.Helper()
	if got := strings.Join(w.log, ", "); w.on != on || got != log {
		t.Errorf("ditahan %v, seharusnya %v; %s, seharusnya %s", w.on, on, got, log)
	}
	w.log = nil
}

func TestHolder(t *testing.T) {
	w := newFakeWin()
	w.run(time.Minute, false)
	if w.check(t, false, ""); w.h.Every() != 0 {
		t.Error("diperiksa terus walau tidak diminta")
	}
	w.h.Order(true)
	w.run(time.Hour, true)
	w.check(t, true, "lepas tombol, menahan true")
	w.h.Order(false)
	w.check(t, false, "menahan false")

	// UAC: tetap ditahan, dan tidak dianggap dilepas
	w.h.Order(true)
	w.secure = true
	w.run(time.Minute, true)
	w.secure = false
	w.run(time.Second, true)
	w.check(t, true, "lepas tombol, menahan true")

	// orang di PC itu menekan Ctrl+Alt+Del: selama layarnya tampil tidak dipasang lagi, dan sesudahnya berakhir
	w.cad()
	w.run(time.Minute, true)
	w.check(t, false, "")
	w.secure = false
	w.h.Tick()
	w.check(t, false, "menahan false cad")
	w.run(time.Second, false)
	w.check(t, false, "")
	w.h.Order(true) // pengontrol menyalakannya lagi
	w.check(t, true, "lepas tombol, menahan true")

	// Ctrl+Alt+Del dari pengontrol: dipasang lagi begitu layarnya ditutup, juga sesudah lama
	w.h.SAS()
	w.run(time.Second, true)
	w.cad()
	w.run(5*time.Minute, true)
	w.check(t, false, "")
	w.secure = false
	w.h.Tick()
	w.check(t, true, "lepas tombol")
	// yang berikutnya dari orang di PC itu
	w.run(time.Minute, true)
	w.cad()
	w.run(time.Second, true)
	w.secure = false
	w.h.Tick()
	w.check(t, false, "menahan false cad")

	// Ctrl+Alt+Del dari pengontrol yang tidak pernah tampil (dimatikan kebijakan Windows) tidak menutupi yang dari orang di PC itu
	w.h.Order(true)
	w.h.SAS()
	w.run(holdSAS+time.Second, true)
	w.cad()
	w.run(time.Second, true)
	w.secure = false
	w.h.Tick()
	w.check(t, false, "lepas tombol, menahan true, menahan false cad")
}

func TestHolderLock(t *testing.T) {
	w := newFakeWin()
	w.locked = true
	w.h.Order(true) // diminta selagi terkunci: baru menahan sesudah dibuka
	w.run(time.Minute, true)
	w.check(t, false, "")
	w.locked = false
	w.h.Tick()
	w.check(t, true, "lepas tombol, menahan true")
	w.locked, w.secure = true, true
	w.h.Tick()
	w.check(t, false, "") // password Windows bisa diketik
	w.run(time.Hour, true)
	w.check(t, false, "")
	w.locked, w.secure = false, false
	w.h.Tick()
	w.check(t, true, "lepas tombol") // yang membukanya dengan password tidak mengakhirinya
	w.h.Close()
	w.check(t, false, "menahan false")
	w.h.Close()
	w.check(t, false, "")

	// orang di PC itu menekan Ctrl+Alt+Del lalu memilih Lock: berakhir, juga sesudah ia masuk lagi
	w.h.Order(true)
	w.cad()
	w.run(time.Second, true)
	w.locked = true
	w.h.Tick()
	w.check(t, false, "lepas tombol, menahan true, menahan false cad")
	w.locked, w.secure = false, false
	w.run(time.Second, false)
	w.check(t, false, "")

	// yang sama dari pengontrol: dipasang lagi sesudah Windows dibuka
	w.h.Order(true)
	w.h.SAS()
	w.cad()
	w.locked = true
	w.run(time.Minute, true)
	w.check(t, false, "lepas tombol, menahan true")
	w.locked, w.secure = false, false
	w.run(time.Second, true)
	w.check(t, true, "lepas tombol")
}

func TestHoldNews(t *testing.T) {
	var n HoldNews
	st, next := n.Get()
	if st.N != 0 || st.On {
		t.Errorf("awalnya %+v", st)
	}
	n.Set(HoldState{On: true})
	<-next
	n.Set(HoldState{Why: HoldCAD})
	if st, _ := n.Get(); st != (HoldState{N: 2, Why: HoldCAD}) {
		t.Errorf("sesudah dua kabar: %+v", st)
	}
}

func TestHolderEnds(t *testing.T) {
	w := newFakeWin()
	w.h.Order(true)
	w.run(HoldDeaf-time.Second, false)
	w.check(t, true, "lepas tombol, menahan true")
	w.run(2*time.Second, false) // pemintanya macet
	w.check(t, false, "menahan false lost")
	if w.h.Every() != 0 {
		t.Error("masih diperiksa sesudah berakhir")
	}
	w.refuse = true // mis. program lain sedang menahannya
	w.h.Order(true)
	w.check(t, false, "menahan false refused")
}

func TestHoldOrder(t *testing.T) {
	for _, on := range []bool{true, false} {
		if got, ok := HoldOrder(HoldMsg(on)); got != on || !ok {
			t.Errorf("%v dibaca %v %v", on, got, ok)
		}
	}
	for _, s := range []string{`["k","KeyA",1]`, `["nop"]`, `{}`, ``} {
		if _, ok := HoldOrder([]byte(s)); ok {
			t.Errorf("%s dianggap perintah menahan", s)
		}
	}
}

// Diperiksa di thread penyuntiknya, juga selama tidak ada pesan dan selama pesannya datang terus; dan berakhir bersama pipanya.
func TestServeInputHold(t *testing.T) {
	var mu sync.Mutex
	blocks, ticks := []bool{}, 0
	h := &Holder{Normal: func() bool { ticks++; return true }, Locked: func() bool { return false }, Free: func() {}, Tell: func(HoldState) {}, Now: time.Now}
	on := false
	h.Block = func(want bool) bool {
		mu.Lock()
		defer mu.Unlock()
		if on == want {
			return false
		}
		on = want
		blocks = append(blocks, want)
		return true
	}
	rd, wr := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ServeInput(bufio.NewReader(rd), func(b []byte) {
			if want, ok := HoldOrder(b); ok {
				h.Order(want)
			}
		}, func() {
			mu.Lock()
			defer mu.Unlock()
			if !on {
				t.Error("tombolnya dilepas sesudah tahanannya: suntikannya akan ditolak")
			}
		}, h)
	}()
	fmt.Fprintln(wr, string(HoldMsg(true)))
	time.Sleep(3*HoldTick + 50*time.Millisecond)
	for end := time.Now().Add(3 * HoldTick); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		fmt.Fprintln(wr, `["r",1,0]`)
	}
	wr.Close()
	<-done
	if got := fmt.Sprint(blocks); got != "[true false]" || on {
		t.Errorf("urutannya %s, masih ditahan %v", got, on)
	}
	if ticks < 5 || ticks > 9 {
		t.Errorf("diperiksa %d kali dalam 1,5 detik", ticks)
	}
}
