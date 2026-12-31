package host

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"

	"fargrip/internal/desktop"
	"fargrip/internal/proto"
)

func TestNeedAsk(t *testing.T) {
	for _, c := range []struct {
		verify, mode string
		want         bool
	}{
		{"", "pw", false}, {"pw", "pw", false}, {"pw", "acct", false}, {"acct", "acct", false}, {"ask", "ask", true},
		{"ask", "pw", true}, {"pw+ask", "pw", true}, {"ask", "acct", false}, {"pw+ask", "acct", false}, {"pw", "ask", true},
	} {
		if got := needAsk(c.verify, c.mode); got != c.want {
			t.Errorf("%q, masuk dengan %q: %v", c.verify, c.mode, got)
		}
	}
}

// Yang lewat hub: potongan-potongan yang bersama-sama terbuka hanya dengan kunci sesi itu, dan tidak memuat satu nama pun.
func TestAppsReply(t *testing.T) {
	ke := bytes.Repeat([]byte{7}, 16)
	var list []desktop.App
	for i := range 60 {
		list = append(list, desktop.App{Name: fmt.Sprintf("Aplikasi %d", i), Target: desktop.AppsFolder + fmt.Sprint(i), Icon: bytes.Repeat([]byte{byte(i)}, 3000)})
	}
	open := func(ke []byte, msgs []proto.Msg) ([]byte, error) {
		all := ""
		for i, m := range msgs {
			if last := i == len(msgs)-1; m.SID != "s1" || m.Reason != AppsAction || (m.T == "done") != last || !last && m.T != "pending" || len(m.SDP) > appsPart {
				t.Errorf("potongan %d dari %d: %s %s, %d byte", i, len(msgs), m.T, m.Reason, len(m.SDP))
			}
			all += m.SDP
		}
		raw, err := base64.StdEncoding.DecodeString(all)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "Aplikasi") || strings.Contains(string(raw), "AppsFolder") {
			t.Error("daftarnya terbaca oleh hub")
		}
		g := proto.Sealer(ke, appsLabel)
		return g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	}
	msgs := appsReply("s1", ke, list)
	if len(msgs) < 3 {
		t.Fatalf("%d potongan untuk 60 ikon", len(msgs))
	}
	if got, err := open(ke, msgs); err != nil || !bytes.Equal(got, desktop.PackApps(list)) {
		t.Errorf("isinya berubah: %v", err)
	}
	if _, err := open(bytes.Repeat([]byte{8}, 16), msgs); err == nil {
		t.Error("terbuka dengan kunci lain")
	}
	msgs[0], msgs[1] = msgs[1], msgs[0]
	if _, err := open(ke, msgs); err == nil {
		t.Error("potongan yang ditukar tetap terbuka")
	}
	if one := appsReply("s1", ke, nil); len(one) != 1 || one[0].T != "done" {
		t.Errorf("daftar kosong: %v", one)
	}
	// contoh tetap untuk tes halaman (tests/pake.test.js), supaya kedua sisi membacanya sama
	if os.Getenv("BD_APPS_VECTOR") != "" {
		fmt.Println(appsReply("s1", ke, []desktop.App{{Name: "Brave", Target: desktop.AppsFolder + "Brave", Icon: []byte("ikon")}, {Name: "Access", Target: desktop.AppsFolder + "A"}})[0].SDP)
	}
}
