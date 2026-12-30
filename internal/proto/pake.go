package proto

// Verifikasi sambungan v2: SPAKE2 (RFC 9382) di kurva P-256, ditambah ikatan ke fingerprint DTLS.
//
// Masalah yang ditutup:
//   - Password PC tidak lagi dikirim ke hub. Hub (atau siapa pun di tengah) hanya melihat titik kurva
//     acak; dari situ password tidak bisa ditebak secara offline. Satu percobaan sambung = satu tebakan,
//     dan host membatasi percobaan.
//   - Akun yang sama tanpa password berlaku di SEMUA jalur (hub, LAN, Tailscale, IP langsung): rahasianya
//     kunci perangkat akun yang hanya dimiliki PC yang masuk ke akun itu, bukan kata "acct:true" dari hub.
//   - Hub tidak bisa menyelipkan dirinya di tengah sesi: offer dan answer membawa HMAC atas fingerprint
//     DTLS dengan kunci hasil PAKE; fingerprint palsu langsung ketahuan.
//
// Alur (client = pengendali, host = PC yang dikendalikan):
//
//	client -> host  connect  {v:2, mode, pake: PA, name, action}
//	host -> client  pake     {pake: PB, conf: cB}
//	client -> host  pake-ok  {conf: CA}          (client sudah memeriksa cB); menyambung ulang: juga mac (BackMAC)
//	host -> client  offer    {sdp, mac}          mac = HMAC(Ke, "offer" + fingerprint offer)
//	client -> host  answer   {sdp, mac}          mac = HMAC(Ke, "answer" + fingerprint answer)
//
// Implementasi JavaScript yang sama ada di web/pake.js; testdata/pake_vectors.json memastikan keduanya
// menghasilkan angka yang persis sama.

import (
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
)

const (
	PakeVersion  = 2
	pakeClientID = "bebasdesk-client"
)

var (
	pakeCurve = elliptic.P256()
	// M dan N dari RFC 9382 (P-256): titik tanpa logaritma diskret yang diketahui siapa pun.
	pakeMx, pakeMy = pakePoint("02886e2f97ace46e55ba9dd7242579f2993b64e16ef3dcab95afd497333d8fa12f")
	pakeNx, pakeNy = pakePoint("03d8bbd6c639c62937b04d997f38c3770719c629d7014d49a24b4f98baa1292b49")

	errPakePoint = errors.New("titik kurva tidak valid")
)

func pakePoint(compressed string) (*big.Int, *big.Int) {
	b, _ := hex.DecodeString(compressed)
	x, y := elliptic.UnmarshalCompressed(pakeCurve, b)
	if x == nil {
		panic("pake: konstanta titik rusak")
	}
	return x, y
}

// PakeW menurunkan skalar w dari rahasia bersama.
//   - mode "pw": secret = password PC (persis seperti diketik);
//   - mode "acct": secret = kunci perangkat akun (hex), sehingga hanya PC yang masuk ke akun yang sama
//     yang punya w yang cocok.
//
// ID host ikut dicampur supaya w satu PC tidak berlaku di PC lain.
func PakeW(mode, hostID, secret string) *big.Int {
	in := mode + "\n" + hostID + "\n" + secret
	a := sha256.Sum256([]byte("bebasdesk-pake-w0\n" + in))
	b := sha256.Sum256([]byte("bebasdesk-pake-w1\n" + in))
	w := new(big.Int).SetBytes(append(a[:], b[:]...)) // 512 bit mod n: bias bisa diabaikan
	w.Mod(w, pakeCurve.Params().N)
	if w.Sign() == 0 {
		w.SetInt64(1)
	}
	return w
}

func PakeWHex(mode, hostID, secret string) string {
	return hex.EncodeToString(pakeScalarBytes(PakeW(mode, hostID, secret)))
}

func pakeScalarBytes(k *big.Int) []byte { return k.FillBytes(make([]byte, 32)) }

// pakeAAD mengikat mode, aksi dan nama pemanggil ke kunci konfirmasi: hub tidak bisa mengubah
// "sambung" menjadi "shutdown" atau mengganti nama yang tampil di dialog persetujuan.
func pakeAAD(mode, action, name string) string {
	return "bebasdesk-v2\n" + mode + "\n" + action + "\n" + name
}

