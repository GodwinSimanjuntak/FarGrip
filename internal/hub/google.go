package hub

// Masuk akun dengan Google (OpenID Connect) di hub.
//
// Google hanya menjawab satu hal: siapa yang memakai browser itu, yaitu nomor akun Google dan emailnya. Kunci akun (acctkey.go) tetap
// diturunkan dari password akun, jadi yang masuk lewat Google tidak memegangnya, dan hub tidak bisa memberikannya: PC di akunnya dibuka
// dengan password PC itu, sampai password akunnya dimasukkan di perangkat tersebut.
//
// Satu permintaan masuk (googleAsk) punya dua rahasia. Hub hanya menyimpan hash keduanya:
//   - rahasia peminta, hanya ada di perangkat yang menekan tombolnya;
//   - tiket, hanya ada di browser yang kembali dari Google. Dari sana ia hanya bisa sampai ke perangkat yang sama: tab itu sendiri,
//     127.0.0.1 untuk aplikasi Windows, atau fargrip:// untuk aplikasi Android.
// Token akun keluar bila keduanya ada. Yang mengirim tautan permintaannya sendiri ke orang lain memegang rahasianya, tetapi tidak pernah
// mendapat tiketnya; yang mengirim alamat hasil masuknya sendiri memberi tiket kepada orang yang tidak punya rahasianya. Halaman /google
// di browser juga menyebut nama perangkatnya dan kode yang sama dengan yang tampil di aplikasinya, dan menunggu orangnya setuju.
//
// Aplikasi Windows bisa diatur ke hub mana pun, juga hub jahat yang diam-diam meneruskan permintaannya ke hub ini untuk ikut masuk ke
// akun orangnya di sini. Karena itu tiketnya kembali bersama alamat hub yang memberikannya (googleAsk.back), dan aplikasinya hanya
// menyerahkannya ke hub dengan alamat itu.
//
// Akun FarGrip dikenali dari nomor akun Google (sub), bukan dari emailnya. Akun yang sudah ada dengan email yang sama tidak pernah
// disambungkan karena emailnya sama saja: pendaftaran dengan password tidak memeriksa pemilik emailnya, jadi yang membuatnya bisa orang
// lain. Buktinya password akun itu, atau kode lupa password yang dikirim ke email itu.

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/proto"
)

const (
	googleMax   = 5000 // permintaan yang ditunggu bersamaan (start)
	googleTries = 10   // rahasia atau tiket yang salah, atau kepergian ke Google, sebelum permintaannya dibuang

	googleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL = "https://oauth2.googleapis.com/token"
	GoogleBack     = "/api/account/google/callback" // didaftarkan di Google bersama alamat hubnya: tidak boleh berganti
)

// Peminta (acctIn.App): menentukan bagaimana browsernya kembali.
const (
	AskWeb = "web" // halaman hub ini di browser: tab yang sama

	askDroid = "droid" // aplikasi Android: fargrip:// di HP yang sama
)

// Sebab permintaannya gagal (why di jawabannya).

type googleHub struct {
	id, secret  string   // dari Google Cloud (BD_GOOGLE_ID, BD_GOOGLE_SECRET)
	Site        string   // alamat umum hub ini, tanpa garis miring di akhir
	Names       []string // semua alamat hub ini, termasuk site
	Auth, Token string   // alamat Google; diganti di tes
	client      *http.Client
	Now         func() time.Time
	busy        chan struct{} // pertanyaan ke Google yang sedang berjalan

	mu   sync.Mutex
	asks map[string]*googleAsk // kunci = googleAsk.flow
}

// googleAsk = satu permintaan masuk yang sedang ditunggu. Hanya di memori: hub yang dimulai ulang membatalkannya.
type googleAsk struct {
	flow, app  string
	name, lang string // nama perangkat peminta dan bahasanya, untuk halaman /google
	code       string // kode yang tampil di aplikasi dan di browser
	port       int    // AskApp
	hub        string // AskApp: alamat hub ini yang dipakai aplikasinya, salah satu dari googleHub.names
	owner      string // AimSure: akun yang pemiliknya harus dipastikan; kosong = masuk akun
	secret     string // hash rahasia peminta
	src        string // alamat peminta (LimitKey)
	born       time.Time
	trips      int // kali browsernya berangkat ke Google

	state, nonce, verifier string // perjalanan ke Google yang sedang berlaku; kosong = belum berangkat, atau sudah kembali
	ticket                 string // hash tiket browser yang kembali; kosong = belum kembali
	who                    googleWho
	why                    string // sebab gagalnya; kosong = berhasil
	tries                  int
	exp                    time.Time
}

