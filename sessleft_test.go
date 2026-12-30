package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Penerima pesan hub menunggu sesi yang ditutup, tetapi paling lama closeWait bila satu langkahnya macet.
func TestCloseSoon(t *testing.T) {
	quick := &fakeSleeper{}
	closeSoon(quick, "client keluar", false)
	if quick.reasons() != "client keluar" {
		t.Error("penutupan yang biasa tidak ditunggu")
	}
	free := make(chan struct{})
	defer close(free)
	start := time.Now()
	soon(t, background(func() { closeSoon(&fakeSleeper{onDone: func(string, bool) { <-free }}, "client keluar", false) }), "tertahan sesi yang macet")
	if d := time.Since(start); d < closeWait || d > closeWait+3*time.Second {
		t.Errorf("menunggu %v, harusnya %v", d, closeWait)
	}
}

// Sesi yang ditutup di titik mana pun selama satu tombol diproses tidak meninggalkan tombol yang tertekan.
func TestTakeInputReleasesLateKey(t *testing.T) {
	for _, when := range []string{"sebelumnya", "sebelum tombolnya ditekan", "sesudah tombolnya ditekan", "sesudahnya"} {
		gone, held := false, false
		release := func() { held = false }
		end := func(now string) {
			if now == when { // urutan Session.Close: tandanya dulu, lalu semua tombol dilepas
				gone = true
				release()
			}
		}
		end("sebelumnya")
		takeInput(func() bool { return gone }, func() {
			end("sebelum tombolnya ditekan")
			held = true
			end("sesudah tombolnya ditekan")
		}, release)
		if !gone && !held {
			t.Errorf("%s: tombol yang masih ditahan pengontrol ikut dilepas", when)
		}
		end("sesudahnya")
		if held {
			t.Errorf("sesi ditutup %s: tombolnya tetap tertekan", when)
		}
	}
}

// Sesi yang ditutup sebelum dihitung tidak dihitung lagi, dan yang ditutup sesudahnya dikurangi tepat sekali.
func TestViewerCountedOnce(t *testing.T) {
	users := 0
	add, remove := func() { users++ }, func() { users-- }
	var early, normal, term viewer
	early.end(remove)
	if early.start(add) || users != 0 {
		t.Errorf("sesi yang sudah ditutup dihitung sebagai penonton: %d", users)
	}
	if !normal.start(add) || users != 1 {
		t.Errorf("penonton: %d, harusnya 1", users)
	}
	normal.end(remove)
	normal.end(remove)
	term.end(remove) // Terminal tidak pernah dihitung
	if users != 0 {
		t.Errorf("sesudah semuanya selesai: %d penonton", users)
	}
	// ditutup selagi perekamnya sedang dinyalakan: pengurangannya menyusul
	var race viewer
	in, free := make(chan struct{}), make(chan struct{})
	started := background(func() { race.start(func() { close(in); <-free; add() }) })
	<-in
	ended := background(func() { race.end(remove) })
	close(free)
	soon(t, started, "tidak dihitung")
	soon(t, ended, "tidak dikurangi")
	if users != 0 {
		t.Errorf("ditutup selagi dihitung: %d penonton", users)
	}
}

// fakeSpeaker = speaker PC; perintah pertama tertahan sampai free ditutup, dan semuanya gagal selama down.
type fakeSpeaker struct {
	muted, down atomic.Bool
	calls, done atomic.Int32
	free        chan struct{}
}

func (f *fakeSpeaker) set(on bool) (bool, error) {
	defer f.done.Add(1)
	if f.calls.Add(1) == 1 && f.free != nil {
		<-f.free
	}
	if f.down.Load() {
		return false, errors.New("layanan suara mati")
	}
	return f.muted.Swap(on), nil
}

// wait menunggu ok, paling lama 10 detik.
func (f *fakeSpeaker) wait(t *testing.T, late string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s (%d perintah, bisu %v)", late, f.done.Load(), f.muted.Load())
		}
	}
}

