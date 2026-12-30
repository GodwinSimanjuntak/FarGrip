//go:build !windows

package main

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/pion/webrtc/v4"
)

// bridgeHost: di Linux sesinya hanya ada di Windows (Session), jadi pesannya langsung ke l dengan aturan yang sama: isLend, lalu message.
func bridgeHost(t *testing.T, l *lender) func(sid, back string, send func(map[string]any)) (to func([]byte), lost func()) {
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
		p := &lendPeer{who: func() string { return who }, view: func() bool { return false }, send: send,
			dial: func(offer string, w lendWires, answer func(string)) (lendLink, error) {
				return newLendRTC(webrtc.Configuration{}, nil, "uji", offer, w, answer)
			}}
		return func(raw []byte) {
			if isLend(raw) {
				l.message(p, raw)
				return
			}
			var m struct {
				T     string `json:"t"`
				Again bool   `json:"again"`
			}
			if json.Unmarshal(raw, &m) == nil && m.T == "bye" {
				l.gone(p, m.Again)
			}
		}, func() { l.gone(p, true) }
	}
}