// googleWho = jawaban Google.
type googleWho struct{ sub, email string }

// newGoogleHub: sites = alamat umum hub ini, yang bersama GoogleBack didaftarkan di Google sebagai alamat baliknya, lalu alamat lain hub
// ini yang masih dipakai aplikasi, mis. yang lama. Semuanya selalu dari setelan, tidak pernah dari header Host: hub jahat yang meneruskan
// permintaan ke sini bisa mengisi header itu semaunya.
func newGoogleHub(id, secret, sites string) (*googleHub, error) {
	var names []string
	for _, s := range strings.Fields(strings.ReplaceAll(sites, ",", " ")) {
		u, err := url.Parse(s)
		if err != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || common.HubName(s) == "" {
			return nil, fmt.Errorf("alamat umum hub harus https://, mis. https://desk.domainmu.com (sekarang %q)", s)
		}
		names = append(names, common.HubName(s))
	}
	switch {
	case names == nil:
		return nil, errors.New("isi alamat umum hub ini (-site), mis. https://desk.domainmu.com")
	case id == "" || secret == "":
		return nil, errors.New("isi keduanya: ID klien dan rahasianya")
	}
	return &googleHub{id: id, secret: secret, Site: names[0], Names: names, Auth: googleAuthURL, Token: googleTokenURL, Now: time.Now,
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		busy:   make(chan struct{}, 8), asks: map[string]*googleAsk{}}, nil
}

// ---------------- permintaan yang ditunggu ----------------

// askCode = kode pembanding, mis. "K7F-3QX", tanpa huruf dan angka yang mirip satu sama lain. Bukan rahasia.
func askCode() string {
	const set = "ABCDEFGHJKMNPQRTUVWXY346789"
	b := make([]byte, 6)
	rand.Read(b)
	for i := range b {
		b[i] = set[int(b[i])%len(set)]
	}
	return string(b[:3]) + "-" + string(b[3:])
}

// start mencatat permintaan a. Bila sudah penuh, yang dibuang milik alamat yang paling banyak menunggu, jadi satu alamat tidak bisa
// mengusir permintaan orang lain.
func (g *googleHub) start(a googleAsk) (flow, secret, code string) {
	flow, secret = common.RandHex(16), common.RandHex(32)
	g.mu.Lock()
	defer g.mu.Unlock()
	now, held := g.Now(), map[string]int{}
	a.flow, a.secret, a.code, a.born, a.exp = flow, proto.TokenKey(secret), askCode(), now, now.Add(proto.GoogleWait)
	for k, x := range g.asks {
		if x.exp.After(now) {
			held[x.src]++
		} else {
			delete(g.asks, k)
		}
	}
	if len(g.asks) >= googleMax {
		var out *googleAsk
		for _, x := range g.asks {
			if out == nil || held[x.src] > held[out.src] || held[x.src] == held[out.src] && x.exp.Before(out.exp) {
				out = x
			}
		}
		delete(g.asks, out.flow)
	}
	g.asks[flow] = &a
	return flow, secret, a.code
}

// known = salah satu alamat hub ini yang sama dengan s; "" = bukan alamat hub ini.
func (g *googleHub) known(s string) string {
	if s = common.HubName(s); slices.Contains(g.Names, s) {
		return s
	}
	return ""
}

// live = permintaan flow yang masih berlaku; nil = tidak ada (g.mu dipegang).
func (g *googleHub) live(flow string) *googleAsk {
	a := g.asks[flow]
	if a == nil || a.exp.After(g.Now()) {
		return a
	}
	delete(g.asks, flow)
	return nil
}

