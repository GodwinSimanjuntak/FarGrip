package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/desktop"
	"fargrip/internal/install"
	"fargrip/internal/proto"
	"fargrip/internal/release"
	"fargrip/internal/transfer"
	"fargrip/internal/update"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"github.com/atotto/clipboard"
)

// watchCards mendaftarkan PC ini lagi ke hub bila kartu jaringan yang menyala berubah (cardwatch.go). Sesi yang sedang
// menyambung butuh koneksi hub yang sekarang, jadi ditunggu.
func (h *Host) watchCards() {
	for {
		time.Sleep(cardLook)
		if h.HubWS.Load() == nil || h.wolConf("").Token == "" {
			continue // yang menyala saat ia mendaftar nanti ikut terbaca saat itu
		}
		if now := time.Now(); h.cards.due(now, desktop.CardsUp()) && !h.connectingViaHub() {
			log.Printf("kartu jaringan yang menyala berubah, mendaftar ulang ke hub")
			h.cards.again(now)
			h.hubReconnect()
		}
	}
}

// wakeMacs = MAC yang diumumkan ke hub (hanya bila diizinkan di Pengaturan). Kabel lebih dulu.
func (h *Host) wakeMacs() []string {
	h.Mu.Lock()
	on := h.Cfg.WakeLAN
	h.Mu.Unlock()
	if !on {
		return nil
	}
	var wired, wifi []string
	for _, n := range desktop.Nics() {
		if n.Wired {
			wired = append(wired, n.MAC)
		} else {
			wifi = append(wifi, n.MAC)
		}
	}
	return proto.CleanMacs(append(wired, wifi...))
}

// serveWOL: POST {id, check} = periksa / nyalakan PC akun itu (WakeApp di wol.go).
func (h *Host) serveWOL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST", 405)
		return
	}
	var in wake.WakeIn
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil {
		in = wake.WakeIn{}
	}
	code, out := wake.WakeApp{Hub: h.acctHub, Conf: h.wolConf(wake.HomeNow()), Send: desktop.SendMagic, Reg: h.HubWS.Load() != nil}.Serve(in)
	w.WriteHeader(code)
	common.WriteJSON(w, out)
}

// updateHub = hub untuk cek update. Berbeda dengan akun, hub tanpa HTTPS boleh: lewat hub seperti itu hanya rilis
// bertanda tangan kunci rilis yang diterima (checkUpdate), jadi isi balasan yang dipalsukan di jalan tidak berguna.
func (h *Host) updateHub() (string, string) {
	h.Mu.Lock()
	hub := strings.TrimRight(h.Cfg.Hub, "/")
	h.Mu.Unlock()
	if hub == "" {
		hub = common.DefaultHub
	}
	if hub == "" {
		return "", "Server FarGrip belum diatur. Isi alamat hub di Pengaturan › Jaringan."
	}
	if u, err := url.Parse(hub); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", "Alamat hub tidak valid"
	}
	return hub, ""
}

