package wake

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Kunci bangun hilang di simpanan yang sama dengan kunci akunnya, dan tetap ada selama kunci akunnya sama.
func TestWakeKeysFollowAccountKey(t *testing.T) {
	for name, x := range map[string]struct {
		s    proto.AcctSess
		keep bool
	}{
		"token diganti, kunci akun sama": {proto.AcctSess{Email: "a@contoh.id", Token: "tok-baru", Key: testkit.SimKey}, true},
		"password akun baru":             {proto.AcctSess{Email: "a@contoh.id", Token: "tok-baru", Key: "kunci-baru"}, false},
		"keluar dari akun":               {proto.AcctSess{}, false},
	} {
		c := config.Config{AcctEmail: "a@contoh.id", AcctToken: "tok", AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}
		c.SetAcct(x.s)
		if (c.WakeKeys == testkit.WolKey) != x.keep || (!x.keep && c.WakeKeys != "") || (proto.AcctSess{Email: c.AcctEmail, Token: c.AcctToken, Key: c.AcctKey}) != x.s {
			t.Errorf("%s: %+v", name, c)
		}
	}
	// yang sudah ada tidak pernah digeser atau dibuang, dan jumlahnya terbatas
	many := testkit.WolKey
	for i := range 100 {
		many = proto.AddKeys(many, fmt.Sprintf("%064x", i))
	}
	if f := strings.Fields(many); len(f) != proto.WakeKeyMax || f[0] != testkit.WolKey || f[1] != fmt.Sprintf("%064x", 0) || proto.AddKeys(many, testkit.WolKey) != many {
		t.Errorf("gantungan penuh: %d kunci", len(f))
	}
	if got := proto.AddKeys(testkit.WolKey, "bukan-kunci "+strings.ToUpper(testkit.WolKey)+" abcd"); got != testkit.WolKey {
		t.Errorf("yang bukan kunci ikut tersimpan: %q", got)
	}
}

// Jeda antarpertanyaan: 30 detik lalu berlipat sampai 10 menit; yang tidak bisa membuktikan kunci akun tidak ditanya lagi, dan
// sesudah 3 jawaban seperti itu dalam sejam tidak ada yang ditanya.
func TestWakeAskPace(t *testing.T) {
	var asked []string
	proof := false // yang ditanya menjawab dengan bukti yang salah; kalau tidak, ia putus dari hub
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/client" {
			var list []map[string]any
			for i := range 6 {
				list = append(list, map[string]any{"id": fmt.Sprint(300000000 + i), "online": i != 5, "kids": []string{wolAlien[0].Kid}})
			}
			common.WriteJSON(w, map[string]any{"devices": list})
			return
		}
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var m proto.Msg
		c.ReadJSON(&m)
		asked = append(asked, m.ID)
		if proof {
			ph := proto.PakeRespond(m.ID, "acct", m.Action, m.Name, proto.PakeW("acct", m.ID, "kunci lain"), m.Pake, nil)
			c.WriteJSON(proto.Msg{T: "pake", Pake: ph.PB, Conf: ph.CB})
		} else {
			c.WriteJSON(proto.Msg{T: "bye", Reason: "host-offline"})
		}
	}))
	defer srv.Close()
	run := func(unfit bool, until time.Duration) (at []time.Duration) {
		asked, proof = nil, unfit
		k := &WakeKeeper{Id: "300000004", Name: "X", Dial: websocket.DefaultDialer, Hub: func() (string, string) { return srv.URL, "" }, Unit: time.Second,
			State: func() (proto.AcctSess, string) {
				return proto.AcctSess{Email: "", Token: "tok", Key: testkit.SimKey}, testkit.WolKey
			},
			Add: func(string, string) { t.Error("kunci diterima") }}
		t0 := time.Now()
		for d := time.Duration(0); d <= until; d += 10 * time.Second {
			n := len(asked)
			k.Step(t0.Add(d))
			if len(asked) > n {
				at = append(at, d)
			}
		}
		return at
	}
	s := func(n ...int) (out []time.Duration) {
		for _, x := range n {
			out = append(out, time.Duration(x)*time.Second)
		}
		return out
	}
	if at := run(false, 45*time.Minute); !slices.Equal(at, s(0, 30, 90, 210, 450, 930, 1530, 2130)) {
		t.Errorf("PC yang putus ditanya pada %v", at)
	}
	if at := run(true, 2*time.Hour); !slices.Equal(at, s(0, 30, 90, 3600)) {
		t.Errorf("PC tanpa bukti ditanya pada %v", at)
	}
	slices.Sort(asked)
	if len(slices.Compact(slices.Clone(asked))) != len(asked) || slices.Contains(asked, "300000004") || slices.Contains(asked, "300000005") {
		t.Errorf("yang ditanya: %v", asked)
	}
}

// Bentuk yang dipakai bersama penjaga di Fase 2 (P2-WOL1): berubah berarti PC dan penjaga lama tidak lagi saling mengenal.
func TestWakeKeyVector(t *testing.T) {
	k, ok := proto.ParseWakeKey(strings.Repeat("ab", 32))
	if !ok {
		t.Fatal("kunci uji ditolak")
	}
	const kid = "88eac673d5540a4a"
	tag := k.Tag("02:00:00:00:01:01 192.0.2.0/24")
	for name, x := range map[string][2]string{
		"kid":          {k.Kid, kid},
		"kunci publik": {hex.EncodeToString(k.Pub), "a8b1526b6c306aeaf7a6258c83fd7c30a2f2b029406af06a1b72983a51a37f68"},
		"tanda":        {tag, kid + ".fccf5106a4115bfe711792797bc065c6"},
		"tanpa tanda":  {k.Tag(""), kid + "."},
		"yang ditandatangani": {string(proto.WolText("444555666", tag, []string{"02:00:00:00:00:01"}, "0")),
			`["bebasdesk-bangun-v2","444555666","` + kid + `.fccf5106a4115bfe711792797bc065c6",["02:00:00:00:00:01"],"0"]`},
		"tanda tangan": {k.Sign("444555666", tag, []string{"02:00:00:00:00:01"}, time.Time{}),
			kid + ".0.73753c3f96cb01e02206927874fa8e31f027e5c3358962d22915ded7ef9861a9b66fce945df060416b5b2b571554fa5528aa78c8269c2caaf42dc5a208c6ed0f"},
	} {
		if x[0] != x[1] {
			t.Errorf("%s: %s", name, x[0])
		}
	}
}
