package install

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/release"
)

// sumOf = ExeID berkas p; kosong bila tidak terbaca.
func sumOf(p string) ExeID {
	f, err := os.Open(p)
	if err != nil {
		return ExeID{}
	}
	defer f.Close()
	id, _ := ReadExe(f, -1)
	return id
}

func fileSHA256(p string) string { return sumOf(p).Sum }

// Berkas yang ukurannya beda dianggap lain tanpa dihitung hash-nya: agen memeriksa exe kliennya satu per satu, jadi exe
// yang sangat besar akan menahan semua klien lain.
func TestReadExe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "FarGrip.exe")
	if err := os.WriteFile(p, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	const sum = "9095bdb859308b62acf04036ffd4adfe366d7f737d276eb6c46ae434f3816c9b"
	for size, want := range map[int64]string{-1: sum, 3: sum, 2: "", 4: ""} {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ReadExe(f, size); err != nil || got != (ExeID{want, 3}) {
			t.Errorf("dibandingkan dengan ukuran %d: %+v, %v", size, got, err)
		}
		f.Close()
		if _, err := ReadExe(f, -1); err == nil {
			t.Error("berkas yang tidak terbaca dianggap terbaca")
		}
	}
}

// Penukaran exe yang gagal di langkah mana pun menyisakan exe yang lama di tempatnya, juga yang sudah ditinggal pemanggilnya selagi
// menunggu satu berkas dilepas. Kalau mengembalikannya pun gagal, galatnya menyebut di mana exe itu dan apa yang harus dilakukan,
// juga di log.
func TestUpdateSwapNames(t *testing.T) {
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	const exe, fresh = "FarGrip.exe", "FarGrip.update.tmp"
	for _, c := range []struct {
		name  string
		fail  []string // langkah yang ditolak: isi berkas -> nama barunya
		left  string   // langkah yang baru selesai sesudah pemanggilnya berhenti menunggu
		steps string
		want  string // isi FarGrip.exe sesudahnya
		err   string
	}{
		{"biasa", nil, "", "baru -> x-baru.exe, lama -> x.exe, baru -> FarGrip.exe", "baru", ""},
		{"berkas baru ditahan", []string{"baru -> x-baru.exe"}, "", "baru -> x-baru.exe", "lama", "exe baru tidak bisa dipasang: ditolak"},
		{"exe lama ditahan", []string{"lama -> x.exe"}, "", "baru -> x-baru.exe, lama -> x.exe", "lama", "exe lama tidak bisa diganti: ditolak"},
		{"gagal di tengah", []string{"baru -> FarGrip.exe"}, "", "baru -> x-baru.exe, lama -> x.exe, baru -> FarGrip.exe, lama -> FarGrip.exe", "lama", "exe baru tidak bisa dipasang: ditolak"},
		{"tidak bisa dikembalikan", []string{"baru -> FarGrip.exe", "lama -> FarGrip.exe"}, "",
			"baru -> x-baru.exe, lama -> x.exe, baru -> FarGrip.exe, lama -> FarGrip.exe", "", "dikembalikan dari x.exe (ditolak): coba pasang lagi"},
		{"ditinggal selagi menunggu berkas baru", nil, "baru -> x-baru.exe", "baru -> x-baru.exe", "lama", "tidak kunjung dilepas"},
		{"ditinggal selagi menunggu exe lama", nil, "lama -> x.exe", "baru -> x-baru.exe, lama -> x.exe, lama -> FarGrip.exe", "lama", "tidak kunjung dilepas"},
	} {
		out.Reset()
		files := map[string]string{exe: "lama", fresh: "baru"}
		var steps []string
		var taken atomic.Bool
		mover := func(at string) func(string) error {
			return func(to string) error {
				step := files[at] + " -> " + to
				steps = append(steps, step)
				if slices.Contains(c.fail, step) {
					return errors.New("ditolak")
				}
				if step == c.left {
					taken.Store(true)
				}
				if files[to] != "" {
					t.Errorf("%s: %s menimpa berkas lain", c.name, step)
				}
				files[to] = files[at]
				delete(files, at)
				at = to
				return nil
			}
		}
		err := SwapNames(exe, "x", mover(exe), mover(fresh), &taken)
		if got := strings.Join(steps, ", "); got != c.steps || files[exe] != c.want {
			t.Errorf("%s: %s; exe sesudahnya %q, harusnya %s dan %q", c.name, got, files[exe], c.steps, c.want)
		}
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, harusnya %q", c.name, err, c.err)
		}
		if logged := strings.Contains(out.String(), "installer"); logged != (c.want == "") {
			t.Errorf("%s: log %q", c.name, &out)
		}
	}
}

