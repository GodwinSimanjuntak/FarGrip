package host

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"time"

	agentpkg "fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/media"
	"fargrip/internal/privacy"
	"fargrip/internal/service"
	"fargrip/internal/update"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// watchSecure memantau desktop aman dan mengabari semua sesi saat berubah.
func (h *Host) watchSecure() {
	prev, prevAgent := false, false
	for {
		time.Sleep(300 * time.Millisecond) // cepat: gambar layar kunci / UAC langsung muncul, juga saat kembali ke desktop
		now := agentpkg.OnSecureDesktop()
		h.Priv.WatchLock(func() bool { return now && config.SessionLocked(agentpkg.OwnSession()) })
		// selama layar aman, ketersediaan agen dicek ulang terus: layanan bisa baru jalan / dimulai ulang
		agent := now && agentpkg.AgentUsable()
		if now == prev && agent == prevAgent {
			continue
		}
		prev, prevAgent = now, agent
		agentpkg.SecureNow.Store(now)
		if m, _ := h.avail(); m != nil {
			m.SetSecureMode(agent) // agen SYSTEM tersedia: video & input lewat agen
			if !now {
				m.Unlocked()
			}
		}
		if !now {
			privacy.Monitors.Again() // selama terkunci Windows menolak mengubah susunan layarnya (errVirtLater)
		}
		msg := agentpkg.SecureMsg(now, agent)
		h.eachScreen(func(s *Session) { s.send(msg) })
	}
}

// serveService: GET = status layanan; POST {action: install|uninstall} = minta izin Administrator (UAC) lalu jalankan.
func (h *Host) serveService(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct{ Action string }
		json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in)
		if in.Action != "install" && in.Action != "uninstall" {
			w.WriteHeader(400)
			common.WriteJSON(w, map[string]string{"error": "aksi tidak dikenal"})
			return
		}
		exe, _ := os.Executable()
		tok := common.RandHex(8)
		args := "service " + in.Action + " -token " + tok
		if in.Action == "install" {
			args += ` -ffmpeg "` + media.FindFFmpeg(h.ffmpegFlag) + `"`
		}
		h.Mu.Lock()
		h.svcTok = tok
		h.Mu.Unlock()
		if err := windows.ShellExecute(0, winapi.Utf16("runas"), winapi.Utf16(exe), winapi.Utf16(args), nil, 0); err != nil {
			w.WriteHeader(400)
			common.WriteJSON(w, map[string]string{"error": "Izin Administrator ditolak atau dibatalkan"})
			return
		}
		install.UpdOutcome.ServiceReset()
	}
	install.CheckServiceExe() // bisa baru saja diganti pemasangan yang diminta tadi
	inst, run := config.SvcState()
	h.Mu.Lock()
	tok := h.svcTok
	h.Mu.Unlock()
	// hasil & progres dari proses Administrator yang diminta tadi (bukan sisa pemasangan sebelumnya)
	res := config.ReadInstallFile("install-result.txt", tok)
	prog := config.ReadInstallFile("install-progress.txt", tok)
	// salinan di Program Files beda dengan exe ini (mis. setelah update): agen menolak pipa dari exe yang beda,
	// jadi layar kunci / UAC dan akses tanpa pengawasan baru jalan lagi setelah layanan dipasang ulang
	me := config.RunnerAccount()
	common.WriteJSON(w, map[string]any{"installed": inst, "running": run, "agent": agentpkg.AgentUp(), "result": res, "progress": prog,
		"stale": inst && agentpkg.OtherService(), "installedApp": update.InstalledCopy(), "pid": config.SvcPID(),
		"otherOwner": service.RefusedSync(config.ErrSyncNotOwner), "noOwner": service.RefusedSync(config.ErrSyncNoOwner), "damaged": service.RefusedSync(config.ErrSyncDamaged),
		"ownerCmd": config.OwnerCmd(config.InstallDir(), cmp.Or(me.Name, me.SID))})
}
