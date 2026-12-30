package main

import (
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	sidA = "S-1-5-21-1-2-3-1001" // pemilik
	sidB = "S-1-5-21-1-2-3-1002" // pengguna lain di PC yang sama
)

// Host SYSTEM hanya melayani layar login dan sesi pemiliknya; Terminal hanya sesi pemiliknya yang tidak terkunci.
func TestConsoleDeny(t *testing.T) {
	unread := errors.New("Access is denied.")
	for _, c := range []struct {
		what       string
		c          consoleUser
		owner      string
		deny, term string
	}{
		{"layar login", consoleUser{Nobody: true}, sidA, "", "no-user"},
		{"layar login, belum ada pemilik", consoleUser{Nobody: true}, "", "", "no-user"},
		{"pemilik", consoleUser{SID: sidA}, sidA, "", ""},
		{"pemilik, terkunci", consoleUser{SID: sidA, Locked: true}, sidA, "", "locked"},
		{"pengguna lain", consoleUser{SID: sidB}, sidA, "other-user", "other-user"},
		{"pengguna lain, terkunci", consoleUser{SID: sidB, Locked: true}, sidA, "other-user", "other-user"},
		{"ada yang masuk, belum ada pemilik", consoleUser{SID: sidB}, "", "other-user", "other-user"},
		{"tidak terbaca", consoleUser{Err: unread}, sidA, "internal", "internal"},
		{"tidak terbaca, belum ada pemilik", consoleUser{Err: unread}, "", "internal", "internal"},
		{"tidak terbaca, dengan isian sisa", consoleUser{SID: sidA, Err: unread}, sidA, "internal", "internal"},
		{"tidak terbaca, dan disebut layar login", consoleUser{Nobody: true, Err: unread}, sidA, "internal", "internal"},
		{"tidak diketahui apa-apa", consoleUser{}, sidA, "internal", "internal"},
		{"tidak diketahui apa-apa, belum ada pemilik", consoleUser{}, "", "internal", "internal"},
	} {
		if got := c.c.deny(c.owner); got != c.deny {
			t.Errorf("%s: host SYSTEM %q, harusnya %q", c.what, got, c.deny)
		}
		if got := c.c.denyTerm(c.owner); got != c.term {
			t.Errorf("%s: Terminal %q, harusnya %q", c.what, got, c.term)
		}
	}
}

// Setiap alasan penolakan punya kalimat di pengontrol, dan jendela terminal yang sudah terbuka menampilkan kalimat yang sama.
func TestConsoleDenySentences(t *testing.T) {
	js := readWeb(t, "app.js")
	for _, code := range []string{denyOther, denyNoUser, denyLocked, denyUnread} {
		m := regexp.MustCompile(`(?m)^  '` + code + `': tr\('([^']+)'\),$`).FindStringSubmatch(js)
		if m == nil {
			t.Errorf("alasan %q tidak punya kalimat di web/app.js", code)
		} else if termDenied[code] != m[1] {
			t.Errorf("alasan %q: terminal menampilkan %q, web/app.js %q", code, termDenied[code], m[1])
		}
	}
}

// Kapan layanan menjalankan host SYSTEM, dan sebab yang ditulisnya ke log bila tidak.
func TestSysHostWhy(t *testing.T) {
	for _, c := range []struct {
		what     string
		app      bool
		identity error
		owner    string
		console  consoleUser
		want     string // potongan sebabnya; "" = dijalankan
	}{
		{"layar login", false, nil, sidA, consoleUser{Nobody: true}, ""},
		{"layar login, belum ada pemilik", false, nil, "", consoleUser{Nobody: true}, ""},
		{"pemilik masuk, aplikasinya belum jalan", false, nil, sidA, consoleUser{SID: sidA}, ""},
		{"pemilik, terkunci", false, nil, sidA, consoleUser{SID: sidA, Locked: true}, ""},
		{"aplikasinya sudah jalan", true, nil, sidA, consoleUser{SID: sidA}, "aplikasi FarGrip"},
		{"belum ada identitas", false, errors.New("belum mengirim identitas"), sidA, consoleUser{Nobody: true}, "belum mengirim identitas"},
		{"pengguna lain", false, nil, sidA, consoleUser{SID: sidB}, sidB + ", bukan pemiliknya (" + sidA + ")"},
		{"ada yang masuk, belum ada pemilik", false, nil, "", consoleUser{SID: sidB}, sidB + ", sedangkan pemiliknya belum tercatat"},
		{"tidak terbaca", false, nil, sidA, consoleUser{Err: errors.New("Access is denied.")}, "tidak terbaca: Access is denied."},
	} {
		got := sysHostWhy(c.app, c.identity, c.owner, func() consoleUser { return c.console })
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, harusnya memuat %q", c.what, got, c.want)
		}
	}
}

