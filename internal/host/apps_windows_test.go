package host

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/desktop"
	"fargrip/internal/proto"
)

// Aplikasi yang jalan sebagai pengguna menjawab yang sudah membuktikan password atau kunci akunnya. PC yang ingin ditanya dulu tidak
// membagikan daftarnya diam-diam.
func TestAppsRequest(t *testing.T) {
	ws, next := wsPair(t)
	h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Asking: map[string]bool{}}
	key := bytes.Repeat([]byte{7}, 16)
	for _, c := range []struct {
		what, verify, mode string
		ke                 []byte
		want               string
	}{
		{"password", "pw", "pw", key, "done apps"},
		{"akun, PC yang minta izin", "pw+ask", "acct", key, "done apps"},
		{"password, PC yang minta izin", "pw+ask", "pw", key, "reject need-approval"},
		{"password, PC yang cukup disetujui", "ask", "pw", key, "reject need-approval"},
		{"tanpa bukti", "ask", "ask", nil, "reject bad-action"},
	} {
		h.Cfg.Verify = c.verify
		h.afterAuth(ws, proto.Msg{SID: "uji1234567", Action: AppsAction, Mode: c.mode}, c.ke)
		m, all := next(), ""
		for ; m.T == "pending"; m = next() {
			all += m.SDP
		}
		all += m.SDP
		if got := m.T + " " + m.Reason; got != c.want {
			t.Errorf("%s: %s, harusnya %s", c.what, got, c.want)
			continue
		}
		if m.T != "done" {
			if all != "" {
				t.Errorf("%s: ditolak, tapi %d byte terkirim", c.what, len(all))
			}
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(all)
		if err != nil {
			t.Fatal(err)
		}
		g := proto.Sealer(key, appsLabel)
		b, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		var head struct{ Apps []struct{ N, T string } }
		if err := json.Unmarshal(b[4:4+binary.LittleEndian.Uint32(b)], &head); err != nil {
			t.Fatal(err)
		}
		for _, a := range head.Apps {
			if a.N == "" || !strings.HasPrefix(a.T, desktop.AppsFolder) {
				t.Errorf("%s: %q %q", c.what, a.N, a.T)
			}
		}
		t.Logf("%s: %d aplikasi, %d byte", c.what, len(head.Apps), len(all)) // di sesi layanan menu Start-nya kosong
	}
}
