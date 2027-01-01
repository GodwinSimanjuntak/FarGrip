package common

import (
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

	"fargrip/internal/testkit"
)

func TestLangPref(t *testing.T) {
	for in, want := range map[string]string{
		"en": "en", "id": "id", "": "id", " en\r\n": "en",
		"EN": "id", "en-GB": "id", "english": "id", "en id": "id", "\xef\xbb\xbfen": "id",
	} {
		if got := NormLang(in); got != want {
			t.Errorf("normLang(%q) = %q, mau %q", in, got, want)
		}
	}
	p := filepath.Join(t.TempDir(), "lang")
	if got := LoadLangPref(p); got != "id" {
		t.Fatalf("berkas belum ada: %q, mau id", got)
	}
	if got := LoadLangPref(t.TempDir()); got != "id" {
		t.Fatalf("yang ada sebuah folder: %q, mau id", got)
	}
	for _, pref := range []string{"en", "id", "en"} {
		if err := SaveLangPref(p, pref); err != nil {
			t.Fatal(err)
		}
		if got := LoadLangPref(p); got != pref {
			t.Fatalf("simpan %q, terbaca %q", pref, got)
		}
	}
	// nilai tak dikenal tidak pernah tersimpan mentah
	if err := SaveLangPref(p, "<script>"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "id\n" {
		t.Fatalf("isi berkas: %q", b)
	}
	for _, junk := range []string{"", strings.Repeat("en", 100), "\x00\xff", "e\x00n\x00", "en\nid"} {
		os.WriteFile(p, []byte(junk), 0o644)
		if got := LoadLangPref(p); got != "id" {
			t.Fatalf("berkas rusak %q terbaca %q", junk, got)
		}
	}
}

func noWindows(t *testing.T) func() string {
	return func() string { t.Error("bahasa Windows dibaca"); return "" }
}

// Selama belum ada pilihan yang tersimpan, bahasa yang dipilih di installer yang dipakai; sesudah itu tidak dibaca lagi.
func TestStartLang(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lang")
	for stored, want := range map[string]string{
		"1033": "en", " 1033 ": "en", "1057": "id", "": "id", "0": "id", "2057": "id", "en": "id", "10330": "id", "English": "id",
	} {
		if got := StartLang(p, func() string { return stored }, true, noWindows(t)); got != want {
			t.Errorf("installer %q: %q, mau %q", stored, got, want)
		}
	}
	if _, err := os.Stat(p); err == nil {
		t.Error("membaca bahasa installer tidak boleh menulis pilihan")
	}
	// baru dipasang tanpa ditanya (/S), atau exe lepas: menurut Windows, dan tidak berubah lagi sesudahnya
	for name, want := range map[string]string{
		"en-US": "en", "de-DE": "en", "": "en", "id-ID": "id", "ID": "id", "ig-NG": "en", "idx-X": "en",
	} {
		q := filepath.Join(t.TempDir(), "baru", "lang")
		if got := StartLang(q, func() string { return "" }, false, func() string { return name }); got != want {
			t.Errorf("Windows %q: %q, mau %q", name, got, want)
		}
		if got := StartLang(q, func() string { return "" }, true, noWindows(t)); got != want {
			t.Errorf("Windows %q, dibuka lagi: %q, mau %q", name, got, want)
		}
	}
	if got := StartLang(p, func() string { return "1057" }, false, noWindows(t)); got != "id" {
		t.Errorf("Indonesia yang dipilih di installer: %q", got)
	}
	never := func() string { t.Error("installer dibaca padahal pilihan sudah tersimpan"); return "1033" }
	for _, c := range []struct{ file, want string }{{"id\n", "id"}, {"en\n", "en"}, {"", "id"}, {"rusak", "id"}} {
		if err := os.WriteFile(p, []byte(c.file), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := StartLang(p, never, false, noWindows(t)); got != c.want {
			t.Errorf("berkas %q: %q, mau %q", c.file, got, c.want)
		}
	}
	// nama kunci, nilai, dan bahasanya sama dengan yang ditulis installer
	nsi := testkit.GoSource(t, "installer/fargrip.nsi")
	for _, want := range []string{
		`!define UNKEY "` + UninstallKey + `"`, `!define MUI_LANGDLL_REGISTRY_ROOT HKLM`, `!define MUI_LANGDLL_REGISTRY_KEY "${UNKEY}"`,
		`!define MUI_LANGDLL_REGISTRY_VALUENAME "` + InstallerLangValue + `"`, `!insertmacro MUI_LANGUAGE "English"`,
	} {
		if !strings.Contains(nsi, "\n"+want+"\n") {
			t.Errorf("installer tidak lagi menulis bahasanya di tempat yang dibaca aplikasi: %s", want)
		}
	}
}

func TestLangText(t *testing.T) {
	t.Cleanup(func() { SetUILang("id") })
	if UiLang() != "id" || Lt("Keluar", "Quit") != "Keluar" {
		t.Error("tanpa pilihan harus Indonesia")
	}
	SetUILang("en")
	if UiLang() != "en" || Lt("Keluar", "Quit") != "Quit" {
		t.Error("pilihan en tidak dipakai")
	}
	SetUILang("apa saja")
	if UiLang() != "id" || Lt("Keluar", "Quit") != "Keluar" {
		t.Error("nilai tak dikenal harus kembali ke Indonesia")
	}
}

// funcText = isi fungsi yang diawali head, sampai kurung tutupnya di awal baris.
func funcText(t *testing.T, src, head string) string {
	t.Helper()
	_, body, ok := strings.Cut(src, "\n"+head)
	body, _, end := strings.Cut(body, "\n}\n")
	if !ok || !end {
		t.Fatalf("%q tidak ditemukan", head)
	}
	return body
}

// Teks yang ditampilkan Windows sendiri ditulis dalam dua bahasa berdampingan, lt("Indonesia", "Inggris"), di tempat
// pakainya. Dibaca dari sumbernya, karena app_windows.go tidak bisa dijalankan di Linux.
func TestNativeTextBothLanguages(t *testing.T) {
	fset := token.NewFileSet()
	var decls []ast.Decl
	for _, name := range []string{"app_windows.go", "pick_windows.go"} {
		f, err := parser.ParseFile(fset, name, testkit.GoSource(t, name), 0)
		if err != nil {
			t.Fatal(err)
		}
		decls = append(decls, f.Decls...)
	}
	str := func(e ast.Expr) (string, bool) {
		l, ok := e.(*ast.BasicLit)
		if !ok || l.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(l.Value)
		return s, err == nil
	}
	callee := func(c *ast.CallExpr) string {
		switch x := c.Fun.(type) {
		case *ast.Ident:
			return x.Name
		case *ast.SelectorExpr:
			return x.Sel.Name
		}
		return ""
	}
	verbs, words := regexp.MustCompile(`%[^ ]`), regexp.MustCompile(`\pL{3,}`)
	// panggilan yang teksnya dilihat orang, dan kata yang boleh sama di dua bahasa
	native := []string{"messageBox", "ShellPick", "AddMenuItem", "SetTitle", "SetTooltip"}
	neutral := []string{"RegisterClassEx"}
	var pairs []string
	var outside func(where string, n ast.Node)
	outside = func(where string, n ast.Node) { // teks di dalam n yang tidak lewat lt()
		ast.Inspect(n, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && callee(c) == "Lt" {
				return false
			}
			if e, ok := n.(ast.Expr); ok {
				if s, ok := str(e); ok {
					for _, w := range words.FindAllString(s, -1) {
						if !slices.Contains(neutral, w) {
							t.Errorf("%s: %s: teks %q tidak punya versi Inggris (lt)", fset.Position(n.Pos()), where, s)
							break
						}
					}
				}
			}
			return true
		})
	}
	for _, d := range decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := callee(c)
			switch {
			case name == "Lt":
				if len(c.Args) != 2 {
					t.Errorf("%s: lt() butuh dua teks", fset.Position(c.Pos()))
					return true
				}
				id, ok1 := str(c.Args[0])
				en, ok2 := str(c.Args[1])
				if !ok1 || !ok2 || strings.TrimSpace(id) == "" || strings.TrimSpace(en) == "" || id == en {
					t.Errorf("%s: lt() butuh dua teks langsung yang berisi dan berbeda", fset.Position(c.Pos()))
				}
				if !slices.Equal(verbs.FindAllString(id, -1), verbs.FindAllString(en, -1)) {
					t.Errorf("%s: isian di %q dan %q tidak sama", fset.Position(c.Pos()), id, en)
				}
				pairs = append(pairs, id)
			case slices.Contains(native, name), fn.Name.Name == "newWin" && (name == "New" || name == "Errorf"): // galat newWin tampil di kotak pesan
				for _, a := range c.Args {
					outside(name, a)
				}
			}
			return true
		})
	}
	for _, want := range []string{"FarGrip gagal mulai: ", "Pilih folder untuk file yang diterima",
		"Pilih file untuk dikirim ke perangkat yang meremote", "Buka FarGrip", "Keluar"} {
		if !slices.Contains(pairs, want) {
			t.Errorf("teks %q tidak ada lagi di lt()", want)
		}
	}
}

