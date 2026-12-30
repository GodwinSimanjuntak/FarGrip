package main

// Akun FarGrip di sisi aplikasi: /api/local/account melayani halaman aplikasi (daftar, masuk, ganti password, hapus
// akun, lupa password) dan meneruskannya ke hub. Tanpa ketergantungan Windows supaya semua yang keluar ke hub diuji di
// Linux dengan hub palsu (acctclient_test.go); account_windows.go hanya menyimpan hasilnya di config.json.
//
// Password asli tidak pernah dikirim ke hub, apa pun jawaban hub. Dulu jawaban 401 / 403 dibalas dengan password asli
// untuk memindahkan akun versi lama, jadi hub yang jahat cukup menolak sekali untuk mendapatkannya, menghitung kunci
// perangkat, lalu membuka semua PC di akun itu. Akun versi lama kini pindah lewat "Lupa password" (kode email).

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

var acctClient = &http.Client{Timeout: 15 * time.Second}

// Pesan tetap saat password ditolak, apa pun kata hub: tidak pernah memberi tahu apakah email itu terdaftar atau
// akunnya memang dari versi lama.
const (
	acctBadLogin = `Email atau password salah. Kalau lupa, atau akunnya dibuat di FarGrip versi lama, pakai "Lupa password?" di bawah.`
	acctBadPw    = `Password akun sekarang salah. Kalau lupa, atau akunnya dibuat di FarGrip versi lama, pakai "Lupa password?" di bawah.`
	acctNoHub    = "Server FarGrip tidak bisa dihubungi. Periksa internet atau alamat hub."
)

// acctAuth = nilai auth turunan password (acctkey.go), satu-satunya bentuk password yang bisa dipasang di acctBody.
// Tipe tersendiri supaya password asli (string) tidak ikut terkirim tanpa sengaja; pembuatnya hanya acctDerive.
type acctAuth string

func acctDerive(email, pw string) (auth acctAuth, devKey string) {
	a, d := acctSecrets(email, pw)
	return acctAuth(a), d
}

// acctBody = isi permintaan akun ke hub (acctIn di accounts.go), acctRep = jawabannya.
type acctBody struct {
	Email    string   `json:"email,omitempty"`
	Password acctAuth `json:"password,omitempty"`
	New      acctAuth `json:"new,omitempty"`
	Code     string   `json:"code,omitempty"`
	ID       string   `json:"id,omitempty"` // PC ini, pemilik token yang diminta (forPC di accttoken.go); hub lama mengabaikannya
}

type acctRep struct {
	Email string `json:"email"`
	Token string `json:"token"`
	Error string `json:"error"`
	Why   string `json:"why"` // sebab tokennya tidak berlaku (acctExpired, acctEnded); hub versi lama tidak menyebutnya
}

// reason = pesan untuk halaman saat hub menolak; missing = hub itu belum punya fiturnya (404 / 405).
func (r acctRep) reason(code int, missing string) string {
	switch {
	case code == http.StatusNotFound || code == http.StatusMethodNotAllowed:
		return missing
	case r.Error != "":
		return r.Error
	}
	return "Server menolak permintaan (" + http.StatusText(code) + ")"
}

// acctDo memanggil hub dengan metode tertentu dan mendekode balasan JSON ke into.
func acctDo(method, hub, path string, body any, token string, into any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, hub+"/api/account/"+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := acctClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into)
	return resp.StatusCode, nil
}

// acctCall = satu permintaan akun ke hub: balasan, kode HTTP, dan galat jaringan. body kosong = tanpa isi.
func acctCall(hub, path string, body acctBody, token string) (acctRep, int, error) {
	var b any
	if body != (acctBody{}) {
		b = body
	}
	var out acctRep
	code, err := acctDo(http.MethodPost, hub, path, b, token, &out)
	return out, code, err
}

// acctSess = akun yang sedang masuk di PC ini (email, token hub, kunci perangkat); kosong = belum masuk.
type acctSess struct{ Email, Token, Key string }

