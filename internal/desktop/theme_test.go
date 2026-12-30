package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Latar jendela Windows harus sama persis dengan latar halaman, kalau tidak jendela berkedip ke warna lain saat
// dibuka. Tes ini gagal bila --bg di CSS diubah tanpa mengubah konstanta di theme.go (atau sebaliknya).
func TestThemeColorsMatchCSS(t *testing.T) {
	bgOf := func(file, selector string) string {
		css := readWeb(t, file)
		i := strings.Index(css, selector+" {")
		if i < 0 {
			t.Fatalf("%s: blok %q tidak ada", file, selector)
		}
		m := regexp.MustCompile(`(?s)^[^}]*?--bg:\s*(#[0-9A-Fa-f]{6});`).FindStringSubmatch(css[i:])
		if m == nil {
			t.Fatalf("%s: --bg tidak ada di blok %q", file, selector)
		}
		return strings.ToUpper(m[1])
	}
	for _, c := range []struct {
		file, selector string
		want           uint32
	}{
		{"shell.css", ".shell, .modal, .admin", BgDashLight}, // .admin = halaman admin hub (admin.css)
		{"shell.css", `html[data-theme="dark"] .shell, html[data-theme="dark"] .modal, html[data-theme="dark"] .admin`, BgDashDark},
		{"style.css", ":root", BgSession},
	} {
		if got, want := bgOf(c.file, c.selector), fmt.Sprintf("#%06X", c.want); got != want {
			t.Errorf("%s %q: --bg %s, tapi theme.go memakai %s", c.file, c.selector, got, want)
		}
	}
	// latar <body> saat dasbor tampil ikut warna yang sama
	css := readWeb(t, "shell.css")
	for _, rule := range []string{
		fmt.Sprintf("body.dash { background: #%06X; }", BgDashLight),
		fmt.Sprintf(`html[data-theme="dark"] body.dash { background: #%06X; }`, BgDashDark),
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("shell.css tidak memuat %q", rule)
		}
	}
	if BgrOf(0x112233) != 0x332211 || BgrOf(0x15171A) != 0x1A1715 {
		t.Errorf("bgrOf salah: %06X", BgrOf(0x112233))
	}
}

func TestThemePref(t *testing.T) {
	for in, want := range map[string]string{
		"dark": "dark", "light": "light", "system": "system", "": "system", " dark\n": "dark",
		"DARK": "system", "gelap": "system", "dark; rm -rf": "system",
	} {
		if got := NormThemePref(in); got != want {
			t.Errorf("normThemePref(%q) = %q, mau %q", in, got, want)
		}
	}
	// pilihan tetap menang atas tema sistem; "system" (dan nilai tak dikenal) mengikuti sistem
	for _, c := range []struct {
		pref    string
		sysDark bool
		want    bool
	}{
		{"dark", false, true}, {"dark", true, true},
		{"light", false, false}, {"light", true, false},
		{"system", false, false}, {"system", true, true},
		{"", true, true}, {"apa-saja", false, false},
	} {
		if got := ThemeIsDark(c.pref, c.sysDark); got != c.want {
			t.Errorf("themeIsDark(%q, sistem gelap=%v) = %v, mau %v", c.pref, c.sysDark, got, c.want)
		}
	}
}

func TestThemePrefFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "theme")
	if got := LoadThemePref(p); got != "system" {
		t.Fatalf("berkas belum ada: %q, mau system", got)
	}
	for _, pref := range []string{"dark", "light", "system"} {
		if err := SaveThemePref(p, pref); err != nil {
			t.Fatal(err)
		}
		if got := LoadThemePref(p); got != pref {
			t.Fatalf("simpan %q, terbaca %q", pref, got)
		}
	}
	// nilai tak dikenal tidak pernah tersimpan mentah
	if err := SaveThemePref(p, "<script>"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); strings.TrimSpace(string(b)) != "system" {
		t.Fatalf("isi berkas: %q", b)
	}
	// berkas rusak = ikuti sistem
	for _, junk := range []string{strings.Repeat("dark", 100), "\x00\xff", "dark light"} {
		os.WriteFile(p, []byte(junk), 0o644)
		if got := LoadThemePref(p); got != "system" {
			t.Fatalf("berkas rusak %q terbaca %q", junk, got)
		}
	}
}
