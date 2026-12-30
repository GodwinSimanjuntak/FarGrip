package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tanda tangan rilis: update lewat layanan SYSTEM hanya dipasang bila ditandatangani kunci rilis, jadi hub yang
// dibobol tidak bisa menyebarkan exe palsu ke semua PC.
func TestReleaseSignVerify(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "rilis.key")
	pub, err := releaseKeygen(key)
	if err != nil || len(pub) != 64 {
		t.Fatalf("keygen: %q %v", pub, err)
	}
	if _, err := releaseKeygen(key); err == nil {
		t.Fatal("keygen tidak boleh menimpa kunci yang sudah ada")
	}
	if priv, err := readReleaseKey(key); err != nil || hex.EncodeToString(priv.Public().(ed25519.PublicKey)) != pub {
		t.Fatalf("kunci publik dari berkas kunci tidak sama dengan hasil keygen: %v", err)
	}
	exe := filepath.Join(dir, "FarGrip.exe")
	os.WriteFile(exe, []byte("isi exe uji"), 0o644)
	spec, err := releaseSign(key, "v1.5.0", "https://contoh.id/FarGrip.exe", exe)
	if err != nil {
		t.Fatal(err)
	}
	r, err := parseRelease(spec)
	if err != nil || r.Version != "1.5.0" || r.Sig == "" || r.spec() != spec {
		t.Fatalf("spec %q: %+v %v", spec, r, err)
	}
	if r.SHA256 != "d2def4ed8ae586a222129af2450df4778e37f384843781363f86b4255b8ba616" { // sha256("isi exe uji")
		t.Fatalf("sha256: %s", r.SHA256)
	}
	if err := verifyRelease(pub, r, true); err != nil {
		t.Fatalf("rilis sah ditolak: %v", err)
	}

	// isi yang diubah setelah ditandatangani
	for name, mut := range map[string]func(*releaseInfo){
		"versi":           func(x *releaseInfo) { x.Version = "9.9.9" },
		"hash":            func(x *releaseInfo) { x.SHA256 = strings.Repeat("0", 64) },
		"tanpa tanda":     func(x *releaseInfo) { x.Sig = "" },
		"tanda tangan":    func(x *releaseInfo) { x.Sig = strings.Repeat("1", 128) },
		"tanda tangan 32": func(x *releaseInfo) { x.Sig = x.Sig[:64] },
	} {
		x := *r
		mut(&x)
		if err := verifyRelease(pub, &x, false); err == nil {
			t.Errorf("%s diubah tapi lolos", name)
		}
	}
	// kunci lain
	pub2, _ := releaseKeygen(filepath.Join(dir, "lain.key"))
	if err := verifyRelease(pub2, r, false); err == nil {
		t.Error("tanda tangan kunci lain lolos")
	}
	// build tanpa kunci rilis: tidak ada update otomatis sama sekali (temuan judge F8: hash dari hub saja
	// tidak melindungi dari hub palsu)
	if err := verifyRelease("", &releaseInfo{Version: "1.5.0", URL: "https://contoh.id/a.exe"}, false); err == nil {
		t.Error("tanpa kunci, update biasa lewat https harus ditolak")
	}
	if err := verifyRelease("", r, true); err == nil {
		t.Error("tanpa kunci, update lewat layanan harus ditolak")
	}
	// format spec bertanda tangan
	if _, err := parseRelease("1.5.0|https://contoh.id/a.exe|" + strings.Repeat("ab", 32) + "|zz"); err == nil {
		t.Error("tanda tangan bukan hex harus ditolak")
	}
	if _, err := releaseSign(key, "1.x", "https://contoh.id/a.exe", exe); err == nil {
		t.Error("versi bukan angka harus ditolak")
	}
	// http:// hanya untuk rilis bertanda tangan (mis. dari folder -dist hub): tanpa tanda tangan ditolak, dan build
	// tanpa kunci rilis tidak pernah memasangnya
	httpSpec, err := releaseSign(key, "1.5.0", "http://203.0.113.5:8780/dl/FarGrip-1.5.0.exe", exe)
	if err != nil {
		t.Fatalf("rilis http bertanda tangan ditolak: %v", err)
	}
	hr, err := parseRelease(httpSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(pub, hr, true); err != nil {
		t.Fatalf("rilis http yang sah ditolak: %v", err)
	}
	for _, requireSig := range []bool{false, true} {
		if err := verifyRelease("", hr, requireSig); err == nil {
			t.Errorf("build tanpa kunci rilis memasang unduhan http (requireSig=%v)", requireSig)
		}
	}
	if _, err := parseRelease("1.5.0|http://contoh.id/a.exe|" + strings.Repeat("ab", 32)); err == nil {
		t.Error("url http tanpa tanda tangan harus ditolak")
	}
	if _, err := parseRelease("1.5.0|ftp://contoh.id/a.exe|" + strings.Repeat("ab", 32) + "|" + hr.Sig); err == nil {
		t.Error("skema selain https/http harus ditolak")
	}
}
