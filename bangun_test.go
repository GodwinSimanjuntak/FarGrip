package main

// HP dan penjaga yang hanya bisa membangunkan PC (bangun.go), di hub sungguhan.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const wakerMail = "a@contoh.id"

type bangunHub struct {
	*wolHub
	add  func(time.Duration) // memajukan jam akun
	seen *strings.Builder    // semua alamat dan isi permintaan yang sampai ke hub
}

// newBangunHub = newWolHub yang tiap permintaannya datang dari alamat lain: batas per alamat bukan yang diuji di sini.
func newBangunHub(t *testing.T) *bangunHub {
	t.Helper()
	h := &bangunHub{wolHub: newWolHub(t), seen: &strings.Builder{}}
	h.add = moveClock(h.accts)
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			h.accts.mu.Lock()
			fmt.Fprintf(h.seen, "%s %s\n", r.URL, b)
			h.accts.mu.Unlock()
		}
		k := n.Add(1)
		r.RemoteAddr = fmt.Sprintf("198.51.%d.%d:5000", 100+k/250, k%250+1)
		h.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

// jar = yang dibawa satu permintaan: token atau kredensial, cookie, dan Origin.
type jar struct{ bearer, cookie, origin string }

func (h *bangunHub) do(method, path string, j jar, body any) (int, map[string]any, *http.Response) {
	h.t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, h.url+path, bytes.NewReader(b))
	if err != nil {
		h.t.Fatal(err)
	}
	if j.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+j.bearer)
	}
	if j.cookie != "" {
		req.Header.Set("Cookie", wakeCookie(req)+"="+j.cookie)
	}
	if j.origin != "" {
		req.Header.Set("Origin", j.origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp
}

// code = kode sekali pakai yang diminta aplikasi dengan token tok.
func (h *bangunHub) code(tok, kind, name, id string) string {
	h.t.Helper()
	code, out, _ := h.do("POST", "/api/account/pair", jar{bearer: tok}, map[string]string{"kind": kind, "name": name, "id": id})
	if code != 200 || out["code"] == "" {
		h.t.Fatalf("minta kode: %d %v", code, out)
	}
	return out["code"].(string)
}

// phone memasangkan HP; hasilnya yang dibawa browsernya.
func (h *bangunHub) phone(tok, name string) jar {
	h.t.Helper()
	code, out, resp := h.do("POST", "/api/bangun/pasang", jar{origin: h.url}, map[string]string{"code": h.code(tok, wakerPhone, name, ""), "kind": wakerPhone})
	if code != 200 || len(resp.Cookies()) != 1 || out["cred"] != nil {
		h.t.Fatalf("memasangkan HP: %d %v", code, out)
	}
	return jar{cookie: resp.Cookies()[0].Value, origin: h.url}
}

func (h *bangunHub) guardCred(tok, name, id string) string {
	h.t.Helper()
	code, out, resp := h.do("POST", "/api/bangun/pasang", jar{}, map[string]string{"code": h.code(tok, wakerGuard, name, id), "kind": wakerGuard})
	if code != 200 || out["cred"] == nil || len(resp.Cookies()) != 0 {
		h.t.Fatalf("memasangkan penjaga: %d %v", code, out)
	}
	return out["cred"].(string)
}

// dial menyambungkan penjaga dengan pesan pendaftaran m; perintah bangun dijawab sent.
func (h *bangunHub) dial(m Msg) inbox {
	h.t.Helper()
	c := hubDial(h.t, wsBase(h.url)+"/ws/host")
	c.WriteJSON(m)
	raw, in := hubInbox(c), make(inbox, 32)
	go func() {
		defer close(in)
		for m := range raw {
			if m.T == "wol" {
				c.WriteJSON(Msg{T: "wol", SID: m.SID, Reason: "sent"})
			}
			in <- m
		}
	}()
	return in
}

func (h *bangunHub) rows(tok string) map[string]wakerRow {
	h.t.Helper()
	var out struct{ Guards []wakerRow }
	if code, err := acctDo("GET", h.url, "devices", nil, tok, &out); err != nil || code != 200 {
		h.t.Fatalf("daftar: %d %v", code, err)
	}
	rows := map[string]wakerRow{}
	for _, r := range out.Guards {
		rows[r.Name] = r
	}
	return rows
}

func (h *bangunHub) why(j jar) string {
	h.t.Helper()
	code, out, _ := h.do("GET", "/api/bangun/pc", j, nil)
	if s, _ := out["why"].(string); code == 401 {
		return s
	}
	return fmt.Sprint(code)
}

func (h *bangunHub) offline(id string) {
	h.t.Helper()
	for i := 0; ; i++ {
		h.mu.Lock()
		gone := h.guards[id] == nil
		h.mu.Unlock()
		if gone {
			return
		}
		if i > 300 {
			h.t.Fatal("penjaga tidak pernah offline di hub")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Kredensial HP dan penjaga hanya membuka jalannya sendiri; tiap jalan akun menolaknya, sebagai token maupun sebagai cookie.
func TestWakerCredOpensNothingElse(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	_, off := h.host(wolTarget, h.token(wakerMail), wolKey, testHome(1), wolMacs, false)
	off()
	if err := h.EnableReports(t.TempDir(), []string{wakerMail}); err != nil {
		t.Fatal(err)
	}
	hp, cred := h.phone(tok, "HP"), h.guardCred(tok, "Raspberry", "")
	for name, j := range map[string]jar{
		"HP sebagai token": {bearer: hp.cookie, origin: h.url}, "penjaga sebagai token": {bearer: cred, origin: h.url},
		"HP": hp, "penjaga sebagai cookie": {cookie: cred, origin: h.url},
	} {
		for _, r := range []struct{ method, path string }{
			{"GET", "me"}, {"GET", "devices"}, {"POST", "devices"}, {"GET", "wallpaper?id=" + wolTarget}, {"POST", "wallpaper?id=" + wolTarget},
			{"GET", "wake?id=" + wolTarget}, {"POST", "wake"}, {"POST", "password"}, {"POST", "delete"}, {"POST", "pair"}, {"POST", "unpair"},
		} {
			body := map[string]string{"id": wolTarget, "kind": wakerPhone, "name": "x", "password": "x", "new": "password-kuat-baru"}
			if code, out, _ := h.do(r.method, "/api/account/"+r.path, j, body); code != 401 {
				t.Errorf("%s: %s %s dijawab %d %v", name, r.method, r.path, code, out)
			}
		}
		if code, _, _ := h.do("GET", "/api/admin/me", j, nil); code != 401 && code != 403 {
			t.Errorf("%s: /api/admin/me dijawab %d", name, code)
		}
		h.do("POST", "/api/account/logout", j, map[string]string{})
	}
	// yang bukan jenisnya
	for name, j := range map[string]jar{"penjaga": {cookie: cred, origin: h.url}, "penjaga sebagai token": {bearer: cred, origin: h.url}, "HP sebagai token": {bearer: hp.cookie}} {
		if code, _, _ := h.do("GET", "/api/bangun/pc", j, nil); code != 401 {
			t.Errorf("%s melihat daftar PC: %d", name, code)
		}
		if code, _, _ := h.do("POST", "/api/bangun/nyala", jar{bearer: j.bearer, cookie: j.cookie, origin: h.url}, map[string]string{"id": wolTarget}); code != 401 {
			t.Errorf("%s menyalakan PC: %d", name, code)
		}
	}
	h.dial(guardRegister(hp.cookie, wolConf{Ring: wolRing})).expect(t, acctRevoked)
	// sebagai PC: tidak masuk akun
	for _, x := range []string{hp.cookie, cred} {
		c := h.dial(Msg{T: "register", ID: "222222222", Key: strings.Repeat("k", 32), Token: x})
		c.expect(t, acctRevoked)
	}
	if h.accts.owns(wakerMail, "222222222") {
		t.Fatal("kredensial dipakai mendaftarkan PC")
	}
	// tidak satu pun yang di atas mengakhiri kredensialnya
	if why := h.why(hp); why != "200" {
		t.Fatalf("HP sesudahnya: %s", why)
	}
	in := h.dial(guardRegister(cred, wolConf{Ring: wolRing}))
	if m := in.expect(t, "registered"); m.Wol != wolGuard {
		t.Fatalf("hub tidak memastikan perannya: %+v", m)
	}
}

// Kode sekali pakai: sekali, 10 menit, untuk jenisnya sendiri, dan hanya selama token yang memintanya berlaku.
func TestPairCodeOnce(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	use := func(code, kind string) int {
		t.Helper()
		got, _, _ := h.do("POST", "/api/bangun/pasang", jar{origin: h.url}, map[string]string{"code": code, "kind": kind})
		return got
	}
	c := h.code(tok, wakerPhone, "HP", "")
	if use(c, wakerPhone) != 200 || use(c, wakerPhone) != 410 {
		t.Fatal("kode harus berlaku tepat sekali")
	}
	c = h.code(tok, wakerGuard, "Raspberry", "")
	if use(c, wakerPhone) != 409 || use(c, wakerGuard) != 200 {
		t.Fatal("kode penjaga di HP harus ditolak tanpa dihabiskan")
	}
	c = h.code(tok, wakerPhone, "HP", "")
	h.add(9 * time.Minute)
	d := h.code(tok, wakerPhone, "HP", "")
	h.add(2 * time.Minute)
	if use(c, wakerPhone) != 410 || use(d, wakerPhone) != 200 {
		t.Fatal("kode harus berlaku 10 menit")
	}
	c = h.code(tok, wakerPhone, "HP", "")
	h.accts.logout(tok)
	if use(c, wakerPhone) != 410 {
		t.Fatal("kode dari token yang dicabut masih berlaku")
	}
	for _, x := range []map[string]string{{"kind": "pc", "name": "x"}, {"kind": wakerPhone, "name": " \n "}} {
		if code, _, _ := h.do("POST", "/api/account/pair", jar{bearer: h.token(wakerMail)}, x); code != 400 {
			t.Errorf("%v: %d", x, code)
		}
	}
}

// Diperpanjang selama dipakai, berakhir 400 hari sesudah pemakaian terakhir, dan paling banyak 20 per akun.
func TestWakerRenewExpireLimit(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	used, idle := h.phone(tok, "dipakai"), h.phone(tok, "diam")
	id := h.dial(guardRegister(h.guardCred(tok, "tersambung", ""), wolConf{Ring: wolRing})).expect(t, "registered").ID
	go h.accts.renewLoop(2 * time.Millisecond) // yang dijalankan hub tiap jam
	left := func() time.Duration {
		h.accts.mu.Lock()
		defer h.accts.mu.Unlock()
		return time.Unix(h.accts.Wakers[id].Exp, 0).Sub(h.accts.now())
	}
	for range 3 {
		h.add(150 * day)
		if why := h.why(used); why != "200" {
			t.Fatalf("HP yang dipakai: %s", why)
		}
		for end := time.Now().Add(3 * time.Second); left() < wakerTTL-time.Hour; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("penjaga yang tetap tersambung: sisa umur %v, tidak diperpanjang", left())
			}
		}
	}
	if why := h.why(idle); why != wakerRemoved {
		t.Fatalf("HP yang 450 hari tidak dipakai: %s", why)
	}
	again, err := openAccounts(h.accts.path)
	if err != nil || len(again.Wakers) != 2 {
		t.Fatalf("berkas akun: %d baris, %v", len(again.Wakers), err)
	}
	tok = h.token(wakerMail)
	for i := range wakerMax - 2 {
		h.phone(tok, fmt.Sprint("HP ", i))
	}
	if code, out, _ := h.do("POST", "/api/account/pair", jar{bearer: tok}, map[string]string{"kind": wakerPhone, "name": "ke-21"}); code != 409 {
		t.Fatalf("yang ke-21: %d %v", code, out)
	}
	h.code(tok, "", "", h.rows(tok)["dipakai"].ID) // memasangkan ulang tidak menambah
	h.phone(h.token("b@contoh.id"), "akun lain")
}

// Kredensial yang habis ditolak dari umurnya sendiri, walau barisnya belum dibersihkan dari berkas.
func TestWakerExpiresWithoutSave(t *testing.T) {
	h := newBangunHub(t)
	hp := h.phone(h.token(wakerMail), "HP")
	h.add(399 * day)
	if why := h.why(hp); why != "200" {
		t.Fatalf("hari ke-399: %s", why)
	}
	h.add(401 * day)
	if why := h.why(hp); why != wakerRemoved || len(h.accts.Wakers) != 1 {
		t.Fatalf("401 hari tidak dipakai: %s, %d baris", why, len(h.accts.Wakers))
	}
}

// Dua hub di satu nama host, beda port: browser mengirim cookie keduanya ke dua-duanya, dan masing-masing membaca miliknya.
func TestPhoneCookiePerHub(t *testing.T) {
	a, b := newBangunHub(t), newBangunHub(t)
	hps, all := []jar{a.phone(a.token(wakerMail), "HP"), b.phone(b.token(wakerMail), "HP")}, ""
	for i, h := range []*bangunHub{a, b} {
		all += wakeCookie(&http.Request{Host: strings.TrimPrefix(h.url, "http://")}) + "=" + hps[i].cookie + "; "
	}
	for _, h := range []*bangunHub{a, b} {
		req, _ := http.NewRequest("GET", h.url+"/api/bangun/pc", nil)
		req.Header.Set("Cookie", all)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || len(resp.Cookies()) != 1 || !strings.Contains(all, resp.Cookies()[0].Name+"="+resp.Cookies()[0].Value) {
			t.Fatalf("hub membaca cookie hub lain: %d %v", resp.StatusCode, resp.Header["Set-Cookie"])
		}
	}
}

// Cookie HP: tidak terbaca skrip, hanya untuk jalan ini, Secure bila halamannya HTTPS (juga di belakang proxy, saat hub
// melihat HTTP polos), dipasang lagi tiap dipakai; POST hanya dari halaman hub itu sendiri.
func TestPhoneCookie(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	host := strings.TrimPrefix(h.url, "http://")
	check := func(resp *http.Response, secure bool) string {
		t.Helper()
		c := resp.Cookies()
		if len(c) != 1 || c[0].Name != wakeCookie(&http.Request{Host: host}) || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Path != "/api/bangun" ||
			c[0].Secure != secure || c[0].MaxAge != 400*24*3600 {
			t.Fatalf("cookie: %v", resp.Header["Set-Cookie"])
		}
		return c[0].Value
	}
	for scheme, secure := range map[string]bool{"https": true, "http": false} {
		origin := scheme + "://" + host
		body := map[string]string{"code": h.code(tok, wakerPhone, "HP", "")}
		for _, bad := range []string{"", "null", "https://lain.contoh.id", scheme + "://" + host + "0"} {
			if code, _, resp := h.do("POST", "/api/bangun/pasang", jar{origin: bad}, body); code != 403 || len(resp.Cookies()) != 0 {
				t.Fatalf("memasangkan dari %q: %d", bad, code)
			}
		}
		_, _, resp := h.do("POST", "/api/bangun/pasang", jar{origin: origin}, body)
		j := jar{cookie: check(resp, secure)}
		_, _, resp = h.do("GET", "/api/bangun/pc", j, nil) // GET dari halaman yang sama tidak membawa Origin
		check(resp, secure)
		for _, path := range []string{"nyala", "lupa"} {
			for _, bad := range []string{"", "https://lain.contoh.id"} {
				if code, _, _ := h.do("POST", "/api/bangun/"+path, jar{cookie: j.cookie, origin: bad}, map[string]string{"id": wolTarget}); code != 403 {
					t.Errorf("%s dari %q: %d", path, bad, code)
				}
			}
		}
		j.origin = origin
		code, _, resp := h.do("POST", "/api/bangun/lupa", j, map[string]string{})
		if c := resp.Cookies(); code != 200 || len(c) != 1 || c[0].MaxAge >= 0 || c[0].Value != "" {
			t.Fatalf("melupakan HP: %d %v", code, resp.Header["Set-Cookie"])
		}
		if why := h.why(j); why != wakerRemoved {
			t.Fatalf("sesudah dilupakan: %s", why)
		}
	}
	if len(h.rows(tok)) != 0 {
		t.Fatal("HP yang dilupakan masih ada di daftar")
	}
	if why := h.why(jar{}); why != "none" {
		t.Fatalf("tanpa cookie: %s", why)
	}
}

// HP yang masih dipasangkan memakai tautan baru: di akun yang sama baris lamanya hilang dan kredensialnya berakhir. Baris akun
// lain tidak disentuh, dan tautan yang ditolak tidak mengakhiri apa pun.
func TestPhonePairedAgainKeepsOneRow(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	first := h.phone(tok, "HP")
	use := func(j jar, code string, want int) jar {
		t.Helper()
		got, out, resp := h.do("POST", "/api/bangun/pasang", j, map[string]string{"code": code, "kind": wakerPhone})
		if got != want {
			t.Fatalf("memasangkan: %d %v, seharusnya %d", got, out, want)
		}
		if want != 200 {
			return j
		}
		return jar{cookie: resp.Cookies()[0].Value, origin: h.url}
	}
	use(first, strings.Repeat("0", 32), 410)
	if why := h.why(first); why != "200" {
		t.Fatalf("sesudah tautan yang ditolak: %s", why)
	}
	second := use(first, h.code(tok, wakerPhone, "HP kedua", ""), 200)
	rows := h.rows(tok)
	if _, ok := rows["HP kedua"]; !ok || len(rows) != 1 {
		t.Fatalf("baris sesudah dipasangkan lagi: %+v", rows)
	}
	if a, b := h.why(first), h.why(second); a != wakerRemoved || b != "200" {
		t.Fatalf("kredensial lama %s, baru %s", a, b)
	}
	// baris yang sama dipasangkan ulang dari HP yang sama: tetap satu
	third := use(second, h.code(tok, wakerPhone, "", rows["HP kedua"].ID), 200)
	if a, b := h.why(second), h.why(third); a != wakerRemoved || b != "200" || len(h.rows(tok)) != 1 {
		t.Fatalf("dipasangkan ulang: lama %s, baru %s, %+v", a, b, h.rows(tok))
	}
	// tautan dari akun lain
	other := h.token("b@contoh.id")
	use(third, h.code(other, wakerPhone, "HP", ""), 200)
	if why := h.why(third); why != "200" || len(h.rows(tok)) != 1 || len(h.rows(other)) != 1 {
		t.Fatalf("akun lain: %s", why)
	}
}

// Dikeluarkan: berakhir saat itu juga. Password baru dan lupa password: semua berakhir, barisnya tinggal sampai dipasangkan
// ulang. Akun dihapus: tidak ada yang tersisa.
func TestWakersEndWithAccess(t *testing.T) {
	h := newBangunHub(t)
	const pw = "password-kuat-sekali"
	tok, e := h.accts.register(wakerMail, pw)
	if e != nil {
		t.Fatal(e.msg)
	}
	conf := wolConf{Ring: wolRing, Home: testHome(1)}
	hp, cred := h.phone(tok, "HP"), h.guardCred(tok, "Raspberry", "")
	in := h.dial(guardRegister(cred, conf))
	in.expect(t, "registered")
	if r := h.rows(tok); !r["Raspberry"].Online || r["HP"].Online || r["HP"].Last == 0 || r["HP"].Kind != wakerPhone || r["Raspberry"].Kind != wakerGuard {
		t.Fatalf("daftar: %+v", r)
	}
	unpair := func(tok, id string) {
		h.do("POST", "/api/account/unpair", jar{bearer: tok}, map[string]string{"id": id})
	}
	unpair(h.token("b@contoh.id"), h.rows(tok)["HP"].ID) // akun lain
	for _, body := range []any{map[string]string{}, map[string]string{"id": ""}, map[string]any{"id": nil}, nil, map[string]string{"id": "x"}} {
		if code, _, _ := h.do("POST", "/api/account/unpair", jar{bearer: tok}, body); code != 400 {
			t.Errorf("mengeluarkan %v: %d", body, code)
		}
	}
	in.none(t, acctRevoked, 60*time.Millisecond)
	if !h.rows(tok)["Raspberry"].Online {
		t.Fatal("tanpa ID, penjaga ikut diputus")
	}
	if why := h.why(hp); why != "200" {
		t.Fatalf("dikeluarkan akun lain: %s", why)
	}
	unpair(tok, h.rows(tok)["HP"].ID)
	unpair(tok, h.rows(tok)["Raspberry"].ID)
	if m := in.expect(t, acctRevoked); m.Reason != wakerRemoved || h.why(hp) != wakerRemoved || len(h.rows(tok)) != 0 {
		t.Fatalf("sesudah dikeluarkan: %+v, %s, %v", m, h.why(hp), h.rows(tok))
	}
	if m := h.dial(guardRegister(cred, conf)).expect(t, acctRevoked); m.Reason != wakerRemoved {
		t.Fatalf("penjaga yang dikeluarkan mendaftar lagi: %+v", m)
	}

	hp, cred = h.phone(tok, "HP"), h.guardCred(tok, "Raspberry", "")
	for _, how := range []string{"password baru", "lupa password"} {
		in = h.dial(guardRegister(cred, conf))
		in.expect(t, "registered")
		pending := h.code(tok, wakerPhone, "HP kedua", "")
		path, body := "password", map[string]string{"password": pw, "new": pw}
		if how == "lupa password" {
			h.accts.mu.Lock()
			h.accts.Resets[wakerMail] = acctReset{Hash: h.accts.codeHash(wakerMail, "123456"), Exp: h.accts.now().Add(time.Hour).Unix()}
			h.accts.mu.Unlock()
			path, body = "forgot", map[string]string{"email": wakerMail, "code": "123456", "new": pw}
		}
		code, out, _ := h.do("POST", "/api/account/"+path, jar{bearer: tok}, body)
		if code != 200 {
			t.Fatalf("%s: %d %v", how, code, out)
		}
		tok = out["token"].(string)
		if m := in.expect(t, acctRevoked); m.Reason != wakerAgain {
			t.Fatalf("%s: penjaga dikabari %+v", how, m)
		}
		if m := h.dial(guardRegister(cred, conf)).expect(t, acctRevoked); m.Reason != wakerAgain || h.why(hp) != wakerAgain {
			t.Fatalf("%s: %+v, HP %s", how, m, h.why(hp))
		}
		if code, _, _ := h.do("POST", "/api/bangun/pasang", jar{origin: h.url}, map[string]string{"code": pending}); code != 410 {
			t.Fatalf("%s: kode dari sebelumnya masih berlaku: %d", how, code)
		}
		h.add(500 * day) // tandanya tidak hilang sendiri
		h.accts.mu.Lock()
		h.accts.save()
		tok = h.accts.issue(wakerMail)
		h.accts.mu.Unlock()
		r := h.rows(tok)
		if len(r) != 2 || !r["HP"].Again || !r["Raspberry"].Again || r["Raspberry"].Online {
			t.Fatalf("%s: daftar %+v", how, r)
		}
		// dipasangkan ulang: baris yang sama, kredensial baru
		old := cred
		if cred = h.guardCred(tok, "", r["Raspberry"].ID); h.rows(tok)["Raspberry"].Again || h.rows(tok)["Raspberry"].ID != r["Raspberry"].ID {
			t.Fatalf("%s: dipasangkan ulang: %+v", how, h.rows(tok))
		}
		if m := h.dial(guardRegister(old, conf)).expect(t, acctRevoked); m.Reason != wakerRemoved {
			t.Fatalf("%s: kredensial lama: %+v", how, m)
		}
		unpair(tok, r["HP"].ID)
		hp = h.phone(tok, "HP")
	}

	in = h.dial(guardRegister(cred, conf))
	in.expect(t, "registered")
	// dipasangkan ulang selagi tersambung: pemegang kredensial lama langsung diputus
	cred = h.guardCred(tok, "", h.rows(tok)["Raspberry"].ID)
	if m := in.expect(t, acctRevoked); m.Reason != wakerRemoved {
		t.Fatalf("dipasangkan ulang selagi tersambung: %+v", m)
	}
	in = h.dial(guardRegister(cred, conf))
	in.expect(t, "registered")
	if code, out, _ := h.do("POST", "/api/account/delete", jar{bearer: tok}, map[string]string{"password": pw}); code != 200 {
		t.Fatalf("hapus akun: %d %v", code, out)
	}
	if m := in.expect(t, acctRevoked); m.Reason != wakerRemoved || h.why(hp) != wakerRemoved || len(h.accts.Wakers) != 0 {
		t.Fatalf("akun dihapus: %+v, HP %s", m, h.why(hp))
	}
}

// Penjaga yang berdiri di dua jaringan, dengan paruh pemeriksa dari tautannya: dipilih untuk PC di salah satunya, lolos
// aturannya sendiri, disebut namanya, dan tidak pernah tampil atau bisa disambungi sebagai PC.
func TestGuardWithTwoNetworks(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	_, off := h.host(wolTarget, h.token(wakerMail), wolKey, testHome(2), wolMacs, false)
	off()
	halves := openHalves(wolAlien[0].half() + "." + wolRing[0].half())
	if len(halves) != 2 || halves[1].sig != nil || halves[1].kid != wolRing[0].kid || strings.Contains(wolRing[0].half(), wolKey) {
		t.Fatalf("paruh pemeriksa: %+v", halves)
	}
	if got := len(openHalves("." + wolKey + ".zz." + wolRing[0].half()[2:])); got != 0 {
		t.Fatalf("%d paruh yang tidak sah diterima", got)
	}
	conf := wolConf{Token: h.guardCred(tok, "Raspberry", ""), Home: testHome(1), Also: []string{testHome(2)}, Ring: halves}
	in := h.dial(guardRegister(conf.Token, conf))
	id := in.expect(t, "registered").ID

	if got := h.rows(tok)["Raspberry"].Kids; !slices.Equal(got, []string{wolAlien[0].kid, wolRing[0].kid}) {
		t.Fatalf("kunci yang bisa diperiksanya: %v", got) // sekali saja, walau disebut untuk tiap jaringan
	}
	code, r := h.wake("GET", tok, wolTarget, "")
	if code != 200 || r.Net != "same" || !slices.Equal(r.Relays, []string{id}) || !slices.Equal(r.Guards, []relayName{{id, "Raspberry"}}) {
		t.Fatalf("pemeriksaan: %d %+v", code, r)
	}
	if code, r = h.wake("POST", tok, wolTarget, ""); code != 200 || r.Relayed != 1 || len(r.Guards) != 1 {
		t.Fatalf("kirim: %d %+v", code, r)
	}
	m := in.expect(t, "wol")
	got := make(chan string, 1)
	new(wolGate).handle(conf, m, time.Now(), func(macs []string) int { return len(macs) }, func(s string) { got <- s })
	if s := <-got; s != "same" {
		t.Fatalf("penjaga menjawab %q untuk %+v", s, m)
	}
	conf.Also = nil // hanya di jaringan lain
	if why := new(wolGate).check(conf, m, time.Now()); why == "" {
		t.Fatal("penjaga di jaringan lain menurut")
	}

	// PC tujuan tanpa tanda jaringan: penjaga ikut dicoba seperti PC
	h.rested()
	h.mu.Lock()
	net, via := h.wakeRelays(wakerMail, "", acctDev{ID: "777888999"}, func(*hubHost) bool { return true })
	h.mu.Unlock()
	if net != "unknown" || len(via) != 1 || via[0].id != id {
		t.Fatalf("jaringan tidak diketahui: %s %+v", net, via)
	}

	for _, d := range h.accts.devices(wakerMail) {
		if d.ID == id {
			t.Fatal("penjaga tercatat sebagai PC")
		}
	}
	c := hubDial(t, wsBase(h.url)+"/ws/client")
	c.WriteJSON(Msg{T: "connect", ID: id, V: pakeVersion, Mode: "ask"})
	if m := hubInbox(c).expect(t, "error"); m.Reason != "offline" {
		t.Fatalf("menyambung ke penjaga: %+v", m)
	}
	in.none(t, "connect", 60*time.Millisecond)
}

// HP: melihat PC yang bisa dinyalakan beserta nama penjaganya, dan menyalakannya. PC tanpa tanda tangan sendiri hanya bisa
// dari aplikasi, dan MAC-nya tidak pernah sampai ke HP.
func TestPhoneWakes(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	_, off := h.host(wolTarget, h.token(wakerMail), wolKey, testHome(1), wolMacs, false)
	off()
	_, off = h.host("555666777", h.token(wakerMail), "", "", wolMacs, false) // versi lama
	off()
	pc, _ := h.host("200000001", h.token(wakerMail), wolKey, testHome(1), nil, false) // tanpa izin dinyalakan
	in := h.dial(guardRegister(h.guardCred(tok, "Raspberry", ""), wolConf{Ring: wolRing, Home: testHome(1)}))
	in.expect(t, "registered")
	hp := h.phone(tok, "HP")

	code, out, _ := h.do("GET", "/api/bangun/pc", hp, nil)
	b, _ := json.Marshal(out)
	var list struct{ Pcs []wakePC }
	json.Unmarshal(b, &list)
	if code != 200 || len(list.Pcs) != 2 || strings.Contains(string(b), wolMacs[0]) {
		t.Fatalf("daftar: %d %s", code, b)
	}
	if p := list.Pcs[0]; p.ID != wolTarget || p.Why != "" || p.Online || p.Net != "same" || !slices.Equal(p.Relays, []string{"PC-200", "Raspberry"}) {
		t.Fatalf("PC yang bertanda tangan: %+v", p)
	}
	if p := list.Pcs[1]; p.Why != wakeAppOnly || p.Net != "" || len(p.Relays) != 0 {
		t.Fatalf("PC versi lama: %+v", p)
	}
	if code, out, _ = h.do("POST", "/api/bangun/nyala", hp, map[string]string{"id": "555666777"}); code != 409 || out["why"] != "app" {
		t.Fatalf("menyalakan PC versi lama: %d %v", code, out)
	}
	pc.none(t, "wol", 60*time.Millisecond)
	if code, out, _ = h.do("POST", "/api/bangun/nyala", hp, map[string]string{"id": wolTarget}); code != 200 || out["net"] != "same" || out["relayed"] != 2.0 || out["macs"] != nil {
		t.Fatalf("menyalakan: %d %v", code, out)
	}
	for _, x := range []inbox{pc, in} {
		if m := x.expect(t, "wol"); new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, m, time.Now()) != "" {
			t.Fatalf("penjaga menolak perintah dari HP: %+v", m)
		}
	}
	if code, _, _ = h.do("POST", "/api/bangun/nyala", h.phone(h.token("b@contoh.id"), "HP lain"), map[string]string{"id": wolTarget}); code != 404 {
		t.Fatalf("HP akun lain: %d", code)
	}
}

// Penjaga yang tidak memegang kunci PC tujuan pasti menolak perintah dari HP: tidak disebut, tidak dikirimi, dan HP diberi
// tahu alasannya. Bila tidak ada yang menyala sama sekali, alasannya bukan itu.
func TestPhoneSkipsGuardWithoutKey(t *testing.T) {
	for _, home := range []string{testHome(1), ""} { // "" = jaringan PC tujuan tidak dikenal
		h := newBangunHub(t)
		tok := h.token(wakerMail)
		_, off := h.host(wolTarget, h.token(wakerMail), wolKey, home, wolMacs, false)
		off()
		hp := h.phone(tok, "HP")
		see := func() wakePC {
			t.Helper()
			_, out, _ := h.do("GET", "/api/bangun/pc", hp, nil)
			b, _ := json.Marshal(out["pcs"])
			var list []wakePC
			if json.Unmarshal(b, &list); len(list) != 1 {
				t.Fatalf("daftar: %s", b)
			}
			return list[0]
		}
		if p := see(); p.Why != "" || len(p.Relays) != 0 {
			t.Fatalf("tidak ada yang menyala: %+v", p)
		}
		cred := h.guardCred(tok, "Raspberry", "")
		in := h.dial(guardRegister(cred, wolConf{Ring: wolAlien, Home: testHome(1)}))
		in.expect(t, "registered")
		pc, _ := h.host("200000001", h.token(wakerMail), wolKeyAlien, testHome(1), nil, false)
		if p := see(); p.Why != wakeNoKey || p.Net != "unknown" || len(p.Relays) != 0 {
			t.Fatalf("hanya penjaga tanpa kuncinya: %+v", p)
		}
		if code, out, _ := h.do("POST", "/api/bangun/nyala", hp, map[string]string{"id": wolTarget}); code != 409 || out["why"] != wakeNoKey || out["error"] == "" {
			t.Fatalf("menyalakan: %d %v", code, out)
		}
		// aplikasi menandatangani sendiri, mungkin dengan kunci yang dikenal penjaga itu: di sana tetap dicoba
		if _, r := h.wake("GET", tok, wolTarget, ""); len(r.Relays) != 2 {
			t.Fatalf("dari aplikasi: %+v", r)
		}
		old, _ := h.host("200000002", h.token(wakerMail), wolKey, testHome(1), nil, false) // memegang kuncinya
		if p := see(); p.Why != "" || !slices.Equal(p.Relays, []string{"PC-200"}) {
			t.Fatalf("satu penjaga memegang kuncinya: %+v", p)
		}
		if code, out, _ := h.do("POST", "/api/bangun/nyala", hp, map[string]string{"id": wolTarget}); code != 200 || out["relayed"] != 1.0 {
			t.Fatalf("lewat yang memegang kuncinya: %d %v", code, out)
		}
		old.expect(t, "wol")
		in.none(t, "wol", 60*time.Millisecond)
		pc.none(t, "wol", 60*time.Millisecond)
	}
}

// Akun yang dihapus dari berkasnya dengan tangan tidak meninggalkan HP dan penjaga untuk yang mendaftar dengan email itu lagi.
func TestWakersNeedTheirAccount(t *testing.T) {
	h := newBangunHub(t)
	h.phone(h.token(wakerMail), "HP")
	h.phone(h.token("b@contoh.id"), "HP")
	b, err := os.ReadFile(h.accts.path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]map[string]any
	var raw map[string]any
	json.Unmarshal(b, &raw)
	delete(raw, "tokensOwned")
	b, _ = json.Marshal(raw)
	if err := json.Unmarshal(b, &file); err != nil || len(file["wakers"]) != 2 {
		t.Fatalf("berkas akun: %v %s", err, b)
	}
	delete(file["users"], wakerMail)
	b, _ = json.Marshal(file)
	os.WriteFile(h.accts.path+".sunting", b, 0o600)
	st, err := openAccounts(h.accts.path + ".sunting")
	if err != nil || len(st.wakersOf(wakerMail)) != 0 || len(st.wakersOf("b@contoh.id")) != 1 {
		t.Fatalf("sesudah akunnya dihapus dari berkas: %v %+v", err, st.Wakers)
	}
}

// Hub yang berbohong tidak bisa menyelipkan kuncinya sendiri, atau tanda kutip, ke tautan lewat kodenya.
func TestPairLinkRejectsForgedCode(t *testing.T) {
	good := strings.Repeat("0a", 16)
	code := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in acctIn
		json.NewDecoder(r.Body).Decode(&in)
		writeJSON(w, pairRep{Code: code, Kind: in.Kind, Name: in.Name, Minutes: 10})
	}))
	defer srv.Close()
	app := newFakeApp(srv.URL, acctSess{wakerMail, "tok", simKey})
	app.wake = func(string) string { return wolKey }
	for _, kind := range []string{wakerPhone, wakerGuard} {
		for _, x := range []string{good, "", good + "." + wolAlien[0].half(), good[2:] + "'; ", good + "\n", strings.ToUpper(good)} {
			code = x
			want := 502
			if x == good {
				want = 200
			}
			if got, out := app.post(map[string]string{"action": "pair", "kind": kind, "name": "x"}); got != want || (out["link"] != nil) != (x == good) {
				t.Errorf("%s, kode %.40q: %d %v", kind, x, got, out)
			}
		}
	}
}

