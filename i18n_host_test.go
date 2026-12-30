package main

// Katalog Inggris untuk teks yang dikirim Go (web/i18n-en-host.js) dicari menurut kalimat Indonesianya. Kalimat yang diganti di
// Go tanpa mengganti kuncinya di sana tampil dalam bahasa Indonesia di halaman Inggris, tanpa galat apa pun. Tes ini menjaga arah
// itu saja: tiap entri masih ada di kode. Kalimat Go tanpa entri tidak dilaporkan, karena banyak yang tidak pernah sampai ke halaman.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const goHole = "\x00" // tempat sebuah nilai di string Go

var (
	goVerb   = regexp.MustCompile(`%[-+# 0]*[\d.]*[a-zA-Z%]`)
	hostHole = regexp.MustCompile(`\{[A-Za-z_]\w*\}`)
	jsNote   = regexp.MustCompile(`(?m)^\s*//.*\n`)
)

// goTexts = semua string di kode Go src, tanpa yang hanya ditulis ke log. 'a' + 'b' dihitung satu; yang bukan string tetap di
// antaranya, dan %v dan sejenisnya, menjadi goHole.
func goTexts(t *testing.T, name string, src []byte) (out []string) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var visit func(n ast.Node) bool
	var values []ast.Expr // yang bukan string di dalam satu sambungan: bisa memuat string lain, mis. argumen fungsi
	var text func(e ast.Expr) (s string, ok bool)
	text = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				s, _ := strconv.Unquote(x.Value)
				return s, true
			}
		case *ast.ParenExpr:
			return text(x.X)
		case *ast.BinaryExpr:
			a, okA := text(x.X)
			b, okB := text(x.Y)
			if x.Op == token.ADD && (okA || okB) {
				return a + b, true
			}
		}
		values = append(values, e)
		return goHole, false
	}
	visit = func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			fun, _ := c.Fun.(*ast.SelectorExpr)
			if fun != nil {
				if pkg, _ := fun.X.(*ast.Ident); pkg != nil && pkg.Name == "log" {
					return false
				}
			}
		}
		if e, ok := n.(ast.Expr); ok {
			values = nil
			s, ok := text(e)
			inner := values
			if ok {
				out = append(out, goVerb.ReplaceAllStringFunc(s, func(v string) string {
					if v == "%%" {
						return "%"
					}
					return goHole
				}), s) // juga apa adanya: "%" di string yang bukan format
				for _, v := range inner {
					ast.Inspect(v, visit)
				}
				return false
			}
		}
		return true
	}
	ast.Inspect(f, visit)
	return out
}

// hostCode = teks yang ada di kode Go.
type hostCode struct {
	whole  map[string]bool // string utuh tanpa nilai
	pieces []string        // potongan tetapnya, tanpa tanda baca di ujungnya
}

func trimPunct(s string) string { return strings.Trim(s, " .,:;()\"") }

func newHostCode(texts []string) (c hostCode) {
	c.whole = map[string]bool{}
	for _, s := range texts {
		if !strings.Contains(s, goHole) {
			c.whole[s] = true
		}
		for _, p := range strings.Split(s, goHole) {
			if p = trimPunct(p); p != "" {
				c.pieces = append(c.pieces, p)
			}
		}
	}
	slices.Sort(c.pieces)
	c.pieces = slices.Compact(c.pieces)
	return c
}

const glueMin = 8 // huruf; potongan yang lebih pendek ada di mana-mana

// has: potongan tetap p ada di satu string Go, atau disusun dari beberapa.
func (c hostCode) has(p string) bool {
	p = trimPunct(p)
	return p == "" || slices.ContainsFunc(c.pieces, func(x string) bool { return strings.Contains(x, p) }) || c.glued(p)
}

// glued: p tersusun dari beberapa potongan utuh; yang pertama boleh hanya ujung belakangnya. Go menyusun kalimat begitu, mis.
// galat di dalam galat.
func (c hostCode) glued(p string) bool {
	return slices.ContainsFunc(c.pieces, func(x string) bool {
		head, ok := strings.CutSuffix(p, x)
		h := trimPunct(head)
		if !ok || len(x) < glueMin || len(h) < glueMin || h == head { // h == head: menempel di tengah kata
			return false
		}
		return slices.ContainsFunc(c.pieces, func(y string) bool { return strings.HasSuffix(y, h) }) || c.glued(h)
	})
}

// entry: kalimat atau templat key masih ada di kode.
func (c hostCode) entry(key string) bool {
	parts := hostHole.Split(key, -1)
	if len(parts) == 1 {
		return c.whole[key] || c.glued(trimPunct(key))
	}
	return !slices.ContainsFunc(parts, func(p string) bool { return !c.has(p) })
}