func TestHostMuteRestored(t *testing.T) {
	for _, orig := range []bool{false, true} {
		sp := &fakeSpeaker{}
		sp.muted.Store(orig)
		m := hostMutes{set: sp.set}
		m.on()
		m.on()
		m.off(true)
		if !sp.muted.Load() {
			t.Error("suaranya kembali selagi sesi lain masih membisukannya")
		}
		m.off(true)
		if sp.muted.Load() != orig {
			t.Errorf("sesudah sesi terakhir: bisu %v, aslinya %v", !orig, orig)
		}
	}
	sp := &fakeSpeaker{}
	m := hostMutes{set: sp.set}
	m.on()
	m.off(false)
	if !sp.muted.Load() {
		t.Error("suaranya dikembalikan padahal pengontrol memilih membiarkannya bisu")
	}
	(&hostMutes{set: func(bool) (bool, error) { return false, errors.New("tidak ada speaker") }}).on()
}

// Layanan suara Windows yang macet tidak menahan sesi yang ditutup, dan begitu menjawab, suaranya tetap kembali seperti aslinya.
func TestHostMuteStuckService(t *testing.T) {
	sp := &fakeSpeaker{free: make(chan struct{})}
	m := hostMutes{set: sp.set}
	start := time.Now()
	soon(t, background(func() { m.on(); m.off(true) }), "tertahan layanan suara")
	if d := time.Since(start); d > 2*hostMuteWait+2*time.Second {
		t.Errorf("dua perintah menunggu %v", d)
	}
	if n := sp.calls.Load(); n != 1 {
		t.Errorf("%d perintah dijalankan sekaligus", n)
	}
	close(sp.free)
	sp.wait(t, "kedua perintah yang ditinggal tidak selesai", func() bool { return sp.done.Load() == 2 })
	if sp.muted.Load() {
		t.Error("PC-nya tetap bisu sesudah sesinya berakhir")
	}
}

// drain = semua pesan yang sampai ke penyuntik.
func drain(q *inputQueue) (got []string) {
	for line, ok := q.next(); ok; line, ok = q.next() {
		got = append(got, string(line))
	}
	return got
}

// Penyuntik agen tertinggal: ratusan gerakan tidak menyingkirkan pelepasan tombol dan klik, dan klik jatuh di posisi terakhir.
func TestInputQueueKeepsReleases(t *testing.T) {
	q := newInputQueue()
	push := func(f string, a ...any) {
		if !q.push(fmt.Appendf(nil, f, a...)) {
			t.Fatalf("antrean penuh pada %s", fmt.Sprintf(f, a...))
		}
	}
	push(`["k","ShiftLeft",1]`)
	for i := range 3 * inputQueueMax {
		push(`["M",%d,7]`, i)
	}
	push(`["b",0,1]`)
	for i := range 3 * inputQueueMax {
		push(`["M",%d,9]`, i)
	}
	push(`["b",0,0]`)
	for range 3 * inputQueueMax {
		push(`["r",1,-2]`)
	}
	push(`["k","ShiftLeft",0]`)
	push(`["rel"]`)
	q.finish()
	want := []string{`["k","ShiftLeft",1]`, `["M",767,7]`, `["b",0,1]`, `["M",767,9]`, `["b",0,0]`, `["r",768,-1536]`, `["k","ShiftLeft",0]`, `["rel"]`}
	if got := drain(q); !slices.Equal(got, want) {
		t.Errorf("yang sampai:\n  %s\nharusnya\n  %s", strings.Join(got, " "), strings.Join(want, " "))
	}

	// gerak relatif: jumlahnya tidak melebihi batas satu pesan, dan tidak ada yang hilang
	q = newInputQueue()
	for range 5 {
		push(`["r",4000,0.5]`)
	}
	q.finish()
	if got := strings.Join(drain(q), " "); got != `["r",8000,1] ["r",8000,1] ["r",4000,0.5]` {
		t.Errorf("gerak relatif: %s", got)
	}
}

