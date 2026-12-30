package main

// Kunci bangun: kunci acak untuk tanda jaringan dan tanda tangan Wake-on-LAN (wol.go). Kunci akun tidak dipakai di sana,
// karena diturunkan dari password: siapa pun yang melihat hasilnya bisa menebak password akun tanpa batas percobaan.
//
// PC yang belum punya kunci memintanya dari PC lain di akunnya, di dalam sesi PAKE mode "acct" (aksi wakeKeyAction), jadi
// hub dan pemegang token tidak pernah mendapatnya; kalau tidak ada yang memberi, PC itu membuat sendiri. Tiap PC
// menandatangani dengan kunci pertamanya dan tidak pernah menggantinya selama kunci akunnya sama; kunci lain yang ditemuinya
// disimpan untuk memeriksa. Jadi yang kemarin bisa dibangunkan tetap bisa, walau kunci baru muncul.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const (
	wakeKeyAction = "kunci-bangun"
	wakeKeyMax    = 64 // sebanyak token satu akun: tiap PC membuat paling banyak satu
)

// wakeKey = satu kunci bangun. Yang disimpan hanya benihnya (64 hex).
type wakeKey struct {
	kid string // pengenal yang boleh dilihat hub: sidik jari kunci publiknya
	sig ed25519.PrivateKey
	pub ed25519.PublicKey
	net []byte // kunci tanda jaringan
}

func derive(secret []byte, label string) []byte {
	b, err := hkdf.Key(sha256.New, secret, nil, label, 32)
	if err != nil {
		panic(err)
	}
	return b
}

func parseWakeKey(s string) (k wakeKey, ok bool) {
	seed, err := hex.DecodeString(s)
	if err != nil || len(seed) != 32 || hex.EncodeToString(seed) != s { // satu kunci, satu tulisan
		return k, false
	}
	k.sig = ed25519.NewKeyFromSeed(derive(seed, "bebasdesk-bangun-tanda-tangan"))
	k.pub = k.sig.Public().(ed25519.PublicKey)
	k.net = derive(seed, "bebasdesk-bangun-jaringan")
	k.kid = wakeKid(k.pub)
	return k, true
}

// Paruh pemeriksa sebuah kunci bangun = kunci publiknya dan kunci tanda jaringannya (128 hex). Hanya ini yang didapat penjaga
// yang bukan PC (bangun.go): cukup untuk menghitung tanda jaringannya sendiri dan memeriksa perintah bangun, tidak untuk
// menandatangani, dan benihnya tidak bisa dihitung darinya.
func (k wakeKey) half() string { return hex.EncodeToString(k.pub) + hex.EncodeToString(k.net) }

// openHalves membuka paruh-paruh yang dipisah titik, seperti di tautan penjaga. Gantungan kuncinya tidak bisa sign.
func openHalves(s string) (r wakeRing) {
	for _, x := range strings.Split(s, ".") {
		b, err := hex.DecodeString(x)
		if err != nil || len(b) != ed25519.PublicKeySize+32 || len(r) >= wakeKeyMax {
			continue
		}
		k := wakeKey{pub: ed25519.PublicKey(b[:ed25519.PublicKeySize]), net: b[ed25519.PublicKeySize:]}
		k.kid = wakeKid(k.pub)
		r = append(r, k)
	}
	return r
}

func wakeKid(pub ed25519.PublicKey) string {
	id := sha256.Sum256(pub)
	return hex.EncodeToString(id[:8])
}

type wakeRing []wakeKey

// openRing membuka gantungan kunci yang tersimpan (benih dipisah spasi).
func openRing(keys string) (r wakeRing) {
	for _, s := range strings.Fields(keys) {
		if k, ok := parseWakeKey(s); ok {
			r = append(r, k)
		}
	}
	return r
}

func (r wakeRing) find(kid string) (wakeKey, bool) {
	i := slices.IndexFunc(r, func(k wakeKey) bool { return k.kid == kid })
	if i < 0 {
		return wakeKey{}, false
	}
	return r[i], true
}

func (r wakeRing) lacks(kid string) bool { _, ok := r.find(kid); return !ok }

