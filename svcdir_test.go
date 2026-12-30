package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	sidCO   = "S-1-3-0" // CREATOR OWNER
	sidUser = "S-1-5-21-1-2-3-1001"
)

func allowACE(sid string, mask uint32, flags uint8) aceFacts {
	return aceFacts{Type: aceAllow, Flags: flags, Mask: mask, SID: sid}
}

// izin yang kita pasang sendiri, dan izin bawaan ProgramData pada folder buatan versi lama
func ourACL() aclFacts {
	return aclFacts{Protected: true, ACEs: []aceFacts{allowACE(sidSystem, aclFull, 3), allowACE(sidAdmins, aclFull, 3), allowACE(sidUsers, aclRead, 3)}}
}

func oldACL() aclFacts {
	return aclFacts{ACEs: []aceFacts{
		allowACE(sidSystem, aclFull, 0x13), allowACE(sidAdmins, aclFull, 0x13), allowACE(sidCO, 1<<28, 0x1B),
		allowACE(sidUsers, aclRead, 0x13), allowACE(sidUsers, aclAdd, 0x12),
	}}
}

func withACE(a aclFacts, e ...aceFacts) aclFacts {
	a.ACEs = append(slices.Clone(a.ACEs), e...)
	return a
}

// refusingACLs = izin yang menolak SYSTEM atau Administrators. flags = tanda warisan izin lainnya.
func refusingACLs(flags uint8) map[string]aclFacts {
	deny := func(sid string) aceFacts { return aceFacts{Type: aceDeny, Flags: flags, Mask: aclFull, SID: sid} }
	acl := func(e ...aceFacts) aclFacts { return aclFacts{Protected: true, ACEs: e} }
	system, admins, users := allowACE(sidSystem, aclFull, flags), allowACE(sidAdmins, aclFull, flags), allowACE(sidUsers, aclRead, flags)
	return map[string]aclFacts{
		"larangan untuk SYSTEM dan Administrators": acl(deny(sidSystem), deny(sidAdmins), users),
		"larangan di samping hak penuh":            acl(deny("S-1-1-0"), system, admins, users),
		"hanya Users yang disebut":                 acl(users),
		"tanpa izin sama sekali":                   acl(),
		"SYSTEM tidak disebut":                     acl(admins, users),
		"Administrators tidak disebut":             acl(system, users),
		"SYSTEM hanya membaca":                     acl(allowACE(sidSystem, aclRead, flags), admins, users),
		"hak penuhnya hanya untuk isinya":          acl(allowACE(sidSystem, aclFull, flags|aceInheritOnly), admins, users),
	}
}