// acctLocal = pelayan /api/local/account dan /api/local/account/devices. hub = alamat hub akun atau pesan galat; edit
// menjalankan f atas akun yang tersimpan di PC ini tanpa disela perubahan lain, dan bila f menjawab true menyimpan
// hasilnya lalu mendaftarkan ulang PC ini ke hub. newPw dipegang selama password baru dibuat, akunnya dihapus, atau akunnya
// ditinggalkan (Keluar) dari PC ini (lihat drop).
type acctLocal struct {
	hub   func() (addr, msg string)
	edit  func(f func(*acctSess) bool)
	gone  func(why string)      // akunnya dicabut dari tempat lain, bukan keluar di PC ini (Config.stayOnHub); dipanggil di dalam edit
	at    func(hub string) bool // hub masih alamat hub PC ini; dipanggil di dalam edit. nil = tidak diperiksa
	late  func(l acctLeft)      // catat pesan keluar yang tidak sampai ke hub (acctleft.go); dipanggil di dalam edit, yang menyimpannya
	newPw *sync.Mutex
	pc    string                  // ID PC ini
	wake  func(tok string) string // kunci bangun PC ini (Config.WakeKeys) selama token akunnya masih tok; selain itu ""
}

func (a acctLocal) get() (s acctSess) {
	a.edit(func(cur *acctSess) bool { s = *cur; return false })
	return s
}

func (a acctLocal) set(s acctSess) {
	a.edit(func(cur *acctSess) bool { *cur = s; return true })
}

// drop: hub menolak token tok (401) atau mengabari bahwa token itu dicabut, jadi PC ini keluar dari akun, kecuali akun
// yang tersimpan sudah memakai token lain. Membuat password baru di PC ini mencabut token lamanya di hub; permintaan yang
// waktu itu masih di jalan dijawab 401 sesudah sesi barunya tersimpan, dan jawaban itu tidak boleh menghapusnya. Kabar
// yang datang sebelum sesi barunya tersimpan menunggu di newPw, supaya PC itu tidak keluar sebentar lalu masuk lagi.
//
// hub = yang menolaknya. Jawaban dari alamat lama yang tiba sesudah alamat hubnya diganti tidak berarti apa pun bagi hub yang baru;
// hub itu ditanya sendiri. why = sebabnya menurut hub (acctExpired, acctEnded, atau kosong).
func (a acctLocal) drop(tok, hub, why string) {
	a.newPw.Lock()
	defer a.newPw.Unlock()
	a.edit(func(cur *acctSess) bool {
		if cur.Token != tok || a.at != nil && !a.at(hub) {
			return false
		}
		log.Printf("akses akun PC ini dicabut di hub (sebab menurut hub: %q): keluar dari akun", why)
		*cur = acctSess{}
		if a.gone != nil {
			a.gone(why)
		}
		return true
	})
}

// state: hasKey=false berarti masuk sejak sebelum ada kunci perangkat. Di hub, akunnya masih bentuk lama (setiap jalan
// ke bentuk sekarang mencabut token lama), jadi masuk ulang dengan password yang benar pun ditolak: halaman menawarkan
// password baru lewat kode email.
func (a acctLocal) state() map[string]any {
	s := a.get()
	return map[string]any{"loggedIn": s.Token != "", "email": s.Email, "hasKey": s.Key != ""}
}