// leave = alamat Google untuk permintaan flow; "" = permintaannya tidak ada lagi. Bisa dipakai lagi selama permintaannya belum selesai,
// mis. sesudah dibatalkan di halaman Google, atau untuk memilih akun Google lain.
func (g *googleHub) leave(flow string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.live(flow)
	if a == nil {
		return ""
	}
	if a.state == "" {
		if a.trips++; a.trips > googleTries {
			delete(g.asks, flow)
			return ""
		}
		a.state, a.nonce, a.verifier = flow+common.RandHex(32), common.RandHex(32), common.RandHex(32)
	}
	sum := sha256.Sum256([]byte(a.verifier))
	q := url.Values{"client_id": {g.id}, "redirect_uri": {g.Site + GoogleBack}, "response_type": {"code"}, "scope": {"openid email"},
		"state": {a.state}, "nonce": {a.nonce}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"prompt": {"select_account"}, "hl": {a.lang}} // akunnya selalu dipilih sendiri: browsernya bisa dipakai beberapa orang
	if a.owner != "" {
		q.Set("login_hint", a.owner)
	}
	return g.Auth + "?" + q.Encode()
}

// landed mencocokkan state dari Google, sekali pakai; hasil = salinan permintaannya untuk ditanyakan ke Google.
func (g *googleHub) landed(state string) (googleAsk, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(state) != 96 {
		return googleAsk{}, false
	}
	a := g.live(state[:32])
	if a == nil || subtle.ConstantTimeCompare([]byte(a.state), []byte(state)) != 1 {
		return googleAsk{}, false
	}
	was := *a
	a.state, a.nonce, a.verifier = "", "", ""
	return was, true
}

// settle mencatat jawaban Google, dan memberi browser yang membawanya sebuah tiket baru; tiket sebelumnya tidak berlaku lagi.
func (g *googleHub) settle(flow string, who googleWho, why string) (ticket string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.live(flow)
	if a == nil {
		return ""
	}
	ticket = common.RandHex(32)
	a.ticket, a.who, a.why, a.tries, a.exp = proto.TokenKey(ticket), who, why, 0, g.Now().Add(proto.GoogleKnown)
	if last := a.born.Add(proto.GoogleLife); a.exp.After(last) {
		a.exp = last
	}
	return ticket
}

// match: rahasia yang diberikan cocok. Yang terlalu sering salah membuang permintaannya (g.mu dipegang).
func (g *googleHub) match(a *googleAsk, ticket string, secret *string) bool {
	ok := a.ticket != "" && subtle.ConstantTimeCompare([]byte(a.ticket), []byte(proto.TokenKey(ticket))) == 1
	if secret != nil {
		ok = subtle.ConstantTimeCompare([]byte(a.secret), []byte(proto.TokenKey(*secret))) == 1 && ok
	}
	if !ok {
		if a.tries++; a.tries >= googleTries {
			delete(g.asks, a.flow)
		}
	}
	return ok
}

// look = isi permintaan flow untuk browser yang memegang tiketnya.
func (g *googleHub) look(flow, ticket string) (googleAsk, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.live(flow)
	if a == nil || !g.match(a, ticket, nil) {
		return googleAsk{}, false
	}
	return *a, true
}

// take mengambil permintaannya untuk diselesaikan: perlu rahasia peminta dan tiket. Selama itu tidak ada yang lain yang bisa memakainya;
// yang belum selesai dikembalikan dengan put.
func (g *googleHub) take(in acctIn) (*googleAsk, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.live(in.Flow)
	if a == nil || !g.match(a, in.Ticket, &in.Secret) {
		return nil, false
	}
	delete(g.asks, a.flow)
	return a, true
}

func (g *googleHub) put(a *googleAsk) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a.exp.After(g.Now()) {
		g.asks[a.flow] = a
	}
}

// back = alamat yang membawa tiketnya dari halaman /google ke aplikasi peminta di perangkat yang sama.
func (a googleAsk) back(ticket string) string {
	switch a.app {
	case proto.AskApp:
		return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(a.port)) + "/google/" + a.flow + "/" + ticket + "?hub=" + url.QueryEscape(a.hub)
	case askDroid:
		return "fargrip://google/" + a.flow + "/" + ticket
	}
	return ""
}

