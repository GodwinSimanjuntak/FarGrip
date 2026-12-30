package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/testkit"
)

// orderPC = PC satu pengguna Windows dengan folder sungguhan. FarGrip menjalankan takeOver yang sebenarnya; BebasDesk ditirukan
// menurut kodenya: ID baru bila folder lamanya kosong, dan menulis lagi config-nya saat ditutup.
type orderPC struct {
	r        *rand.Rand
	u        userMove
	procs    []*orderProc
	held     map[string]bool // nama berkas atau folder yang sedang dipakai program lain
	ids      int
	list, pw string // yang terakhir ditulis FarGrip, atau BebasDesk dengan ID yang sama
	log      []string
	bad      []string
	quiet    bool // tidak ada lagi yang dibuka di tengah pemindahan
	// BebasDesk yang dibuka tepat di antara pemeriksaan dan ganti nama menulis identitasnya lagi, dan berkas itu bisa sedang dipakai
	// program lain, jadi belum bisa disingkirkan (retire). Sampai itu selesai, BebasDesk yang dibuka memakai ID yang sama.
	left bool
}

type orderProc struct {
	name        string
	far, app    bool
	roam, local string
	id          string
	claimed     bool            // memegang nama yang dicari aplikasi BebasDesk
	marks       map[string]bool // penanda folder lama
	raced       bool            // dibuka tepat di antara pemeriksaan dan ganti nama
}

func (d *orderPC) note(f string, a ...any) { d.log = append(d.log, fmt.Sprintf(f, a...)) }
func (d *orderPC) fail(f string, a ...any) {
	d.bad = append(d.bad, fmt.Sprintf(f, a...))
	d.note("  !! "+f, a...)
}

func (d *orderPC) any(f func(p *orderProc) bool) bool { return slices.ContainsFunc(d.procs, f) }

type orderCfg struct{ ID, Password string }

func readOrder(dir string) (c orderCfg) {
	for _, n := range []string{"config.json", config.ConfigBackup} {
		if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil && json.Unmarshal(b, &c) == nil && c.ID != "" {
			return c
		}
	}
	return orderCfg{}
}

func writeOrder(dir string, c orderCfg) {
	b, _ := json.Marshal(c)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
	os.WriteFile(filepath.Join(dir, config.ConfigBackup), b, 0o600)
}

func (d *orderPC) next() string { d.ids++; return fmt.Sprint(100000 + d.ids) }

// load = program p membaca (atau membuat) datanya, dan pemiliknya kadang mengubah password dan daftar PC.
func (d *orderPC) load(p *orderProc) {
	c := readOrder(p.roam)
	if c.ID == "" {
		c = orderCfg{"900" + d.next(), "acak"}
	}
	p.id = c.ID
	if p.far && c.ID != testkit.HostIDForTest {
		d.fail("%s mendapat ID baru", p.name)
	} else if p.far && c.Password != d.pw && !d.left {
		d.fail("%s: password kembali ke yang lama", p.name)
	}
	mine := c.ID == testkit.HostIDForTest && !p.raced && (p.far || !d.left)
	if mine && d.r.IntN(2) == 0 {
		c.Password = "pw" + d.next()
		d.pw = c.Password
	}
	writeOrder(p.roam, c)
	os.MkdirAll(p.local, 0o755)
	if !p.app {
		return
	}
	f := filepath.Join(p.local, "webview", "daftar")
	b, err := os.ReadFile(f)
	if err != nil {
		b = []byte("kosong")
	}
	if p.far && !strings.Contains(string(b), d.list) {
		d.fail("%s: daftar PC hilang (%s)", p.name, b)
	}
	if (p.far || mine && strings.Contains(string(b), d.list)) && d.r.IntN(2) == 0 {
		d.list = "+" + d.next()
		b = append(b, d.list...)
	}
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, b, 0o600)
}

