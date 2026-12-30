package wake

// Kunci bangun: kunci acak untuk tanda jaringan dan tanda tangan Wake-on-LAN (wol.go). Kunci akun tidak dipakai di sana,
// karena diturunkan dari password: siapa pun yang melihat hasilnya bisa menebak password akun tanpa batas percobaan.
//
// PC yang belum punya kunci memintanya dari PC lain di akunnya, di dalam sesi PAKE mode "acct" (aksi WakeKeyAction), jadi
// hub dan pemegang token tidak pernah mendapatnya; kalau tidak ada yang memberi, PC itu membuat sendiri. Tiap PC
// menandatangani dengan kunci pertamanya dan tidak pernah menggantinya selama kunci akunnya sama; kunci lain yang ditemuinya
// disimpan untuk memeriksa. Jadi yang kemarin bisa dibangunkan tetap bisa, walau kunci baru muncul.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"

	"github.com/gorilla/websocket"
)

const (
	WakeKeyAction = "kunci-bangun"
)

// OpenHalves membuka paruh-paruh yang dipisah titik, seperti di tautan penjaga. Gantungan kuncinya tidak bisa sign.
func OpenHalves(s string) (r WakeRing) {
	for _, x := range strings.Split(s, ".") {
		b, err := hex.DecodeString(x)
		if err != nil || len(b) != ed25519.PublicKeySize+32 || len(r) >= proto.WakeKeyMax {
			continue
		}
		k := proto.WakeKey{Pub: ed25519.PublicKey(b[:ed25519.PublicKeySize]), Net: b[ed25519.PublicKeySize:]}
		k.Kid = proto.WakeKid(k.Pub)
		r = append(r, k)
	}
	return r
}

type WakeRing []proto.WakeKey

// OpenRing membuka gantungan kunci yang tersimpan (benih dipisah spasi).
func OpenRing(keys string) (r WakeRing) {
	for _, s := range strings.Fields(keys) {
		if k, ok := proto.ParseWakeKey(s); ok {
			r = append(r, k)
		}
	}
	return r
}

func (r WakeRing) find(kid string) (proto.WakeKey, bool) {
	i := slices.IndexFunc(r, func(k proto.WakeKey) bool { return k.Kid == kid })
	if i < 0 {
		return proto.WakeKey{}, false
	}
	return r[i], true
}

func (r WakeRing) lacks(kid string) bool { _, ok := r.find(kid); return !ok }

// Tags = tanda jaringan home dengan tiap kunci; yang pertama dengan kunci yang dipakai menandatangani.
func (r WakeRing) Tags(home string) (out []string) {
	for _, k := range r {
		out = append(out, k.Tag(home))
	}
	return out
}

// ---------------- serah terima ----------------

func WakeSealer(ke []byte) cipher.AEAD {
	b, _ := aes.NewCipher(proto.Derive(ke, "bebasdesk-serah-kunci-bangun"))
	g, _ := cipher.NewGCM(b)
	return g
}

// WakeKeyReply = jawaban PC ini atas permintaan kunci bangun dari pemanggil yang sudah lolos AuthGate. Hanya untuk mode
// akun: password PC ini saja tidak cukup. Dari pemanggil tidak ada yang disimpan. acctKey dan keys dibaca bersama: kunci
// milik akun yang baru tidak pernah jatuh ke pemanggil yang membuktikan kunci akun lama.
func WakeKeyReply(m proto.Msg, ke []byte, acctKey, keys string) proto.Msg {
	switch {
	case m.Mode != "acct" || len(ke) == 0:
		return proto.Msg{T: "reject", SID: m.SID, Reason: "bad-action"}
	case m.Cred.AcctGone(acctKey):
		return proto.Msg{T: "reject", SID: m.SID, Reason: "acct-bad"}
	}
	g := WakeSealer(ke)
	n := make([]byte, g.NonceSize())
	rand.Read(n)
	return proto.Msg{T: "done", SID: m.SID, Reason: WakeKeyAction, SDP: hex.EncodeToString(g.Seal(n, n, []byte(keys), nil))}
}

func openWakeReply(ke []byte, s string) (keys string, ok bool) {
	g := WakeSealer(ke)
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) < g.NonceSize() {
		return "", false
	}
	b, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	return string(b), err == nil
}

var ErrWakeProof = errors.New("yang menjawab tidak punya kunci akun ini")

