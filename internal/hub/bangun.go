package hub

// HP, browser, dan perangkat kecil yang hanya bisa membangunkan PC (FIT-13). Mereka tidak pernah mendapat token akun atau
// kunci akun, melainkan kredensial sendiri di tabel tersendiri (AccountStore.Wakers). Jalan lain di hub mencari token di
// AccountStore.Tokens, jadi kredensial ini ditolak di sana, juga oleh hub versi lama yang membaca berkas akun yang sama.
//
//   - HP (wakerPhone) hanya bisa melihat PC yang bisa dinyalakan, menyalakannya, dan mengeluarkan dirinya sendiri.
//     Kredensialnya cookie yang dipasang hub, tidak terbaca skrip halaman. HP tidak memegang kunci, jadi hanya bisa
//     menyalakan PC yang menandatangani MAC-nya sendiri.
//   - Penjaga (WakerGuard) hanya bisa mendaftar sebagai penjaga di /ws/host dan mengeluarkan dirinya sendiri. Dari tautannya
//     ia mendapat paruh pemeriksa kunci bangun (WakeKey.half), jadi ia memeriksa sendiri perintah dari hub.
//
// Memasangkan: aplikasi yang masuk akun meminta kode sekali pakai (/api/account/pair) dan membuat tautan <hub>/bangun#<kode>;
// untuk penjaga diikuti .<paruh kunci> untuk tiap kunci. Yang di belakang '#' tidak pernah dikirim browser ke server, dan
// paruh kunci tidak boleh diteruskan ke hub: yang ditukarkan di /api/bangun/pasang hanya kodenya.

import (
	"cmp"
	"crypto/subtle"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/wake"
)

const (
	wakerPhone = "phone" // HP atau browser

	wakerTTL   = 400 * 24 * time.Hour // kredensial berakhir sesudah selama ini tidak dipakai; browser juga membatasi cookie 400 hari
	wakerRenew = 24 * time.Hour       // paling sering selama ini sekali perpanjangannya ditulis ke berkas akun
	wakerMax   = 20                   // HP dan penjaga per akun
	pairTTL    = 10 * time.Minute     // umur kode sekali pakai

	guardTagMax = proto.WakeKeyMax * 8 // tanda jaringan satu penjaga: 8 jaringan dengan tiap kunci

)

// Alasan sebuah PC tidak bisa dinyalakan dari HP sekarang (wakePC.Why, dan why di jawaban 409 /api/bangun/nyala).
const (
	wakeAppOnly = "app" // PC itu tidak punya tanda tangan sendiri (versi lama, atau mati sejak password akun berganti)
	wakeNoKey   = "key" // tidak satu pun penjaga yang menyala memegang kunci untuk memeriksa tanda tangan PC itu
)

// Alasan kredensial ditolak, supaya HP dan penjaga bisa mengatakan apa yang harus dilakukan.
const (
	wakerRemoved = "removed" // tidak dikenal: dikeluarkan dari akun, terlalu lama tidak dipakai, atau dipasangkan di perangkat lain

)

