package config

import (
	"errors"
	"path/filepath"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// testSAS = kebijakan dan catatan nilai asal di kunci sementara milik pengguna ini.
func testSAS(t *testing.T) SasReg {
	t.Helper()
	base := `Software\FarGrip-uji-` + common.RandHex(6)
	r := SasReg{registry.CURRENT_USER, base + `\Policies`, base + `\FarGrip\FarGripHelper`}
	t.Cleanup(func() {
		for _, key := range []string{r.PolicyKey, r.OrigKey, filepath.Dir(r.OrigKey), base} {
			registry.DeleteKey(r.Root, key)
		}
	})
	return r
}

func keyExists(r SasReg, key string) bool {
	k, err := registry.OpenKey(r.Root, key, registry.QUERY_VALUE)
	if err == nil {
		k.Close()
	}
	return err == nil
}

func TestSASRegistry(t *testing.T) {
	r := testSAS(t)
	check := func(step string, v uint64, set bool, rec string) {
		t.Helper()
		gv, gset, err := r.Policy()
		grec, err2 := r.Orig()
		if gv != v || gset != set || grec != rec || err != nil || err2 != nil {
			t.Errorf("%s: kebijakan %d %v, catatan %q (%v %v)", step, gv, gset, grec, err, err2)
		}
	}
	check("awal", 0, false, "")
	if change, err := AllowSAS(r); err != nil || change != "none -> 1" {
		t.Fatalf("%q %v", change, err)
	}
	check("diizinkan", 1, true, "none")
	if change, err := AllowSAS(r); err != nil || change != "" {
		t.Fatalf("kedua kali: %q %v", change, err)
	}
	if err := restoreSAS(r); err != nil {
		t.Fatal(err)
	}
	check("dikembalikan", 0, false, "")
	if keyExists(r, r.OrigKey) || keyExists(r, filepath.Dir(r.OrigKey)) {
		t.Error("kunci catatannya tertinggal")
	}

	if err := r.setPolicy(2); err != nil {
		t.Fatal(err)
	}
	AllowSAS(r)
	check("dari nilai yang ada", 3, true, "2")
	k, _, err := registry.CreateKey(r.Root, filepath.Dir(r.OrigKey), registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	k.SetStringValue("lain", "x")
	k.Close()
	if err := restoreSAS(r); err != nil {
		t.Fatal(err)
	}
	check("nilai semula", 2, true, "")
	if keyExists(r, r.OrigKey) || !keyExists(r, filepath.Dir(r.OrigKey)) {
		t.Error("yang dihapus hanya kunci yang kosong")
	}

	// jenis nilai yang salah dianggap tidak ada
	if k, err = registry.OpenKey(r.Root, r.PolicyKey, registry.SET_VALUE); err != nil {
		t.Fatal(err)
	}
	k.SetStringValue(sasPolicyVal, "1")
	k.Close()
	check("jenis lain", 0, false, "")
}

// Kunci catatan yang sebenarnya hanya bisa ditulis SYSTEM / Administrators.
func TestSASRecordProtected(t *testing.T) {
	if !winapi.IsElevated() {
		t.Skip("butuh proses Administrator")
	}
	testkit.AsPlainUser(t, func() {
		if winapi.IsElevated() { // catatan sungguhan di PC ini akan berubah
			t.Skip("proses ini tidak bisa melepas hak Administrator")
		}
		if err := SasHKLM.SetOrig("3"); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("pengguna biasa menulis catatan: %v", err)
		}
	})
}