// Subfolder host.json dan berkas di dalamnya hanya untuk SYSTEM dan Administrators. Izin lain, sekecil apa pun, dipasang lagi: hak
// mendaftar isi foldernya saja sudah membuat berkasnya bisa ditahan. Tautan tidak dipakai sama sekali.
func TestHostJSONClosedDir(t *testing.T) {
	closed := func(e ...aceFacts) aclFacts {
		return aclFacts{Protected: true, ACEs: append([]aceFacts{allowACE(sidSystem, aclFull, aceToKids), allowACE(sidAdmins, aclFull, aceToKids)}, e...)}
	}
	dir := func(owner string, acl aclFacts) svcDirFacts {
		return svcDirFacts{fileFacts{Dir: true, Links: 1, Owner: owner}, acl}
	}
	link := dir(sidAdmins, closed())
	link.Reparse = true
	unprotected := closed()
	unprotected.Protected = false
	file := func(owner string, e ...aceFacts) svcDirFacts {
		return svcDirFacts{fileFacts{Links: 1, Owner: owner}, aclFacts{Protected: true, ACEs: append([]aceFacts{allowACE(sidSystem, aclFull, 0), allowACE(sidAdmins, aclFull, 0)}, e...)}}
	}
	inherited := file(sidAdmins)
	inherited.ACL.Protected = false
	for _, c := range []struct {
		what  string
		f     svcDirFacts
		loose bool
	}{
		{"seperti yang dibuat", dir(sidAdmins, closed()), false},
		{"milik SYSTEM", dir(sidSystem, closed()), false},
		{"milik seorang Administrator", dir(sidA, closed()), true},
		{"pemiliknya tidak terbaca", dir("", closed()), true},
		{"pengguna biasa boleh mendaftar isinya", dir(sidAdmins, closed(allowACE(sidUsers, 0x1, 0))), true},
		{"satu akun boleh membaca", dir(sidAdmins, closed(allowACE(sidA, aclRead, aceToKids))), true},
		{"hanya isinya yang boleh dibaca", dir(sidAdmins, closed(allowACE(sidUsers, aclRead, aceToKids|aceInheritOnly))), true},
		{"tanpa daftar izin", dir(sidAdmins, aclFacts{Open: true, Protected: true}), true},
		{"ikut berubah menurut folder aplikasi", dir(sidAdmins, unprotected), true},
		{"tidak ada yang boleh", dir(sidAdmins, aclFacts{Protected: true}), true},
		{"menolak SYSTEM", dir(sidAdmins, closed(aceFacts{Type: aceDeny, Mask: aclFull, SID: sidSystem})), true},
		{"izinnya tidak diwariskan ke berkas baru", dir(sidAdmins, file(sidAdmins).ACL), true},
		{"berkas seperti yang dibuat", file(sidAdmins), false},
		{"berkas milik seorang Administrator", file(sidA), true},
		{"berkas yang boleh dibaca satu akun", file(sidAdmins, allowACE(sidA, aclRead, 0)), true},
		{"berkas yang izinnya ikut foldernya", inherited, true},
	} {
		if loose, err := c.f.closed(); loose != c.loose || err != nil {
			t.Errorf("%s: longgar = %v, %v", c.what, loose, err)
		}
	}
	if _, err := link.closed(); err == nil {
		t.Error("tautan diterima")
	}
	if hostDirSDDL != "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" || hostFileSDDL != "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)" {
		t.Errorf("izin yang dipasang: folder %s, berkas %s", hostDirSDDL, hostFileSDDL)
	}
}

// hostDisk = isi host.json di kedua tempatnya; "" = tidak ada. going = yang lama sedang dihapus: namanya masih ada, tapi tidak bisa
// dibuka lagi.
type hostDisk struct {
	now, old string
	going    bool
}

// hostUser = satu proses yang memakai hostDisk; ia berhenti sebelum tiap langkah (step) sampai diberi giliran. Isian Err = galat langkah
// itu.
type hostUser struct {
	*hostDisk
	step                          func()
	existsErr, readErr, createErr error
}

func (u hostUser) exists() (bool, error) { u.step(); return u.now != "", u.existsErr }

func (u hostUser) readOld() ([]byte, error) {
	u.step()
	switch {
	case u.readErr != nil:
		return nil, u.readErr
	case u.going:
		return nil, errors.New("Access is denied.")
	case u.old == "":
		return nil, fs.ErrNotExist
	}
	return []byte(u.old), nil
}

func (u hostUser) create(b []byte) error {
	u.step()
	if u.createErr != nil {
		return u.createErr
	}
	if u.now != "" {
		return fs.ErrExist
	}
	u.now = string(b)
	return nil
}

func (u hostUser) dropOld() {
	u.step()
	u.going = u.old != ""
	u.step()
	u.old, u.going = "", false
}