func (d *orderPC) openOld(app, raced bool) {
	p := &orderProc{name: "BebasDesk host", app: app, raced: raced}
	if app {
		p.name = "BebasDesk"
		if d.any(func(q *orderProc) bool { return q.claimed || !q.far && q.app }) {
			d.note("BebasDesk dibuka: langsung menutup diri")
			return
		}
	}
	p.roam, _ = d.u.pair(d.u.roam)
	p.local, _ = d.u.pair(d.u.local)
	// host tanpa jendela yang dibuka selagi FarGrip memakai folder lama membaca ID yang sama; program lama tidak bisa dicegah
	shared := d.any(func(q *orderProc) bool { return q.far && q.roam == p.roam })
	d.load(p)
	d.note("%s dibuka (di tengah ganti nama: %v), ID %s", p.name, raced, p.id)
	if !shared && !d.left && d.any(func(q *orderProc) bool { return q.far && q.id == p.id }) {
		d.fail("%s jalan di samping FarGrip dengan ID yang sama", p.name)
	}
	d.procs = append(d.procs, p)
}

func (d *orderPC) close(p *orderProc) {
	d.note("%s ditutup", p.name)
	if !p.far && p.id == testkit.HostIDForTest && readOrder(p.roam).ID == "" { // menyimpan yang diingatnya, juga bila foldernya sudah pindah
		writeOrder(p.roam, orderCfg{p.id, "basi"})
	}
	d.procs = slices.DeleteFunc(d.procs, func(q *orderProc) bool { return q == p })
}

func (d *orderPC) closeOne(old bool) {
	for _, i := range d.r.Perm(len(d.procs)) {
		if p := d.procs[i]; p.id != "" && (!old || !p.far) {
			d.close(p)
			return
		}
	}
}

// orderSys = moveSystem untuk satu proses FarGrip.
type orderSys struct {
	d     *orderPC
	p     *orderProc
	waits int
}

func (s *orderSys) oldRuns() bool {
	if s.d.any(func(q *orderProc) bool { return !q.far }) {
		return true
	}
	s.p.claimed = true
	return false
}
func (s *orderSys) tell() { s.d.note("  %s menunggu BebasDesk", s.p.name) }
func (s *orderSys) pause() {
	if s.waits++; s.waits > 3 || s.d.r.IntN(2) == 0 {
		s.d.closeOne(true)
	}
}
func (s *orderSys) retry() func() bool {
	n := 0
	return func() bool {
		if !s.d.quiet && s.d.r.IntN(6) == 0 {
			s.d.openOld(s.d.r.IntN(2) == 0, false)
		}
		n++
		return n < 3
	}
}
func (s *orderSys) held(kind string) bool {
	return s.d.any(func(q *orderProc) bool { return q.marks[kind] })
}
func (s *orderSys) hold(kind string) { s.p.marks[kind] = true }
func (s *orderSys) autostart()       {}

func (d *orderPC) rename(from, to string) error {
	raced := false
	if !d.quiet && d.r.IntN(40) == 0 {
		d.openOld(false, true)
		raced, d.left = true, true // sampai pemindahan ini selesai
	}
	for n := range d.held {
		if filepath.Base(from) == n || strings.HasSuffix(filepath.ToSlash(from), n) {
			return fs.ErrPermission
		}
	}
	if d.any(func(p *orderProc) bool {
		return p.id != "" && !p.raced && (p.roam == from || p.local == from || p.roam == filepath.Dir(from) || p.local == filepath.Dir(from))
	}) && !raced {
		d.fail("%s dipindah di bawah program yang memakainya", filepath.Base(filepath.Dir(from))+"/"+filepath.Base(from))
	}
	return os.Rename(from, to)
}

func (d *orderPC) openFar(app bool) *orderProc {
	p := &orderProc{name: "FarGrip host", far: true, app: app, marks: map[string]bool{}}
	if app {
		p.name = "FarGrip"
		if d.any(func(q *orderProc) bool { return q.far && q.app }) {
			return nil // jendelanya sudah ada
		}
	}
	alone := !d.any(func(q *orderProc) bool { return q.far })
	d.note("%s dibuka, dipakai program lain: %v", p.name, slices.Sorted(maps.Keys(d.held)))
	d.procs = append(d.procs, p)
	u := d.u
	u.rename = d.rename
	roam, local, _ := u.takeOver(&orderSys{d: d, p: p})
	p.roam, p.local = filepath.Join(u.roam, roam), filepath.Join(u.local, local)
	from, _ := u.pair(u.roam)
	id, _ := identityIn(from)
	d.left = roam != common.OldAppName && id == testkit.HostIDForTest && (d.held["config.json"] || d.held[config.ConfigBackup] || d.left && len(p.marks) > 0)
	d.load(p)
	d.note("  %s memakai Roaming\\%s dan Local\\%s, ID %s", p.name, roam, local, p.id)
	if alone && d.any(func(q *orderProc) bool { return !q.far && q.id == p.id }) {
		d.fail("%s mulai di samping BebasDesk dengan ID yang sama", p.name)
	}
	return p
}

