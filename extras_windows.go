package main

// Fitur pelengkap aplikasi desktop:
//   - Wake-on-LAN: kirim paket ajaib ke PC akun yang mati, langsung (satu LAN) dan lewat penjaga di jaringannya (wol.go)
//   - Cek update: versi terbaru dari hub (/api/version), unduh + cek sha256, ganti exe, mulai ulang
//   - Proxy: lalu lintas hub / akun / unduhan lewat proxy HTTP atau SOCKS5
//   - Deteksi undangan di clipboard ("ID: ... Password: ...")
//   - Kirim file dari PC ini ke perangkat yang sedang meremote (dl-* di kanal file)

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/atotto/clipboard"
	"golang.org/x/sys/windows"
)

// ---------------- proxy ----------------

var proxyURL *url.URL // diatur sekali saat mulai (perubahan berlaku setelah mulai ulang)

// proxyFor dipakai http.Transport dan websocket.Dialer.
func proxyFor(r *http.Request) (*url.URL, error) {
	if proxyURL == nil || privateHost(r.URL.Host) {
		if proxyURL == nil {
			return http.ProxyFromEnvironment(r)
		}
		return nil, nil
	}
	return proxyURL, nil
}

// applyProxy memasang proxy untuk HTTP bawaan (akun, ICE, unduhan ffmpeg/update) dan WebView2.
func applyProxy(p string) {
	if p == "" {
		return
	}
	u, err := url.Parse(p)
	if err != nil {
		return
	}
	proxyURL = u
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.Proxy = proxyFor
	}
	// WebView2 (halaman sesi menyambung ke hub publik dari sini); jaringan lokal tetap langsung
	os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--proxy-server="+u.Scheme+"://"+u.Host+
		` --proxy-bypass-list=<local>;127.0.0.0/8;10.0.0.0/8;172.16.0.0/12;192.168.0.0/16;100.64.0.0/10;169.254.0.0/16`)
	log.Printf("proxy: %s://%s", u.Scheme, u.Host)
}

// ---------------- Wake-on-LAN ----------------

type nicInfo struct {
	MAC   string
	Wired bool
}

// nics = kartu jaringan fisik (Ethernet / Wi-Fi) yang menyala. Kabel lebih dulu.
func nics() (out []nicInfo) {
	for _, c := range physCards() {
		if c.Up {
			out = append(out, nicInfo{MAC: c.mac, Wired: c.Wired})
		}
	}
	return out
}

// cardsUp = MAC semua kartu di nics.
func cardsUp() (out []string) {
	for _, n := range nics() {
		out = append(out, n.MAC)
	}
	return out
}

// watchCards mendaftarkan PC ini lagi ke hub bila kartu jaringan yang menyala berubah (cardwatch.go). Sesi yang sedang
// menyambung butuh koneksi hub yang sekarang, jadi ditunggu.
func (h *Host) watchCards() {
	for {
		time.Sleep(cardLook)
		if h.hubWS.Load() == nil || h.wolConf("").Token == "" {
			continue // yang menyala saat ia mendaftar nanti ikut terbaca saat itu
		}
		if now := time.Now(); h.cards.due(now, cardsUp()) && !h.connectingViaHub() {
			log.Printf("kartu jaringan yang menyala berubah, mendaftar ulang ke hub")
			h.cards.again(now)
			h.hubReconnect()
		}
	}
}

// wakeMacs = MAC yang diumumkan ke hub (hanya bila diizinkan di Pengaturan). Kabel lebih dulu.
func (h *Host) wakeMacs() []string {
	h.mu.Lock()
	on := h.cfg.WakeLAN
	h.mu.Unlock()
	if !on {
		return nil
	}
	var wired, wifi []string
	for _, n := range nics() {
		if n.Wired {
			wired = append(wired, n.MAC)
		} else {
			wifi = append(wifi, n.MAC)
		}
	}
	return cleanMacs(append(wired, wifi...))
}

// sendMagic mengirim paket ajaib WoL ke broadcast umum dan broadcast tiap jaringan PC ini.
func sendMagic(macs []string) int {
	targets := []string{"255.255.255.255:9"}
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagBroadcast == 0 {
				continue
			}
			addrs, _ := i.Addrs()
			for _, a := range addrs {
				n, ok := a.(*net.IPNet)
				if !ok || n.IP.To4() == nil || n.IP.IsLoopback() {
					continue
				}
				ip, b := n.IP.To4(), make(net.IP, 4)
				for k := range b {
					b[k] = ip[k] | ^n.Mask[len(n.Mask)-4+k]
				}
				targets = append(targets, b.String()+":9")
			}
		}
	}
	sent := 0
	for _, m := range cleanMacs(macs) {
		pkt := magicPacket(m)
		for _, t := range targets {
			if c, err := net.Dial("udp4", t); err == nil {
				if _, err := c.Write(pkt); err == nil {
					sent++
				}
				c.Close()
			}
		}
	}
	return sent
}