// waker = satu HP atau penjaga. Kredensialnya "<ID>.<rahasia>"; yang disimpan hanya hash-nya.
type waker struct {
	Email   string `json:"email"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Hash    string `json:"hash"`
	Created int64  `json:"created"`
	Last    int64  `json:"last"` // terakhir dipakai
	Exp     int64  `json:"exp"`
	HTTPS   bool   `json:"https,omitempty"` // dipasangkan lewat halaman HTTPS, jadi cookie-nya Secure
	Again   bool   `json:"again,omitempty"` // password akun berganti: kredensialnya berakhir, barisnya tinggal
}

// wakePair = satu kode yang belum ditukarkan. Hanya di memori: hub yang dimulai ulang membuang kode yang tersisa.
type wakePair struct {
	email, kind, name string
	id                string // baris yang dipasangkan ulang; kosong = perangkat baru
	tok               string // hash token yang memintanya: kodenya hanya berlaku selama token itu berlaku
	exp               int64
}

// ---------------- tabel kredensial ----------------

// wakersOf = HP dan penjaga milik email yang masih ada, yang dipasangkan lebih dulu di depan (s.mu dipegang).
func (s *AccountStore) wakersOf(email string) (out []string) {
	for id, w := range s.Wakers {
		if w.Email == email && (w.Again || w.Exp >= s.Now().Unix()) {
			out = append(out, id)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(s.Wakers[a].Created, s.Wakers[b].Created), cmp.Compare(a, b))
	})
	return out
}

// pairCode membuat kode sekali pakai untuk HP atau penjaga bernama name, diminta dengan token tok. id = baris yang
// dipasangkan ulang; jenisnya tetap, dan name kosong berarti namanya juga.
func (s *AccountStore) pairCode(email, tok, kind, name, id string) (out wake.PairRep, e *proto.AcctErr) {
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if id != "" {
		w, ok := s.Wakers[id]
		if !ok || w.Email != email {
			return out, &proto.AcctErr{Code: 410, Msg: "HP atau penjaga itu tidak ada lagi di daftar. Tambahkan sebagai yang baru."}
		}
		kind, name = w.Kind, cmp.Or(name, w.Name)
	}
	switch {
	case kind != wakerPhone && kind != proto.WakerGuard:
		return out, &proto.AcctErr{Code: 400, Msg: "Data tidak terbaca"}
	case name == "":
		return out, &proto.AcctErr{Code: 400, Msg: "Beri nama dulu, misalnya tempat atau pemiliknya"}
	case id == "" && len(s.wakersOf(email)) >= wakerMax:
		return out, wakerFull
	}
	now := s.Now()
	for k, p := range s.pairs {
		if p.exp < now.Unix() {
			delete(s.pairs, k)
		}
	}
	code := common.RandHex(16)
	s.pairs[proto.TokenKey(code)] = wakePair{email: email, kind: kind, name: name, id: id, tok: proto.TokenKey(tok), exp: now.Add(pairTTL).Unix()}
	return wake.PairRep{Code: code, Kind: kind, Name: name, Minutes: int(pairTTL / time.Minute)}, nil
}

var wakerFull = &proto.AcctErr{Code: 409, Msg: "Akun ini sudah punya 20 HP dan penjaga. Keluarkan dulu yang tidak dipakai lagi."}

// pair menukarkan kode dengan kredensial baru; sesudah itu kodenya habis. kind = jenis yang menukarkan: kode untuk jenis
// lain ditolak tanpa dihabiskan. Memasangkan ulang mengganti kredensial lama baris itu.
func (s *AccountStore) pair(code, kind string, https bool) (cred, id string, w waker, e *proto.AcctErr) {
	k := proto.TokenKey(code)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	now := s.Now()
	p, ok := s.pairs[k]
	old, had := s.Wakers[p.id]
	switch {
	case !ok || p.exp < now.Unix() || !s.valid(p.email, p.tok) || (p.id != "" && !had):
		delete(s.pairs, k)
		return "", "", w, &proto.AcctErr{Code: 410, Msg: "Tautan ini sudah dipakai atau kedaluwarsa. Buat yang baru di aplikasi FarGrip."}
	case p.kind != kind && p.kind == proto.WakerGuard:
		return "", "", w, &proto.AcctErr{Code: 409, Msg: "Tautan ini untuk penjaga, bukan untuk HP atau browser. Buat tautan untuk HP di aplikasi FarGrip."}
	case p.kind != kind:
		return "", "", w, &proto.AcctErr{Code: 409, Msg: "Tautan ini untuk HP atau browser, bukan untuk penjaga. Buat tautan untuk penjaga di aplikasi FarGrip."}
	case p.id == "" && len(s.wakersOf(p.email)) >= wakerMax:
		return "", "", w, wakerFull
	}
	// ID 12 angka: aplikasi lama menampilkan penjaga yang mengirim sinyal sebagai ID, dan ID PC hanya 9 angka
	for id = p.id; id == ""; {
		if x := common.RandDigits(12); s.Wakers[x].Email == "" {
			id = x
		}
	}
	cred = id + "." + common.RandHex(32)
	w = waker{Email: p.email, Kind: p.kind, Name: p.name, Hash: proto.TokenKey(cred), Created: now.Unix(), Last: now.Unix(), Exp: now.Add(wakerTTL).Unix(), HTTPS: https}
	if had {
		w.Created = old.Created
	}
	s.Wakers[id] = w
	if err := s.save(); err != nil {
		if delete(s.Wakers, id); had {
			s.Wakers[id] = old
		}
		log.Printf("akun: gagal simpan: %v", err)
		return "", "", w, &proto.AcctErr{Code: 500, Msg: "Server gagal menyimpan. Coba lagi."}
	}
	delete(s.pairs, k)
	return cred, id, w, nil
}

// waker memeriksa kredensial cred untuk jenis kind dan memperpanjangnya. why kosong = sah, selain itu alasannya.
func (s *AccountStore) waker(cred, kind string) (id string, w waker, why string) {
	id, _, _ = strings.Cut(cred, ".")
	s.Mu.Lock()
	defer s.Mu.Unlock()
	w, ok := s.Wakers[id]
	switch {
	case !ok || w.Kind != kind || subtle.ConstantTimeCompare([]byte(w.Hash), []byte(proto.TokenKey(cred))) != 1:
		return "", waker{}, wakerRemoved
	case w.Again:
		return "", waker{}, proto.WakerAgain
	case w.Exp < s.Now().Unix():
		return "", waker{}, wakerRemoved
	}
	if s.touchWaker(id) {
		s.save()
	}
	return id, s.Wakers[id], ""
}

// touchWaker: HP atau penjaga id dipakai sekarang. Yang sudah berakhir tidak dihidupkan lagi. true = umurnya diperpanjang,
// jadi berkasnya perlu disimpan (s.mu dipegang).
func (s *AccountStore) touchWaker(id string) bool {
	now := s.Now()
	w, ok := s.Wakers[id]
	if !ok || w.Again || w.Exp < now.Unix() {
		return false
	}
	w.Last = now.Unix()
	renew := w.Exp <= now.Add(wakerTTL-wakerRenew).Unix()
	if renew {
		w.Exp = now.Add(wakerTTL).Unix()
	}
	s.Wakers[id] = w
	return renew
}

// endWaker mengeluarkan HP atau penjaga id dari akun email.
func (s *AccountStore) endWaker(email, id string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if w, ok := s.Wakers[id]; ok && w.Email == email {
		delete(s.Wakers, id)
		s.save()
	}
}

// staleWakers: password akun berganti, jadi kunci bangunnya juga. Semua kredensial berakhir, tetapi barisnya tinggal dengan
// tanda "harus dipasangkan ulang". Dipanggil dengan s.mu terkunci.
func (s *AccountStore) staleWakers(email string) {
	for _, id := range s.wakersOf(email) {
		w := s.Wakers[id]
		w.Again = true
		s.Wakers[id] = w
	}
}

// ---------------- penjaga yang tersambung ----------------

// serveGuard melayani penjaga yang bukan PC, sesudah pesan pertamanya di /ws/host. Ia dicatat di Hub.guards, bukan
// Hub.hosts, jadi tidak pernah tampil sebagai PC dan tidak ada yang bisa menyambunginya.
func (h *Hub) serveGuard(ws *proto.WsConn, ip string, reg proto.Msg) {
	if h.Accts == nil {
		ws.Send(proto.Msg{T: "error", Reason: "bad-register"})
		return
	}
	if !h.RegLim.allow(ip) {
		ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
		return
	}
	id, w, why := h.Accts.waker(reg.Token, proto.WakerGuard)
	if why != "" {
		ws.Send(proto.Msg{T: proto.AcctRevoked, Reason: why})
		return
	}
	g := &hubHost{id: id, ws: ws, acct: w.Email, tok: "guard " + id, wol: wake.WolRelay, guard: w.Name,
		nets: cleanTags(reg.Nets, guardTagMax), delay: reg.Delay}
	h.Mu.Lock()
	old := h.guards[id]
	h.guards[id] = g
	h.Mu.Unlock()
	if old != nil {
		old.ws.Close()
	}
	h.Accts.Mu.Lock()
	offline := h.Accts.track(id)
	h.Accts.Mu.Unlock()
	defer func() {
		offline()
		h.Mu.Lock()
		gone := h.guards[id] == g
		if gone {
			delete(h.guards, id)
		}
		h.Mu.Unlock()
		if gone {
			h.Accts.Mu.Lock()
			h.Accts.touchWaker(id)
			h.Accts.save()
			h.Accts.Mu.Unlock()
			h.notifyAcct(nil, w.Email)
		}
		log.Printf("[hub] penjaga %s offline", id)
	}()
	// Dicek lagi setelah tercatat: yang dikeluarkan sebelum ini terlihat di sini, yang sesudahnya diputus dropGuards.
	if _, _, why = h.Accts.waker(reg.Token, proto.WakerGuard); why != "" {
		ws.Send(proto.Msg{T: proto.AcctRevoked, Reason: why})
		return
	}
	h.noteMates(g)
	log.Printf("[hub] penjaga %s online, %d tanda jaringan", id, len(g.nets))
	ws.Send(proto.Msg{T: "registered", ID: id, Name: w.Name, Wol: proto.WolGuard})
	h.notifyAcct(nil, w.Email)
	for {
		var in proto.Msg
		if err := ws.C.ReadJSON(&in); err != nil {
			return
		}
		if in.T == "wol" {
			h.wakeAnswer(id, in.SID, in.Reason)
		}
	}
}

// dropGuards memutus penjaga akun email yang kredensialnya baru berakhir (id kosong = semuanya), dan memberi tahu alasannya.
func (h *Hub) dropGuards(email, id string) {
	var drop []*hubHost
	h.Mu.Lock()
	for gid, g := range h.guards {
		if g.acct == email && (id == "" || gid == id) {
			delete(h.guards, gid)
			drop = append(drop, g)
		}
	}
	h.Mu.Unlock()
	for _, g := range drop {
		h.Accts.Mu.Lock()
		why := wakerRemoved
		if h.Accts.Wakers[g.id].Again {
			why = proto.WakerAgain
		}
		h.Accts.Mu.Unlock()
		go func() {
			g.ws.Send(proto.Msg{T: proto.AcctRevoked, Reason: why})
			g.ws.Close()
		}()
	}
}

// wakerRow = satu HP atau penjaga di daftar untuk aplikasi.
type wakerRow struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Online bool   `json:"online"` // hanya penjaga yang bisa online
	Last   int64  `json:"last"`   // terakhir dipakai (unix detik)
	Again  bool   `json:"again"`  // harus dipasangkan ulang
	// kunci bangun yang bisa diperiksanya, seperti kids milik PC; hanya penjaga yang online. Kunci sebuah PC yang tidak ada di
	// sini baru dikenalnya sesudah dipasangkan ulang.
	Kids []string `json:"kids,omitempty"`
}

func (h *Hub) wakerList(email string) []wakerRow {
	out := []wakerRow{}
	h.Accts.Mu.Lock()
	for _, id := range h.Accts.wakersOf(email) {
		w := h.Accts.Wakers[id]
		out = append(out, wakerRow{ID: id, Name: w.Name, Kind: w.Kind, Last: w.Last, Again: w.Again})
	}
	h.Accts.Mu.Unlock()
	h.Mu.Lock()
	defer h.Mu.Unlock()
	for i := range out {
		if g := h.guards[out[i].ID]; g != nil {
			out[i].Online, out[i].Last, out[i].Kids = true, time.Now().Unix(), g.kids()
		}
	}
	return out
}

// ---------------- alamat ----------------

// hubOrigin: permintaan r dikirim halaman di alamat hub ini sendiri. https = skema halaman itu: di belakang proxy, hub hanya
// melihat HTTP polos. Proxy itu harus meneruskan Host apa adanya.
func hubOrigin(r *http.Request) (https, ok bool) {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return false, false
	}
	return u.Scheme == "https", true
}

// wakeCookie = nama cookie HP di alamat hub yang dibuka r. Browser tidak membedakan port, jadi dua hub di satu nama host
// akan saling menimpa cookie yang namanya sama.
func wakeCookie(r *http.Request) string {
	return "bd_bangun_" + proto.TokenKey(strings.ToLower(r.Host))[:12]
}

// setWakeCookie memasang kredensial HP, atau menghapusnya (cred kosong). Dipasang server, karena Safari menghapus yang
// disimpan skrip sesudah 7 hari tanpa kunjungan.
func setWakeCookie(w http.ResponseWriter, r *http.Request, cred string, https bool) {
	c := &http.Cookie{Name: wakeCookie(r), Value: cred, Path: proto.WakePath, MaxAge: int(wakerTTL / time.Second), HttpOnly: true, Secure: https, SameSite: http.SameSiteStrictMode}
	if cred == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// wakePC = satu PC di daftar untuk HP.
type wakePC struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	Last   int64  `json:"last"`
	// Why kosong = bisa dicoba dari HP. wakeAppOnly: hanya dari aplikasi, dan Net kosong. wakeNoKey: penjaganya harus
	// dipasangkan ulang, atau PC penjaganya online bersamaan sebentar dengan PC lain di akun ini; dari aplikasi mungkin tetap bisa.
	Why    string   `json:"why"`
	Net    string   `json:"net"`    // "same" | "none" | "unknown" (wakeRelays)
	Relays []string `json:"relays"` // nama penjaga yang akan mengirimnya; kosong bila Why terisi
}

// wakerRoutes memasang halaman /bangun, /api/account/pair dan /unpair untuk aplikasi (token akun), dan /api/bangun/ untuk HP
// dan penjaga. Hanya hub dengan akun yang memasangnya, jadi hub di dalam aplikasi tidak punya halaman itu.
func (h *Hub) wakerRoutes(post func(func(http.ResponseWriter, *http.Request, acctIn)) http.HandlerFunc) {
	st := h.Accts
	h.mux.HandleFunc("/bangun", servePage("bangun.html", adminCSP))
	fail := func(w http.ResponseWriter, code int, msg, why string) {
		w.WriteHeader(code)
		out := map[string]string{"error": msg}
		if why != "" {
			out["why"] = why
		}
		common.WriteJSON(w, out)
	}
	member := func(f func(w http.ResponseWriter, email, tok string, in acctIn)) http.HandlerFunc {
		return post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
			tok := Bearer(r)
			email := st.Who(tok)
			if email == "" {
				fail(w, 401, "Sesi berakhir, silakan masuk lagi", "")
				return
			}
			f(w, email, tok, in)
		})
	}
	end := func(email, id string) {
		st.endWaker(email, id)
		h.dropGuards(email, id)
		h.notifyAcct(nil, email)
	}
	// {kind, name} = perangkat baru, {id} = memasangkan ulang -> PairRep
	h.mux.HandleFunc("/api/account/pair", member(func(w http.ResponseWriter, email, tok string, in acctIn) {
		out, e := st.pairCode(email, tok, in.Kind, in.Name, in.ID)
		if e != nil {
			fail(w, e.Code, e.Msg, "")
			return
		}
		common.WriteJSON(w, out)
	}))
	// {id}: mengeluarkan HP atau penjaga; kredensialnya langsung berakhir
	h.mux.HandleFunc("/api/account/unpair", member(func(w http.ResponseWriter, email, _ string, in acctIn) {
		if !common.IdRe.MatchString(in.ID) { // dropGuards tanpa ID memutus semuanya
			fail(w, 400, "Data tidak terbaca", "")
			return
		}
		end(email, in.ID)
		common.WriteJSON(w, map[string]bool{"ok": true})
	}))

	ours := func(w http.ResponseWriter, r *http.Request) (https, ok bool) {
		if https, ok = hubOrigin(r); !ok {
			fail(w, 403, "Permintaan ini hanya diterima dari halaman hub itu sendiri", "")
		}
		return https, ok
	}
	// phone = HP yang mengirim r, dari cookie-nya. Dijawab di sini bila tidak ada atau tidak berlaku; selain itu cookie-nya
	// dipasang lagi, jadi umurnya di browser ikut diperpanjang.
	phone := func(w http.ResponseWriter, r *http.Request) (id string, me waker, ok bool) {
		c, err := r.Cookie(wakeCookie(r))
		if err != nil {
			fail(w, 401, "HP atau browser ini belum dipasangkan. Buat tautannya di aplikasi FarGrip.", "none")
			return "", me, false
		}
		id, me, why := st.waker(c.Value, wakerPhone)
		switch why {
		case "":
			setWakeCookie(w, r, c.Value, me.HTTPS)
			return id, me, true
		case proto.WakerAgain:
			fail(w, 401, "Password akun sudah diganti, jadi HP atau browser ini harus dipasangkan ulang dari aplikasi FarGrip.", why)
		default:
			fail(w, 401, "HP atau browser ini sudah dikeluarkan dari akun, atau terlalu lama tidak dipakai. Pasangkan lagi dari aplikasi FarGrip.", why)
		}
		return "", me, false
	}
	// {code, kind}: HP mendapat cookie, penjaga mendapat kredensialnya di jawaban
	h.mux.HandleFunc(proto.WakePath+"/pasang", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		https, ok := false, true
		if in.Kind != proto.WakerGuard {
			in.Kind = wakerPhone
			https, ok = ours(w, r)
		}
		if !ok {
			return
		}
		cred, id, me, e := st.pair(in.Code, in.Kind, https)
		if e != nil {
			fail(w, e.Code, e.Msg, "")
			return
		}
		// HP yang masih dipasangkan di akun ini memakai tautan baru: baris dan kredensial lamanya diganti yang baru
		if c, err := r.Cookie(wakeCookie(r)); err == nil && me.Kind == wakerPhone {
			if old, was, why := st.waker(c.Value, wakerPhone); why == "" && was.Email == me.Email {
				st.endWaker(was.Email, old)
			}
		}
		h.dropGuards(me.Email, id) // dipasangkan ulang: pemegang kredensial lamanya diputus
		h.notifyAcct(nil, me.Email)
		log.Printf("[hub] %s %s dipasangkan ke sebuah akun", me.Kind, id)
		out := map[string]string{"id": id, "name": me.Name, "kind": me.Kind}
		if me.Kind == proto.WakerGuard {
			out["cred"] = cred
		} else {
			setWakeCookie(w, r, cred, https)
		}
		common.WriteJSON(w, out)
	}))
	// PC yang bisa dinyalakan, dan lewat siapa
	h.mux.HandleFunc(proto.WakePath+"/pc", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			fail(w, 405, "Metode tidak didukung", "")
			return
		}
		_, me, ok := phone(w, r)
		if !ok {
			return
		}
		devs, out := st.Devices(me.Email), []wakePC{}
		h.Mu.Lock()
		for _, d := range devs {
			if len(d.Macs) == 0 {
				continue
			}
			x := wakePC{ID: d.ID, Name: d.Name, Last: d.Last, Why: wakeAppOnly, Relays: []string{}}
			if hh := h.Hosts[d.ID]; hh != nil && hh.acct == me.Email {
				x.Online, x.Last = true, time.Now().Unix()
			}
			if d.Sig != "" {
				var via []*hubHost
				x.Net, via, x.Why = h.phoneRelays(me.Email, d)
				x.Relays = relayNames(via, devs)
			}
			out = append(out, x)
		}
		h.Mu.Unlock()
		common.WriteJSON(w, map[string]any{"name": me.Name, "pcs": out})
	})
	// {id}: nyalakan. relays = nama penjaga yang memastikan sudah mengirim
	h.mux.HandleFunc(proto.WakePath+"/nyala", post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		if _, ok := ours(w, r); !ok {
			return
		}
		_, me, ok := phone(w, r)
		if !ok {
			return
		}
		devs, why := st.Devices(me.Email), ""
		h.Mu.Lock()
		for _, d := range devs {
			switch {
			case d.ID != in.ID || len(d.Macs) == 0:
			case d.Sig == "":
				why = wakeAppOnly
			default:
				_, _, why = h.phoneRelays(me.Email, d)
			}
		}
		h.Mu.Unlock()
		switch why {
		case wakeAppOnly:
			fail(w, 409, "PC itu hanya bisa dinyalakan dari aplikasi FarGrip, sampai ia menyala dan masuk akun lagi dengan versi terbaru.", why)
			return
		case wakeNoKey:
			fail(w, 409, "Penjaga yang sedang menyala belum bisa memeriksa perintah untuk PC itu, jadi akan menolaknya. Pasangkan ulang penjaganya, atau coba nyalakan PC itu dari aplikasi FarGrip.", why)
			return
		}
		out, via, e := h.wakeVia(me.Email, "", in.ID, "", 0, true, false)
		if e != nil {
			fail(w, e.Code, e.Msg, "")
			return
		}
		common.WriteJSON(w, map[string]any{"net": out.Net, "relays": relayNames(via, devs), "relayed": out.Relayed})
	}))
	// mengeluarkan diri sendiri: HP dengan cookie-nya, penjaga dengan kredensialnya
	h.mux.HandleFunc(proto.WakePath+"/lupa", post(func(w http.ResponseWriter, r *http.Request, _ acctIn) {
		var id string
		var me waker
		if cred := Bearer(r); cred != "" {
			why := ""
			if id, me, why = st.waker(cred, proto.WakerGuard); why != "" {
				fail(w, 401, "Penjaga ini sudah tidak terdaftar di akun", why)
				return
			}
		} else {
			_, ok := ours(w, r)
			if ok {
				id, me, ok = phone(w, r)
			}
			if !ok {
				return
			}
			w.Header().Del("Set-Cookie") // yang baru saja diperpanjang
			setWakeCookie(w, r, "", me.HTTPS)
		}
		end(me.Email, id)
		common.WriteJSON(w, map[string]bool{"ok": true})
	}))
}

// relayNames = nama penjaga untuk HP, yang tidak punya daftar PC akun.
func relayNames(via []*hubHost, devs []AcctDev) []string {
	out := []string{}
	for _, hh := range via {
		name := hh.guard
		for _, d := range devs {
			if name == "" && d.ID == hh.id {
				name = d.Name
			}
		}
		out = append(out, cmp.Or(name, common.FormatID(hh.id)))
	}
	slices.Sort(out)
	return out
}