// Bahasa hanya datang dari dasbor, dibaca sebelum kotak pesan pertama, dan hanya oleh aplikasi. Host SYSTEM memakai yang dikirim
// aplikasinya, untuk tulisan di layar PC itu; layanan dan agen tetap Indonesia.
func TestLangWiring(t *testing.T) {
	src := testkit.GoSource(t, "app_windows.go")
	run := funcText(t, src, "func runApp(")
	load, box := strings.Index(run, "common.SetUILang(common.StartLang(langFile(), installerLang, common.PathExists(config.ConfigPath()), windowsLang))"), strings.Index(run, "messageBox(")
	if load < 0 || box < load || strings.Index(run, "host.StartHost(") < load {
		t.Error("runApp tidak membaca bahasa sebelum kotak pesan yang pertama")
	}
	if _, c, ok := strings.Cut(funcText(t, src, "func (w *Win) onWebMessage("), "\tcase \"lang\":"); !ok ||
		!regexp.MustCompile(`^[^\n]*\n\t\tif !w\.session \{\n\t\t\ta\.rememberLang\(m\.Text\)\n\t\t\}\n\tcase `).MatchString(c) {
		t.Error("pesan 'lang' harus hanya berlaku dari jendela dasbor")
	}
	if !strings.Contains(funcText(t, src, "func (a *App) rememberLang("), "a.retitleTray()") || !strings.Contains(funcText(t, src, "func (a *App) runTray("), "a.retitleTray()") {
		t.Error("menu tray tidak ditulis ulang saat bahasa berganti")
	}
	win := funcText(t, src, "func (a *App) newWin(")
	if i := strings.Index(win, "window.bdLangInit=%q"); i < 0 || !strings.Contains(win[i:], "UiLang()") || strings.Index(win, ".Navigate(") < i {
		t.Error("bahasa tidak diserahkan ke jendela sebelum halamannya dimuat")
	}
	// halaman yang dimuat ulang diberi tahu lagi apakah jendelanya maksimal, juga bila title bar-nya sudah milik halaman
	if s := funcText(t, src, "func (w *Win) setOwnCaption("); strings.Contains(s, "return") || !strings.Contains(s, "\n\tif w.web != nil {\n\t\tz, ") || !strings.Contains(s, "bdApp.maxState(%v)") {
		t.Error("setOwnCaption tidak selalu mengabarkan keadaan maksimal")
	}
	files, err := testkit.GoFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "/lang.go") || strings.HasSuffix(name, "/app_windows.go") {
			continue
		}
		s := testkit.GoSource(t, name)
		if strings.HasSuffix(name, "/host_windows.go") {
			start := funcText(t, s, "func StartHost(")
			sys, _, _ := strings.Cut(start, "\n\t} else {\n")
			if !strings.Contains(sys, "WaitHostJSON()") || !strings.Contains(sys, "\t\tif cfg.English {\n\t\t\tcommon.SetUILang(\"en\")\n\t\t}\n") {
				t.Error("host SYSTEM tidak memakai bahasa yang dikirim aplikasinya")
			}
			s = strings.Replace(s, "common.SetUILang(\"en\")", "", 1)
		}
		if strings.Contains(s, "SetUILang(") || strings.Contains(s, "LoadLangPref(") || strings.Contains(s, "StartLang(") {
			t.Errorf("%s memasang bahasa; hanya aplikasi yang boleh", name)
		}
	}
}
