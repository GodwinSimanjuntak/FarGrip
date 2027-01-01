package hub

import (
	"bytes"
	"encoding/json"
	"image/jpeg"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"fargrip/internal/common"
	"fargrip/web"
)

const testSite = "https://desk.contoh.id"

func siteHub(t *testing.T, site string) func(path string) *httptest.ResponseRecorder {
	t.Helper()
	h := NewHub(nil)
	h.Site = site
	if err := h.EnableAccounts(filepath.Join(t.TempDir(), "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	return func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
}

// pageTexts = semua yang dibaca orang di sebuah halaman, berurutan. mine = bahasa halamannya: gambar bahasa lain tidak ikut.
func pageTexts(t *testing.T, src []byte, mine string) (out []string) {
	t.Helper()
	doc, err := html.ParseWithOptions(bytes.NewReader(src), html.ParseOptionEnableScripting(false))
	if err != nil {
		t.Fatal(err)
	}
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			if s := strings.Join(strings.Fields(n.Data), " "); s != "" {
				out = append(out, s)
			}
			return
		}
		if n.Type == html.ElementNode {
			get := func(k string) string { return attr(html.Token{Attr: n.Attr}, k) }
			if slices.Contains([]string{"script", "style", "svg"}, n.Data) || get("translate") == "no" {
				return
			}
			class := strings.Fields(get("class"))
			if n.Data == "img" && slices.ContainsFunc(siteLangs, func(l string) bool { return l != mine && slices.Contains(class, l) }) {
				return
			}
			if n.Data == "option" || get("data-tr-ctx") != "" {
				t.Errorf("halaman umum memakai <option> atau data-tr-ctx, yang belum dikenal siteHTML")
			}
			for _, a := range readAttrs {
				if s := strings.Join(strings.Fields(get(a)), " "); s != "" {
					out = append(out, a+"="+s)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// Halaman umum sampai sudah dalam bahasanya: tanpa JavaScript pun isinya Inggris, dan Privasi serta Syarat Indonesia di bawah "/id/". Alamat
// Indonesia halaman yang lain mengantar ke yang Inggris.
func TestSiteLanguages(t *testing.T) {
	get, en := siteHub(t, testSite), siteCatalog()
	if len(en) < 150 {
		t.Fatalf("katalog Inggris halaman umum hanya %d teks", len(en))
	}
	for _, p := range sitePages {
		src, err := fs.ReadFile(web.FS, p.file)
		if err != nil {
			t.Fatal(err)
		}
		if _, missing := siteHTML(src, p, "en", testSite, en); len(missing) > 0 {
			t.Errorf("%s: belum punya versi Inggris: %q", p.path, missing)
		}
		asli := pageTexts(t, src, "id")
		id, inggris := pageTexts(t, get(p.in("id")).Body.Bytes(), "id"), pageTexts(t, get(p.in("en")).Body.Bytes(), "en")
		if w := get("/id" + p.path + "?a=1"); p.id != (w.Code == 200) || !p.id && (w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != p.path+"?a=1" || w.Header().Get("Cache-Control") != "no-cache") {
			t.Errorf("/id%s: %d ke %q", p.path, w.Code, w.Header().Get("Location"))
		}
		cetak := slices.Clone(asli) // tanda petiknya, hanya di teks
		for i, s := range cetak {
			if name, _, ok := strings.Cut(s, "="); !ok || !slices.Contains(readAttrs, name) {
				cetak[i] = strings.Join(strings.Fields(curly(s)), " ")
			}
		}
		if p.id && !slices.Equal(id, cetak) {
			t.Errorf("%s: teks Indonesianya berubah", p.in("id"))
		}
		if len(inggris) != len(asli) {
			t.Fatalf("%s: %d teks Inggris untuk %d teks Indonesia", p.path, len(inggris), len(asli))
		}
		for i, s := range asli {
			name, text, ok := strings.Cut(s, "=")
			if !ok || !slices.Contains(readAttrs, name) {
				name, text = "", s
			}
			want := text
			if v, ok := en[text]; ok {
				want = v
			}
			if name != "" {
				want = name + "=" + want
			} else {
				want = strings.Join(strings.Fields(curly(want)), " ")
			}
			if inggris[i] != want {
				t.Errorf("%s: %q menjadi %q, seharusnya %q", p.path, s, inggris[i], want)
			}
		}
		// yang bukan bahasa tidak ikut hilang: unsur dan kelasnya sama
		tags := func(b []byte, mine string) (out []string) {
			z := html.NewTokenizer(bytes.NewReader(b))
			for k := z.Next(); k != html.ErrorToken; k = z.Next() {
				tk := z.Token()
				if tk.Data == "noscript" && k == html.StartTagToken {
					z.NextIsNotRawText()
				}
				class := attr(tk, "class")
				if k == html.TextToken || tk.Data == "meta" || tk.Data == "html" || tk.Data == "script" && attr(tk, "type") != "" || tk.Data == "link" && (attr(tk, "rel") == "canonical" || attr(tk, "rel") == "alternate") ||
					tk.Data == "img" && slices.ContainsFunc(siteLangs, func(l string) bool { return l != mine && slices.Contains(strings.Fields(class), l) }) {
					continue
				}
				out = append(out, k.String()+" "+tk.Data+" "+strings.NewReplacer(" en", "", "en ", "", " id", "", "id ", "").Replace(class)+" "+attr(tk, "id"))
			}
			return out
		}
		lost := func(b []byte, mine string) string { // </script> data schema.org ikut terhitung di halaman depan
			got, want := tags(b, mine), tags(src, mine)
			got = slices.DeleteFunc(got, func(s string) bool { return s == "EndTag script  " })
			want = slices.DeleteFunc(want, func(s string) bool { return s == "EndTag script  " })
			if slices.Equal(got, want) {
				return ""
			}
			for i := range want {
				if i >= len(got) || got[i] != want[i] {
					return want[i]
				}
			}
			return "lebih banyak dari sumbernya"
		}
		for _, l := range p.langs() {
			if x := lost(get(p.in(l)).Body.Bytes(), l); x != "" {
				t.Errorf("%s: unsurnya berbeda dari %s, mulai dari %s", p.in(l), p.file, x)
			}
		}
	}
	if w := get("/id"); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/" {
		t.Errorf("/id: %d ke %q", w.Code, w.Header().Get("Location"))
	}
	if w := get("/id/login"); w.Code != 404 {
		t.Errorf("/id/login: %d", w.Code)
	}
}

func TestCurly(t *testing.T) {
	for in, want := range map[string]string{
		`that PC's sound isn't sent`: "that PC’s sound isn’t sent", `Pilih "Lanjutkan dengan Google" waktu masuk.`: "Pilih “Lanjutkan dengan Google” waktu masuk.",
		`("beta")`: "(“beta”)", `"Awal" dan "akhir"`: "“Awal” dan “akhir”", `", lalu`: "”, lalu", `buka "`: "buka “", `"`: "”", "sampai 500 Mbps, 144 fps": "sampai 500\u00a0Mbps, 144\u00a0fps", "20 MBit 5 PC": "20 MBit 5 PC", "": "",
	} {
		if got := curly(in); got != want {
			t.Errorf("%q menjadi %q, seharusnya %q", in, got, want)
		}
	}
}

func TestSiteLink(t *testing.T) {
	for _, c := range [][3]string{
		{"/", "/", "/"}, {"/download", "/download", "/download"}, {"/security#sesi", "/security#sesi", "/security#sesi"}, {"/privacy", "/privacy", "/id/privacy"}, {"/terms?a=1#b", "/terms?a=1#b", "/id/terms?a=1#b"},
		{"/login", "/login", "/login"}, {"/bangun", "/bangun", "/bangun"}, {"/dl/FarGrip-Setup.exe", "/dl/FarGrip-Setup.exe", "/dl/FarGrip-Setup.exe"},
		{"situs.css", "/situs.css", "/situs.css"}, {"situs/phone.webp", "/situs/phone.webp", "/situs/phone.webp"},
		{"#isi", "#isi", "#isi"}, {"mailto:a@contoh.id", "mailto:a@contoh.id", "mailto:a@contoh.id"}, {"https://contoh.id/download", "https://contoh.id/download", "https://contoh.id/download"},
		{"data:image/png;base64,AA", "data:image/png;base64,AA", "data:image/png;base64,AA"}, {"", "", ""},
	} {
		if en, id := siteLink(c[0], "en"), siteLink(c[0], "id"); en != c[1] || id != c[2] {
			t.Errorf("%q: %q dan %q", c[0], en, id)
		}
	}
	for in, want := range map[string]string{"": "", "https://desk.contoh.id": testSite, " https://Desk.contoh.id:443/ , https://lama.contoh.id": testSite, "http://localhost:8780": "", "desk.contoh.id": "", "http://desk.contoh.id, https://lain.contoh.id": ""} {
		if got := SiteName(in); got != want {
			t.Errorf("SiteName(%q) = %q, seharusnya %q", in, got, want)
		}
	}
}

// Yang dibaca mesin pencari dan pratinjau tautan di tiap halaman umum.
func TestSiteHead(t *testing.T) {
	get, seen := siteHub(t, testSite), map[string]string{}
	head := func(path string) (title string, tags map[string]string, body string) {
		w := get(path)
		body, tags = w.Body.String(), map[string]string{}
		if w.Code != 200 || w.Header().Get("X-Robots-Tag") != "" {
			t.Errorf("%s: %d, X-Robots-Tag %q", path, w.Code, w.Header().Get("X-Robots-Tag"))
		}
		z := html.NewTokenizer(strings.NewReader(body))
		for k := z.Next(); k != html.ErrorToken; k = z.Next() {
			tk := z.Token()
			key, val := "", ""
			switch {
			case tk.Data == "title" && k == html.StartTagToken:
				z.Next()
				title = z.Token().Data
			case tk.Data == "meta":
				key, val = attr(tk, "name")+attr(tk, "property"), attr(tk, "content")
			case tk.Data == "link" && (attr(tk, "rel") == "canonical" || attr(tk, "rel") == "alternate"):
				key, val = attr(tk, "rel")+attr(tk, "hreflang"), attr(tk, "href")
			case tk.Data == "html" && k == html.StartTagToken:
				key, val = "lang", attr(tk, "lang")
			}
			if key == "" {
				continue
			}
			if _, twice := tags[key]; twice {
				t.Errorf("%s: %s dua kali", path, key)
			}
			tags[key] = val
		}
		return title, tags, body
	}
	for _, p := range sitePages {
		for _, lang := range p.langs() {
			path := p.in(lang)
			title, tags, body := head(path)
			lain := map[bool][3]string{true: {testSite + p.path, testSite + "/id" + p.path, testSite + p.path}}[p.id] // hanya bila ada dua bahasa
			about := tags["description"]
			for k, want := range map[string]string{"lang": lang, "canonical": testSite + path, "alternateen": lain[0], "alternateid": lain[1], "alternatex-default": lain[2],
				"og:url": testSite + path, "og:title": title, "og:description": about, "og:type": "website", "og:site_name": "FarGrip", "og:image": testSite + siteShot, "twitter:card": "summary_large_image"} {
				if tags[k] != want {
					t.Errorf("%s: %s = %q, seharusnya %q", path, k, tags[k], want)
				}
			}
			if n := len([]rune(title)); n < 15 || n > 60 || !strings.Contains(title, "FarGrip") {
				t.Errorf("%s: judulnya %d huruf: %q", path, n, title)
			}
			if n := len([]rune(about)); n < 70 || n > 160 {
				t.Errorf("%s: uraiannya %d huruf: %q", path, n, about)
			}
			for _, s := range []string{title, about} {
				if seen[s] != "" {
					t.Errorf("%s memakai kalimat yang sama dengan %s: %q", path, seen[s], s)
				}
				seen[s] = path
			}
			if n := strings.Count(body, "<h1"); n != 1 {
				t.Errorf("%s: %d <h1>", path, n)
			}
			// keterangan programnya hanya di halaman depan, dan tidak menyebut yang tidak ada: tidak ada nilai atau ulasan
			m := regexp.MustCompile(`<script type="application/ld\+json">([^<]*)</script>`).FindStringSubmatch(body)
			if (m != nil) != (p.path == "/") {
				t.Errorf("%s: data schema.org %v", path, m != nil)
			}
			if m == nil {
				continue
			}
			var facts struct {
				Graph []struct {
					Type        string `json:"@type"`
					Name        string
					URL         string
					Description string
					DownloadURL string   `json:"downloadUrl"`
					SameAs      []string `json:"sameAs"`
				} `json:"@graph"`
			}
			if err := json.Unmarshal([]byte(m[1]), &facts); err != nil || len(facts.Graph) != 3 {
				t.Fatalf("%s: %v, %d bagian", path, err, len(facts.Graph))
			}
			if a := facts.Graph[2]; a.Type != "SoftwareApplication" || a.URL != testSite+path || a.Description != about || get(strings.TrimPrefix(a.DownloadURL, testSite)).Code != 200 || strings.Join(facts.Graph[1].SameAs, " ") != common.SourceURL+" "+common.DiscordURL {
				t.Errorf("%s: %+v", path, facts.Graph)
			}
			if regexp.MustCompile(`(?i)aggregateRating|review`).MatchString(m[1]) {
				t.Errorf("%s: %s", path, m[1])
			}
		}
	}
	w := get(siteShot)
	if c, err := jpeg.DecodeConfig(w.Body); err != nil || c.Width != 1200 || c.Height != 630 || w.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("%s: %v %+v %s", siteShot, err, c, w.Header().Get("Content-Type"))
	}
	if n := w.Body.Len(); n > 300<<10 { // WhatsApp melewatkan gambar yang besar
		t.Errorf("gambar pratinjaunya %d byte", n)
	}
}

// robots.txt, sitemap.xml, dan llms.txt hanya di hub yang alamat umumnya diketahui. Halaman aplikasinya tidak pernah untuk mesin pencari.
func TestSiteRobots(t *testing.T) {
	get := siteHub(t, testSite)
	robots := get("/robots.txt")
	if robots.Code != 200 || !strings.HasPrefix(robots.Header().Get("Content-Type"), "text/plain") || !strings.Contains(robots.Body.String(), "\nSitemap: "+testSite+"/sitemap.xml\n") {
		t.Errorf("robots.txt: %d %q", robots.Code, robots.Body.String())
	}
	// aturan yang paling panjang yang berlaku, seperti di robots.txt sungguhan (RFC 9309)
	allowed := func(path string) bool {
		best, ok := -1, true
		for _, l := range strings.Split(robots.Body.String(), "\n") {
			k, v, _ := strings.Cut(l, ": ")
			if (k == "Allow" || k == "Disallow") && len(v) >= best && regexp.MustCompile("^"+strings.ReplaceAll(regexp.QuoteMeta(v), `\*`, ".*")).MatchString(path) {
				best, ok = len(v), k == "Allow"
			}
		}
		return ok
	}
	for path, want := range map[string]bool{"/": true, "/id/terms": true, "/situs.css": true, "/i18n-en-situs.js": true, "/situs/pratinjau.jpg": true, "/dl/rilis.json": true, "/dl/android.json": true, "/api/version": true,
		"/login": true, "/admin": true, "/dl/FarGrip-Setup.exe": false, "/dl/FarGrip-0.3.0.apk": false, "/dl/latest.txt": false, "/api/account/me": false, "/ws/host": false} {
		if allowed(path) != want {
			t.Errorf("robots.txt: %s boleh diambil = %v, seharusnya %v", path, !want, want)
		}
	}

	body := get("/sitemap.xml").Body.String()
	locs := regexp.MustCompile(`<loc>([^<]*)</loc>`).FindAllStringSubmatch(body, -1)
	if len(locs) != len(sitePages)+2 || strings.Count(body, "<xhtml:link ") != 3*4 || // Privasi dan Syarat dalam dua bahasa
		!strings.HasPrefix(body, "<?xml ") {
		t.Errorf("sitemap.xml: %d alamat\n%s", len(locs), body)
	}
	for _, m := range locs {
		path, ok := strings.CutPrefix(m[1], testSite)
		w := get(path)
		if !ok || w.Code != 200 || !strings.Contains(w.Body.String(), `<link rel="canonical" href="`+m[1]+`">`) || !allowed(path) {
			t.Errorf("sitemap.xml menyebut %s: %d", m[1], w.Code)
		}
		for _, alt := range regexp.MustCompile(`<link rel="(alternate" hreflang="[^"]*" href="[^"]*")>`).FindAllStringSubmatch(w.Body.String(), -1) {
			if !strings.Contains(body, `<xhtml:link rel="`+alt[1]+`/>`) {
				t.Errorf("%s: %s tidak ada di sitemap.xml", path, alt[1])
			}
		}
	}

	llms := get("/llms.txt").Body.String()
	if !strings.HasPrefix(llms, "# FarGrip\n\n> Open your Windows PC") || strings.Contains(llms, "): \n") || strings.Contains(llms, "[]") {
		t.Errorf("llms.txt: %s", llms)
	}
	for _, m := range regexp.MustCompile(`\]\(`+testSite+`([^)]*)\)`).FindAllStringSubmatch(llms, -1) {
		if get(m[1]).Code != 200 {
			t.Errorf("llms.txt menyebut %s", m[1])
		}
	}
	if strings.Count(llms, "\n- [") != len(sitePages)+2 || !strings.Contains(llms, common.DiscordURL) {
		t.Errorf("llms.txt: %s", llms)
	}

	apps := []string{"/login", "/app", "/bangun", "/google"}
	for _, path := range apps {
		if w := get(path); w.Code != 200 || w.Header().Get("X-Robots-Tag") != "noindex" {
			t.Errorf("%s: %d, X-Robots-Tag %q", path, w.Code, w.Header().Get("X-Robots-Tag"))
		}
	}
	// hub tanpa alamat umum: tidak ada yang ditawarkan ke mesin pencari, dan alamatnya tidak ditebak dari header Host
	get = siteHub(t, "")
	for _, path := range []string{"/robots.txt", "/sitemap.xml", "/llms.txt"} {
		if w := get(path); w.Code != 404 {
			t.Errorf("hub tanpa alamat umum menyajikan %s: %d", path, w.Code)
		}
	}
	for _, p := range sitePages {
		for _, lang := range p.langs() {
			w := get(p.in(lang))
			if b := w.Body.String(); w.Code != 200 || w.Header().Get("X-Robots-Tag") != "noindex" || strings.Contains(b, "canonical") || strings.Contains(b, "og:url") || strings.Contains(b, "example.com") || !strings.Contains(b, `property="og:title"`) {
				t.Errorf("%s di hub tanpa alamat umum: %d %q", p.in(lang), w.Code, w.Header().Get("X-Robots-Tag"))
			}
		}
	}
	// hub di dalam aplikasi tidak punya semua ini
	app := NewHub(nil)
	for _, path := range []string{"/robots.txt", "/sitemap.xml", "/llms.txt", "/id/", "/id/download"} {
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 {
			t.Errorf("hub di aplikasi menyajikan %s: %d", path, w.Code)
		}
	}
}
