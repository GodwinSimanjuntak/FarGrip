package app

import (
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/host"
	"fargrip/internal/privacy"
)

// cfgHost = Host yang membuka config.json seperti StartHost. mode = "app" atau "host" (tanpa jendela).
func cfgHost(t *testing.T, mode string) *host.Host {
	t.Helper()
	c := config.LoadConfig()
	if c == nil {
		t.Fatal("config.json tidak terbaca")
	}
	h := revokeWinHost(t, c, mode)
	h.Disk, h.Priv = config.OpenedConfig(c), privacy.NewPrivOwners(privacy.WinScreen{})
	h.RotatePw.Store(c.RotatePw)
	return h
}