func TestSvcDirJudge(t *testing.T) {
	dir := func(owner string, acl aclFacts) svcDirFacts {
		return svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: owner}, acl}
	}
	junction := dir(sidSystem, ourACL())
	junction.Reparse, junction.Tag = true, 0xA0000003
	file := dir(sidSystem, ourACL())
	file.Dir = false
	enc := func(f svcDirFacts) svcDirFacts { f.Encrypted = true; return f }
	own := func(a aclFacts) aclFacts { a.Protected = true; return a }
	for _, c := range []struct {
		name string
		f    svcDirFacts
		want svcDirAct
	}{
		{"buatan kita", dir(sidAdmins, ourACL()), svcDirUse},
		{"buatan kita, milik SYSTEM", dir(sidSystem, ourACL()), svcDirUse},
		{"buatan kita, ditulis sebagai hak generik", dir(sidAdmins, aclFacts{Protected: true, ACEs: []aceFacts{
			allowACE(sidSystem, 1<<28, 3), allowACE(sidAdmins, 1<<28, 3), allowACE(sidUsers, 1<<31|1<<29, 3)}}), svcDirUse},
		{"pembaca tambahan", dir(sidAdmins, withACE(ourACL(), allowACE(sidUser, 1<<31, 3))), svcDirUse},

		{"peninggalan versi lama", dir(sidSystem, oldACL()), svcDirTighten},
		{"peninggalan versi lama, milik Administrators", dir(sidAdmins, oldACL()), svcDirTighten},
		{"izinnya sudah benar tapi warisan", dir(sidAdmins, aclFacts{ACEs: ourACL().ACEs}), svcDirTighten},
		{"pengguna boleh menambah berkas", dir(sidAdmins, withACE(ourACL(), allowACE(sidUsers, 0x2, 0))), svcDirTighten},
		{"pengguna boleh menulis (hak generik)", dir(sidAdmins, withACE(ourACL(), allowACE(sidUsers, 1<<30, 0))), svcDirTighten},
		{"isi barunya bisa diubah pengguna", dir(sidAdmins, withACE(ourACL(), allowACE(sidUsers, aclFull, 0xB))), svcDirTighten},
		{"aplikasi tidak bisa membaca", dir(sidAdmins, aclFacts{Protected: true, ACEs: ourACL().ACEs[:2]}), svcDirTighten},
		{"aplikasi tidak bisa membaca isinya", dir(sidAdmins, aclFacts{Protected: true, ACEs: append(ourACL().ACEs[:2:2], allowACE(sidUsers, aclRead, 0))}), svcDirTighten},
		{"hak penuh SYSTEM tidak diwariskan", dir(sidAdmins, aclFacts{Protected: true, ACEs: append(ourACL().ACEs[1:3:3], allowACE(sidSystem, aclFull, 0))}), svcDirTighten},

		{"junction", junction, svcDirReplace},
		{"berkas", file, svcDirReplace},
		{"terenkripsi, selain itu buatan kita", enc(dir(sidAdmins, ourACL())), svcDirReplace},
		{"terenkripsi, peninggalan versi lama", enc(dir(sidSystem, oldACL())), svcDirReplace},
		{"milik pengguna", dir(sidUser, ourACL()), svcDirReplace},
		{"milik pengguna, izin bawaan", dir(sidUser, oldACL()), svcDirReplace},
		{"tanpa DACL", dir(sidSystem, aclFacts{Open: true, Protected: true}), svcDirReplace},
		{"Everyone penuh", dir(sidAdmins, own(aclFacts{ACEs: []aceFacts{allowACE("S-1-1-0", aclFull, 3)}})), svcDirReplace},
		{"Everyone penuh (hak generik)", dir(sidAdmins, own(aclFacts{ACEs: []aceFacts{allowACE("S-1-1-0", 1<<28, 3)}})), svcDirReplace},
		{"pengguna boleh mengubah izin", dir(sidAdmins, withACE(ourACL(), allowACE(sidUsers, 0x40000, 0))), svcDirReplace},
		{"pengguna boleh mengambil alih", dir(sidAdmins, withACE(ourACL(), allowACE(sidUsers, 0x80000, 0))), svcDirReplace},
		{"pengguna boleh menghapus", dir(sidAdmins, withACE(oldACL(), allowACE(sidUsers, 0x10000, 0))), svcDirReplace},
		{"pengguna boleh menghapus isinya", dir(sidAdmins, withACE(oldACL(), allowACE(sidUsers, 0x40, 0))), svcDirReplace},
		{"izin bersyarat", dir(sidAdmins, withACE(ourACL(), aceFacts{Type: 9})), svcDirReplace},
	} {
		if got, why := c.f.judge(); got != c.want || (why == nil) != (got == svcDirUse) {
			t.Errorf("%s: %d (%v), harusnya %d", c.name, got, why, c.want)
		}
	}
	// pengguna biasa bisa memindahkan folder milik Administrators ke nama ini, dengan izin yang menolak layanan
	for name, acl := range refusingACLs(3) {
		if got, _ := dir(sidAdmins, acl).judge(); got != svcDirTighten {
			t.Errorf("%s: %d, harusnya %d", name, got, svcDirTighten)
		}
	}
}

