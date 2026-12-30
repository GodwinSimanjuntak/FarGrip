package host

import (
	"net/url"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/config"
)

func TestReportHubNeedsHTTPS(t *testing.T) {
	for hub, ok := range map[string]bool{
		"https://hub.contoh.id": true, "http://127.0.0.1:8780": true, "http://100.100.1.2:8780": true,
		"http://hub.contoh.id": false, "http://203.0.113.5": false,
	} {
		h := &Host{Cfg: &config.Config{Hub: hub}}
		_, msg := h.reportHub()
		if (msg == "") != ok {
			t.Errorf("%s: %q", hub, msg)
		}
		u, _ := url.Parse(hub)
		if common.SecureHub(u) != ok {
			t.Errorf("secureHub(%s)", hub)
		}
	}
}