// Urutan acak dari membuka dan menutup aplikasi FarGrip, host tanpa jendelanya, dan BebasDesk, dengan berkas yang sedang dipakai atau
// tidak. Sesudah tiap langkah: FarGrip tidak pernah mendapat ID baru, tidak pernah mulai di samping BebasDesk dengan ID yang sama,
// daftar PC dan password terakhir selalu ada, dan tidak ada folder yang dipindah di bawah program yang memakainya.
func TestMoveOrders(t *testing.T) {
	short := map[string][]string{}
	base := filepath.Join(t.TempDir(), "pc")
	seeds := uint64(1000)
	if runtime.GOOS == "windows" { // aturannya sama, dan berkas di sana jauh lebih lambat
		seeds = 100
	}
	for seed := range seeds {
		os.RemoveAll(base)
		d := &orderPC{r: rand.New(rand.NewPCG(seed, 7)), pw: "rahasia1", list: "daftar",
			u: userMove{roam: filepath.Join(base, "Roaming"), local: filepath.Join(base, "Local")}}
		from, to := d.u.pair(d.u.roam)
		fromL, toL := d.u.pair(d.u.local)
		writeOrder(from, orderCfg{testkit.HostIDForTest, d.pw})
		testkit.Tree(t, fromL, map[string]string{"webview/daftar": "daftar", "theme": "dark"})
		if d.r.IntN(4) == 0 {
			os.MkdirAll(to, 0o755)
		}
		if d.r.IntN(4) == 0 {
			os.MkdirAll(toL, 0o755)
		}
		names := []string{"Roaming/" + common.OldAppName, "Local/" + common.OldAppName, "config.json", config.ConfigBackup, "webview", "theme"}
		for range 3 + d.r.IntN(8) {
			d.held = map[string]bool{}
			for _, n := range names {
				if d.r.IntN(4) == 0 {
					d.held[n] = true
				}
			}
			switch d.r.IntN(7) {
			case 0, 1:
				d.openFar(true)
			case 2:
				d.openFar(false)
			case 3:
				d.openOld(true, false)
			case 4:
				d.openOld(false, false)
			default:
				d.closeOne(false)
			}
		}
		// semuanya ditutup dan tidak ada yang ditahan lagi: pemindahannya selesai
		d.quiet, d.held = true, nil
		for len(d.procs) > 0 {
			d.closeOne(false)
		}
		p := d.openFar(true)
		if name := common.DirName(runtime.GOOS); filepath.Base(p.roam) != name || filepath.Base(p.local) != name {
			d.fail("akhirnya masih memakai %s dan %s", p.roam, p.local)
		}
		if id, _ := identityIn(from); id == testkit.HostIDForTest {
			d.fail("BebasDesk masih bisa jalan dengan ID yang sama")
		}
		for _, b := range d.bad[:min(len(d.bad), 1)] {
			b = strings.TrimRight(strings.SplitN(b, "(", 2)[0], " ")
			if old, ok := short[b]; !ok || len(d.log) < len(old) {
				short[b] = append([]string{fmt.Sprintf("benih %d", seed)}, d.log...)
			}
		}
	}
	for b, l := range short {
		t.Errorf("%s:\n  %s", b, strings.Join(l, "\n  "))
	}
}

// fixedSys = moveSystem dengan jawaban tetap: keadaan yang dilihat proses kedua.
type fixedSys struct {
	runs  []bool // jawaban oldRuns berturut-turut; yang terakhir diulang
	marks map[string]bool
	did   []string
}