func TestDistrustPrivileged(t *testing.T) {
	ok := fileFacts{Links: 1, Owner: sidAdmins}
	for _, c := range []struct {
		name string
		f    fileFacts
		acl  aclFacts
		ok   bool
	}{
		{"log biasa", ok, aclFacts{ACEs: []aceFacts{allowACE(sidSystem, aclFull, 0x10), allowACE(sidAdmins, aclFull, 0x10), allowACE(sidUsers, aclRead, 0x10)}}, true},
		{"log yang tidak bisa dibaca aplikasi", ok, aclFacts{ACEs: []aceFacts{allowACE(sidSystem, aclFull, 0x10), allowACE(sidAdmins, aclFull, 0x10)}}, true},
		{"milik pengguna", fileFacts{Links: 1, Owner: sidUser}, ourACL(), false},
		{"hardlink", fileFacts{Links: 2, Owner: sidAdmins}, ourACL(), false},
		{"milik Administrators, bisa ditulis pengguna", ok, withACE(ourACL(), allowACE(sidUsers, 0x2, 0)), false},
		{"milik Administrators, bisa ditambahi pengguna", ok, withACE(ourACL(), allowACE(sidUsers, 0x4, 0)), false},
		{"milik Administrators, bisa dihapus pengguna", ok, withACE(ourACL(), allowACE(sidUsers, 0x10000, 0)), false},
		{"tanpa DACL", ok, aclFacts{Open: true}, false},
		{"terenkripsi", fileFacts{Links: 1, Owner: sidAdmins, Encrypted: true}, ourACL(), false},
	} {
		if err := c.f.distrustPrivileged(c.acl); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	for name, acl := range refusingACLs(0) {
		if ok.distrustPrivileged(acl) == nil {
			t.Errorf("%s: dipercaya", name)
		}
	}
}

// fakeSvcDir = disk tiruan untuk ensureSvcDir: satu nama di ProgramData, siapa yang mendahuluinya, dan apa yang gagal.
type fakeSvcDir struct {
	now    *svcDirFacts                    // yang ada di nama itu sekarang; nil = tidak ada
	before func(f *fakeSvcDir, act string) // dijalankan sebelum tiap tindakan: pihak lain bergerak lebih dulu
	fail   func(f *fakeSvcDir, act string) error
	acts   []string
}

func (f *fakeSvcDir) act(s string) error {
	if f.before != nil {
		f.before(f, s)
	}
	f.acts = append(f.acts, s)
	if f.fail != nil {
		return f.fail(f, s)
	}
	return nil
}

// failing: act gagal dengan err, n kali pertama.
func failing(act string, n int, err error) func(*fakeSvcDir, string) error {
	return func(f *fakeSvcDir, s string) error {
		if s == act && f.did(act) <= n {
			return err
		}
		return nil
	}
}

func (f *fakeSvcDir) look() (svcDirFacts, error) {
	if err := f.act("lihat"); err != nil {
		return svcDirFacts{}, err
	}
	if f.now == nil {
		return svcDirFacts{}, fs.ErrNotExist
	}
	return *f.now, nil
}

func (f *fakeSvcDir) create() error {
	if err := f.act("buat"); err != nil {
		return err
	}
	if f.now != nil {
		return fs.ErrExist
	}
	f.now = &svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: sidAdmins}, ourACL()}
	return nil
}

func (f *fakeSvcDir) migrate() { f.act("pindahkan") }

func (f *fakeSvcDir) tighten() error {
	err := f.act("perketat")
	if err == nil {
		f.now.ACL = ourACL()
	}
	return err
}

func (f *fakeSvcDir) remove() error {
	err := f.act("singkirkan")
	if err == nil {
		f.now = nil
	}
	return err
}

func (f *fakeSvcDir) did(s string) int {
	n := 0
	for _, a := range f.acts {
		if a == s {
			n++
		}
	}
	return n
}

