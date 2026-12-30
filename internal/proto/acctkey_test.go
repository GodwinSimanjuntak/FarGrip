package proto

import (
	"testing"
)

func TestAcctSecrets(t *testing.T) {
	a1, d1 := AcctSecrets(" Pemilik@Contoh.ID ", "password-akun")
	a2, d2 := AcctSecrets("pemilik@contoh.id", "password-akun")
	if a1 != a2 || d1 != d2 {
		t.Fatal("email harus dinormalkan (huruf kecil, tanpa spasi) supaya kunci sama di semua PC")
	}
	if a1 == d1 || len(a1) != 64 || len(d1) != 64 {
		t.Fatal("auth (untuk hub) dan kunci perangkat harus berbeda, 32 byte hex")
	}
	if a3, d3 := AcctSecrets("pemilik@contoh.id", "password-lain"); a3 == a1 || d3 == d1 {
		t.Fatal("password lain menghasilkan kunci yang sama")
	}
	if a4, _ := AcctSecrets("orang@lain.id", "password-akun"); a4 == a1 {
		t.Fatal("email lain menghasilkan auth yang sama")
	}
	if AcctPwRule("pendek") == "" || AcctPwRule("cukup panjang") != "" {
		t.Fatal("aturan panjang password")
	}
}

// Vektor yang sama dengan tests/acctauth.test.js: halaman admin hub (web/acctauth.js) menurunkan nilai auth yang sama
// dengan aplikasi, jadi admin bisa masuk dengan password akun FarGrip-nya.
func TestAcctAuthVectors(t *testing.T) {
	for _, v := range [][4]string{
		{"admin@contoh.id", "rahasia-admin-123", "4cddc0aae30cc36ef923a3fe92b13e7660fa239b5da2a8ec0173c913181756df", "e997216e1160d9802c5293b22ecb8b3d75f7cfaba48b21d46398df3c8aa3ac0e"},
		{"  Ünï@Contoh.id ", "pässwörd-ñ", "50214885598876241aa1d56de04c736453f5e3ca4500afe78beb2d3bc6e07a20", "d9f9fee3df782ddb62a63e4342b3cc95930115ca3f9660c3d2d453535c6719e9"},
	} {
		if auth, dev := AcctSecrets(v[0], v[1]); auth != v[2] || dev != v[3] {
			t.Errorf("acctSecrets(%q): %s %s", v[0], auth, dev)
		}
	}
}