// Yang tidak bisa dibaca atau disalin tidak mengubah apa pun: pemilik dan identitasnya tetap ada di tempat lama untuk percobaan
// berikutnya.
func TestHostJSONTake(t *testing.T) {
	unread, full := fmt.Errorf("%w: ditahan", errHostUnread), errors.New("There is not enough space on the disk.")
	for _, c := range []struct {
		what   string
		before hostDisk
		user   hostUser
		after  hostDisk
		err    error
	}{
		{what: "belum pernah ada"},
		{what: "dari versi lama", before: hostDisk{old: "lama"}, after: hostDisk{now: "lama"}},
		{what: "sudah dipindahkan", before: hostDisk{now: "baru"}, after: hostDisk{now: "baru"}},
		{what: "dua-duanya ada", before: hostDisk{now: "baru", old: "lama"}, after: hostDisk{now: "baru"}},
		{what: "yang lama ditahan", before: hostDisk{old: "lama"}, user: hostUser{readErr: unread}, after: hostDisk{old: "lama"}, err: unread},
		{what: "yang lama ditahan, tapi sudah dipindahkan", before: hostDisk{now: "baru", old: "lama"}, user: hostUser{readErr: unread}, after: hostDisk{now: "baru"}},
		{what: "salinannya tidak bisa ditulis", before: hostDisk{old: "lama"}, user: hostUser{createErr: full}, after: hostDisk{old: "lama"}, err: full},
		{what: "tidak diketahui sudah dipindahkan atau belum", before: hostDisk{now: "baru", old: "lama"}, user: hostUser{existsErr: unread}, after: hostDisk{now: "baru", old: "lama"}, err: unread},
	} {
		d := c.before
		c.user.hostDisk, c.user.step = &d, func() {}
		if err := takeOldHost(c.user); err != c.err || d != c.after {
			t.Errorf("%s: %+v, %v; harusnya %+v, %v", c.what, d, err, c.after, c.err)
		}
	}
}

// everyOrder menjalankan run untuk tiap urutan pilihan yang mungkin; pick(n) memilih satu dari n.
func everyOrder(run func(pick func(n int) int)) {
	var picked, of []int
	for {
		i := 0
		run(func(n int) int {
			if i == len(picked) {
				picked, of = append(picked, 0), append(of, n)
			}
			i++
			return picked[i-1]
		})
		for len(picked) > 0 && picked[len(picked)-1] == of[len(of)-1]-1 {
			picked, of = picked[:len(picked)-1], of[:len(of)-1]
		}
		if len(picked) == 0 {
			return
		}
		picked[len(picked)-1]++
	}
}

// Layanan dan agennya mulai bersamaan sesudah naik versi, lalu aplikasi pemiliknya langsung mengirim identitas baru. Dalam urutan apa pun,
// dan di langkah mana pun PC-nya mati, pemilik dan identitasnya tidak hilang, tidak pernah terlihat kosong, dan yang baru tidak
// ditimpa lagi oleh yang lama.
func TestHostJSONTakeTogether(t *testing.T) {
	type dead struct{}
	start := func(run func(step func())) (next func() (struct{}, bool), kill func()) {
		return iter.Pull(func(yield func(struct{}) bool) {
			defer func() {
				if r := recover(); r != nil && r != any(dead{}) {
					panic(r)
				}
			}()
			run(func() {
				if !yield(struct{}{}) {
					panic(dead{})
				}
			})
		})
	}
	orders := 0
	everyOrder(func(pick func(n int) int) {
		orders++
		d, want := &hostDisk{old: "lama"}, "lama"
		var order []string
		use := func(who string, then func(step func())) func(step func()) {
			return func(step func()) {
				step = func(wait func()) func() { return func() { wait(); order = append(order, who) } }(step)
				if err := takeOldHost(hostUser{hostDisk: d, step: step}); err != nil {
					t.Fatalf("%v: %s: %v", order, who, err)
				}
				if step(); d.now == "" {
					t.Fatalf("%v: %s mengira belum ada pemiliknya", order, who)
				}
				then(step)
			}
		}
		var alive []func() (struct{}, bool)
		for _, run := range []func(step func()){
			use("layanan", func(func()) {}),
			use("agen", func(step func()) { step(); d.now, want = "baru", "baru" }),
		} {
			next, kill := start(run)
			defer kill()
			alive = append(alive, next)
		}
		for len(alive) > 0 {
			i := pick(len(alive) + 1)
			if i == len(alive) { // PC-nya mati di sini
				break
			}
			if _, ok := alive[i](); !ok {
				alive = slices.Delete(alive, i, i+1)
			}
		}
		d.going = false // tanda itu hilang bersama prosesnya
		if err := takeOldHost(hostUser{hostDisk: d, step: func() {}}); err != nil || *d != (hostDisk{now: want}) {
			t.Fatalf("%v, lalu PC dimulai ulang: %+v, %v; harusnya %q", order, *d, err, want)
		}
	})
	if orders < 1000 {
		t.Errorf("hanya %d urutan yang dicoba", orders)
	}
}