// ---------------- bertanya ke Google ----------------

var errGoogleEmail = errors.New("email belum diverifikasi")

// ask menukar kode dari browser dengan jawaban Google. Tokennya datang langsung dari Google lewat HTTPS, dengan rahasia klien hub ini,
// jadi tanda tangannya tidak perlu diperiksa lagi (OpenID Connect Core 3.1.3.7 nomor 6); isinya tetap diperiksa di claims.
func (g *googleHub) ask(ctx context.Context, a googleAsk, code string) (googleWho, error) {
	select {
	case g.busy <- struct{}{}:
		defer func() { <-g.busy }()
	case <-ctx.Done():
		return googleWho{}, ctx.Err()
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {g.Site + GoogleBack}, "client_id": {g.id},
		"client_secret": {g.secret}, "code_verifier": {a.verifier}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return googleWho{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		return googleWho{}, errors.New("tidak terjangkau") // galatnya sendiri bisa memuat alamat lengkap
	}
	defer resp.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out)
	if resp.StatusCode != http.StatusOK || err != nil {
		return googleWho{}, fmt.Errorf("jawaban %d %q", resp.StatusCode, common.LogText(out.Error[:min(len(out.Error), 40)]))
	}
	return g.claims(out.IDToken, a.nonce)
}

// claims memeriksa isi token identitas: dari Google, untuk hub ini, untuk permintaan ini, dan belum habis.
func (g *googleHub) claims(token, nonce string) (who googleWho, err error) {
	p := strings.Split(token, ".")
	if len(p) != 3 {
		return who, errors.New("token identitas tidak terbaca")
	}
	b, err := base64.RawURLEncoding.DecodeString(p[1])
	if err != nil {
		return who, errors.New("token identitas tidak terbaca")
	}
	var c struct {
		Iss      string `json:"iss"`
		Aud      string `json:"aud"`
		Azp      string `json:"azp"`
		Sub      string `json:"sub"`
		Nonce    string `json:"nonce"`
		Exp      int64  `json:"exp"`
		Email    string `json:"email"`
		Verified any    `json:"email_verified"`
	}
	if json.Unmarshal(b, &c) != nil {
		return who, errors.New("isi token identitas tidak terbaca")
	}
	email, ok := cleanEmail(c.Email)
	switch {
	case c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com":
		return who, errors.New("token identitas bukan dari Google")
	case c.Aud != g.id || c.Azp != "" && c.Azp != g.id:
		return who, errors.New("token identitas untuk aplikasi lain")
	case nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1:
		return who, errors.New("token identitas untuk permintaan lain")
	case c.Exp <= g.Now().Unix():
		return who, errors.New("token identitas sudah habis")
	case c.Sub == "" || len(c.Sub) > 255 || common.LogText(c.Sub) != c.Sub:
		return who, errors.New("token identitas tanpa nomor akun")
	case c.Verified != true && c.Verified != "true" || !ok:
		return who, errGoogleEmail
	}
	return googleWho{sub: c.Sub, email: email}, nil
}

// ---------------- akun ----------------

// googleOf = email akun yang tersambung ke akun Google sub; "" = belum ada (s.mu dipegang).
func (s *AccountStore) googleOf(sub string) string {
	if sub != "" {
		for email, u := range s.Users {
			if u.Google == sub {
				return email
			}
		}
	}
	return ""
}

func (s *AccountStore) ByGoogle(sub string) string {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return s.googleOf(sub)
}

// ways = cara masuk akun email: tersambung ke Google, dan belum punya password akun.
func (s *AccountStore) ways(email string) (google, noPw bool) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	u := s.Users[email]
	return u != nil && u.Google != "", u != nil && u.NoPw
}

