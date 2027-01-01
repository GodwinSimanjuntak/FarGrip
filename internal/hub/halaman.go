package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/net/html"

	"fargrip/internal/common"
	"fargrip/web"
)

// Halaman umum hub berbahasa Inggris, dan dikirim sudah jadi: mesin pencari, pratinjau tautan, dan browser tanpa JavaScript membaca isi yang
// benar. Privasi dan Syarat juga ada dalam bahasa Indonesia, di bawah /id/, karena layanannya dikelola di Indonesia. Sumbernya halaman
// Indonesia di web/ dan katalog i18n-en-situs.js, dan cara menerjemahkannya sama dengan scan di web/i18n.js.

type sitePage struct {
	path, file string
	id         bool // ada juga versi Indonesianya
}

var sitePages = []sitePage{
	{"/", "situs.html", false},
	{"/download", "unduh.html", false},
	{"/security", "keamanan.html", false},
	{"/help", "bantuan.html", false},
	{"/license", "lisensi.html", false},
	{"/privacy", "privasi.html", true}, // keduanya hanya tentang layanan di fargrip.com
	{"/terms", "syarat.html", true},
}

var siteLangs = []string{"en", "id"}

// langs = bahasa halaman ini. Yang pertama di alamat biasa.
func (p sitePage) langs() []string {
	if p.id {
		return siteLangs
	}
	return siteLangs[:1]
}

// in = alamat halaman ini untuk pembaca satu bahasa: alamat biasa bila halamannya tidak ada dalam bahasa itu.
func (p sitePage) in(lang string) string {
	if lang == "id" && p.id {
		return "/id" + p.path
	}
	return p.path
}

// SiteName = alamat umum hub ini dari -site: yang pertama bila ada beberapa. Kosong = tidak diisi, atau bukan https.
func SiteName(sites string) string {
	for _, s := range strings.Fields(strings.ReplaceAll(sites, ",", " ")) {
		if s = common.HubName(s); strings.HasPrefix(s, "https://") {
			return s
		}
		break
	}
	return ""
}

// siteCatalog = teks Inggris halaman umum menurut teks Indonesianya. Berkasnya satu panggilan bdLang.add dengan satu JSON, satu teks per
// baris, dan baris catatan (parseCatalog di tests/i18n.test.js). Bentuk [satu, banyak] hanya untuk teks di skrip, jadi tidak ikut.
var siteCatalog = sync.OnceValue(func() map[string]string {
	en, all := map[string]string{}, map[string]any{}
	src, err := web.FS.ReadFile("i18n-en-situs.js")
	if err == nil {
		b := regexp.MustCompile(`(?m)^\s*//.*$`).ReplaceAll(src, nil)
		from, to := bytes.IndexByte(b, '{'), bytes.LastIndexByte(b, '}')
		if from < 0 || to < from {
			err = errors.New("isinya tidak dikenal")
		} else {
			err = json.Unmarshal(b[from:to+1], &all)
		}
	}
	if err != nil {
		log.Printf("halaman umum tetap berbahasa Indonesia: katalog Inggrisnya tidak terbaca: %v", err)
	}
	for k, v := range all {
		if s, ok := v.(string); ok {
			en[k] = s
		}
	}
	return en
})

// Atribut yang dibaca orang, seperti ATTRS di web/i18n.js.
var readAttrs = []string{"title", "aria-label", "placeholder", "alt", "data-drop"}

var (
	escText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\u00a0", "&nbsp;")
	escAttr = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "\u00a0", "&nbsp;")
)

