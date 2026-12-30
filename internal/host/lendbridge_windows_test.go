package host

import (
	"testing"

	"fargrip/internal/lend"
)

// bridgeHost: sesi layar sungguhan, jadi pesannya lewat Session.onCtrl dan akhirnya lewat Session.Close.
func bridgeHost(t *testing.T, l *lend.Lender) func(sid, back string, send func(map[string]any)) (to func([]byte), lost func()) {
	h, _, _ := afterHost(t)
	h.lend = l
	return func(sid, back string, send func(map[string]any)) (func([]byte), func()) {
		s := afterOpen(t, h, sid, back)
		s.sendFn = func(v any) {
			if m, ok := v.(map[string]any); ok {
				send(m)
			}
		}
		return s.OnCtrl, func() { s.Close("koneksi failed", false) }
	}
}
