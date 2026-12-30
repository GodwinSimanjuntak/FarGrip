package privacy

import (
	"crypto/sha256"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/lend"
	"fargrip/internal/testkit"
)

// web/lisensi.txt memuat lisensi semua yang dibawa program ini, menurut go.mod dan versi komponen yang sekarang.
func TestLicences(t *testing.T) {
	testkit.InRepo(t)
	read := func(p string) string {
		t.Helper()
		b, err := testkit.ReadRepo(p)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	// teks GPL-3.0 dari GitHub, sama dengan yang di repo publik; tidak boleh diubah
	if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(read("LICENSE")))); sum != "e57f1c320b8cf8798a7d2ff83a6f9e06a33a03585f6e065fea97f1d86db84052" {
		t.Errorf("LICENSE bukan teks GPL-3.0 yang asli: %s", sum)
	}
	txt := read("web/lisensi.txt")
	head := regexp.MustCompile(`(?m)^={20,}\n(.+) \[(.+)\]\n={20,}\n`).FindAllStringSubmatch(txt, -1) // pola yang sama di web/shell.js
	if len(head) < 15 || head[0][1] != "FarGrip" || head[0][2] != "GNU GPL 3" {
		t.Fatalf("bagiannya: %v", head)
	}
	for _, m := range regexp.MustCompile(`(?m)^\t(\S+\.\S+/\S+) (v\S+)`).FindAllStringSubmatch(read("go.mod"), -1) {
		if !strings.Contains(txt, m[1]+" "+m[2]) {
			t.Errorf("%s %s tidak ada di web/lisensi.txt", m[1], m[2])
		}
	}
	for _, s := range []string{"OBS Virtual Camera " + lend.ObsCamVersion, "Virtual Display Driver " + vddVersion, "Source code: " + common.SourceURL + "\n"} {
		if !strings.Contains(txt, s) {
			t.Errorf("%q tidak ada di web/lisensi.txt", s)
		}
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("tanpa go: isinya tidak dibandingkan dengan kode")
	}
	if out, err := exec.Command("go", "run", "./tools/licences", "-cek").CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