// Pemasang tidak menunggu exe yang ditahan lebih lama dari batasnya: tanpa itu ia tidak pernah bisa melaporkan apa pun. Penukaran
// yang ditinggal tahu bahwa ia harus batal, dan yang sudah di langkah terakhirnya tidak ditinggal.
func TestUpdateSwapWithin(t *testing.T) {
	const hint = ". " + RetryHint
	other := errors.New("disk penuh")
	swap := func(what, want string, put func(limit chan time.Time, taken *atomic.Bool) error) {
		t.Helper()
		limit, got := make(chan time.Time), make(chan string, 1)
		go func() {
			if err := SwapWithin(limit, func(taken *atomic.Bool) error { return put(limit, taken) }); err != nil {
				got <- err.Error()
			}
			close(got)
		}()
		select {
		case err := <-got:
			if err != want {
				t.Errorf("%s: %q, harusnya %q", what, err, want)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s: masih ditunggu sesudah batasnya lewat", what)
		}
	}
	for _, c := range []struct {
		err  error
		want string
	}{{nil, ""}, {other, other.Error()}, {config.ErrHeld, config.ErrHeld.Error() + hint}} {
		swap("selesai sebelum batasnya", c.want, func(chan time.Time, *atomic.Bool) error { return c.err })
		if c.err != config.ErrHeld {
			swap("batasnya lewat selagi di langkah terakhir", c.want, func(limit chan time.Time, taken *atomic.Bool) error {
				taken.Store(true)
				limit <- time.Time{}
				return c.err
			})
		}
	}
	release, stopped := make(chan bool), make(chan bool, 1)
	swap("berkasnya terus ditahan", "berkas FarGrip "+config.ErrStuck.Error()+hint, func(limit chan time.Time, taken *atomic.Bool) error {
		limit <- time.Time{}
		<-release
		stopped <- !taken.CompareAndSwap(false, true)
		return nil
	})
	close(release)
	select {
	case ok := <-stopped:
		if !ok {
			t.Error("penukaran yang sudah dilaporkan gagal tetap diteruskan")
		}
	case <-time.After(10 * time.Second):
		t.Error("penukaran yang ditinggal tidak pernah selesai")
	}
}

// Berkas yang hanya sebentar dipegang program lain dicoba lagi sampai terbuka. Yang terus dipegang dilaporkan apa adanya sesudah
// batasnya. Galat lain tidak diulang, juga pemegang yang sudah ditunggu pembukanya.
func TestUpdateRetryHeld(t *testing.T) {
	defer func(d time.Duration) { SwapHold = d }(SwapHold)
	other, endless := errors.New("disk penuh"), errors.New("dicoba tanpa akhir")
	const short, long = 100 * time.Millisecond, 10 * time.Second // long: belum lewat juga di mesin yang sangat sibuk
	for _, c := range []struct {
		name  string
		hold  time.Duration
		errs  []error // jawaban tiap percobaan; yang terakhir berlaku seterusnya
		tries int     // 0 = berapa pun
		want  error
	}{
		{"tidak dipegang", short, []error{nil}, 1, nil},
		{"dipegang sebentar", long, []error{config.ErrHeld, config.ErrHeld, nil}, 3, nil},
		{"dipegang sebentar, lalu galat lain", long, []error{config.ErrHeld, other}, 2, other},
		{"terus dipegang", short, []error{config.ErrHeld}, 0, config.ErrHeld},
		{"oplocknya tidak dilepas", short, []error{config.ErrStuck}, 1, config.ErrStuck},
		{"galat lain", short, []error{other}, 1, other},
	} {
		SwapHold = c.hold
		n := 0
		got, err := RetryHeld(func() (int, error) {
			if n++; n > 1000 {
				return n, endless
			}
			return n, c.errs[min(n, len(c.errs))-1]
		})
		if err != c.want || got != n || c.tries != 0 && n != c.tries {
			t.Errorf("%s: %v dari percobaan ke-%d, sesudah %d percobaan; harusnya %v sesudah %d", c.name, err, got, n, c.want, c.tries)
		}
	}
}

// Agen menjawab berhasil hanya untuk rilis yang diminta, dan hanya bila proses yang memulai ulang layanan sudah jalan.
func TestUpdateSlot(t *testing.T) {
	var s UpdateSlot
	var log []string
	var installErr, restartErr error
	run := func(rel *release.ReleaseInfo) error {
		log = nil
		return s.Run(rel,
			func() error { log = append(log, "pasang"); return installErr },
			func() error { log = append(log, "mulai ulang"); return restartErr })
	}
	a := &release.ReleaseInfo{Version: "1.5.0", SHA256: strings.Repeat("a", 64)}
	b := &release.ReleaseInfo{Version: "1.6.0", SHA256: strings.Repeat("b", 64)}

	installErr = errors.New("unduhan terputus")
	if err := run(a); err == nil || !strings.Contains(err.Error(), "unduhan terputus") || strings.Join(log, ",") != "pasang" {
		t.Errorf("pemasangan gagal: %v %v", err, log)
	}
	installErr, restartErr = nil, errors.New("proses baru diblokir")
	if err := run(a); err == nil || !strings.Contains(err.Error(), "1.5.0") || !strings.Contains(err.Error(), "proses baru diblokir") || strings.Join(log, ",") != "pasang,mulai ulang" {
		t.Errorf("mulai ulang gagal: %v %v", err, log)
	}
	// yang terpasang 1.5.0: permintaan versi lain bukan "berhasil"
	restartErr = nil
	if err := run(b); err == nil || !strings.Contains(err.Error(), "1.5.0") || len(log) != 0 {
		t.Errorf("versi lain diminta: %v %v", err, log)
	}
	// rilis yang sama diminta lagi: tidak dipasang dua kali, mulai ulangnya dicoba lagi
	if err := run(&release.ReleaseInfo{Version: "1.5.0", SHA256: a.SHA256}); err != nil || strings.Join(log, ",") != "mulai ulang" {
		t.Errorf("rilis yang sama diminta lagi: %v %v", err, log)
	}
}

// updateFiles = exe lama dan rilis baru untuk satu tes; put mengganti isi exe-nya.
func updateFiles(t *testing.T) (exe, note string, rel *release.ReleaseInfo, put func(string)) {
	d := t.TempDir()
	exe, note = filepath.Join(d, "FarGrip.exe"), filepath.Join(d, "data", "update.json")
	put = func(s string) {
		t.Helper()
		if err := os.WriteFile(exe, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put("exe baru")
	rel = &release.ReleaseInfo{Version: "1.5.0", SHA256: strings.ToUpper(fileSHA256(exe))}
	put("exe lama")
	return exe, note, rel, put
}

// agentLines = pipa yang memberi satu baris tiap dibaca, lalu end.
type agentLines struct {
	t     *testing.T
	lines []string
	end   error
	until time.Time // tenggat untuk pembacaan berikutnya
}

func (a *agentLines) SetReadDeadline(d time.Time) error { a.until = d; return nil }

func (a *agentLines) Read(b []byte) (int, error) {
	if left := time.Until(a.until); left < UpdateQuiet/2 || left > UpdateQuiet {
		a.t.Errorf("sebelum membaca %q agennya masih ditunggu %v", a.lines, left)
	}
	a.until = time.Time{}
	if len(a.lines) == 0 {
		return 0, a.end
	}
	n := copy(b, a.lines[0]+"\n")
	a.lines = a.lines[1:]
	return n, nil
}

// Aplikasi mengikuti kabar agennya sampai selesai. Agen yang memutus pipanya, dan yang diam terlalu lama sesudah kabar terakhirnya,
// bukan "berhasil".
func TestUpdateReplies(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		end   error
		pct   []int
		err   string
	}{
		{"berhasil", []string{`{"pct":5}`, `{"pct":60}`, `bukan json`, `{"ok":true}`}, nil, []int{5, 60}, ""},
		{"gagal", []string{`{"pct":100}`, `{"error":"exe lama tidak bisa diganti"}`}, nil, []int{100}, "exe lama tidak bisa diganti"},
		{"diputus", []string{`{"pct":5}`}, io.EOF, []int{5}, ErrUpdateCut.Error()},
		{"diam", []string{`{"pct":5}`}, os.ErrDeadlineExceeded, []int{5}, "layanan FarGrip tidak memberi kabar selama 5 menit. Mulai ulang PC ini, lalu coba lagi"},
	} {
		var pct []int
		got := ""
		if err := UpdateReplies(&agentLines{t: t, lines: c.lines, end: c.end}, UpdateQuiet, func(p int) { pct = append(pct, p) }); err != nil {
			got = err.Error()
		}
		if got != c.err || !slices.Equal(pct, c.pct) {
			t.Errorf("%s: %q dengan progres %v, harusnya %q dengan %v", c.name, got, pct, c.err, c.pct)
		}
	}
}

// Jawaban "berhasil" dari pemasang tidak dipercaya begitu saja: exe di disk harus sungguh rilis itu. Yang gagal terus ditampilkan,
// juga sesudah cek ke hub yang berhasil, sampai ada hasil yang baru.
func TestUpdateInstalled(t *testing.T) {
	defer func(v string) { common.Version = v }(common.Version)
	common.Version = "1.4.0"
	exe, note, rel, put := updateFiles(t)
	var o UpdateOutcome
	noted := func() bool { _, err := os.Stat(note); return err == nil }
	install := func(err error) error { return o.Installed(rel, sumOf(exe), exe, note, err) }
	shown := func(why string) {
		t.Helper()
		want := "Update ke versi 1.5.0 tidak berhasil, jadi FarGrip masih versi 1.4.0. Sebabnya: " + why
		if text, failed := o.Report("", false); !strings.HasPrefix(failed, want) || text != failed || o.Skips("1.5.0") {
			t.Errorf("yang ditampilkan %q (dasbor) dan %q (panel), harusnya %q; dilewati = %v", failed, text, want, o.Skips("1.5.0"))
		}
	}
	if err := install(nil); err == nil || !strings.Contains(err.Error(), "1.5.0") || noted() {
		t.Errorf("exe tidak berubah tapi dianggap terpasang: %v, catatan %v", err, noted())
	}
	shown("update dilaporkan selesai, tapi")
	fail := errors.New("unduhan gagal")
	if err := install(fail); err != fail || noted() {
		t.Errorf("pemasangan gagal: %v, catatan %v", err, noted())
	}
	shown("unduhan gagal.")
	os.Remove(exe)
	if err := install(nil); err == nil || noted() {
		t.Errorf("exe hilang tapi dianggap terpasang: %v", err)
	}
	// exe-nya sudah berganti, tapi layanannya gagal dimulai ulang: tetap galat, dan tetap diperiksa pada mulai berikutnya
	put("exe baru")
	if err := install(fail); err != fail || !noted() {
		t.Errorf("layanan gagal dimulai ulang: %v, catatan %v", err, noted())
	}
	shown("unduhan gagal.")
	os.Remove(note)
	if err := install(nil); err != nil || !noted() {
		t.Errorf("exe sudah berganti: %v, catatan %v", err, noted())
	}
	if text, failed := o.Report("", false); text+failed != "" {
		t.Errorf("berhasil, tapi yang ditampilkan %q dan %q", failed, text)
	}
}

// Sesudah dimulai ulang, versi yang jalan dibandingkan dengan yang dicatat. Gagalnya terus ditampilkan dan versi itu
// tidak dipasang otomatis lagi, sampai ada hasil yang baru.
func TestUpdateStarted(t *testing.T) {
	exe, note, rel, put := updateFiles(t)
	var o UpdateOutcome
	quiet := func() bool {
		text, failed := o.Report("", false)
		return text == "" && failed == "" && !o.Skips("1.5.0")
	}
	if o.Started(note, exe, "1.4.0") || !quiet() {
		t.Error("tanpa catatan pun ada hasil update")
	}
	put("exe baru")
	if err := o.Installed(rel, sumOf(exe), exe, note, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // dibuka berkali-kali: tetap gagal
		o = UpdateOutcome{}
		if o.Started(note, exe, "1.4.0") || !o.Skips("1.5.0") || o.ServiceOld() {
			t.Fatalf("versi tidak berubah tapi dianggap berhasil: %+v", o.failed)
		}
	}
	if o.Skips("1.6.0") {
		t.Error("versi yang lebih baru ikut dilewati")
	}
	msg, failed := o.Report("", false)
	if !strings.Contains(msg, "1.5.0") || !strings.Contains(msg, "masih versi 1.4.0") || failed != msg {
		t.Errorf("pesan gagal: %q di panel, %q di dasbor", msg, failed)
	}
	if got, failed := o.Report("server tidak bisa dihubungi", false); !strings.HasPrefix(got, msg+" ") || !strings.HasSuffix(got, "server tidak bisa dihubungi") || failed != msg {
		t.Errorf("sesudah cek ke hub yang gagal: %q di panel, %q di dasbor", got, failed)
	}
	if got, failed := o.Report("", true); got+failed != "" {
		t.Errorf("pesan lama tampil selama memasang: %q dan %q", got, failed)
	}
	// dipasang lagi (oleh pengguna) tapi gagal sebelum exe-nya berganti: sebab yang baru ditampilkan, dan versi itu tetap dilewati
	put("exe lama")
	o.Installed(rel, sumOf(exe), exe, note, errors.New("unduhan gagal"))
	if _, failed := o.Report("", false); !strings.Contains(failed, "unduhan gagal") || strings.Contains(failed, "sesudah dimulai ulang") || !o.Skips("1.5.0") {
		t.Errorf("gagal dipasang lagi: %q, dilewati = %v", failed, o.Skips("1.5.0"))
	}
	// kali ini berhasil
	put("exe baru")
	if err := o.Installed(rel, sumOf(exe), exe, note, nil); err != nil || !quiet() {
		t.Errorf("hasil lama masih tersisa: %v %q", err, o.failed)
	}
	for _, v := range []string{"1.5.0", "1.5.1", "2.1"} {
		o = UpdateOutcome{}
		if !o.Started(note, strings.ToUpper(exe), v) || !quiet() {
			t.Errorf("versi %s dianggap gagal: %q", v, o.failed)
		}
	}
	// 2.0.10 memasang 0.3.0 dengan nomor yang diumumkan kepadanya; sesudah dimulai ulang, yang jalan menyebut nomornya sendiri
	jump := *rel
	jump.Version = release.OldApps
	if err := o.Installed(&jump, sumOf(exe), exe, note, nil); err != nil {
		t.Fatal(err)
	}
	if o = (UpdateOutcome{}); !o.Started(note, exe, "0.3.0") || !quiet() {
		t.Errorf("0.3.0 dianggap gagal dipasang: %q", o.failed)
	}
	if o = (UpdateOutcome{}); o.Started(note, exe, "2.0.10") || !o.Skips(release.OldApps) {
		t.Error("masih 2.0.10 tapi dianggap berhasil")
	}
	if err := o.Installed(rel, sumOf(exe), exe, note, nil); err != nil {
		t.Fatal(err)
	}
	o = UpdateOutcome{}
	// salinan FarGrip lain di PC yang sama: bukan urusannya, dan catatannya dibiarkan
	if o.Started(note, filepath.Join(filepath.Dir(exe), "lain", "FarGrip.exe"), "1.4.0") || !quiet() {
		t.Error("catatan salinan lain dipakai")
	}
	if _, err := os.Stat(note); err != nil {
		t.Error("catatan salinan lain terhapus")
	}
	if err := os.WriteFile(note, []byte("{rusak"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !o.Started(note, exe, "1.4.0") || !quiet() {
		t.Error("catatan rusak dianggap update yang gagal (harusnya dihapus)")
	}
}

// Salinan terpasang baru beres bila layanannya menerima aplikasi ini. Tanpa itu, tiap ±2 menit ditandai.
func TestConfirmService(t *testing.T) {
	// answers: "." belum diterima, "-" jawaban yang tidak berarti, "y" diterima; hasil = di putaran mana saja late dipanggil
	run := func(answers string) (late []int, waited time.Duration) {
		i := -1
		ConfirmService(func() (bool, bool) {
			i++
			if i == len(answers) {
				t.Fatalf("%s: masih menunggu sesudah diterima", answers)
			}
			return answers[i] == 'y', answers[i] != '-'
		}, func() { late = append(late, i) }, func(d time.Duration) { waited += d })
		return late, waited
	}
	two := strings.Repeat(".", confirmTries)
	if late, _ := run("y"); late != nil {
		t.Errorf("langsung diterima: %v", late)
	}
	if late, _ := run(two[1:] + "y"); late != nil {
		t.Errorf("diterima dalam ±2 menit: %v", late)
	}
	if late, waited := run(two + "y"); len(late) != 1 || waited < 90*time.Second || waited > 3*time.Minute {
		t.Errorf("belum diterima sesudah %v: %v", waited, late)
	}
	if late, _ := run(two + two + "..y"); len(late) != 2 {
		t.Errorf("belum diterima sesudah ±4 menit: %v", late)
	}
	if late, _ := run(strings.Repeat("-", 100) + two[1:] + "y"); late != nil {
		t.Errorf("jawaban yang tidak berarti ikut dihitung: %v", late)
	}
}

// Tanda "layanan belum ikut" tampil di panel Update saja: di dasbor sudah ada pemberitahuan layanannya sendiri. Tanda itu dan update
// yang gagal tidak saling menghapus.
func TestUpdateServiceLate(t *testing.T) {
	var o UpdateOutcome
	o.ServiceLate("1.5.0")
	text, failed := o.Report("", false)
	if !o.ServiceOld() || !strings.Contains(text, "Perbarui layanan") || failed != "" || o.Skips("1.5.0") {
		t.Errorf("layanan belum ikut: %q di panel, %q di dasbor", text, failed)
	}
	o.Installed(&release.ReleaseInfo{Version: "1.6.0", SHA256: "x"}, ExeID{}, "", "", errors.New("unduhan gagal"))
	o.ServiceLate("1.5.0")
	if both, failed := o.Report("", false); !o.ServiceOld() || !strings.Contains(failed, "unduhan gagal") || both != failed+" "+text {
		t.Errorf("sesudah update berikutnya gagal: %q di panel, %q di dasbor", both, failed)
	}
	o.ServiceReset()
	if text, failed := o.Report("", false); o.ServiceOld() || !strings.Contains(failed, "unduhan gagal") || text != failed {
		t.Errorf("layanan sedang dipasang ulang: %q di panel, %q di dasbor", text, failed)
	}
}