func TestEnsureSvcDir(t *testing.T) {
	old := svcDirPause
	svcDirPause = 0
	defer func() { svcDirPause = old }()
	dir := func(owner string, acl aclFacts) *svcDirFacts {
		return &svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: owner}, acl}
	}
	junction := func() *svcDirFacts {
		f := dir(sidUser, oldACL())
		f.Reparse, f.Tag = true, 0xA0000003
		return f
	}
	users := func(f *fakeSvcDir, act string) { // pengguna membuat lagi foldernya tiap kali namanya kosong
		if act == "buat" && f.now == nil {
			f.now = dir(sidUser, oldACL())
		}
	}
	denied, full := errors.New("Access is denied."), errors.New("There is not enough space on the disk.")
	for _, c := range []struct {
		name string
		f    fakeSvcDir
		fail string // potongan galat; "" = harus berhasil
		acts string // urutan tindakan; "" = tidak diperiksa
	}{
		{"belum ada", fakeSvcDir{}, "", "lihat buat lihat pindahkan"},
		{"sudah benar", fakeSvcDir{now: dir(sidAdmins, ourACL())}, "", "lihat pindahkan"},
		{"peninggalan versi lama", fakeSvcDir{now: dir(sidSystem, oldACL())}, "", "lihat pindahkan perketat lihat"},
		{"izinnya menolak layanan", fakeSvcDir{now: dir(sidAdmins, aclFacts{Protected: true})}, "", "lihat pindahkan perketat lihat"},
		{"milik pengguna", fakeSvcDir{now: dir(sidUser, oldACL())}, "", "lihat singkirkan buat lihat pindahkan"},
		{"junction", fakeSvcDir{now: junction()}, "", "lihat singkirkan buat lihat pindahkan"},
		{"milik Administrators tapi Everyone penuh", fakeSvcDir{now: dir(sidAdmins, aclFacts{Protected: true, ACEs: []aceFacts{allowACE("S-1-1-0", aclFull, 3)}})}, "",
			"lihat pindahkan singkirkan buat lihat"},
		{"pengguna mendahului sekali", fakeSvcDir{before: func(f *fakeSvcDir, act string) {
			if act == "buat" && f.did("buat") == 0 {
				f.now = dir(sidUser, oldACL())
			}
		}}, "", "lihat buat lihat singkirkan buat lihat pindahkan"},
		{"dijadikan junction sesudah diperketat", fakeSvcDir{now: dir(sidSystem, oldACL()), before: func(f *fakeSvcDir, act string) {
			if act == "lihat" && f.did("perketat") == 1 && f.did("singkirkan") == 0 {
				f.now.Reparse, f.now.Tag = true, 0xA0000003
			}
		}}, "", "lihat pindahkan perketat lihat singkirkan buat lihat"},
		{"sebentar ditahan proses yang baru berhenti", fakeSvcDir{now: dir(sidUser, oldACL()), fail: failing("singkirkan", 2, errHeld)}, "",
			"lihat singkirkan lihat singkirkan lihat singkirkan buat lihat pindahkan"},
		{"izinnya tidak bisa diganti", fakeSvcDir{now: dir(sidSystem, oldACL()), fail: failing("perketat", 1, denied)}, "",
			"lihat pindahkan perketat singkirkan buat lihat"},
		{"sekali tidak bisa dibuka", fakeSvcDir{now: dir(sidAdmins, ourACL()), fail: failing("lihat", 1, errHeld)}, "", "lihat lihat pindahkan"},
		{"sekali tidak bisa dibuat", fakeSvcDir{fail: failing("buat", 1, full)}, "", "lihat buat lihat buat lihat pindahkan"},
		{"disingkirkan, lalu sekali tidak bisa dibuat", fakeSvcDir{now: dir(sidUser, oldACL()), fail: failing("buat", 1, full)}, "",
			"lihat singkirkan buat lihat buat lihat pindahkan"},
		// yang baru berhasil di percobaan terakhir tetap dilihat hasilnya
		{"dilepas tepat sebelum percobaan terakhir, lalu diperketat", fakeSvcDir{now: dir(sidSystem, oldACL()), fail: failing("lihat", svcDirTries-1, errHeld)}, "", ""},
		{"dilepas tepat sebelum percobaan terakhir, lalu disingkirkan", fakeSvcDir{now: dir(sidUser, oldACL()), fail: failing("singkirkan", svcDirTries-1, errHeld)}, "", ""},

		{"terus ditahan", fakeSvcDir{now: dir(sidUser, oldACL()), fail: failing("singkirkan", 1000, errHeld)}, "pemiliknya " + sidUser, ""},
		// ditunggu sekali lagi tidak menolong, dan layanan harus segera jalan
		{"tidak kunjung dilepas", fakeSvcDir{now: dir(sidUser, oldACL()), fail: failing("singkirkan", 1000, errStuck)}, "tidak kunjung dilepas", "lihat singkirkan"},
		{"terus didahului", fakeSvcDir{before: users}, "terus diubah", ""},
		{"terus tidak bisa dibuat", fakeSvcDir{fail: failing("buat", 1000, full)}, full.Error(), ""},
		// yang tidak terbaca belum tentu salah: tidak dipakai, tapi juga tidak disingkirkan
		{"terus tidak terbaca", fakeSvcDir{now: dir(sidAdmins, ourACL()), fail: failing("lihat", 1000, errors.New("pemiliknya tidak terbaca"))},
			"tidak terbaca", strings.TrimSpace(strings.Repeat("lihat ", svcDirTries+1))},
	} {
		note, err := ensureSvcDir(&c.f)
		if got := strings.Join(c.f.acts, " "); c.acts != "" && got != c.acts {
			t.Errorf("%s:\n dapat %s\n mau   %s", c.name, got, c.acts)
		}
		if c.fail != "" {
			if err == nil || !strings.Contains(err.Error(), c.fail) {
				t.Errorf("%s: galat %v, harusnya memuat %q", c.name, err, c.fail)
			}
			if n := c.f.did("lihat"); n > svcDirTries+1 {
				t.Errorf("%s: %d percobaan", c.name, n)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if act, why := c.f.now.judge(); act != svcDirUse {
			t.Errorf("%s: folder yang dipakai: %v", c.name, why)
		}
		if fixed := c.f.did("perketat")+c.f.did("singkirkan") > 0; fixed != (note != "") {
			t.Errorf("%s: catatan %q", c.name, note)
		}
	}
	// proses yang baru dihentikan diberi waktu melepas berkasnya
	svcDirPause = 20 * time.Millisecond
	start := time.Now()
	f := fakeSvcDir{now: dir(sidUser, oldACL()), fail: failing("singkirkan", 3, errHeld)}
	if _, err := ensureSvcDir(&f); err != nil || time.Since(start) < 3*svcDirPause {
		t.Errorf("tiga kali ditahan: %v, selesai dalam %v", err, time.Since(start))
	}
}

// Selagi bersiap, semua yang ditunggu berbagi satu batas waktu: pengguna yang melepas berkasnya sesaat sebelum batas tiap
// operasi, berkali-kali, tidak menunda layanan lebih lama dari itu.
func TestPrepare(t *testing.T) {
	if svcPrep > 10*time.Second { // Windows memberi waktu 30 detik untuk seluruh mulainya layanan
		t.Errorf("batasnya %v", svcPrep)
	}
	oldPrep, oldPause := svcPrep, svcDirPause
	svcPrep, svcDirPause = 300*time.Millisecond, 0
	defer func() { svcPrep, svcDirPause = oldPrep, oldPause }()
	late := func(*fakeSvcDir, string) error { // dilepas sesaat sebelum batas satu operasi, tapi foldernya tetap terpakai
		end := waitLimit(200 * time.Millisecond)
		time.Sleep(time.Until(end.Add(-5 * time.Millisecond)))
		if time.Now().After(end) {
			return errStuck
		}
		return errHeld
	}
	start := time.Now()
	done := prepare()
	for range 5 { // mis. foldernya, lognya, lalu berkas crash-nya
		ensureSvcDir(&fakeSvcDir{now: &svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: sidUser}, oldACL()}, fail: late})
	}
	if d := time.Since(start); d > 5*svcPrep {
		t.Errorf("semuanya ditunggu %v, batasnya %v", d, svcPrep)
	}
	// bagian yang selesai lebih dulu tidak mengubah batas persiapan yang memuatnya
	end := waitLimit(time.Hour)
	prepare()()
	if again := waitLimit(time.Hour); !again.Equal(end) || end.Before(start.Add(svcPrep)) || end.After(start.Add(2*svcPrep)) {
		t.Errorf("batasnya %v sesudah mulai, lalu %v", end.Sub(start), again.Sub(start))
	}
	// sesudah batasnya lewat, yang berikutnya tidak mendapat waktu baru, juga tidak untuk jeda sebelum mencoba lagi
	time.Sleep(time.Until(end))
	if d := time.Until(waitLimit(time.Second)); d > 0 {
		t.Errorf("sesudah batasnya lewat masih ditunggu %v", d)
	}
	start, svcDirPause = time.Now(), time.Second
	ensureSvcDir(&fakeSvcDir{now: &svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: sidUser}, oldACL()}, fail: failing("singkirkan", 99, errHeld)})
	if d := time.Since(start); d > svcDirPause/2 {
		t.Errorf("sesudah batasnya lewat masih mencoba selama %v", d)
	}
	done()
	if d := time.Until(waitLimit(time.Hour)); d < time.Minute {
		t.Errorf("sesudah mulai melayani masih dibatasi: %v", d)
	}
}

