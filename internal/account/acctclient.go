package account

// Akun FarGrip di sisi aplikasi: /api/local/account melayani halaman aplikasi (daftar, masuk, ganti password, hapus
// akun, lupa password) dan meneruskannya ke hub. Tanpa ketergantungan Windows supaya semua yang keluar ke hub diuji di
// Linux dengan hub palsu (acctclient_test.go); account_windows.go hanya menyimpan hasilnya di config.json.
//
// Password asli tidak pernah dikirim ke hub, apa pun jawaban hub. Dulu jawaban 401 / 403 dibalas dengan password asli
// untuk memindahkan akun versi lama, jadi hub yang jahat cukup menolak sekali untuk mendapatkannya, menghitung kunci
// perangkat, lalu membuka semua PC di akun itu. Akun versi lama kini pindah lewat "Lupa password" (kode email).

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/wake"
)

// Pesan tetap saat password ditolak, apa pun kata hub: tidak pernah memberi tahu apakah email itu terdaftar atau
// akunnya memang dari versi lama.
const (
	AcctBadLogin = `Email atau password salah. Kalau lupa, atau akunnya dibuat di FarGrip versi lama, pakai "Lupa password?" di bawah.`
	AcctBadPw    = `Password akun sekarang salah. Kalau lupa, atau akunnya dibuat di FarGrip versi lama, pakai "Lupa password?" di bawah.`
	acctNoHub    = "Server FarGrip tidak bisa dihubungi. Periksa internet atau alamat hub."
)

// acctAuth = nilai auth turunan password (acctkey.go), satu-satunya bentuk password yang bisa dipasang di acctBody.
// Tipe tersendiri supaya password asli (string) tidak ikut terkirim tanpa sengaja; pembuatnya hanya acctDerive.
type acctAuth string

func acctDerive(email, pw string) (auth acctAuth, devKey string) {
	a, d := proto.AcctSecrets(email, pw)
	return acctAuth(a), d
}

// acctBody = isi permintaan akun ke hub (acctIn di accounts.go), AcctRep = jawabannya.
type acctBody struct {
	Email    string   `json:"email,omitempty"`
	Password acctAuth `json:"password,omitempty"`
	New      acctAuth `json:"new,omitempty"`
	Code     string   `json:"code,omitempty"`
	Reset    string   `json:"reset,omitempty"` // forgot: tiket dari forgot/check, pengganti kodenya
	ID       string   `json:"id,omitempty"`    // PC ini, pemilik token yang diminta (forPC di accttoken.go); hub lama mengabaikannya

	// masuk dengan Google (googleapp.go)
	Flow   string `json:"flow,omitempty"`
	Secret string `json:"secret,omitempty"`
	Ticket string `json:"ticket,omitempty"`
	App    string `json:"app,omitempty"`
	Name   string `json:"name,omitempty"`
	Port   string `json:"port,omitempty"`
	Hub    string `json:"hub,omitempty"`
	Aim    string `json:"aim,omitempty"`
	Lang   string `json:"lang,omitempty"`
	Create string `json:"create,omitempty"`
}

// acctCall = satu permintaan akun ke hub: balasan, kode HTTP, dan galat jaringan. body kosong = tanpa isi.
func acctCall(hub, path string, body acctBody, token string) (proto.AcctRep, int, error) {
	var b any
	if body != (acctBody{}) {
		b = body
	}
	var out proto.AcctRep
	code, err := proto.AcctDo(http.MethodPost, hub, path, b, token, &out)
	return out, code, err
}

