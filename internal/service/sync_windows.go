package service

import (
	"bufio"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/config"
	"fargrip/internal/install"
)

// syncRefusal = penolakan agen atas identitas dari aplikasi ini; svc = nomor proses layanan yang menolaknya. Sesudah layanannya
// dipasang ulang, penolakan yang lama tidak berlaku lagi.
type syncRefusal struct {
	why error
	svc uint32
}

var syncRefused atomic.Pointer[syncRefusal]

// RefusedSync: layanan yang sekarang jalan menolak identitas dari aplikasi ini karena why (ditampilkan di dasbor).
func RefusedSync(why error) bool {
	r := syncRefused.Load()
	return r != nil && r.why == why && r.svc == config.SvcPID()
}

// SyncToService (aplikasi): kirim identitas & pengaturan ke layanan SYSTEM. sent = sudah diterima; tanpa layanan: false,
// tanpa galat. Penolakan agen yang dikenali (RefusalIn) dikembalikan apa adanya.
func SyncToService(c *config.Config) (sent bool, err error) {
	if c == nil || !agent.AgentUp() {
		return false, nil
	}
	svc := config.SvcPID()
	f, err := agent.AgentOpen(agent.AgentHello{Role: "sync"}, install.AgentBusyWait)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, _ := json.Marshal(config.SyncedFrom(c))
	if _, err := f.Write(append(b, '\n')); err != nil {
		return false, err
	}
	f.SetReadDeadline(time.Now().Add(config.HostWait + 5*time.Second)) // agen bisa harus menunggu host.json (storeIdentity)
	resp, _ := bufio.NewReader(f).ReadString('\n')
	resp = strings.TrimSpace(resp)
	if why := config.RefusalIn(resp); why != nil {
		syncRefused.Store(&syncRefusal{why, svc})
		return false, why
	}
	syncRefused.Store(nil)
	switch resp {
	case "ok":
		return true, nil
	case "":
		return false, errors.New("layanan tidak menjawab (pasang ulang layanan setelah memperbarui FarGrip)")
	}
	return false, errors.New(resp)
}