// Layanan, agen, dan host SYSTEM menyiapkan log dan berkas crash-nya lewat svcStart sebelum melayani, dan aplikasi menyiapkan
// berkas crash-nya di folder data penggunanya. Pekerjaan lain yang bisa
// ditahan pengguna jalan di latar atau termasuk persiapan itu, bukan tiap kali gambar layar kunci dimulai.
func TestSvcStart(t *testing.T) {
	for _, c := range []struct {
		file, from string
		want       []string // berurutan
		serve      string
	}{
		{"svc_windows.go", "\tcase \"run\":\n", []string{`svcStart("service")`, "go removeOldExes("}, "svc.Run("},
		{"agent_windows.go", "\nfunc runAgent(", []string{"done := prepare()", `svcStart("agent")`, `agentFFLog = svcData.childLog("agent-ffmpeg.log")`, "done()"}, "setDPIAware()"},
		// host.json bisa ditahan lama, dan selama itu pun host SYSTEM harus ikut berhenti bersama layanannya
		{"host_windows.go", "\tif o.System {\n", []string{`svcStart("host")`, "exitWithService()"}, "waitHostJSON("},
		{"app_windows.go", "\nfunc runApp(", []string{"data := openUserDir()", `setupCrashOutput(data, "app")`, "data.close()"}, "startHost("},
	} {
		src, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(src), "\r\n", "\n")
		_, body, _ := strings.Cut(text, c.from)
		body, _, ok := strings.Cut(body, c.serve)
		for _, want := range c.want {
			_, rest, found := strings.Cut(body, want)
			if !ok || !found {
				t.Errorf("%s: %s tidak ada di tempatnya sebelum %s", c.file, want, c.serve)
			}
			body = rest
		}
		if n := strings.Count(text, ".childLog("); c.file == "agent_windows.go" && n != 1 {
			t.Errorf("%s: log ffmpeg dibuka di %d tempat", c.file, n)
		}
	}
}

