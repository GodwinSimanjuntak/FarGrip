package proto

import (
	"encoding/hex"
	"testing"

	"fargrip/internal/testkit"
)

// Bukti identitas PC (KAM-03, temuan X-bd288743b9): kunci akun yang sama tidak cukup untuk mengaku sebagai PC lain.
func TestHostIdentityProof(t *testing.T) {
	const victim, other = "kunci-id-pc-korban", "kunci-id-perangkat-lama"
	w := PakeW("acct", testkit.HostIDForTest, "kunci-akun")
	try := func(key string) (*pakeClient, PakeKeys, string) {
		c := NewPakeClient(testkit.HostIDForTest, "acct", "", "X", w, nil)
		pA := hex.EncodeToString(c.PA)
		h := PakeRespond(testkit.HostIDForTest, "acct", "", "X", w, pA, nil)
		keys, ok := c.Finish(h.PB, h.CB)
		if !ok {
			t.Fatal("PAKE dengan kunci akun yang sama harus lolos")
		}
		return c, keys, h.Identity(key, w, pA)
	}
	c, keys, idp := try(victim)
	if !c.proved(keys, HostPub(victim), idp) {
		t.Fatal("PC yang dituju ditolak")
	}
	c2, keys2, idp2 := try(other) // perangkat yang sudah dikeluarkan: kunci akun dan ID sama, kunci ID-nya lain
	if c2.proved(keys2, HostPub(victim), idp2) {
		t.Fatal("perangkat lain diterima sebagai PC yang dituju")
	}
	if c2.proved(keys2, HostPub(victim), idp) {
		t.Fatal("bukti dari sambungan lain diterima")
	}
	for _, bad := range []string{"", "zz", idp[:60]} {
		if c.proved(keys, HostPub(victim), bad) || c.proved(keys, bad, idp) {
			t.Fatalf("bukti atau kunci rusak diterima: %q", bad)
		}
	}
	// titik client yang rusak dijawab dengan bentuk yang sama
	if h := PakeRespond(testkit.HostIDForTest, "acct", "", "X", w, "04", nil); len(h.Identity(victim, w, "04")) != len(idp) {
		t.Fatal("bentuk balasan untuk pA rusak berbeda")
	}
}
