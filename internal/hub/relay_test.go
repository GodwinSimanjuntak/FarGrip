package hub

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// relayClient = pengontrol uji (PAKE mode pw) yang mengumpulkan semua pesan dari hub sampai selesai.
func relayClient(t *testing.T, base, secret string) []proto.Msg {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "GO-UJI", proto.PakeW("pw", testkit.HostIDForTest, secret), nil)
	conn.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: "pw", Name: "GO-UJI", Pake: hex.EncodeToString(pc.PA)})
	var keys proto.PakeKeys
	var got []proto.Msg
	for {
		var m proto.Msg
		if conn.ReadJSON(&m) != nil {
			return got
		}
		got = append(got, m)
		switch m.T {
		case "pake":
			k, ok := pc.Finish(m.Pake, m.Conf)
			if !ok { // password salah: pengontrol pamit tanpa konfirmasi
				conn.WriteJSON(proto.Msg{T: "bye"})
				return got
			}
			keys = k
			conn.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
		case "offer":
			sdp := "v=0\r\na=fingerprint:sha-256 01:02\r\n"
			conn.WriteJSON(proto.Msg{T: "answer", SDP: sdp, Mac: proto.SdpMAC(keys.Ke, "answer", sdp)})
		case "done", "reject", "error":
			return got
		}
	}
}

// Kunci relay hanya untuk host yang dimintai sambungan dan pengontrol yang sudah lolos verifikasi; tidak lewat
// /api/ice yang bisa diambil siapa saja.
func TestHubRelayCredsOnlyAfterVerify(t *testing.T) {
	hub := NewHub(ParseICE(""))
	hub.Relay = testRelay(t, false)
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	seen := make(chan proto.Msg, 4)
	fakeHost(t, base, access.AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"}, seen)

	for _, tc := range []struct {
		secret string
		ok     bool
	}{{"salah", false}, {"rahasia1", true}} {
		msgs := relayClient(t, base, tc.secret)
		var conn proto.Msg
		select {
		case conn = <-seen:
		case <-time.After(3 * time.Second):
			t.Fatal("host tidak menerima connect")
		}
		if len(conn.ICE) != 1 || !strings.HasSuffix(conn.ICE[0].Username, ":h-"+conn.SID) || len(conn.ICE[0].URLs) != 2 {
			t.Errorf("%s: host tidak mendapat kunci relay sesi ini: %+v", tc.secret, conn.ICE)
		}
		var offer *proto.Msg
		for i, m := range msgs {
			if m.T == "offer" {
				offer = &msgs[i]
			} else if len(m.ICE) > 0 {
				t.Errorf("%s: kunci relay ikut pesan %q", tc.secret, m.T)
			}
		}
		switch {
		case tc.ok && (offer == nil || len(offer.ICE) != 1 || !strings.HasSuffix(offer.ICE[0].Username, ":c-"+conn.SID)):
			t.Errorf("pengontrol yang lolos tidak mendapat kunci relay sesi ini: %+v", offer)
		case !tc.ok && offer != nil:
			t.Errorf("pengontrol yang gagal verifikasi mendapat offer: %+v", offer)
		}
	}

	resp, err := http.Get(srv.URL + "/api/ice")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list []proto.ICEServer
	json.NewDecoder(resp.Body).Decode(&list)
	for _, s := range list {
		if s.Username != "" || strings.Contains(strings.Join(s.URLs, " "), "turn:127.0.0.1") {
			t.Fatalf("/api/ice membagikan relay bawaan: %+v", list)
		}
	}
}
