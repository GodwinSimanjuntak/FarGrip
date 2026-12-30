package main

// Akun FarGrip di aplikasi Windows: tempat simpannya (config.json; token tidak pernah dikirim ke halaman web), alamat
// hubnya, dan wallpaper mesin akun. Daftar, masuk, semua yang memakai password, dan daftar mesin ada di acctclient.go.

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// defaultHub = alamat server FarGrip yang ditanam di aplikasi (kosong = pakai alamat hub dari Pengaturan).
// Isi saat build, mis.: go build -ldflags "-X main.defaultHub=https://desk.domainmu.com"
var defaultHub = ""

// acctHub mengembalikan alamat hub untuk akun, atau pesan galat. Password hanya boleh lewat HTTPS
// (atau loopback, untuk uji lokal).
func (h *Host) acctHub() (string, string) {
	h.mu.Lock()
	hub := strings.TrimRight(h.cfg.Hub, "/")
	h.mu.Unlock()
	if hub == "" {
		hub = defaultHub
	}
	if hub == "" {
		return "", "Server FarGrip belum diatur. Isi alamat hub di Pengaturan › Jaringan."
	}
	u, err := url.Parse(hub)
	if err != nil || u.Host == "" {
		return "", "Alamat hub tidak valid"
	}
	if !secureHub(u) {
		return "", "Masuk akun hanya lewat hub HTTPS, supaya password tidak terkirim polos"
	}
	return hub, ""
}

// serveAcctWallpaper: GET ?id= = wallpaper mesin akun dari hub (token ditambahkan di sini, bukan di halaman);
// POST = unggah wallpaper PC ini (JPEG mentah) ke hub.
func (h *Host) serveAcctWallpaper(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	tok, myID := h.cfg.AcctToken, h.cfg.ID
	h.mu.Unlock()
	hub, msg := h.acctHub()
	if tok == "" || msg != "" {
		http.NotFound(w, r)
		return
	}
	id := r.URL.Query().Get("id")
	var body io.Reader
	if r.Method == http.MethodPost {
		id = myID
		b, _ := io.ReadAll(io.LimitReader(r.Body, 400<<10+1))
		if len(b) > 400<<10 {
			http.Error(w, "terlalu besar", 413)
			return
		}
		body = bytes.NewReader(b)
	} else if !idRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	req, err := http.NewRequest(r.Method, hub+"/api/account/wallpaper?id="+url.QueryEscape(id), body)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := acctClient.Do(req)
	if err != nil {
		http.Error(w, "hub tidak terjangkau", 502)
		return
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "" {
		w.Header().Set("Cache-Control", cc)
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 1<<20))
}

// acct = pelayan akun halaman aplikasi (acctclient.go) di atas config.json PC ini.
func (h *Host) acct() acctLocal {
	return acctLocal{hub: h.acctHub, edit: h.acctEdit, gone: h.acctGone, at: h.atHub, late: h.keepLogout, newPw: &h.acctNewPw, pc: h.cfg.ID, wake: h.wakeKeysOf}
}

// acctGone dan atHub dipanggil di dalam acctEdit: h.mu sudah terkunci. hub = alamatnya, atau alamat WebSocket-nya (runHubOnce).
func (h *Host) acctGone(why string) {
	h.cfg.stayOnHub(why)
	h.disk.revoked = h.cfg.AcctToken
}

func (h *Host) atHub(hub string) bool {
	now := h.effHubLocked()
	return hub == now || hub == wsHubURL(now)
}

// acctEdit menjalankan f atas akun di config.json selama h.mu terkunci; true = simpan, putuskan sesi yang masuk dengan
// kunci akun yang tidak lagi tersimpan, lalu daftar ulang ke hub dengan token baru. Keluar di PC ini juga melepasnya dari hub
// bawaan; akun yang dicabut dari tempat lain tidak (Config.StayHub). Host tanpa jendela hanya menghapus akunnya sendiri dari
// berkas yang ditulis aplikasi: config.json, atau host.json untuk host SYSTEM.
func (h *Host) acctEdit(f func(*acctSess) bool) {
	h.mu.Lock()
	old, s, changed := h.cfg.editAcct(f)
	oldTok := old.Token
	forget := changed && h.headless && s.Token == ""
	if changed && !forget {
		h.saveCfg()
	}
	hub, why := h.cfg.Hub, h.cfg.AcctGone
	h.mu.Unlock()
	if !changed {
		return
	}
	if forget && !systemMode {
		go func() { h.takeConfigAcct(forgetConfigAcct(oldTok, hub, why, configForgetWait)) }()
	}
	h.closeSessions("akses akun dicabut", func(sess *Session) bool { return sess.cred.acctGone(s.Key) })
	if forget && systemMode { // di latar: host.json bisa sedang ditahan
		forgetHostJSONAcct(oldTok)
	}
	h.hubReconnect()
}

