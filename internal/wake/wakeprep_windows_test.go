package wake

import (
	"encoding/json"
	"net"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/network"
	"fargrip/internal/testkit"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// testWake = setelan kartu dan Fast Startup di kunci sementara milik pengguna ini, dengan satu kartu yang drivernya mengenal
// paket ajaib dan satu yang tidak.
func testWake(t *testing.T) WinWake {
	t.Helper()
	base := `Software\FarGrip-uji-` + common.RandHex(6)
	w := WinWake{registry.CURRENT_USER, base + `\Class`, base + `\Power`}
	keys := []string{w.FastKey, w.ClassKey + `\0000\Ndi\Params\` + MagicVal, w.ClassKey + `\0000\Ndi\Params`, w.ClassKey + `\0000\Ndi`,
		w.ClassKey + `\0000`, w.ClassKey + `\0001`, w.ClassKey, base}
	t.Cleanup(func() {
		for _, key := range keys {
			registry.DeleteKey(w.Root, key)
		}
	})
	set := func(key string, f func(k registry.Key) error) {
		k, _, err := registry.CreateKey(w.Root, key, registry.SET_VALUE)
		if err == nil {
			err = f(k)
			k.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	set(w.FastKey, func(k registry.Key) error { return k.SetDWordValue(FastVal, 1) })
	set(w.ClassKey+`\0000`, func(k registry.Key) error { return k.SetStringValue("NetCfgInstanceId", testkit.CardA) })
	set(keys[1], func(k registry.Key) error { return k.SetStringValue("default", "1") })
	set(w.ClassKey+`\0001`, func(k registry.Key) error { return k.SetStringValue("NetCfgInstanceId", testkit.CardB) })
	return w
}

// Setelan di registry: nilai yang tidak ada mengikuti bawaan driver, dan dikembalikan menjadi tidak ada lagi.
func TestWakeRegistry(t *testing.T) {
	w := testWake(t)
	is := func(step, state string, v WakeValue) {
		t.Helper()
		if got, err := w.Value(testkit.CardA, MagicVal); got != v || err != nil || w.State(testkit.CardA, MagicVal) != state {
			t.Fatalf("%s: %+v %v, keadaan %q", step, got, err, w.State(testkit.CardA, MagicVal))
		}
	}
	set := func(v WakeValue) {
		t.Helper()
		if err := w.SetValue(strings.ToLower(testkit.CardA), MagicVal, v); err != nil {
			t.Fatal(err)
		}
	}
	is("bawaan driver", "on", WakeValue{})
	set(WakeValue{true, "0"})
	is("dimatikan", "off", WakeValue{true, "0"})
	set(WakeValue{true, "1"})
	is("dinyalakan", "on", WakeValue{true, "1"})
	set(WakeValue{})
	set(WakeValue{})
	is("dikembalikan", "on", WakeValue{})
	if w.State(testkit.CardB, MagicVal) != "" {
		t.Error("driver yang tidak mengenal setelannya")
	}
	if _, err := w.Value("{99999999-2222-3333-4444-555555555555}", MagicVal); err == nil {
		t.Error("kartu yang tidak ada")
	}
	k, err := registry.OpenKey(w.Root, w.ClassKey+`\0000`, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	for n, want := range map[uint32]bool{0: false, 0x100: false, 0x18: true, 0x118: true} {
		if err := k.SetDWordValue(idleVal, n); err != nil || w.locked(testkit.CardA) != want {
			t.Errorf("PnPCapabilities %#x: %v %v", n, !want, err)
		}
	}
	if w.locked(testkit.CardB) {
		t.Error("tanpa PnPCapabilities")
	}
	if v, err := w.Fast(); v != (WakeValue{true, "1"}) || err != nil {
		t.Fatalf("Fast Startup: %+v %v", v, err)
	}
	if err := w.SetFast(WakeValue{true, "0"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := w.Fast(); v.V != "0" {
		t.Fatalf("Fast Startup dimatikan: %+v", v)
	}
	if w.SetFast(WakeValue{}) == nil {
		t.Error("nilai semula yang tidak ada")
	}
}

// Keadaan PC ini terbaca tanpa hak khusus, dan yang disebut hanya kartu fisik.
func TestWakeFactsWindows(t *testing.T) {
	f := WakeHKLM.Facts()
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
			t.Logf("%s %q %q: %q, fisik %v", r.ID, r.Name, r.Dev, network.CardInst(r.ID), physCard(network.CardInst(r.ID), r.Dev))
		}
	}
	adapters(func(a *windows.IpAdapterAddresses) {
		if a.IfType != 6 && a.IfType != 71 {
			return
		}
		r, ok := rows[windows.BytePtrToString(a.AdapterName)]
		if !ok || r.filter || r.Dev != windows.UTF16PtrToString(a.Description) || r.Mac != net.HardwareAddr(a.PhysicalAddress[:a.PhysicalAddressLength]).String() {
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
