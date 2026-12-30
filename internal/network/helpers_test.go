package network

import (
	"net"
	"testing"

	"fargrip/internal/relay"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/relay/relay_test.go

// testRelay = relay bawaan di 127.0.0.1. loopback = izinkan tujuan loopback (dua peer uji di mesin ini);
// tanpa itu aturan tujuan sama dengan di VPS.
func testRelay(t *testing.T, loopback bool) *relay.RelayServer {
	return testRelayAt(t, "127.0.0.1", loopback)
}

// testRelayAt: ip = alamat relay yang diumumkan ke client.
func testRelayAt(t *testing.T, ip string, loopback bool) *relay.RelayServer {
	t.Helper()
	c := relay.RelayConfig{Listen: "127.0.0.1:0", IP: ip, Ports: "51000-51999"}
	if loopback {
		c.AllowPeer = func(ip net.IP) bool { return ip.IsLoopback() || relay.RelayPeerOK(ip) }
	}
	r, err := relay.StartRelay(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