// AcctLocal = pelayan /api/local/account dan /api/local/account/devices. hub = alamat hub akun atau pesan galat; edit
// menjalankan f atas akun yang tersimpan di PC ini tanpa disela perubahan lain, dan bila f menjawab true menyimpan
// hasilnya lalu mendaftarkan ulang PC ini ke hub. NewPw dipegang selama password baru dibuat, akunnya dihapus, atau akunnya
// ditinggalkan (Keluar) dari PC ini (lihat drop).
type AcctLocal struct {
	Hub   func() (addr, msg string)
	Edit  func(f func(*proto.AcctSess) bool)
	Gone  func(why string)       // akunnya dicabut dari tempat lain, bukan keluar di PC ini (Config.StayOnHub); dipanggil di dalam edit
	At    func(hub string) bool  // hub masih alamat hub PC ini; dipanggil di dalam edit. nil = tidak diperiksa
	Late  func(l proto.AcctLeft) // catat pesan keluar yang tidak sampai ke hub (acctleft.go); dipanggil di dalam edit, yang menyimpannya
	NewPw *sync.Mutex
	Pc    string                  // ID PC ini
	Wake  func(tok string) string // kunci bangun PC ini (Config.WakeKeys) selama token akunnya masih tok; selain itu ""
	G     *GoogleApp              // masuk dengan Google (googleapp.go); nil = tidak ada, mis. host tanpa jendela
}

func (a AcctLocal) Get() (s proto.AcctSess) {
	a.Edit(func(cur *proto.AcctSess) bool { s = *cur; return false })
	return s
}

func (a AcctLocal) Set(s proto.AcctSess) {
	a.Edit(func(cur *proto.AcctSess) bool { *cur = s; return true })
}

// Drop: hub menolak token tok (401) atau mengabari bahwa token itu dicabut, jadi PC ini keluar dari akun, kecuali akun
// yang tersimpan sudah memakai token lain. Membuat password baru di PC ini mencabut token lamanya di hub; permintaan yang
// waktu itu masih di jalan dijawab 401 sesudah sesi barunya tersimpan, dan jawaban itu tidak boleh menghapusnya. Kabar
// yang datang sebelum sesi barunya tersimpan menunggu di NewPw, supaya PC itu tidak keluar sebentar lalu masuk lagi.
//
// hub = yang menolaknya. Jawaban dari alamat lama yang tiba sesudah alamat hubnya diganti tidak berarti apa pun bagi hub yang baru;
// hub itu ditanya sendiri. why = sebabnya menurut hub (AcctExpired, AcctEnded, atau kosong).
func (a AcctLocal) Drop(tok, hub, why string) {
	a.NewPw.Lock()
	defer a.NewPw.Unlock()
	a.Edit(func(cur *proto.AcctSess) bool {
		if cur.Token != tok || a.At != nil && !a.At(hub) {
			return false
		}
		log.Printf("akses akun PC ini dicabut di hub (sebab menurut hub: %q): keluar dari akun", why)
		*cur = proto.AcctSess{}
		if a.Gone != nil {
			a.Gone(why)
		}
		return true
	})
}

// state: hasKey=false tanpa bare berarti masuk sejak sebelum ada kunci perangkat. Di hub, akunnya masih bentuk lama (setiap jalan
// ke bentuk sekarang mencabut token lama), jadi masuk ulang dengan password yang benar pun ditolak: halaman menawarkan
// password baru lewat kode email. bare = masuk lewat Google tanpa password akun: kuncinya memang belum pernah ada di PC ini.
// google dan noPw (akunnya belum punya password akun) menurut jawaban hub terakhir. Ketiganya hanya ditulis bila benar.
func (a AcctLocal) state() map[string]any {
	s := a.Get()
	m := map[string]any{"loggedIn": s.Token != "", "email": s.Email, "hasKey": s.Key != ""}
	if s.Key == "" && proto.BareToken(s.Token) {
		m["bare"] = true
	}
	google, noPw := a.G.waysFor(s.Token)
	if google {
		m["google"] = true
	}
	if noPw {
		m["noPw"] = true
	}
	return m
}