// Mulai ulang PC hanya disarankan bila ada program yang menahan foldernya atau berkasnya.
func TestSvcLogMsg(t *testing.T) {
	stuck := &fakeSvcDir{now: &svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: sidUser}, oldACL()}, fail: failing("singkirkan", 1, errStuck)}
	_, held := ensureSvcDir(stuck)
	for _, c := range []struct {
		err     error
		restart bool
	}{
		{fmt.Errorf("folder x tidak bisa dipakai: %w", held), true},
		{fmt.Errorf("service.log: %w", errHeld), true},
		{errors.New("folder x tidak bisa dipakai: There is not enough space on the disk."), false},
	} {
		if s := svcLogMsg(c.err); strings.Contains(s, "mulai ulang PC") != c.restart || !strings.HasSuffix(s, "Sebabnya: "+c.err.Error()) {
			t.Errorf("%v: %s", c.err, s)
		}
	}
}

// Selama layanan lama jalan, berkas yang ia buka menahan foldernya. Jadi pemasangan memeriksanya lagi sesudah layanan dan
// agen lama berhenti, sebelum kabar pertama ditulis.
func TestSvcInstallReopensLog(t *testing.T) {
	src, err := os.ReadFile("svc_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	// setupService jalan sesudah layanan lama berhenti: TestOwnerInstallSteps
	_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "\nfunc setupService(")
	body, _, _ = strings.Cut(body, "\n}\n")
	reopened, news := strings.Index(body, `svcLog("service.log")`), strings.Index(body, "installProgress(")
	if reopened < 0 || news < reopened {
		t.Errorf("log dibuka lagi di %d, kabar pertama di %d", reopened, news)
	}
}

// Path folder data layanan hanya dikenal svcdir_windows.go. Kode lain yang memakainya sendiri melewati pemeriksaannya.
func TestSvcDirOneDoor(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "svcdir_windows.go" {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "dataDirAll") || strings.Contains(line, `"ProgramData"`) {
				t.Errorf("%s:%d: %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestFileRights(t *testing.T) {
	for in, want := range map[uint32]uint32{1 << 31: 0x120089, 1 << 30: 0x120116, 1 << 29: 0x1200A0, 1 << 28: aclFull, 1<<31 | 1<<29: aclRead, 0x2: 0x2} {
		if got := fileRights(in); got != want {
			t.Errorf("%#x: %#x, harusnya %s", in, got, fmt.Sprintf("%#x", want))
		}
	}
}