// Host SYSTEM membaca host.json sekali, lalu memakai isi yang sudah diperiksa itu. Dibaca dari sumbernya, karena bacaan kedua hanya
// terlihat bedanya bila berkasnya kebetulan berganti atau ditahan di antaranya.
func TestHostJSONReadOnce(t *testing.T) {
	for _, c := range []struct{ file, from, to, read string }{
		{"host_windows.go", "\n\tif o.System {\n", "\n\t} else {\n", "waitHostJSON("},
		{"unattended_windows.go", "\nfunc waitHostJSON(", "\n}\n", "readHostFile("},
	} {
		src, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), c.from)
		body, _, ok := strings.Cut(body, c.to)
		if n := strings.Count(body, c.read); !ok || n != 1 {
			t.Errorf("%s: %s ada %d kali", c.file, c.read, n)
		}
		for _, again := range []string{"loadConfig(", "readHostJSON(", "os.ReadFile("} {
			if strings.Contains(body, again) {
				t.Errorf("%s: dibaca lagi dengan %s", c.file, again)
			}
		}
	}
}

// Isi berkas sementara sudah sampai di disk sebelum ia menjadi host.json. Dibaca dari sumbernya, karena bedanya baru terlihat bila
// listrik mati tepat sesudahnya: isinya kosong, dan pemiliknya hilang.
func TestHostJSONFlushed(t *testing.T) {
	src, err := os.ReadFile("unattended_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "\nfunc fillHost(")
	body, _, _ = strings.Cut(body, "\n}\n")
	write, flush, rename := strings.Index(body, "windows.WriteFile("), strings.Index(body, "windows.FlushFileBuffers("), strings.Index(body, "renameToHost(")
	if write < 0 || flush < write || rename < flush {
		t.Errorf("ditulis di %d, sampai di disk di %d, menjadi host.json di %d", write, flush, rename)
	}
}

// Uninstaller menghapus host.json di kedua tempatnya, beserta foldernya dan sisa versi lama: isinya password dan kunci PC ini.
func TestHostJSONUninstalled(t *testing.T) {
	src, err := os.ReadFile("installer/fargrip.nsi")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(src), `Section "Uninstall"`)
	for _, step := range []string{`Delete "$INSTDIR\` + hostJSON + `"`, `Delete "$INSTDIR\` + hostTmp + `"`, `Delete "$INSTDIR\` + hostLock + `"`, `Delete "$INSTDIR\` + hostDirName + `\` + hostJSON + `"`,
		`Delete "$INSTDIR\` + hostDirName + `\` + hostTmp + `"`, `RMDir "$INSTDIR\` + hostDirName + `"`, `RMDir "$INSTDIR"`} {
		_, after, found := strings.Cut(rest, step)
		if !found {
			t.Fatalf("%s tidak ada sesudah langkah sebelumnya", step)
		}
		rest = after
	}
}

// host.json yang tidak terbaca tidak mengubah apa pun; yang sungguh berubah, hilang, atau rusak langsung berlaku.
func TestHostMemo(t *testing.T) {
	var m hostMemo
	unread := fmt.Errorf("%w: Access is denied.", errHostUnread)
	gone := errors.New("layanan belum punya pemilik")
	for i, c := range []struct{ got, want hostState }{
		{hostState{"", unread}, hostState{"", unread}}, // belum pernah terbaca: tidak ada yang bisa dipakai
		{hostState{"", gone}, hostState{"", gone}},
		{hostState{"", unread}, hostState{"", gone}},
		{hostState{sidA, nil}, hostState{sidA, nil}},
		{hostState{"", unread}, hostState{sidA, nil}},
		{hostState{"", unread}, hostState{sidA, nil}},
		{hostState{sidB, nil}, hostState{sidB, nil}},
		{hostState{"", gone}, hostState{"", gone}},
	} {
		if owner, err := m.look(func() (string, error) { return c.got.owner, c.got.err }, time.Minute); owner != c.want.owner || err != c.want.err {
			t.Errorf("pembacaan ke-%d: pemilik %q, %v; harusnya %+v", i, owner, err, c.want)
		}
	}
}

// Program yang menahan host.json tidak menahan pengawas layanan, juga bila berkas itu belum pernah terbaca. Hasilnya dipakai begitu
// ada, dan selama itu tidak ada pembacaan lain.
func TestHostMemoHeld(t *testing.T) {
	for _, before := range []string{"", sidA} { // pemilik yang terbaca sebelum berkasnya ditahan; "" = belum pernah terbaca
		var m hostMemo
		if before != "" {
			m.look(func() (string, error) { return before, nil }, time.Minute)
		}
		reads, free := make(chan bool, 10), make(chan bool)
		held := func() (string, error) { reads <- true; <-free; return sidB, nil }
		returned := make(chan bool)
		go func() {
			defer close(returned)
			for range 5 {
				if owner, err := m.look(held, time.Millisecond); owner != before || (err == nil) != (before != "") || before == "" && !errors.Is(err, errHostUnread) {
					t.Errorf("tadinya %q, selagi ditahan: pemilik %q, %v", before, owner, err)
				}
			}
		}()
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			t.Error("pengawas menunggu berkas yang ditahan")
		}
		close(free)
		<-returned
		again := func() (string, error) { return "", errors.New("dibaca lagi, padahal yang tadi belum dipakai") }
		if owner, err := m.look(again, time.Minute); owner != sidB || err != nil {
			t.Errorf("tadinya %q, sesudah dilepas: pemilik %q, %v", before, owner, err)
		}
		if len(reads) != 1 {
			t.Errorf("tadinya %q, dibaca %d kali sekaligus", before, len(reads))
		}
	}
}

