package proto

import (
	"crypto/elliptic"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"testing"

	"fargrip/internal/testkit"
)

func TestPakeRoundTrip(t *testing.T) {
	const id = "123456789"
	w := PakeW("pw", id, "abc23xyz")
	c := NewPakeClient(id, "pw", "", "LAPTOP", w, nil)
	h := PakeRespond(id, "pw", "", "LAPTOP", w, hex.EncodeToString(c.PA), nil)
	keys, ok := c.Finish(h.PB, h.CB)
	if !ok {
		t.Fatal("client menolak host dengan password yang sama")
	}
	if !h.Confirm(hex.EncodeToString(keys.CA)) {
		t.Fatal("host menolak konfirmasi client yang sah")
	}
	if hex.EncodeToString(keys.Ke) != hex.EncodeToString(h.Keys.Ke) {
		t.Fatal("kunci sesi berbeda")
	}
	if h.Confirm(hex.EncodeToString(keys.cB)) || h.Confirm("") || h.Confirm("zz") {
		t.Fatal("host menerima konfirmasi yang salah")
	}
}

func TestPakeWrongSecret(t *testing.T) {
	const id = "123456789"
	c := NewPakeClient(id, "pw", "", "X", PakeW("pw", id, "salah"), nil)
	h := PakeRespond(id, "pw", "", "X", PakeW("pw", id, "benar"), hex.EncodeToString(c.PA), nil)
	keys, ok := c.Finish(h.PB, h.CB)
	if ok {
		t.Fatal("client menerima host dengan password berbeda")
	}
	if h.Confirm(hex.EncodeToString(keys.CA)) {
		t.Fatal("host menerima client dengan password berbeda")
	}
	// password sama tapi ID host berbeda: w berbeda, harus gagal juga
	c2 := NewPakeClient("123456789", "pw", "", "X", PakeW("pw", "999999999", "benar"), nil)
	h2 := PakeRespond("123456789", "pw", "", "X", PakeW("pw", "123456789", "benar"), hex.EncodeToString(c2.PA), nil)
	if _, ok := c2.Finish(h2.PB, h2.CB); ok {
		t.Fatal("w tidak terikat ID host")
	}
}

// Hub tidak boleh bisa mengubah aksi, mode atau nama di tengah jalan.
func TestPakeAADBinding(t *testing.T) {
	const id = "123456789"
	w := PakeW("acct", id, "kunci")
	for _, tc := range []struct{ mode, action, name string }{
		{"pw", "", "X"}, {"acct", "shutdown", "X"}, {"acct", "", "Y"},
	} {
		c := NewPakeClient(id, "acct", "", "X", w, nil)
		h := PakeRespond(id, tc.mode, tc.action, tc.name, w, hex.EncodeToString(c.PA), nil)
		if _, ok := c.Finish(h.PB, h.CB); ok {
			t.Fatalf("konteks %+v diubah tapi tetap lolos", tc)
		}
	}
}

func TestPakeRejectsBadPoints(t *testing.T) {
	const id = "123456789"
	w := PakeW("pw", id, "pw")
	params := pakeCurve.Params()
	// w*M persis: PA - w*M = titik tak hingga
	wx, wy := pakeCurve.ScalarMult(pakeMx, pakeMy, pakeScalarBytes(w))
	bad := []string{
		"", "00", "zz",
		hex.EncodeToString(elliptic.Marshal(pakeCurve, wx, wy)),
		// titik di luar kurva
		"04" + hex.EncodeToString(params.Gx.FillBytes(make([]byte, 32))) + hex.EncodeToString(new(big.Int).Add(params.Gy, big.NewInt(1)).FillBytes(make([]byte, 32))),
		// encoding terkompresi tidak diterima
		hex.EncodeToString(elliptic.MarshalCompressed(pakeCurve, params.Gx, params.Gy)),
	}
	for _, pA := range bad {
		h := PakeRespond(id, "pw", "", "X", w, pA, nil)
		if h.valid || h.Confirm(h.CB) {
			t.Fatalf("pA %q diterima", pA)
		}
		if len(h.PB) != 130 || len(h.CB) != 64 {
			t.Fatalf("bentuk balasan untuk pA rusak berbeda: %d %d", len(h.PB), len(h.CB))
		}
	}
}

