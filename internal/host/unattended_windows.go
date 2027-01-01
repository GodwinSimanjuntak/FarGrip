package host

import (
	"encoding/json"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/service"
)

// syncConfig = config yang dikirim ke layanan, sesudah yang disimpan program lain di config.json (aplikasi, atau "FarGrip.exe host")
// dipakai di sini juga: password, alamat hub, akun, dan pengaturan. Host tanpa jendela mengirim isi berkasnya, dan galat selama berkas
// itu tidak terbaca (mis. sedang ditulis); aplikasi juga mengirim perubahannya yang belum tersimpan.
func (h *Host) syncConfig() (config.Config, error) {
	for { // dibaca tanpa memegang h.mu
		h.Mu.Lock()
		base := h.Disk.Base
		h.Mu.Unlock()
		file, err := config.ReadUsable(config.ConfigPath(), time.Now())
		h.Mu.Lock()
		if h.Disk.Base == base { // selain itu ada yang disimpan sesudah berkasnya dibaca
			defer h.Mu.Unlock()
			if was := *h.Cfg; err == nil && h.Disk.Adopt(h.Cfg, file) {
				h.tookCfg(was)
			}
			if h.Headless {
				return file, err
			}
			return h.Disk.View(*h.Cfg, file, err), nil
		}
		h.Mu.Unlock()
	}
}

// syncLoop menjaga host.json tetap sama dengan config aplikasi, dan meneruskan penyimpanan config.json yang belum berhasil.
func (h *Host) syncLoop() {
	var memo agent.SyncMemo
	for {
		h.flushCfg()
		h.syncOnce(&memo)
		select {
		case <-h.saveSoon:
		case <-time.After(20 * time.Second):
		}
	}
}

// syncOnce mengirim identitas ke layanan, kecuali layanan yang sekarang jalan sudah menjawabnya (SyncKey, SyncMemo).
func (h *Host) syncOnce(memo *agent.SyncMemo) {
	c, err := h.syncConfig()
	if err != nil {
		return // config.json tidak terbaca (mis. sedang ditulis aplikasi): jangan kirim apa pun, coba lagi di putaran berikutnya
	}
	c.English = common.UiLang() == "en"
	b, _ := json.Marshal(config.SyncedFrom(&c))
	cur := config.SyncKey(b, config.SvcPID())
	if !memo.Due(cur, time.Now()) {
		return
	}
	sent, err := service.SyncToService(&c)
	if err != nil {
		common.LogRare("sinkron ke layanan: %v", err)
	}
	memo.Done(cur, sent, err != nil && config.RefusalIn(err.Error()) != nil, time.Now())
}