// Pemilik yang tidak diketahui bukan berarti belum ada: berkas yang tidak ada, yang belum mengenal pemilik, yang tidak terbaca, dan yang
// rusak dibedakan. Selain pemilik yang tercatat tidak satu pun membuat identitas diterima, dan aplikasi mengenali tiap sebabnya.
func TestHostOwner(t *testing.T) {
	const ada = `{"id":"111222333","owner":"` + sidA + `"}`
	locked := errors.New("The process cannot access the file because another process has locked a portion of the file.")
	for _, c := range []struct {
		what, body string
		err        error // galat membacanya
		owner      string
		unknown    error // kenapa pemiliknya tidak diketahui; nil = tercatat, atau memang belum ada
		a, b       error // jawaban untuk sidA dan sidB yang dikenali aplikasi; nil = diterima, atau galat biasa
	}{
		{"ada pemiliknya", ada, nil, sidA, nil, nil, errSyncNotOwner},
		{"berkasnya tidak ada", "", fmt.Errorf("layanan belum punya pemilik: %w", fs.ErrNotExist), "", nil, errSyncNoOwner, errSyncNoOwner},
		{"belum mengenal pemilik", `{"id":"111222333"}`, nil, "", nil, errSyncNoOwner, errSyncNoOwner},
		{"tidak terbaca", "", locked, "", errHostUnread, nil, nil},
		{"tidak terbaca, sebagian isinya sudah didapat", ada, locked, "", errHostUnread, nil, nil},
		{"tidak terbaca karena foldernya", "", fmt.Errorf("%w: %w", errHostUnread, fs.ErrNotExist), "", errHostUnread, nil, nil},
		{"terpotong", `{"id":"111222333","owner":"S-1-5`, nil, "", errSyncDamaged, errSyncDamaged, errSyncDamaged},
		{"terpotong sesudah pemiliknya", ada[:len(ada)-1], nil, "", errSyncDamaged, errSyncDamaged, errSyncDamaged},
		{"kosong", "", nil, "", errSyncDamaged, errSyncDamaged, errSyncDamaged},
		{"hanya nol", "\x00\x00\x00\x00", nil, "", errSyncDamaged, errSyncDamaged, errSyncDamaged},
		{"bukan objek", `["` + sidA + `"]`, nil, "", errSyncDamaged, errSyncDamaged, errSyncDamaged},
	} {
		owner, err := hostOwner([]byte(c.body), c.err)
		if owner != c.owner || !errors.Is(err, c.unknown) {
			t.Errorf("%s: pemilik %q, %v; harusnya %q, %v", c.what, owner, err, c.owner, c.unknown)
		}
		for sid, want := range map[string]error{sidA: c.a, sidB: c.b} {
			got := err
			if got == nil {
				got = syncAllowed(owner, sid)
			}
			if accepted := got == nil; accepted != (owner == sid) {
				t.Errorf("%s: identitas dari %s diterima = %v", c.what, sid, accepted)
			}
			if got != nil && refusalIn("galat: "+got.Error()) != want {
				t.Errorf("%s: jawaban untuk %s dikenali sebagai %v, harusnya %v", c.what, sid, refusalIn("galat: "+got.Error()), want)
			}
		}
	}
}

