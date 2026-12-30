package install

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/config"
)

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
		{"pemiliknya tidak bisa dicatat", &running, nil, config.ErrHostUnread, all, "layanan sudah jalan, tapi pemiliknya tidak bisa dicatat: host.json tidak bisa dibaca"},
		{"tidak mau jalan", with(func(u *fakeUnit) { u.startErr = errors.New("Access is denied.") }), nil, nil, all, "Access is denied."},
		{"tidak pernah jalan", with(func(u *fakeUnit) { u.runIn = -1 }), nil, nil, all, "tidak jalan lagi"},
		{"yang jalan proses lama", with(func(u *fakeUnit) { u.next = oldPID }), nil, nil, all, "yang lama"},
	} {
		u := &fakeUnit{state: unitStopped, next: newPID, runIn: 3}
		var old SvcUnit
		if c.old != nil {
			*u = *c.old
			old = u
		}
		step := func(name string, err error) error { u.log = append(u.log, name); return err }
		err := InstallOver(old, func() (SvcUnit, error) { return u, step("pasang", c.setup) }, func() error { return step("catat", c.record) }, func(time.Duration) {})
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
