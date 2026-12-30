package host

import (
	"path/filepath"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/desktop"
	"fargrip/internal/wake"
)

// newWakePrep menyiapkan /api/local/wakeprep, dan menilai uji Shut down yang baru saja selesai.
func (h *Host) newWakePrep() *wake.WakePrep {
	t := wake.NewWakeTester(wake.WakeHKLM, filepath.Join(config.AppDataDir(), "wake.json"), func() (wake.WakeApp, string, []string) {
		h.Mu.Lock()
		id := h.Cfg.ID
		h.Mu.Unlock()
		return wake.WakeApp{Hub: h.acctHub, Conf: h.wolConf(wake.HomeNow()), Send: desktop.SendMagic, Reg: h.HubWS.Load() != nil}, id, h.wakeMacs()
	})
	t.Again = h.hubReconnect
	wake.WakeTest.Store(t)
	go func() {
		defer common.Guard("uji bangun")
		t.Resume()
	}()
	return &wake.WakePrep{Sys: wake.WakeHKLM, Test: t}
}