// Identitas hanya diterima dari pemiliknya. Selama belum ada pemilik tidak ada yang diterima, juga pengirim pertama.
func TestSyncAllowed(t *testing.T) {
	for _, c := range []struct {
		owner, sid string
		want       error // nil = diterima
	}{
		{sidA, sidA, nil},
		{sidA, sidB, errSyncNotOwner},
		{"", sidA, errSyncNoOwner},
	} {
		if err := syncAllowed(c.owner, c.sid); err != c.want {
			t.Errorf("pemilik %q, pengirim %q: %v, harusnya %v", c.owner, c.sid, err, c.want)
		}
	}
	for _, owner := range []string{"", sidA} {
		if err := syncAllowed(owner, ""); err == nil || err == errSyncNoOwner || err == errSyncNotOwner {
			t.Errorf("pemilik %q, pengirim tidak dikenal: %v", owner, err)
		}
	}
	for _, why := range []error{errSyncNotOwner, errSyncNoOwner, errSyncDamaged} { // aplikasi membedakannya dari teksnya
		if got := refusalIn("galat: " + why.Error() + ": unexpected end of JSON input"); got != why {
			t.Errorf("%q dikenali sebagai %v", why, got)
		}
	}
	for _, other := range []string{"", "ok", "galat: ID tidak valid", "galat: " + errHostUnread.Error()} {
		if got := refusalIn(other); got != nil {
			t.Errorf("%q dikenali sebagai %v", other, got)
		}
	}
}

// Layanan yang dipasang ulang dikirimi identitas lagi, juga bila yang lama sudah menerimanya atau baru saja menolaknya.
func TestSyncKeyReinstalled(t *testing.T) {
	id, now := []byte(`{"id":"111222333"}`), time.Now()
	for _, answer := range []struct {
		what         string
		sent, denied bool
	}{{"diterima", true, false}, {"ditolak", false, true}} {
		var m syncMemo
		m.done(syncKey(id, 100), answer.sent, answer.denied, now)
		if m.due(syncKey(id, 100), now.Add(20*time.Second)) {
			t.Errorf("%s: dikirim lagi ke layanan yang sama", answer.what)
		}
		if !m.due(syncKey(id, 200), now.Add(20*time.Second)) {
			t.Errorf("%s: tidak dikirim ke layanan yang baru dipasang", answer.what)
		}
	}
}

func TestOwnerUserSID(t *testing.T) {
	for sid, want := range map[string]bool{
		sidA: true, "S-1-12-1-1-2-3-4": true, "S-1-5-21-1-2-3-500": true,
		"": false, sidSystem: false, sidAdmins: false, sidUsers: false, "S-1-1-0": false, "S-1-5-19": false,
		"S-1-5-80-1-2-3-4-5": false, "S-1-5-82-1": false, "S-1-5-210-1": false,
	} {
		if got := userSID(sid); got != want {
			t.Errorf("%q: akun pengguna = %v", sid, got)
		}
	}
}

// Siapa yang dicatat "service install", dan yang dikabarkannya.
func TestOwnerChoice(t *testing.T) {
	budi, admin := account{`PC\budi`, sidA}, account{`PC\admin`, sidB}
	system := account{`NT AUTHORITY\SYSTEM`, sidSystem}
	for _, c := range []struct {
		what string
		f    installFacts
		want string
		note string
	}{
		{"diminta Administrator", installFacts{Asked: sidA, Someone: true, Session: admin, Runner: admin}, sidA, ": NAMA. Menggantinya, CARANYA"},
		{"diganti Administrator", installFacts{Asked: sidA, Recorded: sidB}, sidA, "diganti menjadi NAMA"},
		{"diminta, sudah pemiliknya", installFacts{Asked: sidA, Recorded: sidA}, sidA, "tidak diubah). Menggantinya, CARANYA"},
		{"sudah tercatat", installFacts{Recorded: sidB, Someone: true, Session: budi, Runner: budi}, sidB, "tidak diubah). Menggantinya, CARANYA"},
		{"dipasang pengguna sesi itu", installFacts{Someone: true, Session: budi, Runner: budi}, sidA, ": NAMA. Menggantinya, CARANYA"},
		{"password Administrator diisi di jendela UAC pengguna biasa", installFacts{Someone: true, Session: budi, Runner: admin}, sidA, ": NAMA"},
		{"alat penyebar aplikasi di sesi pengguna", installFacts{Someone: true, Session: budi, Runner: system}, sidA, ": NAMA"},
		{"SID-nya tidak didapat, tapi orangnya sama", installFacts{Someone: true, Session: account{Name: `pc\BUDI`}, Runner: budi}, sidA, ": NAMA"},
		{"SID-nya tidak didapat, orangnya lain", installFacts{Someone: true, Session: account{Name: `PC\budi`}, Runner: admin}, "", "Cara mencatatnya, CARANYA"},
		{"nama sama, domain lain", installFacts{Someone: true, Session: account{Name: `KANTOR\admin`}, Runner: admin}, "", "Cara mencatatnya, CARANYA"},
		{"sesinya tidak terbaca", installFacts{Someone: true, Runner: admin}, "", "Cara mencatatnya, CARANYA"},
		{"sesinya dan namanya sendiri tidak terbaca", installFacts{Someone: true, Runner: account{SID: sidB}}, "", "Cara mencatatnya, CARANYA"},
		{"yang masuk bukan akun pengguna", installFacts{Someone: true, Session: account{`PC\x`, "S-1-5-90-0-1"}, Runner: admin}, "", "Cara mencatatnya, CARANYA"},
		{"lewat SSH atau WinRM", installFacts{Runner: admin}, sidB, ": NAMA"},
		{"SYSTEM tanpa siapa pun", installFacts{Runner: system}, "", "Cara mencatatnya, CARANYA"},
		{"tidak ada yang diketahui", installFacts{}, "", "Cara mencatatnya, CARANYA"},
	} {
		if got := c.f.owner(); got != c.want {
			t.Errorf("%s: pemilik %q, harusnya %q", c.what, got, c.want)
		}
		if got := c.f.note("NAMA", "CARANYA"); !strings.Contains(got, c.note) || strings.Contains(got, "NAMA (") != (c.want != "" && c.want == c.f.Recorded) {
			t.Errorf("%s: kabarnya %q, harusnya memuat %q", c.what, got, c.note)
		}
	}
	// bila identitasnya sudah ada (dari versi yang belum mengenal pemilik), layar login tetap dilayani dengan password itu
	if got := (installFacts{}).note("", ""); !strings.Contains(got, "tidak bisa diremote") || !strings.Contains(got, "password yang lama") {
		t.Errorf("belum ada pemilik: kabarnya %q", got)
	}
	// perintahnya bisa disalin apa adanya: folder FarGrip tidak ada di PATH
	if got, want := howToOwn(`C:\Program Files\FarGrip`), `Command Prompt sebagai Administrator: "C:\Program Files\FarGrip\FarGrip.exe" service install -owner "NAMA-PC\nama"`; !strings.HasSuffix(got, want) {
		t.Errorf("cara mencatat pemilik: %s", got)
	}
}

