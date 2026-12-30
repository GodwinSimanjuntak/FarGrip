package hub

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// Lewat hub: ID pemanggil diteruskan ke host (isian yang bukan ID dibuang), dan host menolak kendali balik.
func TestReverseThroughHub(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	seen := make(chan proto.Msg, 8)
	fakeHost(t, base, access.AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"}, seen)
	access.Outgoing.Set(t, "555666777")
	t.Cleanup(func() { access.Outgoing.Set(t, "") })

	caller := func() string {
		select {
		case m := <-seen:
			return m.Caller
		case <-time.After(5 * time.Second):
			return "(host tidak menerima connect)"
		}
	}
	if r := goClientAs(t, base, "pw", "rahasia1", "555 666 777"); r != "reverse" {
		t.Fatalf("kendali balik lewat hub: %q", r)
	}
	if c := caller(); c != "555666777" {
		t.Fatalf("hub meneruskan caller %q", c)
	}
	if r := goClientAs(t, base, "pw", "rahasia1", "555666777<script>"); r != "ok" {
		t.Fatalf("caller asal: %q", r)
	}
	if c := caller(); c != "" {
		t.Fatalf("hub meneruskan isian yang bukan ID: %q", c)
	}
	if r := goClientAs(t, base, "pw", "rahasia1", "111222333"); r != "ok" {
		t.Fatalf("PC lain lewat hub: %q", r)
	}
	if c := caller(); c != "111222333" {
		t.Fatalf("hub meneruskan caller %q", c)
	}
}
