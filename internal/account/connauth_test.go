package account

import (
	"encoding/hex"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

func goClient(t *testing.T, base, mode, secret string) string {
	t.Helper()
	return goClientAs(t, base, mode, secret, "")
}

// goClientAs = goClient yang menyebut ID PC-nya sendiri (caller).
func goClientAs(t *testing.T, base, mode, secret, caller string) string {
	t.Helper()
	return goClientFor(t, base, mode, secret, caller, 5*time.Second)
}

// goClientFor = goClientAs yang menunggu paling lama limit.
func goClientFor(t *testing.T, base, mode, secret, caller string, limit time.Duration) string {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(limit))
	pc := proto.NewPakeClient(testkit.HostIDForTest, mode, "", "GO-UJI", proto.PakeW(mode, testkit.HostIDForTest, secret), nil)
	conn.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: mode, Name: "GO-UJI", Pake: hex.EncodeToString(pc.PA), Caller: caller})
	var keys proto.PakeKeys
	for {
		var m proto.Msg
		if err := conn.ReadJSON(&m); err != nil {
			return "putus: " + err.Error()
		}
		switch m.T {
		case "pake":
			k, ok := pc.Finish(m.Pake, m.Conf)
			if !ok {
				return "wrong"
			}
			keys = k
			conn.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
		case "offer":
			if !proto.SdpMACOK(keys.Ke, "offer", m.SDP, m.Mac) {
				return "tampered"
			}
			sdp := "v=0\r\na=fingerprint:sha-256 01:02\r\n"
			conn.WriteJSON(proto.Msg{T: "answer", SDP: sdp, Mac: proto.SdpMAC(keys.Ke, "answer", sdp)})
		case "done":
			return "ok"
		case "reject", "error":
			return m.Reason
		case "bye": // koneksi host ke hub putus di tengah percobaan ini: tidak akan ada jawaban lagi
			return "bye: " + m.Reason
		}
	}
}