// Pengguna sesi yang tidak dikenali dengan pasti tidak ditebak: orang yang salah akan bisa meremote PC ini.
func TestOwnerSessionAccount(t *testing.T) {
	unread := errors.New("The RPC server is unavailable.")
	for _, c := range []struct {
		what         string
		user, domain string
		err          error
		desktop      []string // pemilik tiap explorer.exe di sesi itu
		want         account
		someone      bool
	}{
		{"dikenali dari namanya", "budi", "PC", nil, []string{sidB}, account{`PC\budi`, sidA}, true},
		{"tidak ada orang", "", "", nil, []string{sidB}, account{}, false},
		{"namanya tidak bisa dicari", "jauh", "KANTOR", nil, []string{sidB, sidB}, account{`KANTOR\jauh`, sidB}, true},
		{"domainnya tidak terbaca", "budi", "", nil, nil, account{}, true},
		{"domainnya tidak terbaca, desktop-nya ada", "budi", "", nil, []string{sidB}, account{"", sidB}, true},
		{"namanya tidak terbaca", "", "", unread, nil, account{}, true},
		{"namanya tidak terbaca, dengan isian sisa", "budi", "PC", unread, nil, account{}, true},
		{"desktop milik dua orang", "jauh", "KANTOR", nil, []string{sidA, sidB}, account{`KANTOR\jauh`, ""}, true},
		{"satu desktop tidak terbaca pemiliknya", "jauh", "KANTOR", nil, []string{sidA, ""}, account{`KANTOR\jauh`, ""}, true},
		{"satu desktop tidak terbaca pemiliknya, yang pertama", "jauh", "KANTOR", nil, []string{"", sidA}, account{`KANTOR\jauh`, ""}, true},
		{"namanya milik grup", "Administrators", "BUILTIN", nil, []string{sidB}, account{`BUILTIN\Administrators`, sidB}, true},
	} {
		find := func(name string) string {
			return map[string]string{`PC\budi`: sidA, `\budi`: sidB, "budi": sidB, `BUILTIN\Administrators`: sidAdmins}[name]
		}
		if a, someone := sessionAccount(c.user, c.domain, c.err, find, func() []string { return c.desktop }); a != c.want || someone != c.someone {
			t.Errorf("%s: %+v, ada orang = %v; harusnya %+v, %v", c.what, a, someone, c.want, c.someone)
		}
	}
}

// Hanya explorer.exe di sesi itu yang dihitung. Yang pemiliknya tidak terbaca tetap dihitung: bisa saja milik orang lain, dan orang yang
// lain di sesi yang sama berarti pemakainya tidak pasti.
func TestOwnerDesktops(t *testing.T) {
	procs := []winProcess{{1, "explorer.exe", sidB}, {2, "svchost.exe", sidSystem}, {2, "Explorer.EXE", sidA}, {2, "explorer.exe", ""}, {0, "explorer.exe", sidB}}
	for session, want := range map[uint32][]string{1: {sidB}, 2: {sidA, ""}, 3: nil} {
		if got := desktopOwners(procs, session); !slices.Equal(got, want) {
			t.Errorf("sesi %d: %q, harusnya %q", session, got, want)
		}
	}
	if got := onlyOne(desktopOwners(procs, 2)); got != "" {
		t.Errorf("satu desktop tidak terbaca pemiliknya, tapi pemakainya dianggap %s", got)
	}
}

