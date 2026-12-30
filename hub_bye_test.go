package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// No. 14: hub membedakan pengontrol yang pamit ("") dari yang koneksinya ke hub putus ("client-lost"), supaya host
// tidak mengakhiri sesi yang jalur langsungnya masih hidup hanya karena gangguan ke hub.

func hubDial(t *testing.T, u string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(u, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// hubExpect membaca pesan sampai bertemu jenis want (pesan lain dilewati), maks. 3 detik.
func hubExpect(t *testing.T, c *websocket.Conn, want string) Msg {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var m Msg
		if err := c.ReadJSON(&m); err != nil {
			t.Fatalf("menunggu %q: %v", want, err)
		}
		if m.T == want {
			return m
		}
	}
}

func TestHubByeReasons(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")

	host := hubDial(t, base+"/ws/host")
	host.WriteJSON(Msg{T: "register", ID: testHostID, Key: strings.Repeat("k", 32), Name: "HOST-UJI"})
	hubExpect(t, host, "registered")
	connect := Msg{T: "connect", ID: testHostID, V: 2, Mode: "ask", Name: "UJI"}

	// pengontrol pamit
	c1 := hubDial(t, base+"/ws/client")
	c1.WriteJSON(connect)
	m1 := hubExpect(t, host, "connect")
	c1.WriteJSON(Msg{T: "bye"})
	if b := hubExpect(t, host, "bye"); b.SID != m1.SID || b.Reason != "" {
		t.Fatalf("pamit: %+v", b)
	}

	// koneksi pengontrol ke hub putus begitu saja
	c2 := hubDial(t, base+"/ws/client")
	c2.WriteJSON(connect)
	m2 := hubExpect(t, host, "connect")
	c2.Close()
	if b := hubExpect(t, host, "bye"); b.SID != m2.SID || b.Reason != "client-lost" {
		t.Fatalf("putus: %+v", b)
	}

	// pengontrol yang sudah pamit lalu putus: host tidak diberi kabar kedua
	c3 := hubDial(t, base+"/ws/client")
	c3.WriteJSON(connect)
	m3 := hubExpect(t, host, "connect")
	c3.WriteJSON(Msg{T: "bye"})
	hubExpect(t, host, "bye")
	c3.Close()
	c4 := hubDial(t, base+"/ws/client")
	c4.WriteJSON(connect)
	if m := hubExpect(t, host, "connect"); m.SID == m3.SID {
		t.Fatal("SID dipakai ulang")
	}
	host.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var extra Msg
	if err := host.ReadJSON(&extra); err == nil {
		t.Fatalf("pesan tak terduga ke host: %+v", extra)
	}

	// PC itu lepas dari hub: pengontrol yang sesinya masih tercatat diberi tahu "host-offline"
	// (app.js meneruskan sesi yang sudah tersambung; lihat tests/ui/smoke.js)
	host.Close()
	if b := hubExpect(t, c4, "bye"); b.Reason != "host-offline" {
		t.Fatalf("host lepas: %+v", b)
	}
}
