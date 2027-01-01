package input

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/media"
	"fargrip/internal/power"
	"fargrip/internal/testkit"
)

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
		m := media.HostMutes{Set: sp.set}
		m.On()
		m.On()
		m.Off(true)
		if !sp.muted.Load() {
			t.Error("suaranya kembali selagi sesi lain masih membisukannya")
		}
		m.Off(true)
		if sp.muted.Load() != orig {
			t.Errorf("sesudah sesi terakhir: bisu %v, aslinya %v", !orig, orig)
		}
	}
	sp := &fakeSpeaker{}
	m := media.HostMutes{Set: sp.set}
	m.On()
	m.Off(false)
	if !sp.muted.Load() {
		t.Error("suaranya dikembalikan padahal pengontrol memilih membiarkannya bisu")
	}
	(&media.HostMutes{Set: func(bool) (bool, error) { return false, errors.New("tidak ada speaker") }}).On()
}

// Layanan suara Windows yang macet tidak menahan sesi yang ditutup, dan begitu menjawab, suaranya tetap kembali seperti aslinya.
func TestHostMuteStuckService(t *testing.T) {
	sp := &fakeSpeaker{free: make(chan struct{})}
	m := media.HostMutes{Set: sp.set}
	start := time.Now()
	testkit.Soon(t, testkit.Background(func() { m.On(); m.Off(true) }), "tertahan layanan suara")
	if d := time.Since(start); d > 2*media.HostMuteWait+2*time.Second {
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
	for line, ok := q.next(0); ok; line, ok = q.next(0) {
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
	m := media.HostMutes{Set: sp.set, Pause: time.Millisecond}
	m.On()
	sp.down.Store(true)
	m.Off(true)
	sp.wait(t, "tidak dicoba lagi", func() bool { return sp.done.Load() >= 6 })
	sp.down.Store(false)
	sp.wait(t, "suaranya tidak kembali", func() bool { return !sp.muted.Load() })
	stopped := func() bool { m.Mu.Lock(); defer m.Mu.Unlock(); return !m.Retry }
	sp.wait(t, "percobaannya tidak berhenti", stopped)

	m.On()
	sp.down.Store(true)
	m.Off(true)
	m.On() // selagi masih dicoba
	sp.wait(t, "percobaannya tidak berhenti walau PC-nya dibisukan lagi", stopped)
	sp.down.Store(false)
	n := sp.done.Load()
	m.On()
	time.Sleep(20 * time.Millisecond)
	if !sp.muted.Load() || sp.done.Load() != n+1 {
		t.Errorf("suaranya kembali selagi ada sesi yang membisukannya (%d perintah)", sp.done.Load()-n)
	}
	m.Off(true)
	m.Off(true)
	if sp.muted.Load() {
		t.Error("sesudah sesi berikutnya selesai, PC-nya tetap bisu")
	}
	if n := strings.Count(out.String(), "kembalikan suara PC"); n != 2 {
		t.Errorf("%d baris log untuk dua kali gagal:\n%s", n, out.String())
	}

	// layanannya hidup lagi, tetapi sesi berikutnya membisukan lebih dulu daripada percobaan berikutnya
	sp = &fakeSpeaker{}
	next := media.HostMutes{Set: sp.set, Pause: time.Hour}
	next.On()
	sp.down.Store(true)
	next.Off(true)
	sp.down.Store(false)
	next.On()
	if next.Off(true); sp.muted.Load() {
		t.Error("bisu buatan sesi sebelumnya dianggap milik orang di PC itu")
	}

	// PC yang memang dibisukan pemiliknya, dan perintah membisukan yang gagal: tidak ada yang dikembalikan
	sp = &fakeSpeaker{}
	sp.muted.Store(true)
	sp.down.Store(true)
	own := media.HostMutes{Set: sp.set}
	own.On()
	sp.down.Store(false)
	if own.Off(true); !sp.muted.Load() {
		t.Error("bisu milik orang di PC itu dimatikan")
	}

	// PC yang sudah bisu sebelum sesi, dan pemiliknya menyalakan suaranya selagi sesi itu masih berjalan
	sp = &fakeSpeaker{}
	sp.muted.Store(true)
	his := media.HostMutes{Set: sp.set}
	his.On()
	sp.muted.Store(false)
	if his.Off(true); sp.muted.Load() {
		t.Error("suara yang dinyalakan orang di PC itu dibisukan lagi")
	}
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
		go func() { line, ok := q.next(0); got <- fmt.Sprintf("%s %v", line, ok) }()
		testkit.Soon(t, l.waiting, name+": penyuntiknya tidak menunggu")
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
	ended := testkit.Background(func() {
		ServeInput(bufio.NewReader(rd), func([]byte) { note("suntik"); busy <- struct{}{}; <-free }, func() { note("lepas"); close(released) }, nil)
		rd.Close() // agentServe
	})
	if _, err := wr.Write([]byte(key + "\n")); err != nil {
		t.Fatal(err)
	}
	testkit.Soon(t, busy, "penyuntiknya tidak mulai") // kalau tidak, antreannya bisa penuh sebelum thread-nya sempat jalan
	n := 1
	written := testkit.Background(func() {
		for ; n < 100*inputQueueMax; n++ {
			if _, err := wr.Write([]byte(key + "\n")); err != nil {
				break
			}
		}
	})
	testkit.Soon(t, ended, "pipanya menunggu penyuntik yang macet")
	testkit.Soon(t, written, "pipanya tidak diputus")
	if n < inputQueueMax || n > inputQueueMax+10 {
		t.Errorf("pipanya diputus sesudah %d pesan", n)
	}
	if got := steps(); !slices.Equal(got, []string{"suntik"}) {
		t.Errorf("sebelum penyuntiknya jalan lagi: %v", got)
	}
	close(free)
	testkit.Soon(t, released, "tombolnya tidak dilepas")
	if got := steps(); !slices.Equal(got, []string{"suntik", "lepas"}) {
		t.Errorf("sesudah penyuntiknya jalan lagi: %v", got)
	}

	seen = nil
	ServeInput(bufio.NewReader(strings.NewReader(key+"\n"+`["rusak`+"\n"+key+"\n")), func(b []byte) {
		if time.Sleep(5 * time.Millisecond); strings.Contains(string(b), "rusak") {
			panic("pesan rusak")
		}
		note("suntik")
	}, func() { note("lepas") }, nil)
	if got := steps(); !slices.Equal(got, []string{"suntik", "suntik", "lepas"}) {
		t.Errorf("pipa yang ditutup aplikasinya: %v", got)
	}
}

// Sesi yang berakhir hanya melepas yang masih ditahannya sendiri, dengan pesan yang dikenal agen versi mana pun.
func TestHeldInputReleasesOwn(t *testing.T) {
	var h heldInput
	for _, s := range []string{`["k","ShiftLeft",1]`, `["k","KeyA",1]`, `["k","KeyA",0]`, `["b",2,1]`, `["b",0,1]`, `["b",0,0]`, `["b",0,1]`, `["b",99,1]`, `["M",5,1]`, `["w",0,1]`} {
		m, _ := ParseInputMsg([]byte(s))
		h.sent(m)
	}
	if got := string(bytes.Join(h.Release(), []byte(" "))); got != `["k","ShiftLeft",0] ["b",0,0] ["b",2,0]` {
		t.Errorf("dilepas: %s", got)
	}
	if got := h.Release(); len(got) != 0 {
		t.Errorf("dilepas dua kali: %s", got)
	}
}

// Kanal ctrl menerima tepat aksi daya yang ditawarkan menu sesi; menu perangkat di dasbor tetap punya semuanya.
func TestSessionPowerIsTheMenu(t *testing.T) {
	b, err := testkit.ReadRepo("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	var menu []string
	for _, m := range regexp.MustCompile(`data-power="([^"]*)"`).FindAllStringSubmatch(string(b), -1) {
		menu = append(menu, m[1])
	}
	var ok []string
	for a, on := range power.SessionPower {
		if on {
			ok = append(ok, a)
		}
		if !power.PowerActions[a] {
			t.Errorf("%q bukan aksi daya", a)
		}
	}
	slices.Sort(menu)
	slices.Sort(ok)
	if len(menu) == 0 || !slices.Equal(menu, ok) {
		t.Errorf("menu sesi menawarkan %v, host menerima %v", menu, ok)
	}
	if a, deny := power.PowerAction("sleep", "ok"); a != "sleep" || deny != "" {
		t.Errorf("sleep dari menu perangkat: %q %q", a, deny)
	}
}

// Penjaga: kanal input, penghitung penonton, dan antrean agen di kode Windows memakai aturan di atas, dan penerima pesan hub tidak
// pernah menutup sesi tanpa batas waktu.
func TestSessionLeftWiring(t *testing.T) {
	read := func(name string) string {
		b, err := testkit.ReadRepo(name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n") // salinan kerja di Windows bisa berakhiran baris CRLF
	}
	host, agent := read("host_windows.go"), read("agent_windows.go")
	for want, src := range map[string]string{
		"\t\ts.onInput(msg.Data)\n":   host,
		"\tif !s.watch() {":           host,
		"\tinput.ServeInput(br, ":     agent,
		"\t}, in.ReleaseAll, hold)\n": agent,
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
			if strings.Contains(line, "\ts.Close(") && !strings.Contains(line, "func() { s.Close(") { // yang terakhir: lewat timer
				t.Errorf("%s menutup sesi tanpa batas waktu: %s", f, strings.TrimSpace(line))
			}
		}
	}
}
