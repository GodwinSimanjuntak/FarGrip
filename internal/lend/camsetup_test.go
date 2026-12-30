package lend

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// fakeCamPC = PC tiruan. DLL di folder kita bernama "kita/<nama>", milik OBS Studio "obs/<nama>".
type fakeCamPC struct {
	regs  map[int]camReg
	files map[string]string // isi folder kita
	fail  map[string]bool
	log   []string
}

func (f *fakeCamPC) Reg(bits int) camReg {
	r := f.regs[bits]
	if f.Ours(r.Path) {
		_, r.Real = f.files[strings.TrimPrefix(r.Path, "kita/")]
	}
	return r
}
func (f *fakeCamPC) Ours(p string) bool     { return strings.HasPrefix(p, "kita/") }
func (f *fakeCamPC) fresh(name string) bool { return f.files[name] == "baru" }
func (f *fakeCamPC) put(name string) error {
	if f.fail[name] {
		return errors.New("tidak bisa ditulis")
	}
	if !f.fresh(name) {
		f.log = append(f.log, "tulis "+name)
	}
	f.files[name] = "baru"
	return nil
}
func (f *fakeCamPC) run(d camDLL, undo bool) error {
	if _, ok := f.files[d.name]; !ok {
		return errors.New("DLL-nya tidak ada")
	}
	if f.fail[fmt.Sprint("daftar ", d.Bits)] {
		return errors.New("ditolak")
	}
	if undo {
		f.log = append(f.log, fmt.Sprint("lepas ", d.Bits))
		delete(f.regs, d.Bits)
		return nil
	}
	f.log = append(f.log, fmt.Sprint("daftar ", d.Bits))
	f.regs[d.Bits] = camReg{Path: "kita/" + d.name, Real: true}
	return nil
}
func (f *fakeCamPC) drop() error { f.log = append(f.log, "hapus folder"); clear(f.files); return nil }

func (f *fakeCamPC) did() string { s := strings.Join(f.log, ", "); f.log = nil; return s }

func newFakeCamPC() *fakeCamPC {
	return &fakeCamPC{regs: map[int]camReg{}, files: map[string]string{}, fail: map[string]bool{}}
}

func TestSetupCam(t *testing.T) {
	d64, d32 := CamDLLs[0].name, CamDLLs[1].name
	extras := "tulis " + strings.Join(camExtras, ", tulis ") + ", "
	obs := func(bits int, real bool) func(*fakeCamPC) {
		return func(f *fakeCamPC) { f.regs[bits] = camReg{Path: "obs/x.dll", Real: real} }
	}
	do := func(what string, f *fakeCamPC, have []int, bad bool, did string) {
		t.Helper()
		got, err := SetupCam(f)
		if log := f.did(); !slices.Equal(got, have) || (err != nil) != bad || log != did {
			t.Errorf("%s: tersedia %v, galat %v, dikerjakan %q; seharusnya %v, %v, %q", what, got, err, log, have, bad, did)
		}
	}
	both := []int{64, 32}

	f := newFakeCamPC()
	do("PC tanpa OBS", f, both, false, extras+"tulis "+d64+", daftar 64, tulis "+d32+", daftar 32")
	do("dipasang lagi", f, both, false, "")
	f.files[d64] = "lama"
	do("FarGrip baru membawa DLL baru", f, both, false, "tulis "+d64+", daftar 64")
	delete(f.files, d32)
	do("berkasnya dihapus orang", f, both, false, "tulis "+d32+", daftar 32")

	f = newFakeCamPC()
	obs(64, true)(f)
	obs(32, true)(f)
	do("OBS Studio terpasang", f, both, false, "")
	if err := undoCam(f); err != nil || f.did() != "hapus folder" || len(f.regs) != 2 {
		t.Errorf("melepas punya kita menyentuh milik OBS Studio: %v %v", err, f.regs)
	}
	obs(64, false)(f) // OBS Studio dihapus tanpa membereskan pendaftarannya
	delete(f.regs, 32)
	do("sisa OBS Studio", f, both, false, extras+"tulis "+d64+", daftar 64, tulis "+d32+", daftar 32")
	obs(64, true)(f) // OBS Studio dipasang belakangan dan mengambil alih
	if err := undoCam(f); err != nil || f.did() != "lepas 32, hapus folder" || f.regs[64].Path != "obs/x.dll" {
		t.Errorf("sesudah OBS Studio mengambil alih: %v %v", err, f.regs)
	}

	f = newFakeCamPC()
	f.fail["daftar 32"] = true
	do("hanya 64-bit yang berhasil", f, []int{64}, true, extras+"tulis "+d64+", daftar 64, tulis "+d32)
	f.fail[d64], f.files, f.regs = true, map[string]string{}, map[int]camReg{}
	do("keduanya gagal", f, nil, true, extras+"tulis "+d32)
	f = newFakeCamPC()
	f.regs[64] = camReg{Path: "kita/" + d64} // pendaftarannya tertinggal, berkasnya hilang
	if err := undoCam(f); err != nil || f.did() != "tulis "+d64+", lepas 64, hapus folder" || len(f.regs) != 0 {
		t.Errorf("pendaftaran yang tertinggal: %v %v", err, f.regs)
	}
}

// build.sh membaca versi patokannya dari camsetup.go dan harus mengenal hash zip-nya, dan menyiapkan semua berkas yang dipasang.
func TestBuildKnowsCamera(t *testing.T) {
	b, err := testkit.ReadRepo("build.sh")
	if err != nil {
		t.Fatal(err)
	}
	sh := string(b)
	for _, want := range append([]string{ObsCamVersion + ") want=", CamDLLs[0].name, CamDLLs[1].name}, camExtras...) {
		if !strings.Contains(sh, want) {
			t.Errorf("build.sh tidak menyebut %q", want)
		}
	}
}