func (h *Host) checkUpdate() (*release.ReleaseInfo, error) {
	hub, msg := h.updateHub()
	if msg != "" {
		return nil, errors.New(msg)
	}
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Get(hub + "/api/version")
	if err != nil {
		return nil, errors.New("server FarGrip tidak bisa dihubungi")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("server di alamat itu belum mendukung cek update")
	}
	var v struct {
		Latest *release.ReleaseInfo `json:"latest"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<14)).Decode(&v) != nil {
		return nil, errors.New("balasan server tidak terbaca")
	}
	if v.Latest != nil {
		// validasi ulang di sisi aplikasi: versi angka, sha256, url https (http hanya bila bertanda tangan)
		if _, err := release.ParseRelease(v.Latest.Spec()); err != nil {
			return nil, errors.New("info update dari server tidak valid")
		}
		if !strings.HasPrefix(hub, "https://") && v.Latest.Verify(true) != nil {
			return nil, errors.New("hub tanpa https: update hanya diterima bila bertanda tangan kunci rilis versi ini")
		}
	}
	return v.Latest, nil
}

func (h *Host) updateState() map[string]any {
	desktop.Upd.Mu.Lock()
	defer desktop.Upd.Mu.Unlock()
	text, failed := install.UpdOutcome.Report(desktop.Upd.Err, desktop.Upd.Busy)
	m := map[string]any{"current": common.Version, "busy": desktop.Upd.Busy, "ready": desktop.Upd.Ready, "progress": desktop.Upd.Progress, "error": text, "failed": failed}
	if desktop.Upd.Latest != nil {
		m["latest"] = desktop.Upd.Latest.Version
		m["newer"] = release.NewerVersion(desktop.Upd.Latest.Version, common.Version)
	}
	if !desktop.Upd.Checked.IsZero() {
		m["checked"] = desktop.Upd.Checked.Unix()
	}
	m["dev"] = common.Version == "dev"
	m["installed"] = update.InstalledCopy() // terpasang lewat installer: update dipasang layanan (update_windows.go)
	return m
}

func (h *Host) refreshUpdate() {
	rel, err := h.checkUpdate()
	desktop.Upd.Mu.Lock()
	desktop.Upd.Checked = time.Now()
	if err != nil {
		desktop.Upd.Err = err.Error()
	} else {
		desktop.Upd.Latest, desktop.Upd.Err = rel, ""
	}
	desktop.Upd.Mu.Unlock()
}

// installUpdate memasang rilis terbaru. Salinan terpasang (Program Files, lewat installer) diperbarui oleh layanan
// SYSTEM, karena pengguna biasa tidak bisa menulis di sana dan layanan harus memakai exe yang sama persis dengan
// aplikasi (No. 19). Salinan lepas (portable) menukar exe-nya sendiri.
func (h *Host) installUpdate() error {
	desktop.Upd.Mu.Lock()
	rel := desktop.Upd.Latest
	if desktop.Upd.Busy || rel == nil || !release.NewerVersion(rel.Version, common.Version) {
		desktop.Upd.Mu.Unlock()
		return errors.New("tidak ada update untuk dipasang")
	}
	desktop.Upd.Busy, desktop.Upd.Progress, desktop.Upd.Err = true, 0, ""
	desktop.Upd.Mu.Unlock()
	setProgress := func(p int) {
		desktop.Upd.Mu.Lock()
		desktop.Upd.Progress = p
		desktop.Upd.Mu.Unlock()
	}
	err := func() error {
		if update.InstalledCopy() {
			return update.UpdateViaService(rel, setProgress)
		}
		if err := rel.Verify(false); err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := update.InstallExe(exe, func(f *os.File) error { return update.FetchRelease(rel, f, setProgress) }); err != nil {
			return err
		}
		log.Printf("update %s -> %s terpasang", common.Version, rel.Version)
		return nil
	}()
	err = update.UpdateInstalled(rel, err)
	desktop.Upd.Mu.Lock()
	desktop.Upd.Busy = false
	if err == nil {
		desktop.Upd.Ready = true
	}
	desktop.Upd.Mu.Unlock()
	return err
}

// serveUpdate: GET = status (cek ke hub bila ?check=1); POST {action: install|restart}.
func (h *Host) serveUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct{ Action string }
		json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in)
		switch in.Action {
		case "install":
			go h.installUpdate()
		case "restart":
			desktop.Upd.Mu.Lock()
			ok := desktop.Upd.Ready
			desktop.Upd.Mu.Unlock()
			if ok && desktop.RequestRestart != nil {
				desktop.RequestRestart()
			}
		}
	} else if r.URL.Query().Get("check") == "1" {
		h.refreshUpdate()
	}
	common.WriteJSON(w, h.updateState())
}

// autoUpdateLoop: cek update di latar (2 menit setelah mulai, lalu tiap 6 jam), supaya dasbor langsung
// memberi tahu "update tersedia" tanpa menunggu pengguna membuka panel Update. Dengan "Update otomatis" menyala,
// rilis baru juga dipasang sendiri saat tidak ada sesi remote dan PC sudah 20 menit tidak dipakai.
func (h *Host) autoUpdateLoop() {
	defer common.Guard("update otomatis")
	update.CheckLastUpdate()
	go update.RemoveOldExes(winapi.ExeDir()) // sisa update sebelumnya
	if common.Version == "dev" {
		return
	}
	time.Sleep(2 * time.Minute)
	for {
		h.refreshUpdate()
		h.Mu.Lock()
		on := h.Cfg.AutoUpdate
		h.Mu.Unlock()
		if on && desktop.Upd.Wanted() && desktop.RequestRestart != nil {
			for h.SessionCount() > 0 || winapi.IdleFor() < 20*time.Minute {
				time.Sleep(time.Minute)
			}
			if h.installUpdate() == nil {
				desktop.RequestRestart()
				return
			}
		}
		time.Sleep(6 * time.Hour)
	}
}

// serveClipInvite: undangan FarGrip di clipboard PC ini (bila fiturnya dinyalakan).
func (h *Host) serveClipInvite(w http.ResponseWriter, r *http.Request) {
	h.Mu.Lock()
	on, self := h.Cfg.ClipInvite, h.Cfg.ID
	h.Mu.Unlock()
	if !on {
		common.WriteJSON(w, map[string]any{})
		return
	}
	txt, err := clipboard.ReadAll()
	if err != nil {
		common.WriteJSON(w, map[string]any{})
		return
	}
	id, pw := common.ParseInvite(txt)
	if id == "" || id == self || !common.IdRe.MatchString(id) {
		common.WriteJSON(w, map[string]any{})
		return
	}
	sum := sha256.Sum256([]byte(txt))
	common.WriteJSON(w, map[string]any{"id": id, "password": pw, "key": hex.EncodeToString(sum[:8])})
}

// servePush: POST ?name=... (isi berkas di body, dari area lepas) atau ?pick=1 (dialog pilih file di PC ini).
// Berkas dikirim ke semua sesi yang sedang berjalan.
func (h *Host) servePush(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) { w.WriteHeader(code); common.WriteJSON(w, map[string]string{"error": msg}) }
	if r.Method != http.MethodPost {
		fail(405, "POST")
		return
	}
	if h.noFiles.Load() {
		fail(400, "Transfer file dimatikan di Pengaturan PC ini")
		return
	}
	var targets []*FileRecv
	h.Each(func(s *Session) {
		if s.File != nil {
			targets = append(targets, s.File)
		}
	})
	if len(targets) == 0 {
		fail(400, "Tidak ada perangkat yang sedang meremote PC ini")
		return
	}
	var path, name string
	if r.URL.Query().Get("pick") == "1" {
		path = desktop.PickFileForRemote()
		if path == "" {
			common.WriteJSON(w, map[string]any{"sent": 0})
			return
		}
		name = filepath.Base(path)
	} else {
		name = transfer.SafeName(r.URL.Query().Get("name"))
		if name == "" {
			fail(400, "Nama berkas kosong")
			return
		}
		f, err := os.CreateTemp("", "fargrip-push-*")
		if err != nil {
			fail(500, err.Error())
			return
		}
		n, err := io.Copy(f, io.LimitReader(r.Body, maxDownload+1))
		f.Close()
		if err != nil || n > maxDownload {
			os.Remove(f.Name())
			fail(400, "Berkas gagal dibaca atau lebih dari 2 GB")
			return
		}
		path = f.Name()
	}
	var wg sync.WaitGroup
	sent := 0
	for _, fr := range targets {
		if !fr.sending.CompareAndSwap(false, true) {
			continue
		}
		sent++
		fr.dlStop.Store(false)
		wg.Add(1)
		go func(fr *FileRecv) {
			defer wg.Done()
			defer fr.sending.Store(false)
			fr.sendPath(path, name, true, "", false)
		}(fr)
	}
	if r.URL.Query().Get("pick") != "1" {
		go func() { wg.Wait(); os.Remove(path) }()
	}
	common.WriteJSON(w, map[string]any{"sent": sent, "name": name})
}
