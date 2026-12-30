package wake

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/proto"
)

// Host SYSTEM (layanan) mendaftar dengan ID yang sama setiap aplikasi ditutup. Tanpa setelan ini ia mendaftar tanpa MAC,
// jadi PC yang dimatikan sesudah pengguna keluar dari Windows tidak bisa dinyalakan lagi dari jauh.
func TestSyncedWakeSettings(t *testing.T) {
	c := config.Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), WakeLAN: true, NoWolRelay: true}
	for i := range proto.WakeKeyMax { // kunci bangunnya juga, sebanyak apa pun
		c.WakeKeys = proto.AddKeys(c.WakeKeys, fmt.Sprintf("%064x", i))
	}
	b, _ := json.Marshal(config.SyncedFrom(&c))
	if err := config.SyncedFrom(&c).Valid(); err != nil || len(b) > 16<<10 {
		t.Fatalf("host.json dengan gantungan penuh: %v, %d byte", err, len(b))
	}
	var host config.Config // host.json dibaca host SYSTEM sebagai Config (WaitHostJSON)
	if err := json.Unmarshal(b, &host); err != nil || !host.WakeLAN || !host.NoWolRelay || host.WakeKeys != c.WakeKeys {
		t.Fatalf("setelan Wake-on-LAN tidak sampai ke host SYSTEM: %s", b)
	}
}

// Jaringan rumah PC sungguhan: nilainya tergantung mesin, jadi hanya bentuk dan ketetapannya yang diperiksa.
func TestHomeNow(t *testing.T) {
	for _, n := range homeNets() {
		t.Logf("kabel %v, virtual %v, metrik %d, /%d, bisa dipakai %v", n.Wired, n.virtual, n.metric, n.Bits, n.usable())
	}
	home := HomeNow()
	if home == "" {
		t.Skip("mesin ini tidak punya gateway IPv4 yang menjawab ARP")
	}
	if HomeNow() != home || !NetTagRe.MatchString(wolRing[0].Tag(home)) {
		t.Fatal("jaringan yang sama tidak menghasilkan nilai yang sama, atau tandanya bukan bentuknya")
	}
}