// Jeda di penjaga: hanya dengan tanda tangan pengirim yang mencakupnya, dan selama menunggu perintah lain tetap jalan.
func TestWolGateDelay(t *testing.T) {
	now, conf, tag := time.Now(), wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, testTag(1)
	base := Msg{T: "wol", ID: wolTarget, Macs: wolMacs, Net: tag, Sig: wolRing[0].sign(wolTarget, tag, wolMacs, time.Time{})}
	later := base
	later.Delay, later.By = 30, wolRing[0].signLater(wolTarget, tag, wolMacs, 30, now.Add(time.Minute))
	edit := func(f func(*Msg)) Msg { m := later; f(&m); return m }
	for name, x := range map[string]struct {
		m  Msg
		ok bool
	}{
		"sah":                          {later, true},
		"jeda diubah di jalan":         {edit(func(m *Msg) { m.Delay = 5 }), false},
		"jeda ditambahkan hub":         {edit(func(m *Msg) { m.By = wolRing[0].sign(wolTarget, tag, wolMacs, now.Add(time.Minute)) }), false},
		"hanya tanda tangan PC tujuan": {edit(func(m *Msg) { m.By = "" }), false},
		"jeda dilepas, tanpa tanda tangan PC tujuan": {edit(func(m *Msg) { m.Delay, m.Sig = 0, "" }), false},
		"terlalu lama": {edit(func(m *Msg) {
			m.Delay, m.By = 61, wolRing[0].signLater(wolTarget, tag, wolMacs, 61, now.Add(time.Minute))
		}), false},
		"negatif": {edit(func(m *Msg) { m.Delay = -1 }), false},
	} {
		if why := new(wolGate).check(conf, x.m, now); (why == "") != x.ok {
			t.Errorf("%s: %q, harusnya boleh = %v", name, why, x.ok)
		}
	}

	slept, wake := make(chan time.Duration, 9), make(chan bool)
	g := &wolGate{sleep: func(d time.Duration) { slept <- d; <-wake }}
	sent, said := make(chan string, 9), make(chan string, 9)
	run := func(m Msg, name string) bool {
		return g.handle(conf, m, time.Now(), func([]string) int { sent <- name; return 1 }, func(s string) { said <- name + " " + s })
	}
	if !run(later, "berjeda") || <-said != "berjeda same" || <-slept != 30*time.Second {
		t.Fatal("perintah berjeda harus dijawab begitu diterima, lalu menunggu 30 detik")
	}
	if !run(base, "biasa") || <-sent != "biasa" || <-said != "biasa same" {
		t.Fatal("perintah lain terhalang perintah yang menunggu")
	}
	wake <- true // jedanya lewat, tetapi perintah biasa baru saja dikirim: tetap satu per 10 detik
	if d := <-slept; d >= wolEvery || len(sent) != 0 {
		t.Fatalf("menunggu giliran %v, %d dikirim", d, len(sent))
	}
	g.mu.Lock()
	g.last = time.Now().Add(-wolEvery)
	g.mu.Unlock()
	wake <- true
	if <-sent != "berjeda" || len(said) != 0 {
		t.Fatal("perintah berjeda tidak dikirim sesudah gilirannya, atau dijawab dua kali")
	}
	for i := range wolWaitMax + 1 {
		if ok := run(later, "banyak"); ok != (i < wolWaitMax) {
			t.Fatalf("perintah berjeda ke-%d: diterima %v", i+1, ok)
		}
	}
	close(wake)
}