// serve: GET[?check=1] = status (check memastikan token masih berlaku di server);
// POST {action: login|register|logout|password|delete|forgot|pakew|pair|unpair, ...}.
func (a acctLocal) serve(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		writeJSON(w, map[string]string{"error": msg})
	}
	cur := a.get()
	if r.Method == http.MethodGet {
		if r.URL.Query().Get("check") == "1" {
			a.verify()
		}
		writeJSON(w, a.state())
		return
	}
	var in struct{ Action, Email, Password, New, Code, ID, Kind, Name string }
	if json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&in) != nil {
		fail(400, "Data tidak terbaca")
		return
	}
	switch in.Action {
	case "pakew":
		// w untuk membuktikan "akun yang sama" ke PC lain (pake.go). Yang keluar hanya w khusus ID itu,
		// bukan kunci perangkatnya; hanya halaman aplikasi di PC ini yang bisa meminta (LocalOnly).
		id := strings.ReplaceAll(in.ID, " ", "")
		if !idRe.MatchString(id) {
			fail(400, "ID tidak valid")
			return
		}
		if cur.Token == "" || cur.Key == "" {
			writeJSON(w, map[string]string{"w": ""})
			return
		}
		writeJSON(w, map[string]string{"w": pakeWHex("acct", id, cur.Key)})
	case "logout":
		// Pemeriksaan token PC ini sendiri (verify) bisa dijawab 401 begitu hub mencabutnya. Jawaban itu menunggu (lihat
		// drop): keluar di sini bukan pencabutan dari tempat lain, dan simpanannya tetap satu kali.
		a.newPw.Lock()
		defer a.newPw.Unlock()
		cur = a.get()      // password baru yang tadi masih dibuat sudah mengganti tokennya: yang ditinggalkan token yang baru
		var left *acctLeft // pesan keluar yang tidak sampai; keluar lokal tetap jalan
		if cur.Token != "" {
			if hub, msg := a.hub(); msg == "" {
				var out struct{ OK bool }
				if code, err := acctDo(http.MethodPost, hub, "logout", nil, cur.Token, &out); err != nil || code != http.StatusOK || !out.OK {
					l := newLeft(hub, cur.Token, time.Now().Unix())
					left = &l
				}
			}
		}
		// Satu kali simpan untuk keduanya. Tiap simpan disinkronkan sendiri ke layanan SYSTEM, dan sinkron yang datang
		// selagi agen sibuk hilang: simpanan antara yang masih berisi akun bisa tertinggal di host.json, lalu host
		// SYSTEM masuk lagi ke akun yang sudah ditinggalkan.
		a.edit(func(s *acctSess) bool {
			*s = acctSess{}
			if left != nil && a.late != nil {
				a.late(*left)
			}
			return true
		})
		writeJSON(w, a.state())
	case "login", "register":
		hub, msg := a.hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		if in.Action == "register" {
			if e := acctPwRule(in.Password); e != "" {
				fail(400, e)
				return
			}
		}
		auth, devKey := acctDerive(in.Email, in.Password)
		out, code, err := acctCall(hub, in.Action, acctBody{Email: in.Email, Password: auth, ID: a.pc}, "")
		switch {
		case err != nil:
			fail(502, acctNoHub)
		case in.Action == "login" && code == http.StatusUnauthorized:
			fail(code, acctBadLogin)
		case code != http.StatusOK || out.Token == "":
			fail(code, out.reason(code, "Server di alamat itu belum mendukung akun FarGrip"))
		default:
			a.set(acctSess{out.Email, out.Token, devKey})
			writeJSON(w, a.state())
		}
	case "password", "delete": // ganti password / hapus akun (butuh password sekarang)
		if cur.Token == "" {
			fail(401, "Kamu belum masuk akun")
			return
		}
		hub, msg := a.hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		var body acctBody
		var newKey string
		if in.Action == "password" {
			if e := acctPwRule(in.New); e != "" {
				fail(400, e)
				return
			}
			body.New, newKey = acctDerive(cur.Email, in.New)
			body.ID = a.pc
		}
		body.Password, _ = acctDerive(cur.Email, in.Password)
		a.newPw.Lock()
		defer a.newPw.Unlock()
		out, code, err := acctCall(hub, in.Action, body, cur.Token)
		switch {
		case err != nil:
			fail(502, acctNoHub)
			return
		case code == http.StatusForbidden && out.Error != "": // dari hub, bukan 403 dari proxy di depannya
			fail(code, acctBadPw)
			return
		case code != http.StatusOK:
			fail(code, out.reason(code, "Server di alamat itu belum mendukung fitur ini"))
			return
		}
		if in.Action == "delete" {
			a.set(acctSess{})
		} else if out.Token != "" {
			// semua PC lain di akun ini ikut keluar (token dicabut hub) dan mendapat kunci baru saat masuk lagi
			a.set(acctSess{cur.Email, out.Token, newKey})
		}
		writeJSON(w, a.state())
	case "forgot": // lupa password: {email} = kirim kode; {email, code, new} = password baru (lalu langsung masuk)
		hub, msg := a.hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		body := acctBody{Email: in.Email, Code: in.Code}
		var newKey string
		if in.Code != "" {
			if e := acctPwRule(in.New); e != "" {
				fail(400, e)
				return
			}
			body.New, newKey = acctDerive(in.Email, in.New)
			body.ID = a.pc
			a.newPw.Lock()
			defer a.newPw.Unlock()
		}
		out, code, err := acctCall(hub, "forgot", body, "")
		switch {
		case err != nil:
			fail(502, acctNoHub)
		case code != http.StatusOK:
			fail(code, out.reason(code, "Server di alamat itu belum mendukung lupa password"))
		case out.Token != "":
			a.set(acctSess{out.Email, out.Token, newKey})
			writeJSON(w, a.state())
		default:
			writeJSON(w, map[string]bool{"sent": true})
		}
	case "pair", "unpair": // tautan untuk memasangkan HP atau penjaga {kind, name, id}, atau mengeluarkannya {id} (bangun.go)
		if cur.Token == "" {
			fail(401, "Kamu belum masuk akun")
			return
		}
		hub, msg := a.hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		var ring wakeRing
		if a.wake != nil {
			ring = openRing(a.wake(cur.Token))
		}
		if in.Action == "pair" && in.Kind == wakerGuard && len(ring) == 0 {
			if cur.Key == "" {
				fail(409, "Akunmu dari FarGrip versi lama, jadi penjaga belum bisa memeriksa perintahnya. Pilih \"Buat password akun baru\" di menu akun dulu.")
			} else {
				fail(409, "Kunci untuk penjaga sedang disiapkan. Tunggu sekitar satu menit, lalu coba lagi.")
			}
			return
		}
		var out pairRep
		code, err := acctDo(http.MethodPost, hub, in.Action, map[string]string{"kind": in.Kind, "name": in.Name, "id": in.ID}, cur.Token, &out)
		switch {
		case err != nil:
			fail(502, acctNoHub)
		case code != http.StatusOK:
			fail(code, acctRep{Error: out.Error}.reason(code, "Server FarGrip-mu masih versi lama. Perbarui server dulu untuk memakai HP atau penjaga."))
		case in.Action == "unpair":
			writeJSON(w, map[string]bool{"ok": true})
		case !pairCodeRe.MatchString(out.Code) || (out.Kind == wakerGuard) != (in.Kind == wakerGuard):
			// kodenya masuk ke tautan: hub tidak boleh menyelipkan paruh kuncinya sendiri di sana, dan paruh kunci akun ini
			// hanya untuk tautan penjaga
			fail(502, "Jawaban server tidak sah")
		default:
			writeJSON(w, map[string]any{"link": pairLink(hub, out, ring), "kind": out.Kind, "name": out.Name, "minutes": out.Minutes})
		}
	default:
		fail(400, "Aksi tidak dikenal")
	}
}