// change menjalankan f atas salinan data akun lalu menyimpannya; galat, juga saat berkasnya gagal ditulis, mengembalikan semuanya.
func (s *AccountStore) change(f func() *proto.AcctErr) *proto.AcctErr {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	old := s.acctData
	s.acctData = old.clone()
	e := f()
	if e == nil && s.save() != nil {
		e = &proto.AcctErr{Code: 500, Msg: "Server gagal menyimpan akun"}
	}
	if e != nil {
		s.acctData = old
	}
	return e
}

// googleIn memberi token untuk akun yang tersambung ke akun Google sub.
func (s *AccountStore) googleIn(sub string) (email, tok string, e *proto.AcctErr) {
	e = s.change(func() *proto.AcctErr {
		if email = s.googleOf(sub); email == "" {
			return proto.GoogleSays[proto.GoogleExpired]
		}
		tok = s.issueTok(email, proto.BareMark+common.RandHex(32))
		return nil
	})
	return email, tok, e
}

// googleSalt + sub menggantikan garam password di akun tanpa password akun. Hub versi lama yang sempat dijalankan lagi menulis ulang berkas
// akunnya tanpa Google dan NoPw, tetapi garamnya tetap, jadi sesudah itu pemiliknya masih bisa masuk (googleAgain).
const googleSalt = "google:"

// googleAgain mengembalikan yang dihapus hub versi lama itu, saat berkasnya dibuka.
func (u *AcctUser) googleAgain() {
	if sub, ok := strings.CutPrefix(u.Salt, googleSalt); ok && u.Google == "" {
		u.Google, u.NoPw = sub, true
	}
}

// googleNew membuat akun untuk akun Google sub, tanpa password akun. Hash-nya acak: tidak ada password yang cocok dengannya, juga di hub
// versi lama yang membaca berkas akun ini dan tidak mengenal NoPw.
func (s *AccountStore) googleNew(email, sub string) (tok string, e *proto.AcctErr) {
	e = s.change(func() *proto.AcctErr {
		switch {
		case s.Users[email] != nil || s.googleOf(sub) != "":
			return proto.GoogleSays[proto.GoogleExpired] // dibuat dari tempat lain pada saat yang sama
		case len(s.Users) >= maxAccounts && !s.makeRoom():
			return &proto.AcctErr{Code: 503, Msg: "Pendaftaran sedang penuh"}
		}
		s.Users[email] = &AcctUser{Email: email, Salt: googleSalt + sub, Hash: common.RandHex(32), Iter: pwIter, Created: s.Now().Unix(), NoPw: true, Google: sub}
		tok = s.issueTok(email, proto.BareMark+common.RandHex(32))
		return nil
	})
	return tok, e
}

