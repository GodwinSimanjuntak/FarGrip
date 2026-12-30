package host

import (
	"os"
	"time"

	"fargrip/internal/desktop"
	"fargrip/internal/proto"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

// WolConf = keadaan penjaga PC ini; home = jaringannya.
func (h *Host) wolConf(home string) wake.WolConf {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return wake.WolConf{Token: h.Cfg.AcctToken, Home: home, Ring: wake.OpenRing(h.Cfg.WakeKeys), Off: h.Cfg.NoWolRelay || h.Cfg.AcctKey == ""}
}

// wakeKeysOf = kunci bangun PC ini, untuk tautan penjaga (AcctLocal.wake). Kosong bila tokennya sudah bukan tok: kunci itu
// milik akun lain.
func (h *Host) wakeKeysOf(tok string) string {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.Cfg.AcctToken != tok {
		return ""
	}
	return h.Cfg.WakeKeys
}

// newWakeKeeper melengkapi kunci bangun PC ini dari PC lain di akunnya (wolkey.go). Hanya aplikasi yang membuat dan menyimpan
// kunci; host tanpa jendela memakai yang ada di berkasnya, dan yang dipelajarinya tidak disimpan di sini (hanya ikut
// tersimpan bila "FarGrip.exe host" menulis config.json karena hal lain, mis. password baru sesudah sesi).
func (h *Host) newWakeKeeper() *wake.WakeKeeper {
	name, _ := os.Hostname()
	return &wake.WakeKeeper{Id: h.Cfg.ID, Name: name, Hub: h.acctHub, Headless: h.Headless, Unit: time.Second, Poke: make(chan struct{}, 1),
		Dial: &websocket.Dialer{HandshakeTimeout: 10 * time.Second, Proxy: desktop.ProxyFor},
		State: func() (proto.AcctSess, string) {
			h.Mu.Lock()
			defer h.Mu.Unlock()
			return proto.AcctSess{Email: h.Cfg.AcctEmail, Token: h.Cfg.AcctToken, Key: h.Cfg.AcctKey}, h.Cfg.WakeKeys
		},
		Add: func(acctKey, keys string) {
			h.Mu.Lock()
			changed := h.Cfg.LearnWakeKeys(acctKey, keys)
			if changed && !h.Headless {
				h.saveCfg()
			}
			h.Mu.Unlock()
			if changed { // tanda jaringan dan tanda tangannya dibuat lagi
				h.hubReconnect()
			}
		}}
}