// Antrean yang penuh oleh pesan lain tidak membuang satu pesan diam-diam: pipanya harus diputus, dan penyuntiknya berhenti lalu
// melepas semua tombol.
func TestInputQueueFull(t *testing.T) {
	q := newInputQueue()
	key := []byte(`["k","KeyA",1]`)
	for range inputQueueMax {
		if !q.push(key) {
			t.Fatal("penuh terlalu cepat")
		}
	}
	if q.push([]byte(`["k","KeyA",0]`)) {
		t.Fatal("pelepasan tombol yang tidak muat dianggap sampai")
	}
	if got := drain(q); len(got) != 0 {
		t.Errorf("%d pesan lama masih disuntikkan sesudah pipanya diputus", len(got))
	}
}

// Layanan suara yang mati saat suaranya harus kembali dicoba lagi sampai berhasil, dengan satu baris log. Sesi yang membisukan lagi
// menghentikan percobaannya, dan akhir sesi itu mengembalikan status yang asli, bukan bisu buatan sesi sebelumnya.
func TestHostMuteRetriesRestore(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	sp := &fakeSpeaker{}
	m := hostMutes{set: sp.set, pause: time.Millisecond}
	m.on()
	sp.down.Store(true)
	m.off(true)
	sp.wait(t, "tidak dicoba lagi", func() bool { return sp.done.Load() >= 6 })
	sp.down.Store(false)
	sp.wait(t, "suaranya tidak kembali", func() bool { return !sp.muted.Load() })
	stopped := func() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.retry }
	sp.wait(t, "percobaannya tidak berhenti", stopped)

	m.on()
	sp.down.Store(true)
	m.off(true)
	m.on() // selagi masih dicoba
	sp.wait(t, "percobaannya tidak berhenti walau PC-nya dibisukan lagi", stopped)
	sp.down.Store(false)
	n := sp.done.Load()
	m.on()
	time.Sleep(20 * time.Millisecond)
	if !sp.muted.Load() || sp.done.Load() != n+1 {
		t.Errorf("suaranya kembali selagi ada sesi yang membisukannya (%d perintah)", sp.done.Load()-n)
	}
	m.off(true)
	m.off(true)
	if sp.muted.Load() {
		t.Error("sesudah sesi berikutnya selesai, PC-nya tetap bisu")
	}
	if n := strings.Count(out.String(), "kembalikan suara PC"); n != 2 {
		t.Errorf("%d baris log untuk dua kali gagal:\n%s", n, out.String())
	}

	// layanannya hidup lagi, tetapi sesi berikutnya membisukan lebih dulu daripada percobaan berikutnya
	sp = &fakeSpeaker{}
	next := hostMutes{set: sp.set, pause: time.Hour}
	next.on()
	sp.down.Store(true)
	next.off(true)
	sp.down.Store(false)
	next.on()
	if next.off(true); sp.muted.Load() {
		t.Error("bisu buatan sesi sebelumnya dianggap milik orang di PC itu")
	}

	// PC yang memang dibisukan pemiliknya, dan perintah membisukan yang gagal: tidak ada yang dikembalikan
	sp = &fakeSpeaker{}
	sp.muted.Store(true)
	sp.down.Store(true)
	own := hostMutes{set: sp.set}
	own.on()
	sp.down.Store(false)
	if own.off(true); !sp.muted.Load() {
		t.Error("bisu milik orang di PC itu dimatikan")
	}

	// PC yang sudah bisu sebelum sesi, dan pemiliknya menyalakan suaranya selagi sesi itu masih berjalan
	sp = &fakeSpeaker{}
	sp.muted.Store(true)
	his := hostMutes{set: sp.set}
	his.on()
	sp.muted.Store(false)
	if his.off(true); sp.muted.Load() {
		t.Error("suara yang dinyalakan orang di PC itu dibisukan lagi")
	}
}

// Pelepasan tombol yang macet tidak menunda kunci PC dan password baru (leave) sampai sesudah penerima pesan hub jalan lagi.
func TestSessEndStuckRelease(t *testing.T) {
	if releaseWait >= closeWait {
		t.Fatalf("pelepasan tombol ditunggu %v, penerima pesan hub hanya %v", releaseWait, closeWait)
	}
	free, released, left, nop := make(chan struct{}), make(chan struct{}), make(chan struct{}), func() {}
	e := sessEnd{hangUp: nop, rest: nop, release: func() { <-free; close(released) }, leave: func() { close(left) }}
	start := time.Now()
	done := background(e.run)
	select {
	case <-left:
		if d := time.Since(start); d < releaseWait {
			t.Errorf("tombolnya hanya ditunggu %v", d)
		}
	case <-time.After(closeWait):
		t.Error("kunci PC dan password baru menunggu pelepasan tombol")
	}
	close(free)
	soon(t, released, "pelepasannya tidak dilanjutkan")
	soon(t, done, "tidak selesai")
}