// firstPassword memberi akun tanpa password akun password yang pertama. Belum ada kunci akun yang berganti, jadi perangkat lain tetap
// masuk; yang diganti hanya token peminta (tok), karena sejak ini perangkatnya memegang kunci akun.
func (s *AccountStore) firstPassword(email, pw, tok string) (now string, e *proto.AcctErr) {
	if e := checkNewPw(pw); e != nil {
		return "", e
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash := hashPw(pw, salt, pwIter) // dihitung di luar kunci
	e = s.change(func() *proto.AcctErr {
		u := s.Users[email]
		if u == nil || !u.NoPw { // sementara itu dibuat di tempat lain
			return &proto.AcctErr{Code: 409, Msg: "Akun ini sudah punya password akun, dibuat di perangkat lain. Masukkan password itu."}
		}
		n := *u
		n.Salt, n.Hash, n.Iter, n.Auth, n.NoPw = hex.EncodeToString(salt), hex.EncodeToString(hash), pwIter, derivedPw(pw), false
		s.Users[email] = &n
		delete(s.Resets, email)
		delete(s.Tokens, proto.TokenKey(tok))
		now = s.Issue(email)
		return nil
	})
	return now, e
}

// googleCut memutus akun Google dari akun email. Perangkat yang masuk hanya lewat Google ikut keluar; hasil = hash token yang dicabut.
func (s *AccountStore) googleCut(email string) (gone []string, e *proto.AcctErr) {
	e = s.change(func() *proto.AcctErr {
		u := s.Users[email]
		if u == nil || u.NoPw { // satu-satunya cara masuk
			return &proto.AcctErr{Code: 409, Msg: "Buat password akun dulu. Tanpa itu, Google satu-satunya cara masuk ke akun ini."}
		}
		n := *u
		n.Google = ""
		s.Users[email] = &n
		for k, t := range s.Tokens {
			if t.Email == email && t.Google {
				delete(s.Tokens, k)
				gone = append(gone, k)
			}
		}
		for i := range s.Devs[email] {
			if d := &s.Devs[email][i]; d.NoKey && s.Tokens[d.Tok].Email != email {
				d.Ended = true
			}
		}
		return nil
	})
	return gone, e
}

// ---------------- alamat di hub ----------------

// EnableGoogle menyalakan masuk dengan Google di hub yang punya akun.
func (h *Hub) EnableGoogle(id, secret, site string) error {
	g, err := newGoogleHub(id, secret, site)
	if err == nil {
		h.Google = g
	}
	return err
}

// proven: permintaan di in terbukti dari pemilik akun email lewat Google (AimSure). put mengembalikannya bila ternyata belum jadi dipakai.
func (h *Hub) proven(in acctIn, email string) (put func(), e *proto.AcctErr) {
	if h.Google == nil {
		return nil, proto.GoogleSays[proto.GoogleExpired]
	}
	a, ok := h.Google.take(in)
	switch {
	case !ok || a.owner != email:
		return nil, proto.GoogleSays[proto.GoogleExpired]
	case a.why != "":
		return nil, proto.GoogleSays[a.why]
	case h.Accts.ByGoogle(a.who.sub) != email:
		return nil, proto.GoogleSays[proto.GoogleOther]
	}
	return func() { h.Google.put(a) }, nil
}

// provenMail = nomor akun Google di in, bila pemiliknya baru saja dipastikan dan emailnya memang email itu; kosong = tidak ada. Untuk
// menyambungkannya ke akun yang password-nya dibuat ulang lewat kode email. put mengembalikannya bila ternyata belum jadi dipakai.
func (h *Hub) provenMail(in acctIn, email string) (sub string, put func()) {
	if in.Flow == "" || h.Google == nil {
		return "", func() {}
	}
	a, ok := h.Google.take(in)
	if !ok || a.owner != "" || a.why != "" || a.who.email != email {
		return "", func() {}
	}
	return a.who.sub, func() { h.Google.put(a) }
}

// signFunc memeriksa password akun email dengan batas percobaannya, lalu menjawab dengan token baru; sub = akun Google yang sekalian
// disambungkan. false = belum berhasil, dan sebabnya sudah dijawab.
type signFunc func(w http.ResponseWriter, r *http.Request, in acctIn, email, sub string) bool

func (h *Hub) googleRoutes(post func(func(http.ResponseWriter, *http.Request, acctIn)) http.HandlerFunc, signIn signFunc) {
	st, lim := h.Accts, h.acctLim
	fail := func(w http.ResponseWriter, e *proto.AcctErr, why string) {
		w.WriteHeader(e.Code)
		common.WriteJSON(w, map[string]string{"error": e.Msg, "why": why})
	}
	on := func(f func(http.ResponseWriter, *http.Request, acctIn)) http.HandlerFunc {
		return post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
			if h.Google == nil {
				fail(w, &proto.AcctErr{Code: 404, Msg: "Server ini belum menerima masuk dengan Google"}, "")
				return
			}
			f(w, r, in)
		})
	}
	h.mux.HandleFunc("/api/account/google/start", on(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		a := googleAsk{app: in.App, name: askName(in.Name), lang: "en", src: access.LimitKey(h.clientIP(r))}
		if in.Lang == "id" {
			a.lang = "id"
		}
		switch in.App {
		case AskWeb, askDroid:
		case proto.AskApp:
			if a.port, _ = strconv.Atoi(in.Port); a.port < 1 || a.port > 65535 {
				fail(w, &proto.AcctErr{Code: 400, Msg: "Data tidak terbaca"}, "")
				return
			}
			if a.hub = h.Google.known(in.Hub); a.hub == "" {
				fail(w, &proto.AcctErr{Code: 409, Msg: "Di server ini, masuk dengan Google hanya jalan lewat alamat " + h.Google.Site + ". Ganti alamat hub di Pengaturan › Jaringan, atau masuk dengan password."}, "")
				return
			}
		default:
			fail(w, &proto.AcctErr{Code: 400, Msg: "Data tidak terbaca"}, "")
			return
		}
		if in.Aim == proto.AimSure {
			if a.owner = st.Who(Bearer(r)); a.owner == "" {
				fail(w, &proto.AcctErr{Code: 401, Msg: "Sesi berakhir, silakan masuk lagi"}, "")
				return
			}
			if linked, _ := st.ways(a.owner); !linked {
				fail(w, &proto.AcctErr{Code: 409, Msg: "Akun ini tidak tersambung ke Google"}, "")
				return
			}
		}
		flow, secret, code := h.Google.start(a)
		common.WriteJSON(w, map[string]any{"flow": flow, "secret": secret, "code": code, "url": h.Google.Site + "/google/" + flow, "minutes": int(proto.GoogleWait.Minutes())})
	}))
	h.mux.HandleFunc("/api/account/google/look", on(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		a, ok := h.Google.look(in.Flow, in.Ticket)
		if !ok {
			fail(w, proto.GoogleSays[proto.GoogleExpired], proto.GoogleExpired)
			return
		}
		out := map[string]any{"app": a.app, "name": a.name, "code": a.code, "email": a.who.email, "sure": a.owner != "", "back": a.back(in.Ticket)}
		if a.why != "" {
			out["why"], out["error"] = a.why, proto.GoogleSays[a.why].Msg
		}
		common.WriteJSON(w, out)
	}))
	h.mux.HandleFunc("/api/account/google/finish", on(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		a, ok := h.Google.take(in)
		if !ok {
			fail(w, proto.GoogleSays[proto.GoogleExpired], proto.GoogleExpired)
			return
		}
		if a.why != "" {
			fail(w, proto.GoogleSays[a.why], a.why)
			return
		}
		done := false
		defer func() {
			if !done { // belum selesai: permintaannya tetap berlaku untuk langkah berikutnya
				h.Google.put(a)
			}
		}()
		ip := h.clientIP(r)
		mine := st.ByGoogle(a.who.sub)
		if a.owner != "" {
			if mine != a.owner {
				done = true
				fail(w, proto.GoogleSays[proto.GoogleOther], proto.GoogleOther)
				return
			}
			common.WriteJSON(w, map[string]any{"step": "sure"})
			return
		}
		email := a.who.email
		switch {
		case mine != "": // sudah tersambung
			email, tok, e := st.googleIn(a.who.sub)
			if e != nil {
				fail(w, e, "")
				return
			}
			if st.crowded(email, in.ID) {
				st.Logout(tok)
				fail(w, acctCrowded, "")
				return
			}
			done = true
			lim.known.add(email, access.LimitKey(ip))
			st.forPC(tok, in.ID)
			_, noPw := st.ways(email)
			common.WriteJSON(w, map[string]any{"email": email, "token": tok, "google": true, "noPw": noPw})
		case st.Has(email): // email yang sama saja bukan bukti
			if in.Password == "" {
				_, noPw := st.ways(email)
				common.WriteJSON(w, map[string]any{"step": "link", "email": email, "noPw": noPw})
				return
			}
			done = signIn(w, r, in, email, a.who.sub)
		case st.kept(email): // yang membuatnya menjadi admin hub ini (startReset)
			done = true
			fail(w, acctKeptErr, "")
		case in.Create == "":
			common.WriteJSON(w, map[string]any{"step": "new", "email": email})
		case !lim.join.allow(ip):
			fail(w, acctJoinErr, "")
		default:
			tok, e := st.googleNew(email, a.who.sub)
			if e != nil {
				lim.join.undo(ip)
				fail(w, e, "")
				return
			}
			done = true
			lim.known.add(email, access.LimitKey(ip))
			st.forPC(tok, in.ID)
			log.Printf("akun baru, lewat Google")
			common.WriteJSON(w, map[string]any{"email": email, "token": tok, "google": true, "noPw": true, "fresh": true})
		}
	}))
	// putuskan Google: {password}
	h.mux.HandleFunc("/api/account/google/cut", on(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		email := st.Who(Bearer(r))
		if email == "" {
			fail(w, &proto.AcctErr{Code: 401, Msg: "Sesi berakhir, silakan masuk lagi"}, "")
			return
		}
		if !lim.mine.Allow(email) {
			fail(w, &proto.AcctErr{Code: 429, Msg: "Terlalu banyak percobaan. Coba lagi beberapa menit lagi."}, "")
			return
		}
		leave, ok := lim.hash.enter(r.Context(), access.LimitKey(h.clientIP(r)), true)
		if !ok {
			lim.mine.Undo(email)
			fail(w, acctBusy, "")
			return
		}
		defer leave()
		if !st.CheckPw(email, in.Password) {
			fail(w, &proto.AcctErr{Code: 403, Msg: "Password salah"}, "")
			return
		}
		gone, e := st.googleCut(email)
		if e != nil {
			fail(w, e, "")
			return
		}
		if len(gone) > 0 {
			h.dropAcctHosts(email, "-", gone...)
			h.notifyAcct(nil, email)
		}
		common.WriteJSON(w, map[string]bool{"ok": true})
	}))

	// Yang dibuka browser. Tidak satu pun mengubah apa pun selain permintaannya sendiri, dan yang ditolak karena terlalu sering belum
	// memakai apa pun, jadi memuat ulang halamannya cukup.
	flood := func(w http.ResponseWriter, r *http.Request) bool {
		if lim.google.allow(h.clientIP(r)) {
			return false
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Terlalu banyak permintaan dari jaringan ini. Tunggu sebentar, lalu muat ulang halaman ini.\n"+
			"Too many requests from this network. Wait a moment, then reload this page.", http.StatusTooManyRequests)
		return true
	}
	go303 := func(w http.ResponseWriter, r *http.Request, to string) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
	h.mux.HandleFunc("GET /google/{flow}", func(w http.ResponseWriter, r *http.Request) {
		if flood(w, r) {
			return
		}
		to := ""
		if h.Google != nil {
			to = h.Google.leave(r.PathValue("flow"))
		}
		go303(w, r, cmp.Or(to, "/google#habis"))
	})
	h.mux.HandleFunc("GET "+GoogleBack, func(w http.ResponseWriter, r *http.Request) {
		if h.Google == nil {
			http.NotFound(w, r)
			return
		}
		if flood(w, r) {
			return
		}
		q := r.URL.Query()
		a, ok := h.Google.landed(q.Get("state"))
		if !ok {
			go303(w, r, "/google#habis")
			return
		}
		who, why := googleWho{}, ""
		switch {
		case q.Get("error") == "access_denied":
			why = proto.GoogleDenied
		case q.Get("code") == "":
			why = proto.GoogleFailed
			common.LogRare("google: tidak memberi kode (%q)", common.LogText(q.Get("error")[:min(len(q.Get("error")), 40)]))
		default:
			ctx, stop := context.WithTimeout(r.Context(), 15*time.Second)
			defer stop()
			var err error
			if who, err = h.Google.ask(ctx, a, q.Get("code")); errors.Is(err, errGoogleEmail) {
				why = proto.GoogleUnsure
			} else if err != nil {
				why = proto.GoogleFailed
				common.LogRare("google: akunnya tidak bisa dipastikan: %v", err)
			}
		}
		ticket := h.Google.settle(a.flow, who, why)
		switch {
		case ticket == "":
			go303(w, r, "/google#habis")
		case a.app == AskWeb: // tab yang meminta, dan rahasianya masih di sana
			go303(w, r, "/login#google="+ticket)
		default:
			go303(w, r, "/google?l="+a.lang+"#"+a.flow+"."+ticket)
		}
	})
	h.mux.HandleFunc("/google", servePage("google.html", adminCSP))
}

// askName = nama perangkat peminta untuk halaman /google.
func askName(s string) string {
	s = strings.Join(strings.Fields(common.LogText(s)), " ")
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	return s
}
