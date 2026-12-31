package account

// Masuk dengan Google di sisi aplikasi Windows; sisi hub di google.go. Google menolak halamannya di dalam WebView, jadi halamannya
// terbuka di browser bawaan PC ini. Hasilnya kembali lewat 127.0.0.1 ke proses ini, yang memegang rahasia permintaannya. Tanpa
// ketergantungan Windows, supaya semuanya diuji di Linux (googleapp_test.go).

import (
	"cmp"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

// GoogleApp = yang dibutuhkan masuk dengan Google dari aplikasinya, dan permintaan yang sedang ditunggu (satu pada satu waktu).
type GoogleApp struct {
	Port int              // server lokal aplikasi ini
	Name string           // nama PC ini, untuk halaman persetujuan di browser
	Open func(url string) // buka alamat di browser bawaan
	Show func()           // jendela aplikasi ke depan; nil = tidak ada

	mu  sync.Mutex
	ask *googleTrip
	run int // naik tiap kali permintaan dimulai atau ditinggalkan: jawaban hub yang terlambat dikenali darinya
	// ways = cara masuk akun yang sedang masuk (ways di google.go) menurut jawaban hub terakhir, untuk token waysOf
	waysOf       string
	google, noPw bool
	// on = onHub menerima masuk dengan Google, menurut /api/version-nya pada onAt
	onHub string
	on    bool
	onAt  time.Time
}

// Keadaan googleTrip, juga untuk halamannya (acctDialog di shell.js).
const (
	tripWait = "wait" // browsernya belum kembali
	tripBusy = "busy" // sudah kembali; hub sedang ditanya
	tripNew  = "new"  // belum ada akun FarGrip: menunggu disetujui
	tripLink = "link" // email itu sudah punya akun FarGrip: menunggu password akunnya
	tripSure = "sure" // pemilik akunnya sudah dipastikan
	tripDone = "done" // sudah masuk
	tripFail = "fail"
)

type googleTrip struct {
	hub, url             string
	flow, secret, ticket string
	code, lang           string
	create               bool
	step, email, err     string
	noPw                 bool // tripLink: akun itu belum punya password akun, jadi jalannya kode email
	at                   time.Time
}

// googleRep = jawaban hub di jalur Google.
type googleRep struct {
	Flow, Secret, Code, URL string // google/start
	Step, Email, Token      string // google/finish
	Google, NoPw            bool
	Error, Why              string
}

func (r googleRep) reason(code int) string {
	return proto.AcctRep{Error: r.Error}.Reason(code, "Server di alamat itu belum menerima masuk dengan Google")
}

// hubHas: hub itu menerima masuk dengan Google; known=false bila hubnya tidak menjawab. Yang belum pernah ditanya, atau sudah lama,
// ditanyakan sekarang.
func (g *GoogleApp) hubHas(hub string) (on, known bool) {
	g.mu.Lock()
	if g.onHub == hub && time.Since(g.onAt) < 10*time.Minute {
		defer g.mu.Unlock()
		return g.on, true
	}
	g.mu.Unlock()
	var v struct{ Google string }
	c := &http.Client{Timeout: 5 * time.Second, Transport: proto.AcctClient.Transport}
	ok := getJSON(c, hub+"/api/version", &v)
	g.mu.Lock()
	defer g.mu.Unlock()
	if ok {
		g.onHub, g.on, g.onAt = hub, v.Google != "", time.Now()
	}
	return v.Google != "", ok
}

// learn mencatat cara masuk akun bertoken tok.
func (g *GoogleApp) learn(tok string, google, noPw bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.waysOf, g.google, g.noPw = tok, google, noPw
}

func (g *GoogleApp) waysFor(tok string) (google, noPw bool) {
	if g == nil || tok == "" {
		return false, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waysOf != tok {
		return proto.BareToken(tok), false
	}
	return g.google, g.noPw
}

// trip = salinan permintaan yang sedang ditunggu; step kosong = tidak ada.
func (g *GoogleApp) trip() (t googleTrip) {
	if g == nil {
		return t
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ask != nil && g.ask.step != tripDone && time.Since(g.ask.at) > proto.GoogleLife { // hub pun sudah melupakannya
		g.ask.end(proto.GoogleSays[proto.GoogleExpired].Msg)
	}
	if g.ask != nil {
		t = *g.ask
	}
	return t
}

func (t *googleTrip) end(msg string) { t.step, t.err = tripFail, msg }

// set mengganti keadaan permintaan flow; yang sementara itu dibatalkan atau diganti permintaan lain dibiarkan.
func (g *GoogleApp) set(flow string, f func(*googleTrip)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ask != nil && g.ask.flow == flow {
		f(g.ask)
	}
}

// drop meninggalkan permintaannya, juga yang jawaban hubnya masih ditunggu (googleStart): browsernya tidak jadi dibuka.
func (g *GoogleApp) drop() (run int) {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ask = nil
	g.run++
	return g.run
}

// proof menambahkan bukti dari permintaan yang sudah sampai di step itu ke body; false = tidak ada.
func (g *GoogleApp) proof(step string, body *acctBody) bool {
	t := g.trip()
	if t.step == "" || t.step != step {
		return false
	}
	body.Flow, body.Secret, body.Ticket = t.flow, t.secret, t.ticket
	return true
}

// view = keadaan permintaannya untuk halaman aplikasi. Rahasia dan tiketnya tidak pernah ikut.
func (a AcctLocal) googleView() map[string]any {
	t := a.G.trip()
	m := map[string]any{"step": t.step}
	switch t.step {
	case tripWait, tripBusy:
		m["code"] = t.code
	case tripNew:
		m["email"] = t.email
	case tripLink:
		m["email"], m["noPw"] = t.email, t.noPw
	case tripFail:
		m["error"] = t.err
	case tripDone:
		for k, v := range a.state() {
			m[k] = v
		}
	}
	return m
}

// googleLink: alamat yang boleh dibuka di browser: halaman /google hub itu sendiri untuk permintaan ini, lewat HTTPS. Hub yang jahat
// tidak bisa menyuruh PC ini membuka yang lain.
func googleLink(s, flow string) bool {
	u, err := url.Parse(s)
	return err == nil && proto.FlowRe.MatchString(flow) && common.SecureHub(u) && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Path == "/google/"+flow &&
		u.String() == s && !strings.ContainsAny(s, " \"'\\")
}

// googleStart: tombolnya ditekan. aim = AimSure untuk memastikan pemilik akun yang sedang masuk.
func (a AcctLocal) googleStart(create bool, aim, lang string) (msg string) {
	hub, msg := a.Hub()
	if msg != "" {
		return msg
	}
	run := a.G.drop() // yang sebelumnya diganti yang ini
	body := acctBody{App: proto.AskApp, Name: a.G.Name, Port: strconv.Itoa(a.G.Port), Hub: common.HubName(hub), Aim: aim, Lang: lang}
	tok := ""
	if aim == proto.AimSure {
		tok = a.Get().Token
	}
	var out googleRep
	code, err := proto.AcctDo(http.MethodPost, hub, "google/start", body, tok, &out)
	switch {
	case err != nil:
		return acctNoHub
	case code != http.StatusOK:
		return out.reason(code)
	case !googleLink(out.URL, out.Flow) || out.Secret == "":
		return "Jawaban server tidak sah"
	}
	a.G.mu.Lock()
	late := a.G.run != run // dibatalkan, atau sudah masuk dengan cara lain, selagi hub ditanya
	if !late {
		a.G.ask = &googleTrip{hub: hub, url: out.URL, flow: out.Flow, secret: out.Secret, code: out.Code, lang: lang, create: create, step: tripWait, at: time.Now()}
	}
	a.G.mu.Unlock()
	if !late {
		a.G.Open(out.URL)
	}
	return ""
}

// googleGo menyelesaikan permintaannya di hub sejauh mungkin; pw = password akun yang diketik (tripLink). Pesannya kosong bila langkah
// berikutnya sudah tercatat, juga bila itu tripFail.
func (a AcctLocal) googleGo(t googleTrip, pw string) (msg string) {
	body := acctBody{Flow: t.flow, Secret: t.secret, Ticket: t.ticket, ID: a.Pc}
	if t.create {
		body.Create = "1"
	}
	key := ""
	if pw != "" {
		body.Password, key = acctDerive(t.email, pw)
	}
	var out googleRep
	code, err := proto.AcctDo(http.MethodPost, t.hub, "google/finish", body, "", &out)
	switch {
	case err != nil:
		msg = acctNoHub
	case pw != "" && code == http.StatusUnauthorized:
		msg = AcctBadPw
	case code != http.StatusOK:
		msg = out.reason(code)
	case out.Token != "":
		if a.G.trip().flow != t.flow { // dibatalkan selagi hub ditanya: tokennya tidak dipakai
			proto.AcctDo(http.MethodPost, t.hub, "logout", nil, out.Token, &struct{}{})
			return ""
		}
		a.G.learn(out.Token, true, out.NoPw)
		a.Set(proto.AcctSess{Email: out.Email, Token: out.Token, Key: key})
		a.G.set(t.flow, func(q *googleTrip) { q.step = tripDone })
		return ""
	case out.Step == tripNew || out.Step == tripLink || out.Step == tripSure:
		a.G.set(t.flow, func(q *googleTrip) { q.step, q.email, q.noPw = out.Step, out.Email, out.NoPw })
		return ""
	default:
		msg = "Jawaban server tidak sah"
	}
	if (t.step == tripNew || t.step == tripLink) && out.Why == "" { // password salah, atau server sedang sibuk: masih bisa dicoba lagi
		return msg
	}
	a.G.set(t.flow, func(q *googleTrip) { q.end(msg) })
	return ""
}

// GoogleBack (GET /google/{flow}/{ticket}?hub=, dari browser di PC ini) menerima tiketnya, lalu mengembalikan browsernya ke halaman hub,
// yang mengatakan apa langkah berikutnya. Situs mana pun bisa menyuruh browser membuka alamat ini, tetapi tidak tahu nomor permintaannya.
// hub = yang memberikan tiketnya. Tiket hub lain tidak pernah sampai ke hub aplikasi ini: hub ini yang meneruskan permintaannya ke sana,
// supaya bisa ikut masuk ke akun orangnya di hub itu.
func (a AcctLocal) GoogleBack(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	flow, ticket, t := r.PathValue("flow"), r.PathValue("ticket"), a.G.trip()
	twice := t.step == tripBusy && t.ticket == ticket // tombol di browsernya ditekan dua kali
	if a.G == nil || !common.IsLoopback(r) || host != "127.0.0.1" || t.step == "" || t.step == tripBusy && !twice || !proto.TicketRe.MatchString(ticket) ||
		subtle.ConstantTimeCompare([]byte(flow), []byte(t.flow)) != 1 {
		http.Error(w, "Permintaan masuk ini tidak ditunggu lagi. Kembali ke FarGrip, lalu mulai lagi dari tombol Google.\n"+
			"This sign-in is no longer expected. Go back to FarGrip and start again from the Google button.", http.StatusNotFound)
		return
	}
	from := common.HubName(r.URL.Query().Get("hub"))
	switch {
	case twice: // hasil yang pertama ditunggu, paling lama selama hub ditanya
		for end := time.Now().Add(proto.AcctClient.Timeout + time.Second); a.G.trip().step == tripBusy && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
		}
	case t.step == tripDone:
	case from == "" || from != common.HubName(t.hub):
		msg := "Masuk dibatalkan: jawabannya dari server " + cmp.Or(from, "lain") + ", bukan dari server yang dipakai FarGrip ini (" + common.HubName(t.hub) + ")."
		log.Print("google: " + msg)
		a.G.set(flow, func(q *googleTrip) { q.end(msg) })
	default:
		t.ticket = ticket
		a.G.set(flow, func(q *googleTrip) { q.ticket, q.step = ticket, tripBusy })
		a.googleGo(t, "")
	}
	if a.G.Show != nil {
		a.G.Show()
	}
	to := "gagal"
	switch a.G.trip().step {
	case tripDone, tripSure:
		to = "selesai"
	case tripNew, tripLink:
		to = "lanjut"
	}
	http.Redirect(w, r, strings.TrimSuffix(t.url, "/"+flow)+"?l="+t.lang+"#"+to, http.StatusSeeOther)
}

// serveGoogle melayani aksi halaman yang hanya ada untuk Google; false = bukan salah satunya.
//
//	google        mulai: buka browser. {create, aim, lang}
//	google-open   buka browsernya sekali lagi untuk permintaan yang sama
//	google-state  sampai di mana
//	google-go     lanjutkan sesudah tripNew {create} atau tripLink {password}
//	google-stop   batal
//	unlock        {password}: masukkan password akun di PC yang masuk lewat Google, supaya PC ini memegang kunci akunnya
//	google-cut    {password}: putuskan Google dari akunnya
func (a AcctLocal) serveGoogle(w http.ResponseWriter, action, pw, create, aim, lang string) bool {
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		common.WriteJSON(w, map[string]string{"error": msg})
	}
	switch action {
	case "google", "google-open", "google-state", "google-go", "google-stop", "google-cut", "unlock":
		if a.G == nil {
			fail(400, "Aksi tidak dikenal")
			return true
		}
	default:
		return false
	}
	switch action {
	case "google":
		if lang != "id" {
			lang = "en"
		}
		if aim != proto.AimSure {
			aim = ""
		}
		if msg := a.googleStart(create != "", aim, lang); msg != "" {
			fail(502, msg)
			return true
		}
	case "google-open":
		if t := a.G.trip(); t.step == tripWait && time.Since(t.at) > proto.GoogleWait {
			a.G.set(t.flow, func(q *googleTrip) { q.end(proto.GoogleSays[proto.GoogleExpired].Msg) })
		} else if t.step == tripWait {
			a.G.Open(t.url)
		}
	case "google-stop":
		a.G.drop()
	case "google-go":
		t := a.G.trip()
		if t.step == tripLink && pw == "" || t.step != tripNew && t.step != tripLink {
			break
		}
		t.create = t.create || create != ""
		if msg := a.googleGo(t, pw); msg != "" {
			fail(401, msg)
			return true
		}
	case "unlock", "google-cut":
		if msg := a.unlock(pw, action == "google-cut"); msg != "" {
			fail(403, msg)
			return true
		}
		common.WriteJSON(w, a.state())
		return true
	}
	common.WriteJSON(w, a.googleView())
	return true
}

// unlock memasukkan password akun di PC yang masuk lewat Google: hub memberi token baru, dan PC ini memegang kunci akunnya. cut =
// sekalian memutus Google dari akunnya; PC yang sudah memegang kunci langsung ke sana.
func (a AcctLocal) unlock(pw string, cut bool) (msg string) {
	hub, msg := a.Hub()
	if msg != "" {
		return msg
	}
	cur := a.Get()
	if cur.Token == "" {
		return "Kamu belum masuk akun"
	}
	auth, key := acctDerive(cur.Email, pw)
	if cur.Key == "" {
		out, code, err := acctCall(hub, "login", acctBody{Email: cur.Email, Password: auth, ID: a.Pc}, "")
		switch {
		case err != nil:
			return acctNoHub
		case code == http.StatusUnauthorized:
			return AcctBadPw
		case code != http.StatusOK || out.Token == "":
			return out.Reason(code, "Server di alamat itu belum mendukung akun FarGrip")
		}
		a.G.learn(out.Token, true, false)
		a.Set(proto.AcctSess{Email: out.Email, Token: out.Token, Key: key})
		proto.AcctDo(http.MethodPost, hub, "logout", nil, cur.Token, &struct{}{}) // yang lama tidak dipakai lagi; kalau gagal ia habis sendiri
		cur.Token = out.Token
	}
	if !cut {
		return ""
	}
	out, code, err := acctCall(hub, "google/cut", acctBody{Password: auth}, cur.Token)
	switch {
	case err != nil:
		return acctNoHub
	case code == http.StatusForbidden && out.Error != "":
		return AcctBadPw
	case code != http.StatusOK:
		return out.Reason(code, "Server di alamat itu belum mendukung fitur ini")
	}
	a.G.learn(cur.Token, false, false)
	return ""
}

// getJSON mengambil jawaban JSON dari url ke into; false = tidak terjangkau, bukan 200, atau bukan JSON.
func getJSON(c *http.Client, url string, into any) bool {
	resp, err := c.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(into) == nil
}
