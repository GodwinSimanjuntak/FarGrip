package host

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fargrip/internal/account"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
)

// acctHub mengembalikan alamat hub untuk akun, atau pesan galat. Password hanya boleh lewat HTTPS
// (atau loopback, untuk uji lokal).
func (h *Host) acctHub() (string, string) {
	h.Mu.Lock()
	hub := strings.TrimRight(h.Cfg.Hub, "/")
	h.Mu.Unlock()
	if hub == "" {
		hub = common.DefaultHub
	}
	if hub == "" {
		return "", "Server FarGrip belum diatur. Isi alamat hub di Pengaturan › Jaringan."
	}
	u, err := url.Parse(hub)
	if err != nil || u.Host == "" {
		return "", "Alamat hub tidak valid"
	}
	if !common.SecureHub(u) {
		return "", "Masuk akun hanya lewat hub HTTPS, supaya password tidak terkirim polos"
	}
	return hub, ""
}

// serveAcctWallpaper: GET ?id= = wallpaper mesin akun dari hub (token ditambahkan di sini, bukan di halaman);
// POST = unggah wallpaper PC ini (JPEG mentah) ke hub.
func (h *Host) serveAcctWallpaper(w http.ResponseWriter, r *http.Request) {
	h.Mu.Lock()
	tok, myID := h.Cfg.AcctToken, h.Cfg.ID
	h.Mu.Unlock()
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
	} else if !common.IdRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	req, err := http.NewRequest(r.Method, hub+"/api/account/wallpaper?id="+url.QueryEscape(id), body)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := proto.AcctClient.Do(req)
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
func (h *Host) acct() account.AcctLocal {
	return account.AcctLocal{Hub: h.acctHub, Edit: h.acctEdit, Gone: h.acctGone, At: h.atHub, Late: h.keepLogout, NewPw: &h.acctNewPw, Pc: h.Cfg.ID, Wake: h.wakeKeysOf, G: h.google}
}

// acctGone dan atHub dipanggil di dalam acctEdit: h.mu sudah terkunci. hub = alamatnya, atau alamat WebSocket-nya (runHubOnce).
func (h *Host) acctGone(why string) {
	h.Cfg.StayOnHub(why)
	h.Disk.Revoked = h.Cfg.AcctToken
}

func (h *Host) atHub(hub string) bool {
	now := h.effHubLocked()
	return hub == now || hub == wsHubURL(now)
}

// acctEdit menjalankan f atas akun di config.json selama h.mu terkunci; true = simpan, putuskan sesi yang masuk dengan
// kunci akun yang tidak lagi tersimpan, lalu daftar ulang ke hub dengan token baru. Keluar di PC ini juga melepasnya dari hub
// bawaan; akun yang dicabut dari tempat lain tidak (Config.StayHub). Host tanpa jendela hanya menghapus akunnya sendiri dari
// berkas yang ditulis aplikasi: config.json, atau host.json untuk host SYSTEM.
func (h *Host) acctEdit(f func(*proto.AcctSess) bool) {
	h.Mu.Lock()
	old, s, changed := h.Cfg.EditAcct(f)
	oldTok := old.Token
	forget := changed && h.Headless && s.Token == ""
	if changed && !forget {
		h.saveCfg()
	}
	hub, why := h.Cfg.Hub, h.Cfg.AcctGone
	h.Mu.Unlock()
	if !changed {
		return
	}
	if forget && !config.SystemMode {
		go func() { h.takeConfigAcct(account.ForgetConfigAcct(oldTok, hub, why, account.ConfigForgetWait)) }()
	}
	h.closeSessions("akses akun dicabut", func(sess *Session) bool { return sess.Cred.AcctGone(s.Key) })
	if forget && config.SystemMode { // di latar: host.json bisa sedang ditahan
		config.ForgetHostJSONAcct(oldTok)
	}
	h.hubReconnect()
}