// Jeda dari aplikasi lewat hub: hanya ke penjaga yang menyebut mengenalnya, tanpa paket dari PC ini sendiri. Perintah tanpa
// jeda sesudahnya tidak terhalang. Hub yang belum mengenal jeda tidak pernah disuruh mengirim.
func TestWakeAppDelay(t *testing.T) {
	h := newBangunHub(t)
	home := testHome(1)
	_, off := h.host(wolTarget, h.token(wakerMail), wolKey, home, wolMacs, false)
	off()
	tok := h.token(wakerMail)
	old := h.dial(Msg{T: "register", ID: "200000001", Key: strings.Repeat("k", 32), Token: h.token(wakerMail), Wol: wolRelay, Nets: wolRing.tags(home)})
	old.expect(t, "registered")
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return h.url, "" }, conf: wolConf{Token: tok, Ring: wolRing, Home: home}, send: sent.send}
	if code, out := app.serve(wakeIn{ID: wolTarget, Check: true, Delay: 30}); code != 200 || out.(wakeRep).Net != "same" || len(out.(wakeRep).Relays) != 0 {
		t.Fatalf("pemeriksaan, penjaga tanpa jeda: %d %+v", code, out)
	}
	if code, out := app.serve(wakeIn{ID: wolTarget, Delay: 30}); code != 409 || !strings.Contains(fmt.Sprint(out), "versi lama") {
		t.Fatalf("penjaga tanpa jeda: %d %v", code, out)
	}
	old.none(t, "wol", 60*time.Millisecond)

	in := h.dial(guardRegister(h.guardCred(tok, "Raspberry", ""), wolConf{Ring: wolRing, Home: home}))
	in.expect(t, "registered")
	code, out := app.serve(wakeIn{ID: wolTarget, Delay: 30})
	if r, _ := out.(wakeRep); code != 200 || r.Local != 0 || r.Relayed != 1 || len(r.Guards) != 1 || r.Guards[0].Name != "Raspberry" || len(sent.macs) != 0 {
		t.Fatalf("berjeda: %d %+v", code, out)
	}
	m := in.expect(t, "wol")
	if why := new(wolGate).check(wolConf{Token: "x", Ring: openHalves(wolRing[0].half()), Home: home}, m, time.Now()); m.Delay != 30 || why != "" {
		t.Fatalf("yang sampai di penjaga: %+v (%s)", m, why)
	}
	if code, out = app.serve(wakeIn{ID: wolTarget}); code != 200 || out.(wakeRep).Relayed != 2 {
		t.Fatalf("perintah biasa sesudahnya: %d %+v", code, out)
	}
	// tanpa jeda, penjaga dari sebelum ada jeda mendapat pesan yang bentuknya sama seperti dulu
	b, _ := json.Marshal(old.expect(t, "wol"))
	if strings.Contains(string(b), "delay") {
		t.Fatalf("perintah biasa: %s", b)
	}
	for _, d := range []int{-1, 61} {
		if code, _ = app.serve(wakeIn{ID: wolTarget, Delay: d}); code != 400 {
			t.Errorf("jeda %d: %d", d, code)
		}
	}
	if code, _, _ = h.do("POST", "/api/account/wake", jar{bearer: tok}, map[string]any{"id": wolTarget, "delay": 30}); code != 400 {
		t.Errorf("jeda tanpa tanda tangan: %d", code)
	}

	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // hub sebelum ada jeda
		if r.Method == http.MethodPost {
			posts++
		}
		writeJSON(w, map[string]any{"net": "same", "relays": []string{"200000001"}, "relayed": 1, "macs": wolMacs, "tag": testTag(1)})
	}))
	defer srv.Close()
	app.hub = func() (string, string) { return srv.URL, "" }
	for _, check := range []bool{true, false} {
		if code, out = app.serve(wakeIn{ID: wolTarget, Macs: wolMacs, Delay: 30, Check: check}); code != 409 || posts != 0 || !strings.Contains(fmt.Sprint(out), "Perbarui server") {
			t.Fatalf("hub lama: %d %v, %d POST", code, out, posts)
		}
	}
}

