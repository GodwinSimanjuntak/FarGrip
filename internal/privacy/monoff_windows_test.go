package privacy

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"
)

// Biner uji ini juga menjadi pemegang monitornya, dengan satu monitor tiruan: monitor mesin uji tidak pernah disentuh.
func init() {
	if p := os.Getenv("FARGRIP_UJI_MONITOR"); p != "" && len(os.Args) > 1 && os.Args[1] == "monitor" {
		monSettle, monWakeGap = 50*time.Millisecond, 50*time.Millisecond
		serveMonitors(os.Args[2:], fileMon(p), nil)
		os.Exit(0)
	}
}

// fileMon = monitor yang keadaannya disimpan di berkas, supaya bisa dilihat dari proses lain.
type fileMon string

func (f fileMon) list() ([]monDev, error) {
	return []monDev{{Key: "uji", Name: "uji", Kind: monCable}}, nil
}
func (f fileMon) refresh(monDev) {}
func (f fileMon) get(_ monDev, code byte) (uint32, error) {
	if code != vcpPower {
		return 0, errors.New("tidak didukung")
	}
	b, err := os.ReadFile(string(f))
	if err != nil {
		return 0, err
	}
	v, err := strconv.Atoi(string(b))
	return uint32(v), err
}
func (f fileMon) set(_ monDev, code byte, v uint32) error {
	return os.WriteFile(string(f), []byte(strconv.Itoa(int(v))), 0o600)
}

func monFixture(t *testing.T) (is func(want string)) {
	t.Setenv("AppData", t.TempDir())
	p := t.TempDir() + `\monitor`
	t.Setenv("FARGRIP_UJI_MONITOR", p)
	is = func(want string) {
		t.Helper()
		testkit.WaitUntil("daya monitornya "+want, t, func() bool { b, _ := os.ReadFile(p); return string(b) == want })
	}
	if err := os.WriteFile(p, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	return is
}

// Proses pemegang yang sebenarnya: monitornya mati selama ia dipegang, dan menyala lagi begitu pipanya tertutup, seperti saat FarGrip
// berhenti mendadak. Sesudahnya tidak ada catatan yang tertinggal.
func TestMonitorHolderProcess(t *testing.T) {
	is := monFixture(t)
	said := make(chan MonReport, 4)
	for range 2 {
		h, err := startMonHolder(func(r MonReport) { said <- r })
		if err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-said:
			if r != (MonReport{N: 1, Off: 1}) {
				t.Errorf("kabarnya %+v", r)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("tidak ada kabar")
		}
		is("4")
		if _, err := os.Stat(monNotePath()); err != nil {
			t.Errorf("tidak ada catatannya: %v", err)
		}
		if monNoteLeft(monNotePath()) {
			t.Error("catatan yang sedang dipegang dianggap tertinggal")
		}
		h.Poke()
		h.(*monProc).in.Close()
		select {
		case <-h.Ended():
		case <-time.After(20 * time.Second):
			t.Fatal("tidak berakhir")
		}
		is("1")
		if _, err := os.Stat(monNotePath()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("catatannya tertinggal: %v", err)
		}
		if !h.Release() {
			t.Error("yang sudah berakhir dianggap macet")
		}
	}
	HealMonitors() // tidak ada yang perlu dikerjakan
	is("1")
}

// Pemegangnya sendiri yang dihentikan paksa, mis. oleh installer: monitornya dinyalakan waktu FarGrip dimulai lagi.
func TestMonitorHolderKilled(t *testing.T) {
	is := monFixture(t)
	said := make(chan MonReport, 4)
	h, err := startMonHolder(func(r MonReport) { said <- r })
	if err != nil {
		t.Fatal(err)
	}
	<-said
	h.(*monProc).cmd.Process.Kill()
	<-h.Ended()
	is("4")
	if !monNoteLeft(monNotePath()) {
		b, err := os.ReadFile(monNotePath())
		t.Fatalf("catatannya tidak tertinggal: %q, %v", b, err)
	}
	HealMonitors()
	is("1")
	if _, err := os.Stat(monNotePath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("catatannya tertinggal: %v", err)
	}
}

// Daftar monitornya cocok dengan layar yang dikenal Windows, dan membacanya tidak mengubah apa pun. Mesin tanpa monitor dilewati.
func TestWindowsMonitorList(t *testing.T) {
	w := &winMonitors{}
	list, err := w.list()
	if err != nil {
		t.Skipf("Windows di mesin ini tidak menyebut susunan layarnya: %v", err)
	}
	names := map[string]bool{}
	for _, m := range winapi.ListMonitors() {
		names[m.Name] = true
	}
	for _, d := range list {
		if d.Key == "" || strings.TrimSpace(d.Name) == "" || !names[w.at[d.Key].gdi] {
			t.Errorf("%+v di layar %+v, padahal layarnya %v", d, w.at[d.Key], names)
		}
		v, err := w.get(d, vcpPower)
		l, err2 := w.get(d, vcpLight)
		t.Logf("%+v: daya %d (%v), kecerahan %d (%v)", d, v, err, l, err2)
	}
}