func TestSDPFingerprintAndMAC(t *testing.T) {
	sdp := "v=0\r\na=fingerprint:SHA-256 ab:cd:ef\r\nm=video\r\na=fingerprint:sha-256 AB:CD:EF\r\n"
	fp, ok := sdpFingerprint(sdp)
	if !ok || fp != "sha-256 AB:CD:EF" {
		t.Fatalf("fingerprint %q %v", fp, ok)
	}
	if _, ok := sdpFingerprint("v=0\r\na=fingerprint:sha-256 AA\r\na=fingerprint:sha-256 BB\r\n"); ok {
		t.Fatal("fingerprint berbeda-beda diterima")
	}
	if _, ok := sdpFingerprint("v=0\r\n"); ok {
		t.Fatal("SDP tanpa fingerprint diterima")
	}
	ke := []byte("0123456789abcdef")
	mac := SdpMAC(ke, "offer", sdp)
	if !SdpMACOK(ke, "offer", sdp, mac) {
		t.Fatal("MAC sah ditolak")
	}
	if SdpMACOK(ke, "answer", sdp, mac) {
		t.Fatal("MAC offer diterima sebagai answer")
	}
	if SdpMACOK(ke, "offer", "v=0\r\na=fingerprint:sha-256 AB:CD:EE\r\n", mac) {
		t.Fatal("fingerprint lain diterima")
	}
	if SdpMACOK(nil, "offer", sdp, mac) || SdpMACOK(ke, "offer", sdp, "") {
		t.Fatal("MAC kosong / kunci kosong diterima")
	}
}

// Vektor uji bersama Go <-> JavaScript (web/pake.js memakai berkas yang sama di tests/pake.test.js).
// Buat ulang dengan: BD_WRITE_VECTORS=1 go test -run TestPakeVectors
type pakeVector struct {
	Mode, HostID, Secret, Action, Name string
	X, Y                               string
	W, PA, PB, CA, CB, Ke              string
	Offer, OfferMAC                    string
	BackMAC                            string // bukti menyambung ulang (sessafter.go)
	IDKey, Pub, Idp                    string // bukti identitas host (pakeid.go)
}

const pakeVectorFile = "testdata/pake_vectors.json"

func pakeVectorCases() []pakeVector {
	sdp := "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\na=fingerprint:sha-256 0A:1B:2C:3D:4E:5F:60:71:82:93:A4:B5:C6:D7:E8:F9:0A:1B:2C:3D:4E:5F:60:71:82:93:A4:B5:C6:D7:E8:F9\r\n"
	return []pakeVector{
		{Mode: "pw", HostID: "123456789", Secret: "abc23xyz", Name: "LAPTOP-GILANG",
			X: "1f", Y: "2e", Offer: sdp},
		{Mode: "pw", HostID: "987654321", Secret: "Pässwörd dengan spasi", Action: "shutdown", Name: "PC Kantor ✓",
			X: "7fffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632550", Y: "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20", Offer: sdp},
		{Mode: "acct", HostID: "111222333", Secret: "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff", Action: "kick", Name: "",
			X: "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632550", Y: "01", Offer: sdp},
	}
}

func (v *pakeVector) compute(t *testing.T) {
	x, _ := new(big.Int).SetString(v.X, 16)
	y, _ := new(big.Int).SetString(v.Y, 16)
	w := PakeW(v.Mode, v.HostID, v.Secret)
	c := NewPakeClient(v.HostID, v.Mode, v.Action, v.Name, w, x)
	h := PakeRespond(v.HostID, v.Mode, v.Action, v.Name, w, hex.EncodeToString(c.PA), y)
	keys, ok := c.Finish(h.PB, h.CB)
	if !ok || !h.Confirm(hex.EncodeToString(keys.CA)) {
		t.Fatalf("vektor %s/%s tidak lolos", v.Mode, v.HostID)
	}
	v.W = hex.EncodeToString(pakeScalarBytes(w))
	v.PA, v.PB, v.CA, v.CB = hex.EncodeToString(c.PA), h.PB, hex.EncodeToString(keys.CA), h.CB
	v.Ke = hex.EncodeToString(keys.Ke)
	v.OfferMAC = SdpMAC(keys.Ke, "offer", v.Offer)
	v.BackMAC = BackMAC(keys.Ke, v.CA)
	v.IDKey = "kunci-id-" + v.HostID
	v.Pub, v.Idp = HostPub(v.IDKey), h.Identity(v.IDKey, w, v.PA)
	if !c.proved(keys, v.Pub, v.Idp) {
		t.Fatalf("vektor %s/%s: bukti identitas ditolak", v.Mode, v.HostID)
	}
}

func TestPakeVectors(t *testing.T) {
	testkit.InRepo(t)
	cases := pakeVectorCases()
	for i := range cases {
		cases[i].compute(t)
	}
	if os.Getenv("BD_WRITE_VECTORS") == "1" {
		b, _ := json.MarshalIndent(cases, "", "  ")
		if err := os.WriteFile(pakeVectorFile, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(pakeVectorFile)
	if err != nil {
		t.Fatal(err)
	}
	var want []pakeVector
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(cases) {
		t.Fatalf("jumlah vektor %d, dihitung %d", len(want), len(cases))
	}
	for i := range cases {
		if cases[i] != want[i] {
			t.Errorf("vektor %d berbeda:\n hitung %+v\n berkas %+v", i, cases[i], want[i])
		}
	}
}
