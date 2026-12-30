package main

// Deteksi "desktop aman" (layar kunci, UAC, layar login). Di sana Windows hanya mengizinkan program SYSTEM
// menangkap layar dan mengetik. Bila layanan FarGripHelper terpasang, video & input dialihkan ke agen SYSTEM;
// kalau tidak, gambar berhenti di bingkai terakhir dan host memberi tahu client.

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	secUser32      = windows.NewLazySystemDLL("user32.dll")
	procOpenInDesk = secUser32.NewProc("OpenInputDesktop")
	procCloseDesk  = secUser32.NewProc("CloseDesktop")
	procGetUObjInf = secUser32.NewProc("GetUserObjectInformationW")
	secureNow      atomic.Bool
)

// onSecureDesktop: true bila desktop input saat ini bukan "Default".
func onSecureDesktop() bool {
	h, _, _ := procOpenInDesk.Call(0, 0, 0x0001) // DESKTOP_READOBJECTS
	if h == 0 {
		return true // akses ditolak = desktop Winlogon (kunci / UAC / login)
	}
	defer procCloseDesk.Call(h)
	var name [64]uint16
	var need uint32
	if r, _, _ := procGetUObjInf.Call(h, 2 /* UOI_NAME */, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&need))); r == 0 {
		return false
	}
	return windows.UTF16ToString(name[:]) != "Default"
}

// watchSecure memantau desktop aman dan mengabari semua sesi saat berubah.
func (h *Host) watchSecure() {
	prev, prevAgent := false, false
	for {
		time.Sleep(300 * time.Millisecond) // cepat: gambar layar kunci / UAC langsung muncul, juga saat kembali ke desktop
		now := onSecureDesktop()
		h.priv.watchLock(func() bool { return now && sessionLocked(ownSession()) })
		// selama layar aman, ketersediaan agen dicek ulang terus: layanan bisa baru jalan / dimulai ulang
		agent := now && agentUsable()
		if now == prev && agent == prevAgent {
			continue
		}
		prev, prevAgent = now, agent
		secureNow.Store(now)
		if m, _ := h.avail(); m != nil {
			m.SetSecureMode(agent) // agen SYSTEM tersedia: video & input lewat agen
			if !now {
				m.Unlocked()
			}
		}
		if !now {
			monitors.again() // selama terkunci Windows menolak mengubah susunan layarnya (errVirtLater)
		}
		msg := secureMsg(now, agent)
		h.eachScreen(func(s *Session) { s.send(msg) })
	}
}

// secureMsg: kabar layar aman untuk client, termasuk keadaan layanan SYSTEM supaya pesannya tepat. agent = layarnya
// tampil lewat agen (agentUsable); kalau tidak, client menjelaskan sebabnya.
func secureMsg(on, agent bool) map[string]any {
	return map[string]any{"t": "secure", "on": on, "agent": agent, "svc": secureState(agent)}
}

// secureState = bisakah layar kunci / UAC PC ini dilihat dan diketik dari jauh: "ok", atau sebabnya tidak bisa
// (serviceTrouble).
func secureState(agent bool) string {
	inst, run := svcState()
	return serviceTrouble(inst, run, agent, onConsole(), otherService)
}

// otherService: layanan di PC ini bukan versi ini: exe-nya beda, atau sudah sama tapi layanannya belum memakainya.
func otherService() bool { return serviceStale() || updOutcome.serviceOld() }

// lockScreenState = secureState untuk peringatan "Kunci layar" (No. 22). Host SYSTEM (akses tanpa pengawasan)
// selalu bisa, karena videonya memang diambil agen.
func lockScreenState() string {
	if systemMode {
		return "ok"
	}
	return secureState(agentUsable())
}

// serveService: GET = status layanan; POST {action: install|uninstall} = minta izin Administrator (UAC) lalu jalankan.
func (h *Host) serveService(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct{ Action string }
		json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in)
		if in.Action != "install" && in.Action != "uninstall" {
			w.WriteHeader(400)
			writeJSON(w, map[string]string{"error": "aksi tidak dikenal"})
			return
		}
		exe, _ := os.Executable()
		tok := randHex(8)
		args := "service " + in.Action + " -token " + tok
		if in.Action == "install" {
			args += ` -ffmpeg "` + findFFmpeg(h.ffmpegFlag) + `"`
		}
		h.mu.Lock()
		h.svcTok = tok
		h.mu.Unlock()
		if err := windows.ShellExecute(0, utf16("runas"), utf16(exe), utf16(args), nil, 0); err != nil {
			w.WriteHeader(400)
			writeJSON(w, map[string]string{"error": "Izin Administrator ditolak atau dibatalkan"})
			return
		}
		updOutcome.serviceReset()
	}
	checkServiceExe() // bisa baru saja diganti pemasangan yang diminta tadi
	inst, run := svcState()
	h.mu.Lock()
	tok := h.svcTok
	h.mu.Unlock()
	// hasil & progres dari proses Administrator yang diminta tadi (bukan sisa pemasangan sebelumnya)
	res := readInstallFile("install-result.txt", tok)
	prog := readInstallFile("install-progress.txt", tok)
	// salinan di Program Files beda dengan exe ini (mis. setelah update): agen menolak pipa dari exe yang beda,
	// jadi layar kunci / UAC dan akses tanpa pengawasan baru jalan lagi setelah layanan dipasang ulang
	me := runnerAccount()
	writeJSON(w, map[string]any{"installed": inst, "running": run, "agent": agentUp(), "result": res, "progress": prog,
		"stale": inst && otherService(), "installedApp": installedCopy(), "pid": svcPID(),
		"otherOwner": refusedSync(errSyncNotOwner), "noOwner": refusedSync(errSyncNoOwner), "damaged": refusedSync(errSyncDamaged),
		"ownerCmd": ownerCmd(installDir(), cmp.Or(me.Name, me.SID))})
}
