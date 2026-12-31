package web

import (
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// Halaman aplikasi memakai document.querySelector('#id'), yang selalu mengambil elemen PERTAMA dengan id itu.
// Dua elemen dengan id sama pernah membuat "Ganti password akun" membuka dialog password PC lain
// (dan password akun ikut terkirim ke PC itu). Tes ini mencegah hal serupa terulang.

// readWeb = isi berkas web dengan akhir baris LF: di Windows git memberinya CRLF.
func readWeb(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(FS, name)
	if err != nil {
		t.Fatalf("baca %s: %v", name, err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func TestWebNoDuplicateIDs(t *testing.T) {
	seen := map[string]int{}
	for _, m := range testkit.HtmlIDRe.FindAllStringSubmatch(readWeb(t, "index.html"), -1) {
		seen[m[1]]++
	}
	var dup []string
	for id, n := range seen {
		if n > 1 {
			dup = append(dup, id)
		}
	}
	sort.Strings(dup)
	if len(dup) > 0 {
		t.Fatalf("id ganda di web/index.html: %v", dup)
	}
}

func TestWebIDReferencesExist(t *testing.T) {
	ids := map[string]bool{}
	for _, m := range testkit.HtmlIDRe.FindAllStringSubmatch(readWeb(t, "index.html"), -1) {
		ids[m[1]] = true
	}
	for _, f := range []string{"app.js", "shell.js", "webhub.js", "sambut.js"} {
		for _, m := range testkit.JsIDRe.FindAllStringSubmatch(readWeb(t, f), -1) {
			byID := m[1] == "#" || strings.Contains(m[0], "getElementById")
			if byID && !ids[m[2]] {
				t.Errorf("%s memakai #%s, tapi id itu tidak ada di index.html", f, m[2])
			}
		}
	}
}

// Safari sebelum 16.4 (iPhone sampai iOS 16.3) tidak mengenal look-behind di ekspresi reguler dan menolak seluruh berkasnya: halaman
// hub dan /bangun lalu mati di sana, dalam bahasa apa pun.
func TestWebNoLookBehind(t *testing.T) {
	list, err := fs.Glob(FS, "*.js")
	if err != nil || len(list) < 5 {
		t.Fatalf("berkas web: %v, %v", list, err)
	}
	for _, p := range list {
		for i, line := range strings.Split(readWeb(t, p), "\n") {
			if code, _, _ := strings.Cut(line, "//"); strings.Contains(code, "(?<!") || strings.Contains(code, "(?<=") {
				t.Errorf("%s:%d memakai look-behind: %s", p, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// Every file next to web.go is in the program, whatever kind it is: a missing one would only show as a hole in a page.
func TestEverythingIsEmbedded(t *testing.T) {
	n := 0
	err := fs.WalkDir(os.DirFS("."), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".go") {
			return err
		}
		n++
		if _, err := fs.Stat(FS, p); err != nil {
			t.Errorf("web/%s is not in the program: add its kind to web.go", p)
		}
		return nil
	})
	if err != nil || n < 50 {
		t.Fatalf("%d files, %v", n, err)
	}
}