// devices: GET = daftar mesin milik akun ini (online, jumlah sesi) dari hub; POST {id} = hapus mesin itu dari akun.
// loggedIn=false di jawabannya berarti PC ini tidak masuk akun (lagi). guards = HP dan penjaga akun itu (bangun.go); null
// berarti hubnya versi lama dan harus diperbarui dulu.
func (a acctLocal) devices(w http.ResponseWriter, r *http.Request) {
	var body any
	if r.Method == http.MethodPost {
		var in struct{ ID string }
		json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in)
		body = in
	}
	for {
		tok := a.get().Token
		if tok == "" {
			writeJSON(w, map[string]any{"devices": []any{}, "loggedIn": false})
			return
		}
		hub, msg := a.hub()
		if msg != "" {
			w.WriteHeader(400)
			writeJSON(w, map[string]string{"error": msg})
			return
		}
		var out struct {
			Devices []any  `json:"devices"`
			Guards  []any  `json:"guards"`
			Why     string `json:"why,omitempty"`
		}
		code, err := acctDo(r.Method, hub, "devices", body, tok, &out)
		if err != nil {
			w.WriteHeader(502)
			writeJSON(w, map[string]string{"error": "Server FarGrip tidak bisa dihubungi"})
			return
		}
		if code == http.StatusUnauthorized {
			a.drop(tok, hub, out.Why)
			continue // sekarang belum masuk, atau tokennya baru diganti di PC ini: tanya lagi dengan yang baru
		}
		if code != http.StatusOK { // mis. 502 dari proxy hub yang mati: daftar lama halaman tetap dipakai, dan mesinnya belum terhapus
			w.WriteHeader(502)
			writeJSON(w, map[string]string{"error": acctRep{}.reason(code, "server itu belum mendukungnya")})
			return
		}
		if out.Devices == nil {
			out.Devices = []any{}
		}
		writeJSON(w, out)
		return
	}
}