// serveWOL: POST {id, check} = periksa / nyalakan PC akun itu (wakeApp di wol.go).
func (h *Host) serveWOL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST", 405)
		return
	}
	var in wakeIn
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil {
		in = wakeIn{}
	}
	code, out := wakeApp{hub: h.acctHub, conf: h.wolConf(homeNow()), send: sendMagic, reg: h.hubWS.Load() != nil}.serve(in)
	w.WriteHeader(code)
	writeJSON(w, out)
}

// ---------------- update ----------------

type updater struct {
	mu       sync.Mutex
	latest   *releaseInfo
	checked  time.Time
	err      string // galat cek terakhir; hasil pemasangannya di updOutcome
	busy     bool
	ready    bool // exe baru sudah terpasang, tinggal mulai ulang
	progress int
}

var upd updater

// requestRestart diisi aplikasi desktop: keluar lalu jalankan exe (yang baru) lagi.
var requestRestart func()

// updateHub = hub untuk cek update. Berbeda dengan akun, hub tanpa HTTPS boleh: lewat hub seperti itu hanya rilis
// bertanda tangan kunci rilis yang diterima (checkUpdate), jadi isi balasan yang dipalsukan di jalan tidak berguna.
func (h *Host) updateHub() (string, string) {
	h.mu.Lock()
	hub := strings.TrimRight(h.cfg.Hub, "/")
	h.mu.Unlock()
	if hub == "" {
		hub = defaultHub
	}
	if hub == "" {
		return "", "Server FarGrip belum diatur. Isi alamat hub di Pengaturan › Jaringan."
	}
	if u, err := url.Parse(hub); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", "Alamat hub tidak valid"
	}
	return hub, ""
}

// openSite membuka halaman aturan layanan bawaan (/terms atau /privacy) di browser PC ini.
func openSite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Page string `json:"page"`
	}
	if r.Method != http.MethodPost || defaultHub == "" || json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil ||
		in.Page != "terms" && in.Page != "privacy" {
		http.Error(w, "halaman tidak dikenal", http.StatusBadRequest)
		return
	}
	exec.Command("explorer.exe", strings.TrimRight(defaultHub, "/")+"/"+in.Page).Start()
	writeJSON(w, map[string]bool{"ok": true})
}

