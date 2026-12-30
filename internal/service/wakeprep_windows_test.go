package service

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
)

// regWake = WinWake di atas registry sementara: hanya powercfg dan memulai ulang kartunya yang tiruan.
type regWake struct {
	wake.WinWake
	armed bool
}

func (w *regWake) Facts() wake.WakeFacts {
	f := wake.WakeFacts{Fast: "off", Cards: []wake.WakeCard{{ID: testkit.CardA, Name: "Ethernet", Dev: "Kartu Uji", Wired: true, Wake: "off", Magic: w.State(testkit.CardA, wake.MagicVal)}}}
	if w.armed {
		f.Cards[0].Wake = "on"
	}
	if v, _ := w.Fast(); v.V == "1" {
		f.Fast = "on"
	}
	return f
}

func (w *regWake) SetWake(_ wake.WakeCard, on bool) error { w.armed = on; return nil }

func (w *regWake) Restart(string) (bool, error) { return false, nil }

// "setup wake" dengan folder layanan sungguhan: kartu yang tidak dikenal ditolak tanpa mengubah apa pun, dan yang dicatat
// dikembalikan persis. Aplikasi hanya membaca laporan permintaannya sendiri.
func TestSetupWake(t *testing.T) {
	pd := fakeProgramData(t)
	if err := openSvcLog("setup.log"); err != nil {
		t.Fatal(err)
	}
	w := &regWake{WinWake: testWake(t)}
	run := func(args ...string) (d wake.WakeDone) {
		t.Helper()
		wake.SetupWake(append([]string{"-token", "penanda"}, args...), w)
		if err := json.Unmarshal([]byte(w.StepResult("penanda")), &d); err != nil {
			t.Fatalf("laporannya: %v", err)
		}
		return d
	}
	if d := run("-card", "{99999999-2222-3333-4444-555555555555}", "-nofast"); d.Error == "" || len(d.Changed) != 0 || testkit.Exists(filepath.Join(pd, "FarGrip", wake.WakeOldFile)) {
		t.Fatalf("kartu yang tidak dikenal: %+v", d)
	}
	if w.StepResult("lain") != "" {
		t.Fatal("laporan permintaan lain terbaca")
	}
	if err := w.SetValue(testkit.CardA, wake.MagicVal, wake.WakeValue{Set: true, V: "0"}); err != nil {
		t.Fatal(err)
	}
	if d := run("-card", testkit.CardA, "-nofast"); d.Error != "" || len(d.Changed) != 3 {
		t.Fatalf("diatur: %+v", d)
	}
	if o := w.Old(); !o.Any() || o.At == 0 || o.Cards[testkit.CardA].Magic == nil || o.Cards[testkit.CardA].Magic.V != "0" || o.Fast.V != "1" {
		t.Fatalf("nilai semula yang dibaca aplikasi: %+v", o)
	}
	if d := run("-undo"); d.Error != "" || len(d.Changed) != 3 || w.armed || w.Old().Any() {
		t.Fatalf("dikembalikan: %+v", d)
	}
	if v, _ := w.Value(testkit.CardA, wake.MagicVal); v != (wake.WakeValue{Set: true, V: "0"}) {
		t.Fatalf("paket ajaib: %+v", v)
	}
	if v, _ := w.Fast(); v.V != "1" {
		t.Fatalf("Fast Startup: %+v", v)
	}
	// penghapusan FarGrip: dikembalikan, dan catatannya hilang
	run("-card", testkit.CardA)
	if err := wake.RestoreWake(w); err != nil || testkit.Exists(filepath.Join(pd, "FarGrip", wake.WakeOldFile)) {
		t.Fatalf("dihapus: %v", err)
	}
	if v, _ := w.Value(testkit.CardA, wake.MagicVal); v != (wake.WakeValue{Set: true, V: "0"}) || w.armed {
		t.Fatalf("sesudah dihapus: %+v", v)
	}
}

// Catatan nilai semula diganti utuh: berkas sementaranya tidak tertinggal, isinya tidak tercampur, dan izinnya tetap izin layanan.
func TestReplaceSvcFile(t *testing.T) {
	pd := fakeProgramData(t)
	if err := openSvcLog("setup.log"); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"isi yang panjang sekali", "pendek"} {
		if err := config.SvcData.Replace(wake.WakeOldFile, body); err != nil {
			t.Fatal(err)
		}
		if b, err := config.SvcData.Read(wake.WakeOldFile, 100); string(b) != body || err != nil {
			t.Fatalf("%q %v", b, err)
		}
	}
	if testkit.Exists(filepath.Join(pd, "FarGrip", wake.WakeOldFile+".baru")) {
		t.Error("berkas sementaranya tertinggal")
	}
}