func pakeRandScalar() *big.Int {
	n1 := new(big.Int).Sub(pakeCurve.Params().N, big.NewInt(1))
	k, err := rand.Int(rand.Reader, n1)
	if err != nil {
		panic(err)
	}
	return k.Add(k, big.NewInt(1))
}

// pakeShare = k*G + w*P (P = M untuk client, N untuk host), dalam encoding SEC1 tak terkompresi.
func pakeShare(k, w *big.Int, px, py *big.Int) []byte {
	gx, gy := pakeCurve.ScalarBaseMult(pakeScalarBytes(k))
	wx, wy := pakeCurve.ScalarMult(px, py, pakeScalarBytes(w))
	x, y := pakeCurve.Add(gx, gy, wx, wy)
	return elliptic.Marshal(pakeCurve, x, y)
}

// pakeUnmask = peer - w*P. Menolak titik di luar kurva dan hasil titik tak hingga.
func pakeUnmask(w *big.Int, peer []byte, px, py *big.Int) (tx, ty *big.Int, err error) {
	x, y := elliptic.Unmarshal(pakeCurve, peer) // nil bila bukan titik di kurva
	if x == nil {
		return nil, nil, errPakePoint
	}
	wx, wy := pakeCurve.ScalarMult(px, py, pakeScalarBytes(w))
	wy.Sub(pakeCurve.Params().P, wy) // -w*P
	tx, ty = pakeCurve.Add(x, y, wx, wy)
	if tx.Sign() == 0 && ty.Sign() == 0 {
		return nil, nil, errPakePoint
	}
	return tx, ty, nil
}

// pakeSecret = k * (peer - w*P). Menolak titik di luar kurva dan hasil titik tak hingga.
func pakeSecret(k, w *big.Int, peer []byte, px, py *big.Int) ([]byte, error) {
	tx, ty, err := pakeUnmask(w, peer, px, py)
	if err != nil {
		return nil, err
	}
	kx, ky := pakeCurve.ScalarMult(tx, ty, pakeScalarBytes(k))
	if kx.Sign() == 0 && ky.Sign() == 0 {
		return nil, errPakePoint
	}
	return elliptic.Marshal(pakeCurve, kx, ky), nil
}

// PakeKeys = kunci sesi (Ke) dan dua MAC konfirmasi, persis seperti RFC 9382 §3.3–3.4 dengan SHA-256.
type PakeKeys struct {
	Ke     []byte // kunci untuk HMAC fingerprint SDP
	CA, cB []byte // konfirmasi milik client dan milik host
	tt     []byte // transkrip percobaan ini, diikat ke bukti identitas host (pakeid.go)
}

func pakeTranscript(hostID string, pA, pB, k []byte, w *big.Int) []byte {
	var tt []byte
	for _, part := range [][]byte{[]byte(pakeClientID), []byte(hostID), pA, pB, k, pakeScalarBytes(w)} {
		tt = binary.LittleEndian.AppendUint64(tt, uint64(len(part)))
		tt = append(tt, part...)
	}
	return tt
}

func pakeDerive(tt []byte, aad string) PakeKeys {
	h := sha256.Sum256(tt)
	ke, ka := h[:16], h[16:]
	kc, err := hkdf.Key(sha256.New, ka, nil, "ConfirmationKeys"+aad, 32)
	if err != nil {
		panic(err)
	}
	mac := func(key []byte) []byte {
		m := hmac.New(sha256.New, key)
		m.Write(tt)
		return m.Sum(nil)
	}
	return PakeKeys{Ke: append([]byte(nil), ke...), CA: mac(kc[:16]), cB: mac(kc[16:]), tt: tt}
}

// PakeHost = keadaan satu percobaan verifikasi di sisi host.
type PakeHost struct {
	PB    string // dikirim ke client
	CB    string // dikirim ke client
	Keys  PakeKeys
	valid bool // false bila PA dari client rusak: host tetap menjawab (supaya tidak jadi oracle), tapi tidak akan pernah lolos
}

