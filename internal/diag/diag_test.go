package diag

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/hub"
	"fargrip/internal/proto"
)

func TestDiagQueue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "q.jsonl")
	q := NewDiagQueue(p)
	q.now = func() time.Time { return time.UnixMilli(1765000000123) }
	n := q.Add(
		map[string]any{"t": "fail", "reason": "ice-failed"},
		map[string]any{"t": "rahasia", "isi": "x"}, // jenis tidak dikenal: dibuang
		map[string]any{"t": "session", "via": "LAN", "rtt": 2.0, "ct": 5.0},
	)
	if n != 2 {
		t.Fatalf("masuk antrean: %d", n)
	}
	got := NewDiagQueue(p).List() // bertahan walau aplikasi ditutup
	if len(got) != 2 || got[0]["reason"] != "ice-failed" || got[0]["ct"] != 1765000000123.0 || got[1]["ct"] != 5.0 {
		t.Fatalf("isi antrean: %v", got)
	}
	q.Drop(1)
	if got := q.List(); len(got) != 1 || got[0]["t"] != "session" {
		t.Fatalf("setelah drop: %v", got)
	}
	// batas jumlah: yang tertua dibuang
	for i := 0; i < diagQueueMax+20; i++ {
		q.Add(map[string]any{"t": "fail", "reason": fmt.Sprint("r", i)})
	}
	got = q.List()
	if len(got) != diagQueueMax || got[0]["reason"] != "r20" || got[len(got)-1]["reason"] != fmt.Sprint("r", diagQueueMax+19) {
		t.Fatalf("batas jumlah: %d, %v .. %v", len(got), got[0], got[len(got)-1])
	}
	// batas ukuran
	q.clear()
	big := strings.Repeat("x", 30<<10)
	for i := 0; i < 30; i++ {
		q.Add(map[string]any{"t": "crash", "stack": big, "n": float64(i)})
	}
	if st, err := os.Stat(p); err != nil || st.Size() > diagQueueBytes {
		t.Fatalf("antrean melewati batas ukuran: %v", st.Size())
	}
	if got := q.List(); got[len(got)-1]["n"] != 29.0 {
		t.Fatal("yang terbaru ikut dibuang")
	}
	q.clear()
	if _, err := os.Stat(p); !os.IsNotExist(err) || len(q.List()) != 0 {
		t.Fatal("antrean tidak dikosongkan")
	}
}

func TestDiagBatch(t *testing.T) {
	var small []map[string]any
	for i := 0; i < 150; i++ {
		small = append(small, map[string]any{"t": "fail", "reason": "x"})
	}
	if n := len(DiagBatch(small)); n != proto.DgMaxEvent {
		t.Fatalf("batas jumlah per kiriman: %d", n)
	}
	var big []map[string]any
	for i := 0; i < 10; i++ {
		big = append(big, map[string]any{"t": "crash", "stack": strings.Repeat("s", CrashStackMax)})
	}
	b := DiagBatch(big)
	j, _ := json.Marshal(proto.DiagIn{Install: strings.Repeat("a", 32), Version: "1.5.0", OS: "Windows 11", Events: b})
	if len(b) == 0 || len(b) >= 10 || len(j) > hub.DgMaxBody {
		t.Fatalf("kiriman %d event, %d byte (batas hub %d)", len(b), len(j), hub.DgMaxBody)
	}
	if len(DiagBatch(nil)) != 0 {
		t.Fatal("antrean kosong")
	}
}

func TestRedactLog(t *testing.T) {
	hex := strings.Repeat("ab12", 16)
	cases := map[string]string{
		"password=abc123 lanjut":                          "password=[disensor] lanjut",
		`{"accountToken":"` + hex + `","x":1}`:            `{"accountToken":"[disensor]","x":1}`,
		"Authorization: Bearer eyJhbGciOi.payload.sig":    "Authorization: Bearer [disensor]",
		"kunci " + hex + " selesai":                       "kunci [disensor] selesai",
		"blob " + strings.Repeat("QUJD", 12) + "== akhir": "blob [disensor] akhir",
		"ID: 123 456 789 Password: Abc12345":              "ID: 123 456 789 Password: [disensor]",
		// teks biasa tidak tersentuh
		"password salah dari LAPTOP (10.0.0.2)":              "password salah dari LAPTOP (10.0.0.2)",
		"keyboard: 5 tombol, monitor 1920x1080":              "keyboard: 5 tombol, monitor 1920x1080",
		`file diterima: C:\Users\Contoh\Downloads\a (1).jpg`: `file diterima: C:\Users\Contoh\Downloads\a (1).jpg`,
		"sesi 123456789 mulai lewat LAN":                     "sesi 123456789 mulai lewat LAN",
	}
	for in, want := range cases {
		if got := redactLog(in); got != want {
			t.Errorf("redactLog(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestTailText(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.log")
	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "baris %03d\n", i)
	}
	os.WriteFile(p, []byte(b.String()), 0o644)
	got := tailText(p, 55) // 10 byte per baris: ekor 55 byte dimulai dari awal baris berikutnya
	if !strings.HasPrefix(got, "baris 095\n") || !strings.HasSuffix(got, "baris 099\n") {
		t.Fatalf("ekor log: %q", got)
	}
	if tailText(p, 1<<20) != b.String() {
		t.Fatal("berkas kecil harus utuh")
	}
	if tailText(filepath.Join(t.TempDir(), "tidak-ada"), 10) != "" {
		t.Fatal("berkas tidak ada")
	}
}

