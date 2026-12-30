package service

import (
	"os"
	"path/filepath"
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"
)

// Catatan versi lama dipakai hanya bila buatan layanan sendiri.
func TestSASMigrateFile(t *testing.T) {
	const name = "sas-policy-asal.txt"
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, p string)
		want  string // "" = diabaikan dan berkasnya dibiarkan
	}{
		{"buatan layanan", func(t *testing.T, p string) { writeSD(t, p, "O:BA", "none\r\n") }, "none"},
		{"tidak sah", func(t *testing.T, p string) { writeSD(t, p, "O:BA", "4") }, ""},
		{"kosong", func(t *testing.T, p string) { writeSD(t, p, "O:BA", "") }, ""},
		{"terlalu besar", func(t *testing.T, p string) { writeSD(t, p, "O:BA", "0                 ") }, ""},
		{"milik pengguna", func(t *testing.T, p string) { writeAs(t, p, "3") }, ""},
		{"bisa diubah pengguna", func(t *testing.T, p string) { writeSD(t, p, "O:BAD:P(A;;FA;;;WD)", "3") }, ""},
		{"symlink", func(t *testing.T, p string) {
			writeSD(t, p+".sasaran", "O:BA", "3")
			if err := os.Symlink(p+".sasaran", p); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(fakeProgramData(t), "FarGrip")
			mkdirSD(t, dir, "O:BA")
			writeSD(t, filepath.Join(dir, "service.log"), "O:BA", "catatan lama")
			c.plant(t, filepath.Join(dir, name))
			r := testSAS(t)
			d, _, err := config.OpenSvcDir("service.log", r)
			if err != nil {
				t.Fatal(err)
			}
			d.Close()
			if rec, err := r.Orig(); rec != c.want || err != nil {
				t.Errorf("catatan %q %v, harusnya %q", rec, err, c.want)
			}
			if testkit.Exists(filepath.Join(dir, name)) != (c.want == "") {
				t.Error("berkasnya salah dihapus / tertinggal")
			}
		})
	}
}

// Catatan di folder yang harus diganti ikut dipindahkan bila foldernya milik Administrators, dan diabaikan bila milik
// pengguna: di sana pemilik foldernya bisa mengubah berkas milik layanan.
func TestSASMigrateReplaced(t *testing.T) {
	for _, c := range []struct {
		name string
		make func(t *testing.T, dir string)
		want string
	}{
		{"milik Administrators, terlalu longgar", func(t *testing.T, dir string) { mkdirSD(t, dir, "O:BAD:P(A;OICI;FA;;;WD)") }, "2"},
		{"milik pengguna", func(t *testing.T, dir string) {
			testkit.AsPlainUser(t, func() {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			})
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(fakeProgramData(t), "FarGrip")
			c.make(t, dir)
			writeSD(t, filepath.Join(dir, "sas-policy-asal.txt"), "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)", "2")
			r := testSAS(t)
			d, _, err := config.OpenSvcDir("service.log", r)
			if err != nil {
				t.Fatal(err)
			}
			d.Close()
			wantSecured(t, dir)
			if rec, err := r.Orig(); rec != c.want || err != nil {
				t.Errorf("catatan %q %v, harusnya %q", rec, err, c.want)
			}
		})
	}
}

// "service uninstall" mengembalikan kebijakan juga bila layanannya sudah dihapus dengan cara lain.
func TestSASRestoredWithoutService(t *testing.T) {
	if !winapi.IsElevated() {
		t.Skip("butuh proses Administrator")
	}
	if installed, _ := config.SvcState(); installed {
		t.Skip("layanan FarGrip terpasang di PC ini")
	}
	old := config.SasHKLM
	config.SasHKLM = testSAS(t)
	defer func() { config.SasHKLM = old }()
	if _, err := config.AllowSAS(config.SasHKLM); err != nil {
		t.Fatal(err)
	}
	if err := svcUninstall(); err != nil {
		t.Fatal(err)
	}
	if v, set, err := config.SasHKLM.Policy(); set || err != nil {
		t.Errorf("kebijakan sesudahnya: %d %v %v", v, set, err)
	}
}
