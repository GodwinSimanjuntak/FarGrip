package main

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// testWake = setelan kartu dan Fast Startup di kunci sementara milik pengguna ini, dengan satu kartu yang drivernya mengenal
// paket ajaib dan satu yang tidak.
func testWake(t *testing.T) winWake {
	t.Helper()
	base := `Software\FarGrip-uji-` + randHex(6)
	w := winWake{registry.CURRENT_USER, base + `\Class`, base + `\Power`}
	keys := []string{w.fastKey, w.classKey + `\0000\Ndi\Params\` + magicVal, w.classKey + `\0000\Ndi\Params`, w.classKey + `\0000\Ndi`,
		w.classKey + `\0000`, w.classKey + `\0001`, w.classKey, base}
	t.Cleanup(func() {
		for _, key := range keys {
			registry.DeleteKey(w.root, key)
		}
	})
	set := func(key string, f func(k registry.Key) error) {
		k, _, err := registry.CreateKey(w.root, key, registry.SET_VALUE)
		if err == nil {
			err = f(k)
			k.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	set(w.fastKey, func(k registry.Key) error { return k.SetDWordValue(fastVal, 1) })
	set(w.classKey+`\0000`, func(k registry.Key) error { return k.SetStringValue("NetCfgInstanceId", cardA) })
	set(keys[1], func(k registry.Key) error { return k.SetStringValue("default", "1") })
	set(w.classKey+`\0001`, func(k registry.Key) error { return k.SetStringValue("NetCfgInstanceId", cardB) })
	return w
}

// Setelan di registry: nilai yang tidak ada mengikuti bawaan driver, dan dikembalikan menjadi tidak ada lagi.
func TestWakeRegistry(t *testing.T) {
	w := testWake(t)
	is := func(step, state string, v wakeValue) {
		t.Helper()
		if got, err := w.value(cardA, magicVal); got != v || err != nil || w.state(cardA, magicVal) != state {
			t.Fatalf("%s: %+v %v, keadaan %q", step, got, err, w.state(cardA, magicVal))
		}
	}
	set := func(v wakeValue) {
		t.Helper()
		if err := w.setValue(strings.ToLower(cardA), magicVal, v); err != nil {
			t.Fatal(err)
		}
	}
	is("bawaan driver", "on", wakeValue{})
	set(wakeValue{true, "0"})
	is("dimatikan", "off", wakeValue{true, "0"})
	set(wakeValue{true, "1"})
	is("dinyalakan", "on", wakeValue{true, "1"})
	set(wakeValue{})
	set(wakeValue{})
	is("dikembalikan", "on", wakeValue{})
	if w.state(cardB, magicVal) != "" {
		t.Error("driver yang tidak mengenal setelannya")
	}
	if _, err := w.value("{99999999-2222-3333-4444-555555555555}", magicVal); err == nil {
		t.Error("kartu yang tidak ada")
	}
	k, err := registry.OpenKey(w.root, w.classKey+`\0000`, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	for n, want := range map[uint32]bool{0: false, 0x100: false, 0x18: true, 0x118: true} {
		if err := k.SetDWordValue(idleVal, n); err != nil || w.locked(cardA) != want {
			t.Errorf("PnPCapabilities %#x: %v %v", n, !want, err)
		}
	}
	if w.locked(cardB) {
		t.Error("tanpa PnPCapabilities")
	}
	if v, err := w.fast(); v != (wakeValue{true, "1"}) || err != nil {
		t.Fatalf("Fast Startup: %+v %v", v, err)
	}
	if err := w.setFast(wakeValue{true, "0"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := w.fast(); v.V != "0" {
		t.Fatalf("Fast Startup dimatikan: %+v", v)
	}
	if w.setFast(wakeValue{}) == nil {
		t.Error("nilai semula yang tidak ada")
	}
}

// Keadaan PC ini terbaca tanpa hak khusus, dan yang disebut hanya kartu fisik.
func TestWakeFactsWindows(t *testing.T) {
	f := wakeHKLM.facts()
	f.advise(false)
	b, _ := json.Marshal(f)
	t.Logf("%s", b)
	if f.Fast != "on" && f.Fast != "off" && f.Fast != "no" {
		t.Errorf("Fast Startup: %q", f.Fast)
	}
	for _, c := range f.Cards {
		if !wakeCardRe.MatchString(c.ID) || c.Name == "" || c.Dev == "" || softCard(c.Dev) {
			t.Errorf("kartu: %+v", c)
		}
	}
	// tiap adapter yang memegang IP ada juga di daftar ini, dengan ID, nama, dan alamat yang sama
	rows := map[string]cardRow{}
	for _, r := range cardRows() {
		rows[r.ID] = r
		if !r.filter && (r.ifType == 6 || r.ifType == 71) {
			t.Logf("%s %q %q: %q, fisik %v", r.ID, r.Name, r.Dev, cardInst(r.ID), physCard(cardInst(r.ID), r.Dev))
		}
	}
	adapters(func(a *windows.IpAdapterAddresses) {
		if a.IfType != 6 && a.IfType != 71 {
			return
		}
		r, ok := rows[windows.BytePtrToString(a.AdapterName)]
		if !ok || r.filter || r.Dev != windows.UTF16PtrToString(a.Description) || r.mac != net.HardwareAddr(a.PhysicalAddress[:a.PhysicalAddressLength]).String() {
			t.Errorf("%s: %+v", windows.BytePtrToString(a.AdapterName), r)
		}
	})
	if out, err := sysTool("powercfg", "/devicequery", "wake_armed"); err != nil {
		t.Errorf("powercfg: %v %s", err, out)
	}
	if out, err := sysTool("wevtutil", "qe", "System", "/q:"+wakeLogQuery(0), "/f:xml", "/c:3"); err != nil {
		t.Errorf("log Windows: %v %s", err, out)
	} else {
		t.Logf("%+v", parseWakeLog([]byte(out)))
	}
}

// regWake = winWake di atas registry sementara: hanya powercfg dan memulai ulang kartunya yang tiruan.
type regWake struct {
	winWake
	armed bool
}

func (w *regWake) facts() wakeFacts {
	f := wakeFacts{Fast: "off", Cards: []wakeCard{{ID: cardA, Name: "Ethernet", Dev: "Kartu Uji", Wired: true, Wake: "off", Magic: w.state(cardA, magicVal)}}}
	if w.armed {
		f.Cards[0].Wake = "on"
	}
	if v, _ := w.fast(); v.V == "1" {
		f.Fast = "on"
	}
	return f
}
func (w *regWake) setWake(_ wakeCard, on bool) error { w.armed = on; return nil }
func (w *regWake) restart(string) (bool, error)      { return false, nil }

// "setup wake" dengan folder layanan sungguhan: kartu yang tidak dikenal ditolak tanpa mengubah apa pun, dan yang dicatat
// dikembalikan persis. Aplikasi hanya membaca laporan permintaannya sendiri.
func TestSetupWake(t *testing.T) {
	pd := fakeProgramData(t)
	if err := openSvcLog("setup.log"); err != nil {
		t.Fatal(err)
	}
	w := &regWake{winWake: testWake(t)}
	run := func(args ...string) (d wakeDone) {
		t.Helper()
		setupWake(append([]string{"-token", "penanda"}, args...), w)
		if err := json.Unmarshal([]byte(w.stepResult("penanda")), &d); err != nil {
			t.Fatalf("laporannya: %v", err)
		}
		return d
	}
	if d := run("-card", "{99999999-2222-3333-4444-555555555555}", "-nofast"); d.Error == "" || len(d.Changed) != 0 || exists(filepath.Join(pd, "FarGrip", wakeOldFile)) {
		t.Fatalf("kartu yang tidak dikenal: %+v", d)
	}
	if w.stepResult("lain") != "" {
		t.Fatal("laporan permintaan lain terbaca")
	}
	if err := w.setValue(cardA, magicVal, wakeValue{true, "0"}); err != nil {
		t.Fatal(err)
	}
	if d := run("-card", cardA, "-nofast"); d.Error != "" || len(d.Changed) != 3 {
		t.Fatalf("diatur: %+v", d)
	}
	if o := w.old(); !o.any() || o.At == 0 || o.Cards[cardA].Magic == nil || o.Cards[cardA].Magic.V != "0" || o.Fast.V != "1" {
		t.Fatalf("nilai semula yang dibaca aplikasi: %+v", o)
	}
	if d := run("-undo"); d.Error != "" || len(d.Changed) != 3 || w.armed || w.old().any() {
		t.Fatalf("dikembalikan: %+v", d)
	}
	if v, _ := w.value(cardA, magicVal); v != (wakeValue{true, "0"}) {
		t.Fatalf("paket ajaib: %+v", v)
	}
	if v, _ := w.fast(); v.V != "1" {
		t.Fatalf("Fast Startup: %+v", v)
	}
	// penghapusan FarGrip: dikembalikan, dan catatannya hilang
	run("-card", cardA)
	if err := restoreWake(w); err != nil || exists(filepath.Join(pd, "FarGrip", wakeOldFile)) {
		t.Fatalf("dihapus: %v", err)
	}
	if v, _ := w.value(cardA, magicVal); v != (wakeValue{true, "0"}) || w.armed {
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
		if err := svcData.replace(wakeOldFile, body); err != nil {
			t.Fatal(err)
		}
		if b, err := svcData.read(wakeOldFile, 100); string(b) != body || err != nil {
			t.Fatalf("%q %v", b, err)
		}
	}
	if exists(filepath.Join(pd, "FarGrip", wakeOldFile+".baru")) {
		t.Error("berkas sementaranya tertinggal")
	}
}