// waitLock memberi tahu saat pemakainya mulai menunggu: sync.Cond.Wait melepas kuncinya sesudah terdaftar.
type waitLock struct {
	sync.Locker
	waiting chan struct{}
}

func (l waitLock) Unlock() { close(l.waiting); l.Locker.Unlock() }

// Penyuntik yang sedang menunggu dibangunkan oleh pesan baru, dan oleh pipa yang ditutup.
func TestInputQueueWakesInjector(t *testing.T) {
	key := `["k","KeyA",1]`
	for name, c := range map[string]struct {
		wake func(q *inputQueue)
		want string
	}{
		"pesan baru":   {func(q *inputQueue) { q.push([]byte(key)) }, key + " true"},
		"pipa ditutup": {(*inputQueue).finish, " false"},
	} {
		q := newInputQueue()
		l := waitLock{q.ready.L, make(chan struct{})}
		q.ready.L = l
		got := make(chan string, 1)
		go func() { line, ok := q.next(); got <- fmt.Sprintf("%s %v", line, ok) }()
		soon(t, l.waiting, name+": penyuntiknya tidak menunggu")
		c.wake(q)
		select {
		case s := <-got:
			if s != c.want {
				t.Errorf("%s: %q, harusnya %q", name, s, c.want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: penyuntiknya tidak dibangunkan", name)
		}
	}
}

// Penyuntik agen yang macet: begitu antreannya penuh, pipanya langsung diputus tanpa menunggunya. Begitu jalan lagi ia melepas semua
// tombol, tanpa menyuntikkan sisanya. Pipa yang ditutup aplikasinya: semua pesannya dikerjakan dulu, lalu tombolnya dilepas.
func TestServeInput(t *testing.T) {
	key := `["k","KeyA",1]`
	var mu sync.Mutex
	var seen []string
	note := func(s string) { mu.Lock(); defer mu.Unlock(); seen = append(seen, s) }
	steps := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(seen) }

	rd, wr := io.Pipe()
	busy, free, released := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	ended := background(func() {
		serveInput(bufio.NewReader(rd), func([]byte) { note("suntik"); busy <- struct{}{}; <-free }, func() { note("lepas"); close(released) })
		rd.Close() // agentServe
	})
	if _, err := wr.Write([]byte(key + "\n")); err != nil {
		t.Fatal(err)
	}
	soon(t, busy, "penyuntiknya tidak mulai") // kalau tidak, antreannya bisa penuh sebelum thread-nya sempat jalan
	n := 1
	written := background(func() {
		for ; n < 100*inputQueueMax; n++ {
			if _, err := wr.Write([]byte(key + "\n")); err != nil {
				break
			}
		}
	})
	soon(t, ended, "pipanya menunggu penyuntik yang macet")
	soon(t, written, "pipanya tidak diputus")
	if n < inputQueueMax || n > inputQueueMax+10 {
		t.Errorf("pipanya diputus sesudah %d pesan", n)
	}
	if got := steps(); !slices.Equal(got, []string{"suntik"}) {
		t.Errorf("sebelum penyuntiknya jalan lagi: %v", got)
	}
	close(free)
	soon(t, released, "tombolnya tidak dilepas")
	if got := steps(); !slices.Equal(got, []string{"suntik", "lepas"}) {
		t.Errorf("sesudah penyuntiknya jalan lagi: %v", got)
	}

	seen = nil
	serveInput(bufio.NewReader(strings.NewReader(key+"\n"+`["rusak`+"\n"+key+"\n")), func(b []byte) {
		if time.Sleep(5 * time.Millisecond); strings.Contains(string(b), "rusak") {
			panic("pesan rusak")
		}
		note("suntik")
	}, func() { note("lepas") })
	if got := steps(); !slices.Equal(got, []string{"suntik", "suntik", "lepas"}) {
		t.Errorf("pipa yang ditutup aplikasinya: %v", got)
	}
}

// Sesi yang berakhir hanya melepas yang masih ditahannya sendiri, dengan pesan yang dikenal agen versi mana pun.
func TestHeldInputReleasesOwn(t *testing.T) {
	var h heldInput
	for _, s := range []string{`["k","ShiftLeft",1]`, `["k","KeyA",1]`, `["k","KeyA",0]`, `["b",2,1]`, `["b",0,1]`, `["b",0,0]`, `["b",0,1]`, `["b",99,1]`, `["M",5,1]`, `["w",0,1]`} {
		m, _ := parseInputMsg([]byte(s))
		h.sent(m)
	}
	if got := string(bytes.Join(h.release(), []byte(" "))); got != `["k","ShiftLeft",0] ["b",0,0] ["b",2,0]` {
		t.Errorf("dilepas: %s", got)
	}
	if got := h.release(); len(got) != 0 {
		t.Errorf("dilepas dua kali: %s", got)
	}
}

// Kanal ctrl menerima tepat aksi daya yang ditawarkan menu sesi; menu perangkat di dasbor tetap punya semuanya.
func TestSessionPowerIsTheMenu(t *testing.T) {
	b, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	var menu []string
	for _, m := range regexp.MustCompile(`data-power="([^"]*)"`).FindAllStringSubmatch(string(b), -1) {
		menu = append(menu, m[1])
	}
	var ok []string
	for a, on := range sessionPower {
		if on {
			ok = append(ok, a)
		}
		if !powerActions[a] {
			t.Errorf("%q bukan aksi daya", a)
		}
	}
	slices.Sort(menu)
	slices.Sort(ok)
	if len(menu) == 0 || !slices.Equal(menu, ok) {
		t.Errorf("menu sesi menawarkan %v, host menerima %v", menu, ok)
	}
	if a, deny := powerAction("sleep", "ok"); a != "sleep" || deny != "" {
		t.Errorf("sleep dari menu perangkat: %q %q", a, deny)
	}
}

// Penjaga: kanal input, penghitung penonton, dan antrean agen di kode Windows memakai aturan di atas, dan penerima pesan hub tidak
// pernah menutup sesi tanpa batas waktu.
func TestSessionLeftWiring(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n") // salinan kerja di Windows bisa berakhiran baris CRLF
	}
	host, agent := read("host_windows.go"), read("agent_windows.go")
	for want, src := range map[string]string{
		"\t\ts.onInput(msg.Data)\n": host,
		"\tif !s.watch() {":         host,
		"\tserveInput(br, ":         agent,
		"\t}, in.ReleaseAll)\n":     agent,
	} {
		if strings.Count(src, want) != 1 {
			t.Errorf("%q tidak ada tepat sekali", strings.TrimSpace(want))
		}
	}
	for _, f := range []string{"func (h *Host) startSession(", "func (h *Host) startTermSession("} {
		_, body, _ := strings.Cut(host, f)
		if body, _, _ = strings.Cut(body, "\n}\n"); !strings.Contains(body, "\n\tgo h.reportStatus()") {
			t.Errorf("%s menunggu hub publik", f)
		}
	}
	for _, f := range []string{"func (h *Host) runHubOnce(", "func (s *Session) setAnswer(", "func (s *Session) sendOffer("} {
		_, body, ok := strings.Cut(host, f)
		body, _, _ = strings.Cut(body, "\n}\n")
		if !ok || !strings.Contains(body, "closeSoon(s, ") {
			t.Errorf("%s tidak memakai closeSoon", f)
		}
		for line := range strings.Lines(body) {
			if strings.Contains(line, "s.Close(") && !strings.Contains(line, "func() { s.Close(") { // yang terakhir: lewat timer
				t.Errorf("%s menutup sesi tanpa batas waktu: %s", f, strings.TrimSpace(line))
			}
		}
	}
}
