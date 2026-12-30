package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// testSAS = kebijakan dan catatan nilai asal di kunci sementara milik pengguna ini.
func testSAS(t *testing.T) sasReg {
	t.Helper()
	base := `Software\FarGrip-uji-` + randHex(6)
	r := sasReg{registry.CURRENT_USER, base + `\Policies`, base + `\FarGrip\FarGripHelper`}
	t.Cleanup(func() {
		for _, key := range []string{r.policyKey, r.origKey, filepath.Dir(r.origKey), base} {
			registry.DeleteKey(r.root, key)
		}
	})
	return r
}

func keyExists(r sasReg, key string) bool {
	k, err := registry.OpenKey(r.root, key, registry.QUERY_VALUE)
	if err == nil {
		k.Close()
	}
	return err == nil
}

func TestSASRegistry(t *testing.T) {
	r := testSAS(t)
	check := func(step string, v uint64, set bool, rec string) {
		t.Helper()
		gv, gset, err := r.policy()
		grec, err2 := r.orig()
		if gv != v || gset != set || grec != rec || err != nil || err2 != nil {
			t.Errorf("%s: kebijakan %d %v, catatan %q (%v %v)", step, gv, gset, grec, err, err2)
		}
	}
	check("awal", 0, false, "")
	if change, err := allowSAS(r); err != nil || change != "none -> 1" {
		t.Fatalf("%q %v", change, err)
	}
	check("diizinkan", 1, true, "none")
	if change, err := allowSAS(r); err != nil || change != "" {
		t.Fatalf("kedua kali: %q %v", change, err)
	}
	if err := restoreSAS(r); err != nil {
		t.Fatal(err)
	}
	check("dikembalikan", 0, false, "")
	if keyExists(r, r.origKey) || keyExists(r, filepath.Dir(r.origKey)) {
		t.Error("kunci catatannya tertinggal")
	}

	if err := r.setPolicy(2); err != nil {
		t.Fatal(err)
	}
	allowSAS(r)
	check("dari nilai yang ada", 3, true, "2")
	k, _, err := registry.CreateKey(r.root, filepath.Dir(r.origKey), registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	k.SetStringValue("lain", "x")
	k.Close()
	if err := restoreSAS(r); err != nil {
		t.Fatal(err)
	}
	check("nilai semula", 2, true, "")
	if keyExists(r, r.origKey) || !keyExists(r, filepath.Dir(r.origKey)) {
		t.Error("yang dihapus hanya kunci yang kosong")
	}

	// jenis nilai yang salah dianggap tidak ada
	if k, err = registry.OpenKey(r.root, r.policyKey, registry.SET_VALUE); err != nil {
		t.Fatal(err)
	}
	k.SetStringValue(sasPolicyVal, "1")
	k.Close()
	check("jenis lain", 0, false, "")
}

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
			d, _, err := openSvcDir("service.log", r)
			if err != nil {
				t.Fatal(err)
			}
			d.close()
			if rec, err := r.orig(); rec != c.want || err != nil {
				t.Errorf("catatan %q %v, harusnya %q", rec, err, c.want)
			}
			if exists(filepath.Join(dir, name)) != (c.want == "") {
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
			asPlainUser(t, func() {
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
			d, _, err := openSvcDir("service.log", r)
			if err != nil {
				t.Fatal(err)
			}
			d.close()
			wantSecured(t, dir)
			if rec, err := r.orig(); rec != c.want || err != nil {
				t.Errorf("catatan %q %v, harusnya %q", rec, err, c.want)
			}
		})
	}
}

// "service uninstall" mengembalikan kebijakan juga bila layanannya sudah dihapus dengan cara lain.
func TestSASRestoredWithoutService(t *testing.T) {
	if !isElevated() {
		t.Skip("butuh proses Administrator")
	}
	if installed, _ := svcState(); installed {
		t.Skip("layanan FarGrip terpasang di PC ini")
	}
	old := sasHKLM
	sasHKLM = testSAS(t)
	defer func() { sasHKLM = old }()
	if _, err := allowSAS(sasHKLM); err != nil {
		t.Fatal(err)
	}
	if err := svcUninstall(); err != nil {
		t.Fatal(err)
	}
	if v, set, err := sasHKLM.policy(); set || err != nil {
		t.Errorf("kebijakan sesudahnya: %d %v %v", v, set, err)
	}
}

// Kunci catatan yang sebenarnya hanya bisa ditulis SYSTEM / Administrators.
func TestSASRecordProtected(t *testing.T) {
	if !isElevated() {
		t.Skip("butuh proses Administrator")
	}
	asPlainUser(t, func() {
		if isElevated() { // catatan sungguhan di PC ini akan berubah
			t.Skip("proses ini tidak bisa melepas hak Administrator")
		}
		if err := sasHKLM.setOrig("3"); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("pengguna biasa menulis catatan: %v", err)
		}
	})
}