// Serve: GET[?check=1] = status (check memastikan token masih berlaku di server; google=1 menambah googleOn: hub ini menerima masuk
// dengan Google); POST {action: login|register|logout|password|delete|forgot|pakew|pair|unpair, ...}, dan yang di serveGoogle.
func (a AcctLocal) Serve(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		common.WriteJSON(w, map[string]string{"error": msg})
	}
	cur := a.Get()
	if r.Method == http.MethodGet {
		if r.URL.Query().Get("check") == "1" {
			a.Verify()
		}
		out := a.state()
		if r.URL.Query().Get("google") == "1" && a.G != nil {
			if hub, msg := a.Hub(); msg != "" {
				out["googleOn"] = false
			} else if on, known := a.G.hubHas(hub); known { // hub yang tidak menjawab: halamannya memakai yang terakhir diketahui
				out["googleOn"] = on
			}
		}
		common.WriteJSON(w, out)
		return
	}
	var in struct{ Action, Email, Password, New, Code, Reset, ID, Kind, Name, Create, Aim, Lang string }
	if json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&in) != nil {
		fail(400, "Data tidak terbaca")
		return
	}
	if a.serveGoogle(w, in.Action, in.Password, in.Create, in.Aim, in.Lang) {
		return
	}
	switch in.Action {
	case "pakew":
		// w untuk membuktikan "akun yang sama" ke PC lain (pake.go). Yang keluar hanya w khusus ID itu,
		// bukan kunci perangkatnya; hanya halaman aplikasi di PC ini yang bisa meminta (LocalOnly).
		id := strings.ReplaceAll(in.ID, " ", "")
		if !common.IdRe.MatchString(id) {
			fail(400, "ID tidak valid")
			return
		}
		if cur.Token == "" || cur.Key == "" {
			common.WriteJSON(w, map[string]string{"w": ""})
			return
		}
		common.WriteJSON(w, map[string]string{"w": proto.PakeWHex("acct", id, cur.Key)})
	case "logout":
		// Pemeriksaan token PC ini sendiri (verify) bisa dijawab 401 begitu hub mencabutnya. Jawaban itu menunggu (lihat
		// drop): keluar di sini bukan pencabutan dari tempat lain, dan simpanannya tetap satu kali.
		a.G.drop()
		a.NewPw.Lock()
		defer a.NewPw.Unlock()
		cur = a.Get()            // password baru yang tadi masih dibuat sudah mengganti tokennya: yang ditinggalkan token yang baru
		var left *proto.AcctLeft // pesan keluar yang tidak sampai; keluar lokal tetap jalan
		if cur.Token != "" {
			if hub, msg := a.Hub(); msg == "" {
				var out struct{ OK bool }
				if code, err := proto.AcctDo(http.MethodPost, hub, "logout", nil, cur.Token, &out); err != nil || code != http.StatusOK || !out.OK {
					l := proto.NewLeft(hub, cur.Token, time.Now().Unix())
					left = &l
				}
			}
		}
		// Satu kali simpan untuk keduanya. Tiap simpan disinkronkan sendiri ke layanan SYSTEM, dan sinkron yang datang
		// selagi agen sibuk hilang: simpanan antara yang masih berisi akun bisa tertinggal di host.json, lalu host
		// SYSTEM masuk lagi ke akun yang sudah ditinggalkan.
		a.Edit(func(s *proto.AcctSess) bool {
			*s = proto.AcctSess{}
			if left != nil && a.Late != nil {
				a.Late(*left)
			}
			return true
		})
		common.WriteJSON(w, a.state())
	case "login", "register":
		hub, msg := a.Hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		if in.Action == "register" {
			if e := proto.AcctPwRule(in.Password); e != "" {
				fail(400, e)
				return
			}
		}
		auth, devKey := acctDerive(in.Email, in.Password)
		out, code, err := acctCall(hub, in.Action, acctBody{Email: in.Email, Password: auth, ID: a.Pc}, "")
		switch {
		case err != nil:
			fail(502, acctNoHub)
		case in.Action == "login" && code == http.StatusUnauthorized:
			fail(code, AcctBadLogin)
		case code != http.StatusOK || out.Token == "":
			fail(code, out.Reason(code, "Server di alamat itu belum mendukung akun FarGrip"))
		default:
			a.G.drop()
			a.Set(proto.AcctSess{Email: out.Email, Token: out.Token, Key: devKey})
			common.WriteJSON(w, a.state())
		}
	case "password", "delete": // ganti password / hapus akun (butuh password sekarang)
		if cur.Token == "" {
			fail(401, "Kamu belum masuk akun")
			return
		}
		hub, msg := a.Hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		var body acctBody
		var newKey string
		if in.Action == "password" {
			if e := proto.AcctPwRule(in.New); e != "" {
				fail(400, e)
				return
			}
			body.New, newKey = acctDerive(cur.Email, in.New)
			body.ID = a.Pc
		}
		proof := in.Password == "" && a.G.proof(tripSure, &body) // akun tanpa password akun: pemiliknya dipastikan lewat Google
		if !proof && in.Password == "" {                         // terlalu lama ditinggalkan sesudah dipastikan
			fail(proto.GoogleSays[proto.GoogleExpired].Code, proto.GoogleSays[proto.GoogleExpired].Msg)
			return
		}
		if !proof {
			body.Password, _ = acctDerive(cur.Email, in.Password)
		}
		a.NewPw.Lock()
		defer a.NewPw.Unlock()
		out, code, err := acctCall(hub, in.Action, body, cur.Token)
		switch {
		case err != nil:
			fail(502, acctNoHub)
			return
		case code == http.StatusForbidden && out.Error != "" && !proof: // dari hub, bukan 403 dari proxy di depannya
			fail(code, AcctBadPw)
			return
		case code != http.StatusOK:
			fail(code, out.Reason(code, "Server di alamat itu belum mendukung fitur ini"))
			return
		}
		if proof {
			a.G.drop()
		}
		if in.Action == "delete" {
			a.Set(proto.AcctSess{})
		} else if out.Token != "" {
			// semua PC lain di akun ini ikut keluar (token dicabut hub) dan mendapat kunci baru saat masuk lagi; password yang
			// pertama (proof) tidak mengeluarkan siapa pun
			google, _ := a.G.waysFor(cur.Token)
			a.G.learn(out.Token, google, false)
			a.Set(proto.AcctSess{Email: cur.Email, Token: out.Token, Key: newKey})
		}
		common.WriteJSON(w, a.state())
	case "forgot": // lupa password: {email} = kirim kode; {email, code} = periksa kodenya; {email, reset, new} = password baru (lalu langsung masuk)
		hub, msg := a.Hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		no := func(code int, out proto.AcctRep) {
			w.WriteHeader(code)
			common.WriteJSON(w, map[string]string{"error": out.Reason(code, "Server di alamat itu belum mendukung lupa password"), "why": out.Why})
		}
		if in.Code != "" && in.New == "" {
			out, code, err := acctCall(hub, "forgot/check", acctBody{Email: in.Email, Code: in.Code}, "")
			switch {
			case err != nil:
				fail(502, acctNoHub)
			case code == http.StatusNotFound || code == http.StatusMethodNotAllowed: // hub sebelum 0.3.2: kodenya diperiksa nanti, bersama password barunya
				common.WriteJSON(w, map[string]bool{"later": true})
			case code != http.StatusOK:
				no(code, out)
			case out.Reset == "":
				fail(502, "Jawaban server tidak sah")
			default:
				common.WriteJSON(w, map[string]string{"reset": out.Reset})
			}
			return
		}
		body := acctBody{Email: in.Email, Code: in.Code, Reset: in.Reset}
		var newKey string
		if in.Code != "" || in.Reset != "" {
			if e := proto.AcctPwRule(in.New); e != "" {
				fail(400, e)
				return
			}
			body.New, newKey = acctDerive(in.Email, in.New)
			body.ID = a.Pc
			if t := a.G.trip(); strings.EqualFold(t.email, strings.TrimSpace(in.Email)) { // akun Google yang tadi mau disambungkan
				a.G.proof(tripLink, &body)
			}
			a.NewPw.Lock()
			defer a.NewPw.Unlock()
		}
		out, code, err := acctCall(hub, "forgot", body, "")
		switch {
		case err != nil:
			fail(502, acctNoHub)
		case code != http.StatusOK:
			no(code, out)
		case out.Token != "":
			a.G.drop()
			a.G.learn(out.Token, out.Google, false)
			a.Set(proto.AcctSess{Email: out.Email, Token: out.Token, Key: newKey})
			st := a.state()
			if out.Cut {
				st["cut"] = true
			}
			common.WriteJSON(w, st)
		default:
			common.WriteJSON(w, map[string]bool{"sent": true})
		}
	case "pair", "unpair": // tautan untuk memasangkan HP atau penjaga {kind, name, id}, atau mengeluarkannya {id} (bangun.go)
		if cur.Token == "" {
			fail(401, "Kamu belum masuk akun")
			return
		}
		hub, msg := a.Hub()
		if msg != "" {
			fail(400, msg)
			return
		}
		var ring wake.WakeRing
		if a.Wake != nil {
			ring = wake.OpenRing(a.Wake(cur.Token))
		}
		if in.Action == "pair" && proto.BareToken(cur.Token) { // tanpa kunci akun tidak ada PC yang menandatangani atau memeriksa perintahnya
			fail(409, "HP dan penjaga hanya bisa dipakai akun yang punya password akun. Buat, atau masukkan, password akun di menu akun dulu.")
			return
		}
		if in.Action == "pair" && in.Kind == proto.WakerGuard && len(ring) == 0 {
			if cur.Key == "" {
				fail(409, "Akunmu dari FarGrip versi lama, jadi penjaga belum bisa memeriksa perintahnya. Pilih \"Buat password akun baru\" di menu akun dulu.")
			} else {
				fail(409, "Kunci untuk penjaga sedang disiapkan. Tunggu sekitar satu menit, lalu coba lagi.")
			}
			return
		}
		var out wake.PairRep
		code, err := proto.AcctDo(http.MethodPost, hub, in.Action, map[string]string{"kind": in.Kind, "name": in.Name, "id": in.ID}, cur.Token, &out)
		switch {
		case err != nil:
			fail(502, acctNoHub)
		case code != http.StatusOK:
			fail(code, proto.AcctRep{Error: out.Error}.Reason(code, "Server FarGrip-mu masih versi lama. Perbarui server dulu untuk memakai HP atau penjaga."))
		case in.Action == "unpair":
			common.WriteJSON(w, map[string]bool{"ok": true})
		case !proto.PairCodeRe.MatchString(out.Code) || (out.Kind == proto.WakerGuard) != (in.Kind == proto.WakerGuard):
			// kodenya masuk ke tautan: hub tidak boleh menyelipkan paruh kuncinya sendiri di sana, dan paruh kunci akun ini
			// hanya untuk tautan penjaga
			fail(502, "Jawaban server tidak sah")
		default:
			common.WriteJSON(w, map[string]any{"link": wake.PairLink(hub, out, ring), "kind": out.Kind, "name": out.Name, "minutes": out.Minutes})
		}
	default:
		fail(400, "Aksi tidak dikenal")
	}
}