// AskWakeKeys meminta kunci bangun dari PC id, seperti pengendali: PC itu harus membuktikan kunci akunnya lebih dulu, dan
// jawabannya hanya terbuka dengan kunci sesi pembuktian itu. hub = alamat dari acctHub, jadi tidak pernah http polos.
func AskWakeKeys(d *websocket.Dialer, hub, id string, s proto.AcctSess, name string) (string, error) {
	u, err := url.Parse(hub)
	if err != nil {
		return "", err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else { // loopback atau Tailscale (SecureHub)
		u.Scheme = "ws"
	}
	c, _, err := d.Dial(u.String()+"/ws/client", nil)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetReadLimit(64 << 10)
	c.SetReadDeadline(time.Now().Add(20 * time.Second))
	pc := proto.NewPakeClient(id, "acct", WakeKeyAction, name, proto.PakeW("acct", id, s.Key), nil)
	c.WriteJSON(proto.Msg{T: "connect", ID: id, V: proto.PakeVersion, Mode: "acct", Token: s.Token, Action: WakeKeyAction, Name: name, Pake: hex.EncodeToString(pc.PA)})
	var ke []byte
	for {
		var m proto.Msg
		if err := c.ReadJSON(&m); err != nil {
			return "", err
		}
		switch m.T {
		case "pake":
			k, ok := pc.Finish(m.Pake, m.Conf)
			if !ok {
				return "", ErrWakeProof
			}
			ke = k.Ke
			c.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
		case "done":
			if ke == nil { // sebelum buktinya diperiksa
				return "", ErrWakeProof
			}
			if keys, ok := openWakeReply(ke, m.SDP); ok {
				return keys, nil
			}
			return "", ErrWakeProof
		case "reject", "error", "bye": // "bye": PC itu putus dari hub di tengah jalan, mis. sedang mendaftar ulang
			return "", errors.New(m.Reason)
		}
	}
}

// WakeKeeper melengkapi kunci bangun PC ini. Kabar hub (PC mana memegang kunci mana) hanya petunjuk: yang palsu
// membuang percobaan, tidak lebih.
type WakeKeeper struct {
	Id, Name string
	Dial     *websocket.Dialer
	Hub      func() (addr, msg string)
	State    func() (proto.AcctSess, string)
	Add      func(acctKey, keys string) // Config.LearnWakeKeys, lalu mendaftar ulang
	Headless bool                       // tidak menyimpan apa pun (Host.headless), jadi tidak pernah membuat kunci
	Poke     chan struct{}
	Unit     time.Duration // satu detik, kecuali di tes

	makeAt time.Time       // kapan membuat kunci sendiri, bila sampai saat itu tidak ada yang memberi
	bad    map[string]bool // PC yang tidak bisa membuktikan kunci akun: tidak ditanya lagi sampai aplikasi dimulai ulang
	wrong  []time.Time     // kapan itu terjadi, sejam terakhir; tiap kali = satu tebakan password akun bagi yang menjawab
	pause  time.Duration   // jeda sesudah pertanyaan yang gagal, berlipat dua tiap kali
	askAt  time.Time       // tidak bertanya sebelum ini
}

// See: daftar PC akun mungkin berubah.
func (k *WakeKeeper) See() {
	if k == nil { // host yang dirakit tes
		return
	}
	select {
	case k.Poke <- struct{}{}:
	default:
	}
}

func (k *WakeKeeper) Run() {
	for {
		wait := k.Step(time.Now())
		select {
		case <-k.Poke:
		case <-time.After(wait):
		}
		time.Sleep(3*k.Unit + mrand.N(7*k.Unit)) // kabar beruntun jadi satu, dan PC lain tidak bertanya bersamaan
	}
}

const wakeWrongMax = 3 // jawaban tanpa bukti kunci akun per jam; sesudah itu tidak ada yang ditanya

// Step melihat daftar PC akun sekali dan bertanya paling banyak ke satu PC. Hasil = kapan melihat lagi tanpa kabar hub.
func (k *WakeKeeper) Step(now time.Time) time.Duration {
	defer common.Guard("kunci bangun")
	soon, idle := 30*k.Unit, 3600*k.Unit
	s, keys := k.State()
	hub, msg := k.Hub()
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
	if code, err := proto.AcctDo(http.MethodGet, hub, "devices", nil, s.Token, &out); err != nil || code != http.StatusOK {
		return soon
	}
	ring := OpenRing(keys)
	var ask []string
	for _, d := range out.Devices {
		if d.Online && d.ID != k.Id && !k.bad[d.ID] && common.IdRe.MatchString(d.ID) && len(ring) < proto.WakeKeyMax && slices.ContainsFunc(d.Kids, ring.lacks) {
			ask = append(ask, d.ID)
		}
	}
	if len(ask) > 0 && !now.Before(k.askAt) {
		id := ask[mrand.IntN(len(ask))]
		got, err := AskWakeKeys(k.Dial, hub, id, s, k.Name)
		if err == nil && len(proto.AddKeys(keys, got)) > len(keys) {
			log.Printf("kunci bangun diterima dari %s", common.FormatID(id))
			k.pause, k.makeAt = 0, time.Time{} // kunci akun yang baru nanti menunggu dari awal lagi
			k.Add(s.Key, got)
			return soon
		}
		k.pause = min(max(2*k.pause, soon), 600*k.Unit)
		k.askAt = now.Add(k.pause)
		if errors.Is(err, ErrWakeProof) {
			log.Printf("kunci bangun dari %s ditolak: %v", common.FormatID(id), err)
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
	case len(ring) > 0 || k.Headless:
		if len(ask) == 0 {
			return idle
		}
		return max(soon, k.askAt.Sub(now))
	case k.makeAt.IsZero(): // PC lain yang juga baru mulai mungkin membuatnya lebih dulu: satu kunci cukup untuk semua
		k.makeAt = now.Add(20*k.Unit + mrand.N(40*k.Unit))
		return min(soon, k.makeAt.Sub(now))
	case now.Before(k.makeAt):
		return min(soon, k.makeAt.Sub(now))
	}
	b := make([]byte, 32)
	rand.Read(b)
	k.makeAt = time.Time{}
	k.Add(s.Key, hex.EncodeToString(b))
	return soon
}