// Urutan "service install". Selama layanan lama belum sungguh berhenti tidak ada yang disentuh, dan yang gagal tidak pernah disebut
// berhasil. Pemiliknya dicatat di antara layanan lama dan yang baru; kalau gagal, layanannya tetap jalan. Pemasangan yang berhenti di
// tengah jalan tidak meninggalkan PC ini tanpa layanan yang tadinya jalan.
func TestOwnerInstallSteps(t *testing.T) {
	const all = "henti pasang catat jalan"
	running := fakeUnit{state: unitRunning, pid: oldPID, next: newPID, stopIn: 5, runIn: 3}
	with := func(change func(u *fakeUnit)) *fakeUnit { u := running; change(&u); return &u }
	for _, c := range []struct {
		what          string
		old           *fakeUnit // nil = belum terpasang
		setup, record error
		log           string
		err           string // "" = berhasil
	}{
		{"pertama kali", nil, nil, nil, "pasang catat jalan", ""},
		{"di atas yang lama", &running, nil, nil, all, ""},
		{"yang lama tidak mau berhenti", with(func(u *fakeUnit) { u.stopIn = -1 }), nil, nil, "henti", "tidak berhenti: perintah berhenti diterima, tapi tidak selesai. Mulai ulang PC ini"},
		{"berkasnya tidak bisa disalin", &running, errors.New("disk penuh"), nil, "henti pasang jalan", "disk penuh"},
		{"berkasnya tidak bisa disalin, yang lama tidak mau jalan lagi", with(func(u *fakeUnit) { u.startErr = errors.New("Access is denied.") }), errors.New("disk penuh"), nil, "henti pasang jalan", "disk penuh"},
		{"berkasnya tidak bisa disalin, yang lama memang tidak jalan", &fakeUnit{state: unitStopped}, errors.New("disk penuh"), nil, "pasang", "disk penuh"},
		{"berkasnya tidak bisa disalin, belum terpasang", nil, errors.New("disk penuh"), nil, "pasang", "disk penuh"},
		{"pemiliknya tidak bisa dicatat", &running, nil, errHostUnread, all, "layanan sudah jalan, tapi pemiliknya tidak bisa dicatat: host.json tidak bisa dibaca"},
		{"tidak mau jalan", with(func(u *fakeUnit) { u.startErr = errors.New("Access is denied.") }), nil, nil, all, "Access is denied."},
		{"tidak pernah jalan", with(func(u *fakeUnit) { u.runIn = -1 }), nil, nil, all, "tidak jalan lagi"},
		{"yang jalan proses lama", with(func(u *fakeUnit) { u.next = oldPID }), nil, nil, all, "yang lama"},
	} {
		u := &fakeUnit{state: unitStopped, next: newPID, runIn: 3}
		var old svcUnit
		if c.old != nil {
			*u = *c.old
			old = u
		}
		step := func(name string, err error) error { u.log = append(u.log, name); return err }
		err := installOver(old, func() (svcUnit, error) { return u, step("pasang", c.setup) }, func() error { return step("catat", c.record) }, func(time.Duration) {})
		if got := strings.Join(slices.Compact(u.log), " "); got != c.log {
			t.Errorf("%s: %s, harusnya %s", c.what, got, c.log)
		}
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, harusnya %q", c.what, err, c.err)
		}
		if c.setup != nil && c.old != nil && c.old.state == unitRunning && c.old.startErr == nil && u.state != unitRunning {
			t.Errorf("%s: layanan yang tadinya jalan dibiarkan berhenti", c.what)
		}
	}
}

// Sambungan urutan itu di "service install", dibaca dari sumbernya: isi -owner diperiksa selagi layanan lama masih jalan dan yang
// dicatat SID-nya, layanan lama itu yang dihentikan, dan berkasnya baru disentuh sesudah ia berhenti.
func TestOwnerInstallOrder(t *testing.T) {
	src, err := os.ReadFile("svc_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "\nfunc svcInstall(")
	body, _, _ = strings.Cut(body, "\n}\n")
	at := 0
	for _, step := range []string{"owner, err = lookupOwner(owner)", "return err", "old = scmUnit{s}", "err = installOver(old, ", "setupService(", "recordOwner(owner)", "return err"} {
		i := strings.Index(body[at:], step)
		if i < 0 {
			t.Fatalf("svcInstall: %s tidak ada sesudah langkah sebelumnya", step)
		}
		at += i + len(step)
	}
}
