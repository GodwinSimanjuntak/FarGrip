package app

import (
	"testing"

	"fargrip/internal/access"
	"fargrip/internal/config"
	"fargrip/internal/host"
	"fargrip/internal/proto"

	"github.com/pion/webrtc/v4"
)

// revokeWinHost = Host seperti yang dibuat StartHost, sebatas yang dipakai sambungan ke hub, akun, dan sesinya. mode = nama
// yang diberikan ke HostFlags: "app" (aplikasi) atau "host" (tanpa jendela, juga host SYSTEM).
func revokeWinHost(t *testing.T, cfg *config.Config, mode string) *host.Host {
	t.Helper()
	api, err := host.NewAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	h := &host.Host{Cfg: cfg, Api: api, Sessions: map[string]*host.Session{}, Asking: map[string]bool{}, AcctNow: make(chan struct{}, 1),
		Headless: host.HostFlags(mode, nil).Headless}
	h.Gate = access.NewAuthGate(func() access.AuthConf {
		h.Mu.Lock()
		defer h.Mu.Unlock()
		return access.AuthConf{ID: h.Cfg.ID, Password: h.Cfg.Password, AcctKey: h.Cfg.AcctKey}
	}, func(ws access.Sender, m proto.Msg, ke []byte) { ws.Send(proto.Msg{T: "done", SID: m.SID}) })
	return h
}
