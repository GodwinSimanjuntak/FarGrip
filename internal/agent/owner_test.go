package agent

import (
	"testing"
	"time"

	"fargrip/internal/config"
)

// Layanan yang dipasang ulang dikirimi identitas lagi, juga bila yang lama sudah menerimanya atau baru saja menolaknya.
func TestSyncKeyReinstalled(t *testing.T) {
	id, now := []byte(`{"id":"111222333"}`), time.Now()
	for _, answer := range []struct {
		what         string
		sent, denied bool
	}{{"diterima", true, false}, {"ditolak", false, true}} {
		var m SyncMemo
		m.Done(config.SyncKey(id, 100), answer.sent, answer.denied, now)
		if m.Due(config.SyncKey(id, 100), now.Add(20*time.Second)) {
			t.Errorf("%s: dikirim lagi ke layanan yang sama", answer.what)
		}
		if !m.Due(config.SyncKey(id, 200), now.Add(20*time.Second)) {
			t.Errorf("%s: tidak dikirim ke layanan yang baru dipasang", answer.what)
		}
	}
}