// siteHTML menyusun halaman p dalam satu bahasa. site = alamat umum hub (Hub.Site), boleh kosong. missing = teks yang belum punya versi Inggris.
func siteHTML(src []byte, p sitePage, lang, site string, en map[string]string) (page []byte, missing []string) {
	// teks Indonesia ke bahasa halaman ini, dengan spasi di kedua ujungnya dipertahankan
	say := func(s string) string {
		key := strings.Join(strings.Fields(s), " ")
		if lang == "id" || key == "" {
			return s
		}
		v, ok := en[key]
		if !ok {
			if strings.ContainsFunc(key, unicode.IsLetter) && key != common.AppName {
				missing = append(missing, key)
			}
			return s
		}
		head, tail := s[:len(s)-len(strings.TrimLeftFunc(s, unicode.IsSpace))], s[len(strings.TrimRightFunc(s, unicode.IsSpace)):]
		return head + v + tail
	}
	title := ""
	if m := regexp.MustCompile(`<title>([^<]*)</title>`).FindSubmatch(src); m != nil {
		title = say(html.UnescapeString(string(m[1])))
	}

	var out bytes.Buffer
	z := html.NewTokenizer(bytes.NewReader(src))
	quiet, depth := "", 0 // unsur yang isinya tidak diterjemahkan, dan berapa dalam unsur bernama sama di dalamnya
	for {
		kind := z.Next()
		if kind == html.ErrorToken { // akhir berkas: sumbernya di memori, jadi tidak ada galat lain
			return out.Bytes(), missing
		}
		raw := slices.Clone(z.Raw())
		t := z.Token()
		switch kind {
		case html.TextToken:
			if v := t.Data; quiet == "" && strings.TrimSpace(v) != "" {
				if s := curly(say(v)); s != v {
					out.WriteString(escText.Replace(s))
					continue
				}
			}
		case html.EndTagToken:
			if quiet == t.Data {
				if depth--; depth == 0 {
					quiet = ""
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			own := attr(t, "translate") == "no" || slices.Contains([]string{"script", "style", "svg"}, t.Data)
			if t.Data == "meta" && attr(t, "name") == "description" {
				out.WriteString(siteHead(p, lang, site, title, say(attr(t, "content"))))
				continue
			}
			// gambar bahasa lain tidak ikut dikirim
			if class := strings.Fields(attr(t, "class")); t.Data == "img" && slices.ContainsFunc(siteLangs, func(l string) bool { return l != lang && slices.Contains(class, l) }) {
				continue
			}
			changed := false
			for i := range t.Attr {
				a, v := &t.Attr[i], t.Attr[i].Val
				switch {
				case attr(t, "hreflang") != "": // tautan ke halaman yang sama dalam bahasa lain
				case a.Key == "href" || a.Key == "src":
					a.Val = siteLink(v, lang)
				case quiet == "" && !own && slices.Contains(readAttrs, a.Key):
					a.Val = say(v)
				}
				changed = changed || a.Val != v
			}
			if t.Data == "html" {
				t.Attr = []html.Attribute{{Key: "lang", Val: lang}, {Key: "data-katalog", Val: "situs"}, {Key: "data-isi", Val: lang}}
				changed = true
			}
			if t.Data == "noscript" { // isinya halaman biasa bagi yang tanpa JavaScript, dan mereka yang membacanya
				z.NextIsNotRawText()
			}
			switch {
			case kind == html.SelfClosingTagToken || voidTag[t.Data]:
			case quiet == "" && own:
				quiet, depth = t.Data, 1
			case quiet == t.Data:
				depth++
			}
			if changed {
				out.WriteString("<" + t.Data)
				for _, a := range t.Attr {
					out.WriteString(" " + a.Key)
					if a.Val != "" || a.Key == "alt" {
						out.WriteString(`="` + escAttr.Replace(a.Val) + `"`)
					}
				}
				out.WriteString(">")
				continue
			}
		}
		out.Write(raw)
	}
}

// Angka dan satuannya tidak terpisah di ujung baris.
var unitSpace = regexp.MustCompile(`(\d) (Mbps|fps|MB|KB|GB)\b`)

// curly memberi tanda petik dan apostrof bentuk cetaknya. Di sumber dan katalog keduanya lurus, karena kuncinya harus persis sama.
func curly(s string) string {
	r := []rune(unitSpace.ReplaceAllString(s, "$1\u00a0$2"))
	for i, c := range r {
		switch {
		case c == '\'':
			r[i] = '’'
		case c != '"':
		case i > 0 && !unicode.IsSpace(r[i-1]) && !strings.ContainsRune("([/", r[i-1]), // menutup kata di depannya
			i == 0 && (len(r) == 1 || !unicode.IsLetter(r[1]) && !unicode.IsDigit(r[1])): // atau unsur di depannya
			r[i] = '”'
		default:
			r[i] = '“'
		}
	}
	return string(r)
}

var voidTag = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}

func attr(t html.Token, name string) string {
	for _, a := range t.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

var bareLink = regexp.MustCompile(`^[\w.-]+(/|$)`) // "situs.css", "situs/hp.webp": tanpa "/" di depan dan tanpa skema

// siteLink membuat tautan halaman umum berlaku dari alamat mana pun, dan yang ke halaman umum lain tetap dalam bahasanya.
func siteLink(v, lang string) string {
	if bareLink.MatchString(v) {
		return "/" + v
	}
	path, rest := v, ""
	if i := strings.IndexAny(v, "?#"); i >= 0 {
		path, rest = v[:i], v[i:]
	}
	for _, p := range sitePages {
		if p.path == path {
			return p.in(lang) + rest
		}
	}
	return v
}

// siteShot = gambar pratinjau tautannya, 1200 x 630, dari layar FarGrip sungguhan.
const siteShot = "/situs/pratinjau.jpg"

// siteHead = yang dibaca mesin pencari dan pratinjau tautan. Tanpa alamat umum hanya uraiannya: alamatnya tidak pernah dari header Host.
func siteHead(p sitePage, lang, site, title, about string) string {
	var b strings.Builder
	line := func(format string, a ...string) {
		v := make([]any, len(a))
		for i := range a {
			v[i] = escAttr.Replace(a[i])
		}
		fmt.Fprintf(&b, format+"\n", v...)
	}
	line(`<meta name="description" content="%s">`, about)
	line(`<meta property="og:type" content="website">`)
	line(`<meta property="og:site_name" content="%s">`, common.AppName)
	line(`<meta property="og:title" content="%s">`, title)
	line(`<meta property="og:description" content="%s">`, about)
	line(`<meta property="og:locale" content="%s">`, map[string]string{"en": "en_GB", "id": "id_ID"}[lang])
	if site != "" {
		line(`<meta property="og:url" content="%s">`, site+p.in(lang))
		line(`<meta property="og:image" content="%s">`, site+siteShot)
		line(`<meta property="og:image:width" content="1200">`)
		line(`<meta property="og:image:height" content="630">`)
		line(`<meta property="og:image:alt" content="%s">`, map[string]string{"en": "A Windows PC opened with FarGrip on a computer and on a phone", "id": "PC Windows dibuka dengan FarGrip di komputer dan di HP"}[lang])
		line(`<meta name="twitter:card" content="summary_large_image">`)
		line(`<link rel="canonical" href="%s">`, site+p.in(lang))
		if p.id {
			for _, l := range siteLangs {
				line(`<link rel="alternate" hreflang="%s" href="%s">`, l, site+p.in(l))
			}
			line(`<link rel="alternate" hreflang="x-default" href="%s">`, site+p.path)
		}
		if p.path == "/" {
			b.WriteString(`<script type="application/ld+json">` + siteFacts(p, lang, site, about) + "</script>\n")
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// siteFacts = keterangan programnya untuk mesin pencari (schema.org), dalam JSON. Hanya yang juga tertulis di halamannya.
func siteFacts(p sitePage, lang, site, about string) string {
	type m = map[string]any
	ref := func(id string) m { return m{"@id": site + "/#" + id} }
	b, _ := json.Marshal(m{"@context": "https://schema.org", "@graph": []m{
		{"@type": "WebSite", "@id": site + "/#website", "name": common.AppName, "url": site + "/", "inLanguage": "en", "publisher": ref("org")},
		{"@type": "Organization", "@id": site + "/#org", "name": common.AppName, "url": site + "/", "logo": site + "/icon-192.png", "sameAs": []string{common.SourceURL, common.DiscordURL}},
		{"@type": "SoftwareApplication", "@id": site + "/#app", "name": common.AppName, "url": site + p.in(lang), "description": about, "inLanguage": siteLangs,
			"applicationCategory": "UtilitiesApplication", "operatingSystem": "Windows", "image": site + siteShot,
			"downloadUrl": site + sitePage{path: "/download"}.in(lang), "license": "https://www.gnu.org/licenses/gpl-3.0.html",
			"isAccessibleForFree": true, "offers": m{"@type": "Offer", "price": "0", "priceCurrency": "USD"}, "publisher": ref("org")},
	}})
	return string(b) // json.Marshal menulis < dan > sebagai \u003c dan \u003e, jadi tidak bisa menutup <script>
}

// siteParts = judul dan uraian halaman dalam bahasa Inggris, untuk llms.txt.
func siteParts(p sitePage) (title, about string) {
	src, _ := web.FS.ReadFile(p.file)
	say := func(re string) string {
		m := regexp.MustCompile(re).FindSubmatch(src)
		if m == nil {
			return ""
		}
		return siteCatalog()[html.UnescapeString(string(m[1]))]
	}
	return say(`<title>([^<]*)</title>`), say(`<meta name="description" content="([^"]*)">`)
}

// noindex: halaman ini tidak ditampilkan mesin pencari.
func noindex(w http.ResponseWriter) { w.Header().Set("X-Robots-Tag", "noindex") }

// serveSite menyajikan halaman umum p. Halaman jadinya disusun sekali, waktu pertama kali diminta. Hub yang alamat umumnya tidak
// diketahui, biasanya milik orang yang menjalankannya sendiri, tidak menawarkan halamannya ke mesin pencari.
func (h *Hub) serveSite(p sitePage, lang string) http.HandlerFunc {
	page := sync.OnceValue(func() []byte {
		src, err := web.FS.ReadFile(p.file)
		if err != nil {
			return nil
		}
		b, missing := siteHTML(src, p, lang, h.Site, siteCatalog())
		if len(missing) > 0 && len(siteCatalog()) > 0 {
			log.Printf("halaman %s: %d teks belum punya versi Inggris", p.path, len(missing))
		}
		return b
	})
	return func(w http.ResponseWriter, r *http.Request) {
		b := page()
		if b == nil {
			http.NotFound(w, r)
			return
		}
		if h.Site == "" {
			noindex(w)
		}
		writePage(w, b, adminCSP)
	}
}

// serveRobots memasang yang dicari mesin pencari di alamat umum hub ini. Hub tanpa alamat umum tidak punya ketiganya.
func (h *Hub) serveRobots() {
	add := func(path, kind string, body func() string) {
		h.mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			if h.Site == "" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			fmt.Fprint(w, body())
		})
	}
	// Installer dan API tidak perlu diambil; berkas .json dan /api/version dibaca halaman unduhan. Halaman aplikasinya sengaja tidak
	// disebut di sini: mesin pencari harus bisa membaca tanda noindex-nya.
	add("/robots.txt", "text/plain; charset=utf-8", func() string {
		return "User-agent: *\nDisallow: /api/\nAllow: /api/version\nDisallow: /ws/\nDisallow: /dl/\nAllow: /dl/*.json\n\nSitemap: " + h.Site + "/sitemap.xml\n"
	})
	add("/sitemap.xml", "application/xml; charset=utf-8", func() string {
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">` + "\n")
		for _, p := range sitePages {
			same := ""
			if p.id {
				for _, l := range siteLangs {
					same += fmt.Sprintf(`<xhtml:link rel="alternate" hreflang="%s" href="%s"/>`, l, html.EscapeString(h.Site+p.in(l)))
				}
				same += fmt.Sprintf(`<xhtml:link rel="alternate" hreflang="x-default" href="%s"/>`, html.EscapeString(h.Site+p.path))
			}
			for _, l := range p.langs() {
				fmt.Fprintf(&b, "<url><loc>%s</loc>%s</url>\n", html.EscapeString(h.Site+p.in(l)), same)
			}
		}
		return b.String() + "</urlset>\n"
	})
	// ringkasan untuk asisten AI (llmstxt.org), dari judul dan uraian halamannya
	add("/llms.txt", "text/plain; charset=utf-8", func() string {
		_, about := siteParts(sitePages[0])
		s := "# " + common.AppName + "\n\n> " + about + "\n\n## Pages\n\n"
		for _, p := range sitePages {
			title, about := siteParts(p)
			s += "- [" + title + "](" + h.Site + p.path + "): " + about + "\n"
		}
		return s + "\n## Source\n\n- [GitHub](" + common.SourceURL + "): the Windows app, the Android app and the server\n\n## Community\n\n- [Discord](" + common.DiscordURL + "): questions, ideas and news about new versions\n"
	})
}