// PakeRespond menjawab PA dari client. y boleh nil (acak); diisi hanya untuk uji.
func PakeRespond(hostID, mode, action, name string, w *big.Int, pAhex string, y *big.Int) *PakeHost {
	if y == nil {
		y = pakeRandScalar()
	}
	pB := pakeShare(y, w, pakeNx, pakeNy)
	out := &PakeHost{PB: hex.EncodeToString(pB)}
	pA, err := hex.DecodeString(pAhex)
	var k []byte
	if err == nil {
		k, err = pakeSecret(y, w, pA, pakeMx, pakeMy)
	}
	if err != nil {
		// tetap kirim cB acak supaya bentuk balasan sama; client yang jujur tidak akan pernah sampai sini
		junk := make([]byte, 32)
		rand.Read(junk)
		out.CB = hex.EncodeToString(junk)
		return out
	}
	out.Keys = pakeDerive(pakeTranscript(hostID, pA, pB, k, w), pakeAAD(mode, action, name))
	out.CB = hex.EncodeToString(out.Keys.cB)
	out.valid = true
	return out
}

// Confirm memeriksa konfirmasi client (CA). true = client terbukti tahu rahasia yang sama.
func (p *PakeHost) Confirm(cAhex string) bool {
	got, err := hex.DecodeString(cAhex)
	return p.valid && err == nil && hmac.Equal(got, p.Keys.CA)
}

// pakeClient = sisi client (dipakai uji dan untuk membuat vektor uji; aplikasi memakai web/pake.js).
type pakeClient struct {
	hostID, mode, action, name string
	w, x                       *big.Int
	PA                         []byte
}

func NewPakeClient(hostID, mode, action, name string, w, x *big.Int) *pakeClient {
	if x == nil {
		x = pakeRandScalar()
	}
	return &pakeClient{hostID: hostID, mode: mode, action: action, name: name, w: w, x: x,
		PA: pakeShare(x, w, pakeMx, pakeMy)}
}

// Finish memeriksa balasan host; ok=false berarti rahasia berbeda (password salah) atau balasan dipalsukan.
func (c *pakeClient) Finish(pBhex, cBhex string) (keys PakeKeys, ok bool) {
	pB, err := hex.DecodeString(pBhex)
	if err != nil {
		return keys, false
	}
	k, err := pakeSecret(c.x, c.w, pB, pakeNx, pakeNy)
	if err != nil {
		return keys, false
	}
	keys = pakeDerive(pakeTranscript(c.hostID, c.PA, pB, k, c.w), pakeAAD(c.mode, c.action, c.name))
	got, err := hex.DecodeString(cBhex)
	return keys, err == nil && hmac.Equal(got, keys.cB)
}

// sdpFingerprint mengambil fingerprint DTLS dari SDP. Semua baris a=fingerprint harus sama;
// kalau tidak ada atau berbeda-beda, ok=false.
func sdpFingerprint(sdp string) (string, bool) {
	fp := ""
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "a=fingerprint:") {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(line, "a=fingerprint:"))
		if len(f) != 2 {
			return "", false
		}
		v := strings.ToLower(f[0]) + " " + strings.ToUpper(f[1])
		if fp != "" && fp != v {
			return "", false
		}
		fp = v
	}
	return fp, fp != ""
}

// SdpMAC = HMAC-SHA256(Ke, "bebasdesk-sdp-v2\n" + role + "\n" + fingerprint); "" bila SDP tanpa fingerprint.
func SdpMAC(ke []byte, role, sdp string) string {
	fp, ok := sdpFingerprint(sdp)
	if !ok || len(ke) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, ke)
	m.Write([]byte("bebasdesk-sdp-v2\n" + role + "\n" + fp))
	return hex.EncodeToString(m.Sum(nil))
}

// BackMAC = bukti pengontrol yang menyambung ulang: HMAC dengan kunci sesi lamanya atas konfirmasi verifikasi yang baru, jadi hanya
// berlaku untuk verifikasi itu (sessafter.go).
func BackMAC(ke []byte, conf string) string {
	m := hmac.New(sha256.New, ke)
	m.Write([]byte("bebasdesk-kembali-v1\n" + conf))
	return hex.EncodeToString(m.Sum(nil))
}

func BackMACOK(ke []byte, conf, mac string) bool {
	return len(ke) > 0 && hmac.Equal([]byte(BackMAC(ke, conf)), []byte(strings.ToLower(mac)))
}

func SdpMACOK(ke []byte, role, sdp, mac string) bool {
	want := SdpMAC(ke, role, sdp)
	return want != "" && hmac.Equal([]byte(want), []byte(strings.ToLower(mac)))
}
