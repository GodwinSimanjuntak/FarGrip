package power

import (
	"testing"
	"time"

	"fargrip/internal/proto"

	"github.com/gorilla/websocket"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/hub/hub_bye_test.go

// hubExpect membaca pesan sampai bertemu jenis want (pesan lain dilewati), maks. 3 detik.
func hubExpect(t *testing.T, c *websocket.Conn, want string) proto.Msg {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var m proto.Msg
		if err := c.ReadJSON(&m); err != nil {
			t.Fatalf("menunggu %q: %v", want, err)
		}
		if m.T == want {
			return m
		}
	}
}