// takeConfigAcct: akun yang dicabut sudah hilang dari config.json; host tanpa jendela memakai akun dan alamat hub yang
// sementara itu disimpan aplikasi di sana, beserta kunci bangunnya bila akun di berkas itu masih akun yang sama.
// Begitu juga StayHub: kalau yang menghapus akunnya ternyata Keluar di aplikasi, host ini ikut lepas dari hub bawaan.
func (h *Host) takeConfigAcct(s proto.AcctSess, hub string, stay bool) {
	_, file, _ := account.ReadConfig()
	h.Mu.Lock()
	changed := h.Cfg.AcctToken == "" && (s.Token != "" || hub != h.Cfg.Hub || stay != h.Cfg.StayHub)
	if changed {
		h.Cfg.SetAcct(s)
		h.Cfg.LearnWakeKeys(file.AcctKey, file.WakeKeys)
		h.Cfg.Hub = hub
		h.Cfg.StayHub = stay
		if s.Token != "" && s.Token == file.AcctToken {
			h.Cfg.AcctHub = file.AcctHub
		}
		h.Disk.NoteAcct(h.Cfg)
	}
	h.Mu.Unlock()
	if changed {
		h.hubReconnect()
	}
}

// editLeft mengubah daftar pesan keluar akun yang belum sampai ke hub (acctleft.go), lalu menyimpannya.
func (h *Host) editLeft(f func([]proto.AcctLeft) []proto.AcctLeft) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	h.Cfg.AcctLeft = f(h.Cfg.AcctLeft)
	h.saveCfg()
}

// keepLogout dipanggil di dalam acctEdit: h.mu sudah terkunci, dan acctEdit yang menyimpan config.json.
func (h *Host) keepLogout(l proto.AcctLeft) { h.Cfg.AcctLeft = proto.AddLeft(h.Cfg.AcctLeft, l) }

// sendLogouts mengulang pesan keluar akun yang belum sampai.
func (h *Host) sendLogouts() {
	h.Mu.Lock()
	list := h.Cfg.AcctLeft
	h.Mu.Unlock()
	for _, l := range list {
		if done := l.Retry(time.Now()); done != "" {
			h.editLeft(func(list []proto.AcctLeft) []proto.AcctLeft { return proto.DropLeft(list, l) })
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

// AcctRevoked: hub (alamat WebSocket-nya) mengabari bahwa token yang dipakai PC ini mendaftar dicabut. Dasbor (bila ada) langsung ikut keluar.
func (h *Host) acctRevoked(tok, hub, why string) {
	h.acct().Drop(tok, hub, why)
	if f, _ := h.AcctHook.Load().(func()); f != nil {
		f()
	}
}

// acctCheckNow meminta token akun diperiksa ke hub sekarang (AcctLocal.watch); tidak menunggu.
func (h *Host) acctCheckNow() {
	select {
	case h.AcctNow <- struct{}{}:
	default:
	}
}

// AddSession mendaftarkan sesi baru. false = kunci akunnya dicabut selagi sesi ini dibuat (acctEdit tidak sempat
// melihatnya): sesinya sudah ditutup.
func (h *Host) AddSession(s *Session) bool {
	gone := false
	lock, old := h.Ends().Opened(s.Sid, s.Cred.Back, s, s.Ke, func() {
		h.Mu.Lock()
		h.Sessions[s.Sid] = s
		gone = s.Cred.AcctGone(h.Cfg.AcctKey)
		h.Mu.Unlock()
	})
	h.Priv.PayLock() // yang ditunda sesudah sesi sebelumnya, atau baru jatuh tempo di atas karena yang datang pengontrol lain
	for _, o := range old {
		o := o.(*Session)
		o.mu.Lock()
		lock = lock || o.lockAfter
		o.lockAfter = false
		o.mu.Unlock()
		go o.Close(proto.ByeAgain, false)
	}
	if lock && len(old) > 0 {
		h.Ends().Asks(s.Sid)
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

func (h *Host) serveAccount(w http.ResponseWriter, r *http.Request) { h.acct().Serve(w, r) }

func (h *Host) serveAcctDevices(w http.ResponseWriter, r *http.Request) { h.acct().Devices(w, r) }