// hostCatalog membaca kunci web/i18n-en-host.js: kalimat utuh, lalu templatnya.
func hostCatalog(t *testing.T) (keys []string) {
	b, err := webFS.ReadFile("web/i18n-en-host.js")
	if err != nil {
		t.Fatal(err)
	}
	src := jsNote.ReplaceAllString(strings.ReplaceAll(string(b), "\r\n", "\n"), "")
	src, ok := strings.CutPrefix(strings.TrimSpace(src), "bdLang.addHost('en', 'host', ")
	src, ok2 := strings.CutSuffix(src, ");")
	if !ok || !ok2 {
		t.Fatal("bentuk katalognya berubah")
	}
	var exact map[string]string
	var pairs [][2]string
	d := json.NewDecoder(strings.NewReader(src))
	if err := d.Decode(&exact); err != nil {
		t.Fatalf("kalimat: %v", err)
	}
	rest := src[d.InputOffset():]
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(rest), ",")), &pairs); err != nil {
		t.Fatalf("templat: %v", err)
	}
	for k := range exact {
		keys = append(keys, k)
	}
	for _, p := range pairs {
		keys = append(keys, p[0])
	}
	slices.Sort(keys)
	return keys
}

// hostProblems = entri yang tidak ada di kode dan tidak dicatat sebagai teks versi lama, dan catatan yang tidak berlaku lagi.
func hostProblems(c hostCode, keys, legacy []string) (out []string) {
	for _, k := range keys {
		if !slices.Contains(legacy, k) && !c.entry(k) {
			out = append(out, "tidak ada lagi di kode Go: "+k)
		}
	}
	for _, k := range legacy {
		if !slices.Contains(keys, k) {
			out = append(out, "dicatat sebagai teks lama tapi tidak ada di katalog: "+k)
		} else if c.entry(k) {
			out = append(out, "dicatat sebagai teks lama padahal masih ada di kode Go: "+k)
		}
	}
	return out
}

func TestI18nHostCatalogInGo(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 50 {
		t.Fatalf("kode Go tidak ditemukan: %d berkas, %v", len(files), err)
	}
	var texts []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, goTexts(t, f, []byte(strings.ReplaceAll(string(b), "\r\n", "\n")))...)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "i18n_host_legacy.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var legacy []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			legacy = append(legacy, l)
		}
	}
	keys := hostCatalog(t)
	if len(keys) < 200 {
		t.Fatalf("katalognya hanya berisi %d entri", len(keys))
	}
	for _, p := range hostProblems(newHostCode(texts), keys, legacy) {
		t.Error(p)
	}
}

// Pemeriksanya sendiri: kalimat yang diganti ketahuan, juga bila hanya sebagian.
func TestI18nHostCheck(t *testing.T) {
	c := newHostCode(goTexts(t, "x.go", []byte(`package x
var errHeld = errors.New("sedang dipakai program lain")
func f() {
	log.Printf("hanya di log saja")
	fmt.Errorf("versi %s tidak lebih baru dari %d%%", a, b)
	i("tidak kunjung", h("dilepas " + k("NAMA-PC\\nama")))
	g("Folder itu " + "tidak bisa dipakai: " + err.Error() + ". Coba lagi nanti")
	fmt.Errorf("exe lama tidak bisa diganti: %w", errHeld)
	fmt.Errorf("%w. %s", err, "Mulai ulang dulu")
}`)))
	for _, k := range []string{
		"sedang dipakai program lain",
		"versi {a} tidak lebih baru dari {b}%",
		"Folder itu tidak bisa dipakai: {rest}",
		"Folder itu tidak bisa dipakai: {rest}. Coba lagi nanti",
		"exe lama tidak bisa diganti: sedang dipakai program lain",
		"{rest} exe lama tidak bisa diganti: sedang dipakai program lain. Mulai ulang dulu",
		"{perintah}NAMA-PC\\nama\"",
	} {
		if !c.entry(k) {
			t.Errorf("ada di kode, tapi dilaporkan hilang: %s", k)
		}
	}
	for _, k := range []string{
		"sedang dipakai program",
		"hanya di log saja",
		"versi {a} belum lebih baru dari {b}%",
		"Folder itu tidak bisa dipakai: {rest}. Coba lagi besok",
		"exe lama tidak bisa diganti: sedang ditahan program lain",
		"exe lama tidak bisa dihapus: sedang dipakai program lain",
	} {
		if c.entry(k) {
			t.Errorf("tidak ada di kode, tapi lolos: %s", k)
		}
	}
	got := hostProblems(c, []string{"sedang dipakai program lain", "kalimat lama", "kalimat hilang"},
		[]string{"kalimat lama", "sedang dipakai program lain", "tanpa entri"})
	want := []string{"tidak ada lagi di kode Go: kalimat hilang", "dicatat sebagai teks lama padahal masih ada di kode Go: sedang dipakai program lain",
		"dicatat sebagai teks lama tapi tidak ada di katalog: tanpa entri"}
	if !slices.Equal(got, want) {
		t.Errorf("laporannya %q", got)
	}
}