// crashDisk = CrashDir tiruan: nama -> berkas.
type crashDisk map[string]*crashFile

type crashFile struct {
	body    string
	foreign bool // tidak dipercaya (tautan, milik orang lain)
	busy    bool // masih dibuka proses yang jalan
	fixed   bool // boleh dibaca, tidak boleh dihapus (folder layanan dilihat dari aplikasi pengguna)
	held    bool // sedang ditahan program lain
}

func (d crashDisk) get(name string) (*crashFile, error) {
	f := d[name]
	switch {
	case f == nil || f.foreign:
		return nil, os.ErrPermission
	case f.held:
		return nil, config.ErrStuck
	}
	return f, nil
}

// take = get untuk memindah atau menghapus.
func (d crashDisk) take(name string) (*crashFile, error) {
	f, err := d.get(name)
	if err == nil && (f.busy || f.fixed) {
		return nil, os.ErrPermission
	}
	return f, err
}

func (d crashDisk) OpenCrash(string) (*os.File, error) { return nil, os.ErrPermission }
func (d crashDisk) Dup() common.CrashDir               { return d }
func (d crashDisk) Close()                             {}

func (d crashDisk) Names() []string { return slices.Sorted(maps.Keys(d)) }

func (d crashDisk) Size(name string) (int64, error) {
	f, err := d.get(name)
	if err != nil {
		return 0, err
	}
	return int64(len(f.body)), nil
}

func (d crashDisk) Read(name string, max int64) ([]byte, error) {
	f, err := d.get(name)
	if err != nil {
		return nil, err
	}
	if max > CrashStackMax { // berkasnya bisa sebesar apa pun
		return nil, fmt.Errorf("minta %d byte", max)
	}
	return []byte(f.body[:min(int(max), len(f.body))]), nil
}

func (d crashDisk) Rename(from, to string) error {
	f, err := d.take(from)
	if err != nil {
		return err
	}
	delete(d, from)
	d[to] = f
	return nil
}

func (d crashDisk) Remove(name string) error {
	if _, err := d.take(name); err != nil {
		return err
	}
	delete(d, name)
	return nil
}

func TestCollectCrashFiles(t *testing.T) {
	own := fmt.Sprintf("crash-agent-%d.txt", os.Getpid())
	now := time.Unix(1765000000, 0)
	d := crashDisk{
		"crash-agent-111.txt": {body: "panic: x\n"},
		"crash-agent-222.txt": {},
		"crash-app-333.txt":   {body: "panic: app\n"},
		own:                   {body: "punya proses ini"},
		"crash-agent-444.txt": {body: "masih jalan", busy: true},
		"crash-agent-555.txt": {busy: true},
		"crash-agent-666.txt": {body: "buatan orang lain", foreign: true},
		"crash-agent-777.txt": {foreign: true},
		"agent.log":           {body: "log"},
	}
	collectCrashFiles(d, "agent", now)
	for name, want := range map[string]bool{
		"crash-agent-111.txt": false, "crash-agent-222.txt": false, "crash-app-333.txt": true, own: true, "agent.log": true,
		"crash-agent-444.txt": true, "crash-agent-555.txt": true, "crash-agent-666.txt": true, "crash-agent-777.txt": true,
	} {
		if (d[name] != nil) != want {
			t.Errorf("%s: ada=%v, harusnya %v", name, !want, want)
		}
	}
	pend := pendingCrashFiles(d)
	if len(pend) != 1 || roleOfPending(pend[0]) != "agent" || d[pend[0]].body != "panic: x\n" {
		t.Fatalf("crash tertunda: %v", pend)
	}
	// paling banyak crashPendingMax, yang tertua dibuang; yang tidak dipercaya tidak ikut dihitung
	for i := 0; i < crashPendingMax+3; i++ {
		at := now.Add(-time.Hour).UnixNano() + int64(i)
		d[fmt.Sprintf("crash-pending-%d-app-%d.txt", at, 500+i)] = &crashFile{body: "x"}
		d[fmt.Sprintf("crash-pending-%d-app-%d.txt", at, 900+i)] = &crashFile{body: "x", foreign: true}
	}
	collectCrashFiles(d, "app", now)
	pend = pendingCrashFiles(d)
	if len(pend) != crashPendingMax || roleOfPending(pend[len(pend)-1]) != "app" {
		t.Fatalf("batas crash tertunda: %d %v", len(pend), pend)
	}
	if strings.Contains(strings.Join(pend, " "), "-app-500.txt") {
		t.Fatal("crash tertunda tertua tidak dibuang")
	}
	if roleOfPending("crash-pending-1-agent-9.txt") != "agent" || roleOfPending("aneh.txt") != "" {
		t.Fatal("roleOfPending")
	}
}