// Devices: GET = daftar mesin milik akun ini (online, jumlah sesi) dari hub; POST {id} = hapus mesin itu dari akun.
// loggedIn=false di jawabannya berarti PC ini tidak masuk akun (lagi). guards = HP dan penjaga akun itu (bangun.go); null
// berarti hubnya versi lama dan harus diperbarui dulu.
func (a AcctLocal) Devices(w http.ResponseWriter, r *http.Request) {
	var body any
	if r.Method == http.MethodPost {
		var in struct{ ID string }
		json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in)
		body = in
	}
	for {
		tok := a.Get().Token
		if tok == "" {
			common.WriteJSON(w, map[string]any{"devices": []any{}, "loggedIn": false})
			return
		}
		hub, msg := a.Hub()
		if msg != "" {
			w.WriteHeader(400)
			common.WriteJSON(w, map[string]string{"error": msg})
			return
		}
		var out struct {
			Devices []any  `json:"devices"`
			Guards  []any  `json:"guards"`
			Why     string `json:"why,omitempty"`
		}
		code, err := proto.AcctDo(r.Method, hub, "devices", body, tok, &out)
		if err != nil {
			w.WriteHeader(502)
			common.WriteJSON(w, map[string]string{"error": "Server FarGrip tidak bisa dihubungi"})
			return
		}
		if code == http.StatusUnauthorized {
			a.Drop(tok, hub, out.Why)
			continue // sekarang belum masuk, atau tokennya baru diganti di PC ini: tanya lagi dengan yang baru
		}
		if code != http.StatusOK { // mis. 502 dari proxy hub yang mati: daftar lama halaman tetap dipakai, dan mesinnya belum terhapus
			w.WriteHeader(502)
			common.WriteJSON(w, map[string]string{"error": proto.AcctRep{}.Reason(code, "server itu belum mendukungnya")})
			return
		}
		if out.Devices == nil {
			out.Devices = []any{}
		}
		common.WriteJSON(w, out)
		return
	}
}