// addKeys menambahkan kunci yang belum ada di belakang; yang sudah ada tidak pernah digeser atau dibuang.
func addKeys(have, got string) string {
	out := strings.Fields(have)
	for _, s := range strings.Fields(got) {
		if _, ok := parseWakeKey(s); ok && !slices.Contains(out, s) && len(out) < wakeKeyMax {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// setAcct mengganti akun PC ini. Kunci bangun hanya berlaku bersama kunci akun yang dipakai mendapatkannya, jadi ikut hilang
// di simpanan yang sama begitu kunci akunnya berganti atau hilang. Semua jalan yang mengubah akun lewat sini.
func (c *Config) setAcct(s acctSess) {
	if s.Key != c.AcctKey || s.Key == "" {
		c.WakeKeys = ""
	}
	c.AcctEmail, c.AcctToken, c.AcctKey, c.AcctHub = s.Email, s.Token, s.Key, ""
}

// learnWakeKeys menyimpan kunci bangun yang didapat selagi kunci akunnya acctKey. false = tidak ada yang berubah: tidak ada
// yang baru, atau akunnya sudah berganti sejak itu.
func (c *Config) learnWakeKeys(acctKey, keys string) bool {
	now := addKeys(c.WakeKeys, keys)
	if acctKey == "" || acctKey != c.AcctKey || len(now) <= len(c.WakeKeys) {
		return false
	}
	c.WakeKeys = now
	return true
}

// tag = "<kid>.<tanda jaringan home>"; sesudah titik kosong bila jaringannya tidak dikenal.
func (k wakeKey) tag(home string) string {
	if home == "" {
		return k.kid + "."
	}
	m := hmac.New(sha256.New, k.net)
	m.Write([]byte(home))
	return k.kid + "." + hex.EncodeToString(m.Sum(nil)[:16])
}

// tags = tanda jaringan home dengan tiap kunci; yang pertama dengan kunci yang dipakai menandatangani.
func (r wakeRing) tags(home string) (out []string) {
	for _, k := range r {
		out = append(out, k.tag(home))
	}
	return out
}

// ---------------- serah terima ----------------

func wakeSealer(ke []byte) cipher.AEAD {
	b, _ := aes.NewCipher(derive(ke, "bebasdesk-serah-kunci-bangun"))
	g, _ := cipher.NewGCM(b)
	return g
}

// wakeKeyReply = jawaban PC ini atas permintaan kunci bangun dari pemanggil yang sudah lolos authGate. Hanya untuk mode
// akun: password PC ini saja tidak cukup. Dari pemanggil tidak ada yang disimpan. acctKey dan keys dibaca bersama: kunci
// milik akun yang baru tidak pernah jatuh ke pemanggil yang membuktikan kunci akun lama.
func wakeKeyReply(m Msg, ke []byte, acctKey, keys string) Msg {
	switch {
	case m.Mode != "acct" || len(ke) == 0:
		return Msg{T: "reject", SID: m.SID, Reason: "bad-action"}
	case m.cred.acctGone(acctKey):
		return Msg{T: "reject", SID: m.SID, Reason: "acct-bad"}
	}
	g := wakeSealer(ke)
	n := make([]byte, g.NonceSize())
	rand.Read(n)
	return Msg{T: "done", SID: m.SID, Reason: wakeKeyAction, SDP: hex.EncodeToString(g.Seal(n, n, []byte(keys), nil))}
}

func openWakeReply(ke []byte, s string) (keys string, ok bool) {
	g := wakeSealer(ke)
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) < g.NonceSize() {
		return "", false
	}
	b, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	return string(b), err == nil
}

var errWakeProof = errors.New("yang menjawab tidak punya kunci akun ini")

// askWakeKeys meminta kunci bangun dari PC id, seperti pengendali: PC itu harus membuktikan kunci akunnya lebih dulu, dan
// jawabannya hanya terbuka dengan kunci sesi pembuktian itu. hub = alamat dari acctHub, jadi tidak pernah http polos.
func askWakeKeys(d *websocket.Dialer, hub, id string, s acctSess, name string) (string, error) {
	u, err := url.Parse(hub)
	if err != nil {
		return "", err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else { // loopback atau Tailscale (secureHub)
		u.Scheme = "ws"
	}
	c, _, err := d.Dial(u.String()+"/ws/client", nil)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetReadLimit(64 << 10)
	c.SetReadDeadline(time.Now().Add(20 * time.Second))
	pc := newPakeClient(id, "acct", wakeKeyAction, name, pakeW("acct", id, s.Key), nil)
	c.WriteJSON(Msg{T: "connect", ID: id, V: pakeVersion, Mode: "acct", Token: s.Token, Action: wakeKeyAction, Name: name, Pake: hex.EncodeToString(pc.pA)})
	var ke []byte
	for {
		var m Msg
		if err := c.ReadJSON(&m); err != nil {
			return "", err
		}
		switch m.T {
		case "pake":
			k, ok := pc.finish(m.Pake, m.Conf)
			if !ok {
				return "", errWakeProof
			}
			ke = k.ke
			c.WriteJSON(Msg{T: "pake-ok", Conf: hex.EncodeToString(k.cA)})
		case "done":
			if ke == nil { // sebelum buktinya diperiksa
				return "", errWakeProof
			}
			if keys, ok := openWakeReply(ke, m.SDP); ok {
				return keys, nil
			}
			return "", errWakeProof
		case "reject", "error", "bye": // "bye": PC itu putus dari hub di tengah jalan, mis. sedang mendaftar ulang
			return "", errors.New(m.Reason)
		}
	}
}

// wakeKeeper melengkapi kunci bangun PC ini. Kabar hub (PC mana memegang kunci mana) hanya petunjuk: yang palsu
// membuang percobaan, tidak lebih.
type wakeKeeper struct {
	id, name string
	dial     *websocket.Dialer
	hub      func() (addr, msg string)
	state    func() (acctSess, string)
	add      func(acctKey, keys string) // Config.learnWakeKeys, lalu mendaftar ulang
	headless bool                       // tidak menyimpan apa pun (Host.headless), jadi tidak pernah membuat kunci
	poke     chan struct{}
	unit     time.Duration // satu detik, kecuali di tes

	makeAt time.Time       // kapan membuat kunci sendiri, bila sampai saat itu tidak ada yang memberi
	bad    map[string]bool // PC yang tidak bisa membuktikan kunci akun: tidak ditanya lagi sampai aplikasi dimulai ulang
	wrong  []time.Time     // kapan itu terjadi, sejam terakhir; tiap kali = satu tebakan password akun bagi yang menjawab
	pause  time.Duration   // jeda sesudah pertanyaan yang gagal, berlipat dua tiap kali
	askAt  time.Time       // tidak bertanya sebelum ini
}

// see: daftar PC akun mungkin berubah.
func (k *wakeKeeper) see() {
	if k == nil { // host yang dirakit tes
		return
	}
	select {
	case k.poke <- struct{}{}:
	default:
	}
}

func (k *wakeKeeper) run() {
	for {
		wait := k.step(time.Now())
		select {
		case <-k.poke:
		case <-time.After(wait):
		}
		time.Sleep(3*k.unit + mrand.N(7*k.unit)) // kabar beruntun jadi satu, dan PC lain tidak bertanya bersamaan
	}
}

const wakeWrongMax = 3 // jawaban tanpa bukti kunci akun per jam; sesudah itu tidak ada yang ditanya

// step melihat daftar PC akun sekali dan bertanya paling banyak ke satu PC. Hasil = kapan melihat lagi tanpa kabar hub.
func (k *wakeKeeper) step(now time.Time) time.Duration {
	defer guard("kunci bangun")
	soon, idle := 30*k.unit, 3600*k.unit
	s, keys := k.state()
	hub, msg := k.hub()
	if s.Token == "" || s.Key == "" || msg != "" {
		k.makeAt = time.Time{}
		return idle
	}
	var out struct {
		Devices []struct {
			ID     string
			Online bool
			Kids   []string
		}
	}
	if code, err := acctDo(http.MethodGet, hub, "devices", nil, s.Token, &out); err != nil || code != http.StatusOK {
		return soon
	}
	ring := openRing(keys)
	var ask []string
	for _, d := range out.Devices {
		if d.Online && d.ID != k.id && !k.bad[d.ID] && idRe.MatchString(d.ID) && len(ring) < wakeKeyMax && slices.ContainsFunc(d.Kids, ring.lacks) {
			ask = append(ask, d.ID)
		}
	}
	if len(ask) > 0 && !now.Before(k.askAt) {
		id := ask[mrand.IntN(len(ask))]
		got, err := askWakeKeys(k.dial, hub, id, s, k.name)
		if err == nil && len(addKeys(keys, got)) > len(keys) {
			log.Printf("kunci bangun diterima dari %s", formatID(id))
			k.pause, k.makeAt = 0, time.Time{} // kunci akun yang baru nanti menunggu dari awal lagi
			k.add(s.Key, got)
			return soon
		}
		k.pause = min(max(2*k.pause, soon), 600*k.unit)
		k.askAt = now.Add(k.pause)
		if errors.Is(err, errWakeProof) {
			log.Printf("kunci bangun dari %s ditolak: %v", formatID(id), err)
			if k.bad == nil {
				k.bad = map[string]bool{}
			}
			k.bad[id] = true
			k.wrong = append(slices.DeleteFunc(k.wrong, func(t time.Time) bool { return now.Sub(t) >= idle }), now)
			if len(k.wrong) >= wakeWrongMax {
				k.askAt = k.wrong[0].Add(idle)
			}
		}
	}
	switch {
	case len(ring) > 0 || k.headless:
		if len(ask) == 0 {
			return idle
		}
		return max(soon, k.askAt.Sub(now))
	case k.makeAt.IsZero(): // PC lain yang juga baru mulai mungkin membuatnya lebih dulu: satu kunci cukup untuk semua
		k.makeAt = now.Add(20*k.unit + mrand.N(40*k.unit))
		return min(soon, k.makeAt.Sub(now))
	case now.Before(k.makeAt):
		return min(soon, k.makeAt.Sub(now))
	}
	b := make([]byte, 32)
	rand.Read(b)
	k.makeAt = time.Time{}
	k.add(s.Key, hex.EncodeToString(b))
	return soon
}