// Berkas yang sedang ditahan program lain dilewati, berapa pun jumlahnya: yang lain tetap diambil.
func TestCollectCrashFilesHeld(t *testing.T) {
	d := crashDisk{"crash-app-998.txt": {body: "panic: asli"}, "crash-app-999.txt": {}}
	for i := range 2 * crashPendingMax {
		d[fmt.Sprintf("crash-app-%d.txt", 100+i)] = &crashFile{body: "x", held: true}
		d[fmt.Sprintf("crash-pending-%d-app-%d.txt", 100+i, i)] = &crashFile{body: "x", held: true}
	}
	collectCrashFiles(d, "app", time.Unix(1765000000, 0))
	if pend := pendingCrashFiles(d); len(pend) != 1 || d[pend[0]].body != "panic: asli" || d["crash-app-999.txt"] != nil {
		t.Errorf("selagi yang lain ditahan: %v dari %v", pend, d.Names())
	}
	for _, f := range d {
		f.held = false
	}
	collectCrashFiles(d, "app", time.Unix(1765000000, 0))
	if n := len(pendingCrashFiles(d)); n != crashPendingMax || len(d) != n {
		t.Errorf("sesudah dilepas: %v", d.Names())
	}
}

// heldCrashes = folder yang tiap berkasnya baru menjawab sesudah free ditutup, lalu ditolak dengan galat biasa.
type heldCrashes struct {
	crashDisk
	own    string // berkas crash proses ini
	free   chan struct{}
	lent   *heldCrashes // hasil dup
	asked  atomic.Int32
	closed atomic.Bool
}

func (d *heldCrashes) Dup() common.CrashDir {
	d.lent = &heldCrashes{crashDisk: d.crashDisk, free: d.free}
	return d.lent
}
func (d *heldCrashes) Close()                                  { d.closed.Store(true) }
func (d *heldCrashes) OpenCrash(role string) (*os.File, error) { return os.Create(d.own) }
func (d *heldCrashes) Size(string) (int64, error) {
	d.asked.Add(1)
	<-d.free
	return 0, os.ErrPermission
}

// Mengumpulkan crash lama tidak menunda proses yang memulainya, berapa pun jumlah berkasnya dan selama apa pun tiap berkas
// ditahan. Berkas crash proses itu sendiri sudah ada sebelum itu.
func TestSetupCrashOutput(t *testing.T) {
	defer debug.SetCrashOutput(nil, debug.CrashOptions{})
	d := &heldCrashes{crashDisk: crashDisk{}, own: filepath.Join(t.TempDir(), "crash.txt"), free: make(chan struct{})}
	for i := range 100 {
		d.crashDisk[fmt.Sprintf("crash-agent-%d.txt", 9000000+i)] = &crashFile{}
	}
	ready := make(chan (<-chan struct{}), 1)
	go func() { ready <- SetupCrashOutput(d, "agent") }()
	var done <-chan struct{}
	select {
	case done = <-ready:
	case <-time.After(5 * time.Second):
		t.Error("menunggu berkas yang ditahan")
	}
	if _, err := os.Stat(d.own); err != nil {
		t.Errorf("berkas crash proses ini: %v", err)
	}
	close(d.free)
	if done == nil {
		done = <-ready
	}
	<-done
	if d.lent == nil || d.lent.asked.Load() != 100 || !d.lent.closed.Load() {
		t.Errorf("salinan foldernya: %+v", d.lent)
	}
	if n := d.asked.Load(); n != 0 || d.closed.Load() { // aplikasi menutup foldernya begitu SetupCrashOutput kembali
		t.Errorf("folder pemanggilnya: %d berkas diperiksa, ditutup: %v", n, d.closed.Load())
	}
}

func TestTakeCrashes(t *testing.T) {
	d := crashDisk{
		"crash-pending-1-app-10.txt":     {body: "panic: satu"},
		"crash-pending-2-agent-20.txt":   {body: "panic: besar " + strings.Repeat("s", 3*CrashStackMax)},
		"crash-pending-3-agent-30.txt":   {body: "panic: tetap", fixed: true},
		"crash-pending-4-agent-40.txt":   {body: "panic: sudah dikirim", fixed: true},
		"crash-pending-5-app-50.txt":     {body: "panic: palsu", foreign: true},
		"crash-pending-6-service-60.txt": {},
	}
	var got []string
	left := takeCrashes(d, map[string]bool{"crash-pending-4-agent-40.txt": true}, func(ev map[string]any) {
		got = append(got, fmt.Sprintf("%v %.12s", ev["role"], ev["stack"]))
	})
	if s := strings.Join(got, ", "); s != "app panic: satu, agent panic: besar, agent panic: tetap" {
		t.Errorf("crash yang diambil: %s", s)
	}
	if len(left) != 1 || left[0] != "crash-pending-3-agent-30.txt" {
		t.Errorf("yang harus diingat: %v", left)
	}
	if n := slices.Sorted(maps.Keys(d)); len(n) != 3 || n[0] != "crash-pending-3-agent-30.txt" || n[2] != "crash-pending-5-app-50.txt" {
		t.Errorf("sisa berkas: %v", n)
	}
}