func (h *Host) checkUpdate() (*releaseInfo, error) {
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
		Latest *releaseInfo `json:"latest"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<14)).Decode(&v) != nil {
		return nil, errors.New("balasan server tidak terbaca")
	}
	if v.Latest != nil {
		// validasi ulang di sisi aplikasi: versi angka, sha256, url https (http hanya bila bertanda tangan)
		if _, err := parseRelease(v.Latest.spec()); err != nil {
			return nil, errors.New("info update dari server tidak valid")
		}
		if !strings.HasPrefix(hub, "https://") && v.Latest.verify(true) != nil {
			return nil, errors.New("hub tanpa https: update hanya diterima bila bertanda tangan kunci rilis versi ini")
		}
	}
	return v.Latest, nil
}

func (h *Host) updateState() map[string]any {
	upd.mu.Lock()
	defer upd.mu.Unlock()
	text, failed := updOutcome.report(upd.err, upd.busy)
	m := map[string]any{"current": version, "busy": upd.busy, "ready": upd.ready, "progress": upd.progress, "error": text, "failed": failed}
	if upd.latest != nil {
		m["latest"] = upd.latest.Version
		m["newer"] = newerVersion(upd.latest.Version, version)
	}
	if !upd.checked.IsZero() {
		m["checked"] = upd.checked.Unix()
	}
	m["dev"] = version == "dev"
	m["installed"] = installedCopy() // terpasang lewat installer: update dipasang layanan (update_windows.go)
	return m
}

func (h *Host) refreshUpdate() {
	rel, err := h.checkUpdate()
	upd.mu.Lock()
	upd.checked = time.Now()
	if err != nil {
		upd.err = err.Error()
	} else {
		upd.latest, upd.err = rel, ""
	}
	upd.mu.Unlock()
}

// installUpdate memasang rilis terbaru. Salinan terpasang (Program Files, lewat installer) diperbarui oleh layanan
// SYSTEM, karena pengguna biasa tidak bisa menulis di sana dan layanan harus memakai exe yang sama persis dengan
// aplikasi (No. 19). Salinan lepas (portable) menukar exe-nya sendiri.
func (h *Host) installUpdate() error {
	upd.mu.Lock()
	rel := upd.latest
	if upd.busy || rel == nil || !newerVersion(rel.Version, version) {
		upd.mu.Unlock()
		return errors.New("tidak ada update untuk dipasang")
	}
	upd.busy, upd.progress, upd.err = true, 0, ""
	upd.mu.Unlock()
	setProgress := func(p int) {
		upd.mu.Lock()
		upd.progress = p
		upd.mu.Unlock()
	}
	err := func() error {
		if installedCopy() {
			return updateViaService(rel, setProgress)
		}
		if err := rel.verify(false); err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := installExe(exe, func(f *os.File) error { return fetchRelease(rel, f, setProgress) }); err != nil {
			return err
		}
		log.Printf("update %s -> %s terpasang", version, rel.Version)
		return nil
	}()
	err = updateInstalled(rel, err)
	upd.mu.Lock()
	upd.busy = false
	if err == nil {
		upd.ready = true
	}
	upd.mu.Unlock()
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
			upd.mu.Lock()
			ok := upd.ready
			upd.mu.Unlock()
			if ok && requestRestart != nil {
				requestRestart()
			}
		}
	} else if r.URL.Query().Get("check") == "1" {
		h.refreshUpdate()
	}
	writeJSON(w, h.updateState())
}

var procGetLastInputInfo = windows.NewLazySystemDLL("user32.dll").NewProc("GetLastInputInfo")
var procGetTickCount = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount")

// idleFor = lama PC ini tidak disentuh (keyboard / mouse lokal); negatif = tidak diketahui.
func idleFor() time.Duration {
	var li struct{ Size, Time uint32 }
	li.Size = 8
	if r, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li))); r == 0 {
		return -1
	}
	now, _, _ := procGetTickCount.Call()
	return time.Duration(uint32(now)-li.Time) * time.Millisecond
}

// autoUpdateLoop: cek update di latar (2 menit setelah mulai, lalu tiap 6 jam), supaya dasbor langsung
// memberi tahu "update tersedia" tanpa menunggu pengguna membuka panel Update. Dengan "Update otomatis" menyala,
// rilis baru juga dipasang sendiri saat tidak ada sesi remote dan PC sudah 20 menit tidak dipakai.
func (h *Host) autoUpdateLoop() {
	defer guard("update otomatis")
	checkLastUpdate()
	go removeOldExes(exeDir()) // sisa update sebelumnya
	if version == "dev" {
		return
	}
	time.Sleep(2 * time.Minute)
	for {
		h.refreshUpdate()
		h.mu.Lock()
		on := h.cfg.AutoUpdate
		h.mu.Unlock()
		if on && upd.wanted() && requestRestart != nil {
			for h.sessionCount() > 0 || idleFor() < 20*time.Minute {
				time.Sleep(time.Minute)
			}
			if h.installUpdate() == nil {
				requestRestart()
				return
			}
		}
		time.Sleep(6 * time.Hour)
	}
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// ---------------- undangan di clipboard ----------------

// serveClipInvite: undangan FarGrip di clipboard PC ini (bila fiturnya dinyalakan).
func (h *Host) serveClipInvite(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	on, self := h.cfg.ClipInvite, h.cfg.ID
	h.mu.Unlock()
	if !on {
		writeJSON(w, map[string]any{})
		return
	}
	txt, err := clipboard.ReadAll()
	if err != nil {
		writeJSON(w, map[string]any{})
		return
	}
	id, pw := parseInvite(txt)
	if id == "" || id == self || !idRe.MatchString(id) {
		writeJSON(w, map[string]any{})
		return
	}
	sum := sha256.Sum256([]byte(txt))
	writeJSON(w, map[string]any{"id": id, "password": pw, "key": hex.EncodeToString(sum[:8])})
}

// ---------------- kirim file ke yang meremote ----------------

// servePush: POST ?name=... (isi berkas di body, dari area lepas) atau ?pick=1 (dialog pilih file di PC ini).
// Berkas dikirim ke semua sesi yang sedang berjalan.
func (h *Host) servePush(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) { w.WriteHeader(code); writeJSON(w, map[string]string{"error": msg}) }
	if r.Method != http.MethodPost {
		fail(405, "POST")
		return
	}
	if h.noFiles.Load() {
		fail(400, "Transfer file dimatikan di Pengaturan PC ini")
		return
	}
	var targets []*fileRecv
	h.each(func(s *Session) {
		if s.file != nil {
			targets = append(targets, s.file)
		}
	})
	if len(targets) == 0 {
		fail(400, "Tidak ada perangkat yang sedang meremote PC ini")
		return
	}
	var path, name string
	if r.URL.Query().Get("pick") == "1" {
		path = pickFileForRemote()
		if path == "" {
			writeJSON(w, map[string]any{"sent": 0})
			return
		}
		name = filepath.Base(path)
	} else {
		name = safeName(r.URL.Query().Get("name"))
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
		go func(fr *fileRecv) {
			defer wg.Done()
			defer fr.sending.Store(false)
			fr.sendPath(path, name, true, "", false)
		}(fr)
	}
	if r.URL.Query().Get("pick") != "1" {
		go func() { wg.Wait(); os.Remove(path) }()
	}
	writeJSON(w, map[string]any{"sent": sent, "name": name})
}
