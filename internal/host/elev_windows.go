package host

import (
	"time"

	"fargrip/internal/agent"
)

// watchElev memeriksa jendela di depan selama ada sesi. Hanya bila input tidak bisa lewat agen: dengan agen,
// jendela Administrator juga bisa dikendalikan dan tidak ada yang perlu diberitahukan.
func (h *Host) watchElev() {
	sent := map[*Session]string{}
	for {
		time.Sleep(700 * time.Millisecond)
		var list []*Session
		h.eachScreen(func(s *Session) { list = append(list, s) })
		if len(list) == 0 {
			clear(sent)
			continue
		}
		on, app, svc := false, "", ""
		if !agent.SecureNow.Load() {
			if name, blocked := agent.ForegroundBlocked(); blocked && !agent.AgentDeskReady() {
				on, app, svc = true, name, agent.ElevSvc()
			}
		}
		key := ""
		if on {
			key = app + "|" + svc
		}
		live := map[*Session]bool{}
		for _, s := range list {
			live[s] = true
			if prev, ok := sent[s]; !ok || prev != key {
				sent[s] = key
				s.send(agent.ElevMsg(on, app, svc))
			}
		}
		for s := range sent {
			if !live[s] {
				delete(sent, s)
			}
		}
	}
}