// takeConfigAcct: akun yang dicabut sudah hilang dari config.json; host tanpa jendela memakai akun dan alamat hub yang
// sementara itu disimpan aplikasi di sana, beserta kunci bangunnya bila akun di berkas itu masih akun yang sama.
// Begitu juga StayHub: kalau yang menghapus akunnya ternyata Keluar di aplikasi, host ini ikut lepas dari hub bawaan.
func (h *Host) takeConfigAcct(s acctSess, hub string, stay bool) {
	_, file, _ := readConfig()
	h.mu.Lock()
	changed := h.cfg.AcctToken == "" && (s.Token != "" || hub != h.cfg.Hub || stay != h.cfg.StayHub)
	if changed {
		h.cfg.setAcct(s)
		h.cfg.learnWakeKeys(file.AcctKey, file.WakeKeys)
		h.cfg.Hub = hub
		h.cfg.StayHub = stay
		if s.Token != "" && s.Token == file.AcctToken {
			h.cfg.AcctHub = file.AcctHub
		}
		h.disk.noteAcct(h.cfg)
	}
	h.mu.Unlock()
	if changed {
		h.hubReconnect()
	}
}

// editLeft mengubah daftar pesan keluar akun yang belum sampai ke hub (acctleft.go), lalu menyimpannya.
func (h *Host) editLeft(f func([]acctLeft) []acctLeft) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cfg.AcctLeft = f(h.cfg.AcctLeft)
	h.saveCfg()
}

// keepLogout dipanggil di dalam acctEdit: h.mu sudah terkunci, dan acctEdit yang menyimpan config.json.
func (h *Host) keepLogout(l acctLeft) { h.cfg.AcctLeft = addLeft(h.cfg.AcctLeft, l) }

// sendLogouts mengulang pesan keluar akun yang belum sampai.
func (h *Host) sendLogouts() {
	h.mu.Lock()
	list := h.cfg.AcctLeft
	h.mu.Unlock()
	for _, l := range list {
		if done := l.retry(time.Now()); done != "" {
			h.editLeft(func(list []acctLeft) []acctLeft { return dropLeft(list, l) })
			log.Printf("akun: pesan keluar yang tertunda %s", done)
		}
	}
}

func (h *Host) runLogouts() {
	for {
		h.sendLogouts()
		time.Sleep(time.Minute)
	}
}

// acctRevoked: hub (alamat WebSocket-nya) mengabari bahwa token yang dipakai PC ini mendaftar dicabut. Dasbor (bila ada) langsung ikut keluar.
func (h *Host) acctRevoked(tok, hub, why string) {
	h.acct().drop(tok, hub, why)
	if f, _ := h.acctHook.Load().(func()); f != nil {
		f()
	}
}

// acctCheckNow meminta token akun diperiksa ke hub sekarang (acctLocal.watch); tidak menunggu.
func (h *Host) acctCheckNow() {
	select {
	case h.acctNow <- struct{}{}:
	default:
	}
}

// addSession mendaftarkan sesi baru. false = kunci akunnya dicabut selagi sesi ini dibuat (acctEdit tidak sempat
// melihatnya): sesinya sudah ditutup.
func (h *Host) addSession(s *Session) bool {
	gone := false
	lock, old := h.ends().opened(s.sid, s.cred.back, s, s.ke, func() {
		h.mu.Lock()
		h.sessions[s.sid] = s
		gone = s.cred.acctGone(h.cfg.AcctKey)
		h.mu.Unlock()
	})
	h.priv.payLock() // yang ditunda sesudah sesi sebelumnya, atau baru jatuh tempo di atas karena yang datang pengontrol lain
	for _, o := range old {
		o := o.(*Session)
		o.mu.Lock()
		lock = lock || o.lockAfter
		o.lockAfter = false
		o.mu.Unlock()
		go o.Close(byeAgain, false)
	}
	if lock && len(old) > 0 {
		h.ends().asks(s.sid)
	}
	if lock { // pengontrolnya bisa mematikannya lagi begitu tersambung
		s.mu.Lock()
		s.lockAfter = true
		s.mu.Unlock()
	}
	if gone {
		closeSoon(s, "akses akun dicabut", true)
	}
	return !gone
}

func (h *Host) serveAccount(w http.ResponseWriter, r *http.Request)     { h.acct().serve(w, r) }
func (h *Host) serveAcctDevices(w http.ResponseWriter, r *http.Request) { h.acct().devices(w, r) }
