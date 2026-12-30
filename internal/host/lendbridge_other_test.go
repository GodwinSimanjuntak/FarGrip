//go:build !windows

package host

import (
	"encoding/json"
	"sync"
	"testing"

	"fargrip/internal/lend"

	"github.com/pion/webrtc/v4"
)

// bridgeHost: di Linux sesinya hanya ada di Windows (Session), jadi pesannya langsung ke l dengan aturan yang sama: IsLend, lalu message.
func bridgeHost(t *testing.T, l *lend.Lender) func(sid, back string, send func(map[string]any)) (to func([]byte), lost func()) {
	var mu sync.Mutex
	whose := map[string]string{}
	return func(sid, back string, send func(map[string]any)) (func([]byte), func()) {
		mu.Lock()
		who := whose[back]
		if who == "" {
			who = sid
		}
		whose[sid] = who
		mu.Unlock()
		p := &lend.LendPeer{Who: func() string { return who }, View: func() bool { return false }, Send: send,
			Dial: func(offer string, w lend.LendWires, answer func(string)) (lend.LendLink, error) {
				return lend.NewLendRTC(webrtc.Configuration{}, nil, "uji", offer, w, answer)
			}}
		return func(raw []byte) {
			if lend.IsLend(raw) {
				l.Message(p, raw)
				return
			}
			var m struct {
				T     string `json:"t"`
				Again bool   `json:"again"`
			}
			if json.Unmarshal(raw, &m) == nil && m.T == "bye" {
				l.Gone(p, m.Again)
			}
		}, func() { l.Gone(p, true) }
	}
}