func (s *fixedSys) oldRuns() bool {
	r := s.runs[0]
	if len(s.runs) > 1 {
		s.runs = s.runs[1:]
	}
	return r
}
func (s *fixedSys) tell()              { s.did = append(s.did, "kabar") }
func (s *fixedSys) pause()             { s.did = append(s.did, "jeda") }
func (s *fixedSys) retry() func() bool { return func() bool { return false } }
func (s *fixedSys) held(k string) bool { return s.marks[k] }
func (s *fixedSys) hold(k string)      { s.did = append(s.did, "pegang "+k) }
func (s *fixedSys) autostart()         { s.did = append(s.did, "run") }

// Urutan yang ditemukan saat ditinjau, satu per satu.
func TestTakeOver(t *testing.T) {
	name := common.DirName(runtime.GOOS)
	fresh := func() userMove {
		u := newUserMove(t)
		from, _ := u.pair(u.roam)
		fromL, _ := u.pair(u.local)
		testkit.Tree(t, from, oldRoam(testkit.HostIDForTest))
		testkit.Tree(t, fromL, oldLocal)
		return u
	}
	check := func(what string, u userMove, s *fixedSys, roam, local, did string) {
		t.Helper()
		r, l, notes := u.takeOver(s)
		if got := strings.Join(s.did, ", "); r != roam || l != local || got != did {
			t.Errorf("%s: %s %s (%s) %q", what, r, l, got, notes)
		}
	}
	check("biasa", fresh(), &fixedSys{runs: []bool{false}}, name, name, "run, run")
	check("BebasDesk jalan", fresh(), &fixedSys{runs: []bool{true, true, false}}, name, name, "kabar, jeda, jeda, run, run")

	// Local ditahan saat FarGrip pertama dibuka, lalu BebasDesk dibuka sekali dan membuat ID baru: daftar PC tetap ikut
	u := fresh()
	fromL, toL := u.pair(u.local)
	ok := u.rename
	u.rename = func(a, b string) error {
		if a == fromL {
			return fs.ErrPermission
		}
		return ok(a, b)
	}
	check("Local ditahan", u, &fixedSys{runs: []bool{false}}, name, common.OldAppName, "run, run, pegang Local")
	from, to := u.pair(u.roam)
	testkit.Tree(t, from, oldRoam(otherID))
	u.rename = ok
	check("dibuka lagi", u, &fixedSys{runs: []bool{false}}, name, name, "run, run")
	if id, _ := identityIn(to); id != testkit.HostIDForTest || !common.PathExists(filepath.Join(toL, "webview")) {
		t.Errorf("daftar PC tertinggal, atau identitasnya %q", id)
	}

	// proses kedua: folder yang ditandai dipakai bersama dan ikut ditandai; yang tidak ditandai tidak dipakai walau ada
	check("proses kedua", u, &fixedSys{runs: []bool{false}, marks: map[string]bool{kindLocal: true}}, name, common.OldAppName, "run, pegang Local")
	// proses kedua juga menunggu BebasDesk: aplikasinya bisa dibuka lagi sesudah aplikasi FarGrip ditutup, selagi host-nya jalan
	check("proses kedua, BebasDesk jalan", fresh(), &fixedSys{runs: []bool{true, false}, marks: map[string]bool{kindRoam: true}}, common.OldAppName, name, "kabar, jeda, run, pegang Roaming")

	// BebasDesk dibuka selama percobaannya diulang: ditunggu lagi, lalu dipindah
	u = fresh()
	s := &fixedSys{runs: []bool{false}}
	n := 0
	u.rename = func(a, b string) error {
		if n++; n == 1 {
			s.runs = []bool{true, true, true, true, true, false}
			return errors.New("ditahan")
		}
		return ok(a, b)
	}
	check("dibuka di tengah pemindahan", u, s, name, name, "run, kabar, jeda, run, run")

	// identitas lain, tidak ada yang perlu diambil: keduanya boleh jalan
	u = fresh()
	u.run()
	testkit.Tree(t, from, nil)
	from, _ = u.pair(u.roam)
	testkit.Tree(t, from, oldRoam(otherID))
	check("identitas lain", u, &fixedSys{runs: []bool{true}}, name, name, "run")
}