// Aplikasi lama membaca devices saja, dan hub lama membaca berkas akun yang sama: keduanya tidak melihat HP dan penjaga
// sebagai PC atau token.
func TestWakersInvisibleToOldVersions(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	h.host("200000001", h.token(wakerMail), wolKey, testHome(1), nil, false)
	hp, cred := h.phone(tok, "HP"), h.guardCred(tok, "Raspberry", "")
	h.dial(guardRegister(cred, wolConf{Ring: wolRing})).expect(t, "registered")

	_, out, _ := h.do("GET", "/api/account/devices", jar{bearer: tok}, nil)
	list, _ := out["devices"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["id"] != "200000001" || len(out["guards"].([]any)) != 2 {
		t.Fatalf("daftar: %v", out)
	}

	b, err := os.ReadFile(h.accts.path)
	if err != nil {
		t.Fatal(err)
	}
	var old struct { // accountStore sebelum ada HP dan penjaga
		Users  map[string]*acctUser `json:"users"`
		Tokens map[string]acctToken `json:"tokens"`
		Devs   map[string][]acctDev `json:"devices"`
		Resets map[string]acctReset `json:"resets,omitempty"`
		Owned  bool                 `json:"tokensOwned,omitempty"`
	}
	if err := json.Unmarshal(b, &old); err != nil || len(old.Devs[wakerMail]) != 1 || old.Tokens[tokenKey(tok)].Email != wakerMail {
		t.Fatalf("berkas akun di hub lama: %+v %v", old, err)
	}
	for _, c := range []string{hp.cookie, cred} {
		if _, ok := old.Tokens[tokenKey(c)]; ok || strings.Contains(string(b), c) {
			t.Fatal("kredensial terbaca sebagai token, atau tersimpan utuh")
		}
	}
	// hub lama menulis ulang berkasnya tanpa tabel itu; hub ini lalu membukanya lagi
	b, _ = json.Marshal(old)
	os.WriteFile(h.accts.path+".lama", b, 0o600)
	st, err := openAccounts(h.accts.path + ".lama")
	if err != nil || st.Wakers == nil || st.who(tok) != wakerMail {
		t.Fatalf("berkas dari hub lama: %v", err)
	}
}

// Tautan dari aplikasi: alamat hub, lalu kode di belakang '#'. Hanya tautan penjaga yang memuat paruh pemeriksa kunci
// bangun; benihnya tidak pernah ada di tautan mana pun, dan hub tidak pernah menerima paruhnya.
func TestAppPairLink(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	app := newFakeApp(h.url, acctSess{wakerMail, tok, simKey})
	keys := ""
	app.wake = func(got string) string {
		if got != tok {
			t.Errorf("kunci diminta untuk token lain")
		}
		return keys
	}
	pair := func(kind string) (int, map[string]any) {
		return app.post(map[string]string{"action": "pair", "kind": kind, "name": "Ruang  tamu"})
	}
	if code, out := pair(wakerGuard); code != 409 || out["error"] == nil {
		t.Fatalf("penjaga tanpa kunci bangun: %d %v", code, out)
	}
	keys = wolKey + " " + wolKeyAlien
	for kind, halves := range map[string]int{wakerPhone: 0, wakerGuard: 2} {
		code, out := pair(kind)
		link, _ := out["link"].(string)
		rest, ok := strings.CutPrefix(link, h.url+"/bangun#")
		if code != 200 || !ok || out["minutes"] != 10.0 || out["name"] != "Ruang tamu" || strings.Contains(link, wolKey) || strings.Contains(link, wolKeyAlien) {
			t.Fatalf("%s: %d %v", kind, code, out)
		}
		once, half, _ := strings.Cut(rest, ".")
		if ring := openHalves(half); len(ring) != halves || (halves > 0 && !slices.Equal(ring.tags(testHome(1)), openRing(keys).tags(testHome(1)))) {
			t.Fatalf("%s: %d paruh kunci", kind, len(ring))
		}
		if code, _, _ := h.do("POST", "/api/bangun/pasang", jar{origin: h.url}, map[string]string{"code": once, "kind": kind}); code != 200 {
			t.Fatalf("%s: kode dari tautan ditolak: %d", kind, code)
		}
	}
	h.accts.mu.Lock()
	seen := h.seen.String()
	h.accts.mu.Unlock()
	for _, k := range openRing(keys) {
		if strings.Contains(seen, k.half()) || strings.Contains(seen, k.half()[64:]) {
			t.Fatal("paruh kunci sampai ke hub")
		}
	}
	_, out := app.devs("GET", nil)
	guards := out["guards"].([]any)
	if len(guards) != 2 {
		t.Fatalf("daftar: %v", out)
	}
	id := guards[0].(map[string]any)["id"].(string)
	if code, _ := app.post(map[string]string{"action": "unpair", "id": id}); code != 200 || len(h.rows(tok)) != 1 {
		t.Fatalf("mengeluarkan: %d", code)
	}

	// hub versi lama: tidak ada jalannya, dan daftarnya tidak menyebut guards
	was := newFakeApp(newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/account/devices" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"devices": []any{}})
	}).URL, acctSess{wakerMail, tok, simKey})
	was.wake = app.wake
	for _, action := range []string{"pair", "unpair"} {
		if code, out := was.post(map[string]string{"action": action, "kind": wakerGuard, "name": "x", "id": id}); code != 404 || !strings.Contains(fmt.Sprint(out["error"]), "Perbarui server") {
			t.Fatalf("%s di hub lama: %d %v", action, code, out)
		}
	}
	if _, out := was.devs("GET", nil); out["guards"] != nil {
		t.Fatalf("daftar dari hub lama: %v", out)
	}
}
