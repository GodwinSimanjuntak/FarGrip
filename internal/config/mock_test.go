package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"fargrip/internal/common"
	"fargrip/internal/testkit"
)

// File rancangan di .impeccable/ (halaman contoh, catatan alat desain, tangkapan layar) pernah memuat ID, nama PC,
// alamat LAN, dan password yang terlihat asli. Tes ini menolak nilai yang bukan contoh. Karena bagian dari `go test`,
// tes ini ikut jalan di CI (Linux dan Windows) dan di tests/gerbang.sh.
//
// Nilai contoh yang dipakai:
//   - ID: hanya yang ada di mockIDs;
//   - nama PC: PC-RUANG-TAMU (PC ini), LAPTOP-KERJA, atau nama lain yang bukan nama bawaan pemasangan Windows;
//   - alamat: 192.0.2.0/24 (rentang khusus dokumentasi, RFC 5737);
//   - password: contoh12.
//
// Yang dicocokkan hanya bentuk umum nilainya. Kalau tes ini gagal, ganti nilainya di file rancangan. Jangan menulis
// nilai asli, hash-nya, atau potongannya di sini. Tiga angka tiga digit berurutan tanpa kata di antaranya terbaca sebagai
// ID, juga bila beda baris: tulis satuannya (120 fps).
var mockIDs = map[string]bool{
	"987654321": true, // PC ini
	"123456789": true, // PC lain yang sedang dipilih; juga contoh isian kolom ID
	"111222333": true, // PC lain di daftar, berurutan
	"444555666": true,
	"777888999": true,
}

// mockImages: isi gambar tidak bisa dibaca tes, jadi gambar harus dilihat orang dulu. Catat SHA-256 file gambarnya di
// sini hanya setelah semua ID, nama PC, alamat, dan password di dalamnya nilai contoh. Gambar baru atau yang berubah
// ditolak sampai dicatat.
var mockImages = map[string]string{
	"review/desktop.png": "eae096bc72a5f3674d54af7fd63818a495554f9df082544399ee494b03fe78ba",
	"review/mobile.png":  "ee5f54541c3f3583148c848736f3ae20d7143f500ba892fa5a40dcb808b64007",
	"review/tray.png":    "078d09cd44dfb4136463e98543986509e8e8a3bbaf16ba0d3a835298c8b4fbca",
	"review/tray2.png":   "a15e7c71f65bed12e6a5fc90f89da8c107e5181f1754fcb6b8fe8a5bc5f93d81",
	"review/wide.png":    "2bfdb53af0e8a442bbab1131c9a3ef98d30558017c8e63d8b2f0f098463560cb",
}

const (
	mockDigits = "0123456789"
	// pemisah kelompok tiga digit di dalam ID: spasi, tanda hubung, karakter tanpa lebar, tag HTML, dan ganti baris, juga
	// bila baris berikutnya diawali tanda komentar atau kutipan
	mockGap = `(?:[\s\p{Z}\p{Pd}\p{Cf}]|[\r\n]\s*[/*>#]+\s|<[^>]*>)*`
)

var (
	// escape di string JSON dan JS (garis miringnya berlipat bila JSON ada di dalam JSON), dan spasi tak putus di CSS (\a0)
	mockEscape    = regexp.MustCompile(`\\+(?:u[0-9a-fA-F]{4}|u\{[0-9a-fA-F]+\}|x[0-9a-fA-F]{2}|0*[aA]0\s?|[bfnrtv])`)
	mockURLEscape = regexp.MustCompile(`%[0-9a-fA-F]{2}|\+`) // + adalah spasi di query string
	// deretan angka yang bukan ID perangkat: warna rgb(255 255 255), koordinat SVG, UUID, hash, dan ID contoh
	mockNoise = regexp.MustCompile(`(?i)\brgba?\([^)]*\)|\bd=\\?["']\s*M[^"']*|\bpoints=\\?["'][^"']*|` +
		`\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b|\b[0-9a-f]{12,}\b|` + mockSampleIDs())
	// 9 digit menyatu atau tiga-tiga
	mockID = regexp.MustCompile(`(?:^|[^0-9])([0-9]{3})` + mockGap + `([0-9]{3})` + mockGap + `([0-9]{3})(?:$|[^0-9])`)
	// nama bawaan pemasangan Windows: awalan lalu huruf dan angka acak sampai genap 15 karakter
	mockPCName   = regexp.MustCompile(`(?i)\b(?:DESKTOP-[0-9A-Z]{7}|LAPTOP-[0-9A-Z]{8}|WIN-[0-9A-Z]{11})\b`)
	mockIPv4     = regexp.MustCompile(`[0-9]+(?:\.[0-9]+){3}`)
	mockPassword = regexp.MustCompile(`\b[a-hjkmnp-z2-9]{8}\b`) // bentuk password buatan aplikasi (RandPassword di main.go)
	mockBase64   = regexp.MustCompile(`;base64,`)
)

// mockSampleIDs mengembalikan pola semua ID contoh. ID contoh dibuang sebelum ID lain dicari, supaya angka lepas di sel
// atau baris sebelumnya (120, lalu 111 222 333) tidak terbaca sebagai awal ID.
func mockSampleIDs() string {
	var ids []string
	for id := range mockIDs {
		ids = append(ids, id[:3]+mockGap+id[3:6]+mockGap+id[6:])
	}
	return `\b(?:` + strings.Join(ids, "|") + `)\b`
}

// mockLikePassword: tanpa angka tidak bisa dibedakan dari kata biasa, tanpa huruf g-z bisa jadi hash atau warna.
func mockLikePassword(w string) bool {
	return strings.ContainsAny(w, mockDigits) && strings.ContainsAny(w, "ghjkmnpqrstuvwxyz")
}

// mockText membuka satu lapis escape JSON, JS, dan HTML di satu baris. Tanpa ini nilai yang menempel pada escape atau
// garis bawah lolos, karena \b menganggap huruf, angka, atau garis bawah di depannya satu kata dengan nilainya:
// \u003eNAMA-PC, foto_NAMA-PC_1.png. Escape dibuka sebelum entitas HTML, karena alat yang menulis < sebagai \u003c juga
// menulis &nbsp; sebagai \u0026nbsp;.
func mockText(line string) string {
	s := mockEscape.ReplaceAllStringFunc(line, func(e string) string {
		r, _, tail, err := strconv.UnquoteChar(e[strings.LastIndexByte(e, '\\'):], 0)
		if err != nil || tail != "" { // separuh emoji (\ud83d\udcbb adalah dua escape), \u{a0}, atau \a0
			return " "
		}
		return string(r)
	})
	return strings.ReplaceAll(html.UnescapeString(s), "_", " ")
}

// mockURLText membuka satu lapis escape URL di satu baris.
func mockURLText(line string) string {
	return mockURLEscape.ReplaceAllStringFunc(line, func(e string) string {
		b, err := strconv.ParseUint(e[1:], 16, 8)
		if err != nil { // tanda +
			return " "
		}
		return string([]byte{byte(b)})
	})
}

// mockReadings mengembalikan isi file dalam tiap bentuk yang mungkin dibaca orang: escape dibuka selapis demi selapis
// sampai habis, escape URL paling akhir. Semua bentuk harus diperiksa, karena tanda persen di depan nilai bisa awal
// escape (%22246813579%22) atau persen biasa (100%246 813 579), dan membuka yang kedua memakan awal nilainya. Nomor
// baris di semua bentuk sama dengan di file.
func mockReadings(text string) (out []string) {
	open := func(s string, layer func(string) string) string {
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			lines[i] = strings.ReplaceAll(layer(l), "\n", "\r") // ganti baris yang ditulis sebagai escape
		}
		return strings.Join(lines, "\n")
	}
	// %20 dibuka sebelum escape URL lain: di 100%246%20813%20579 hanya spasinya yang escape
	space := func(line string) string { return strings.ReplaceAll(line, "%20", " ") }
	for s := open(text, mockText); !slices.Contains(out, s); {
		out = append(out, s)
		for _, layer := range []func(string) string{mockText, space, mockURLText} {
			if next := open(s, layer); next != s {
				s = next
				break
			}
		}
	}
	return out
}

// mockFindings memeriksa isi satu file. Hasilnya "baris: jenis" untuk nilai yang terlihat seperti data perangkat
// sungguhan, satu untuk tiap jenis di satu baris. Yang dicari seluruh isi file sekaligus, bukan baris demi baris, karena
// tiap kelompok digit ID bisa ada di barisnya sendiri.
func mockFindings(text string) (out []string) {
	kinds := make([][]string, strings.Count(text, "\n")+1)
	for _, s := range mockReadings(text) {
		s = mockNoise.ReplaceAllStringFunc(s, func(n string) string {
			return "," + strings.Repeat("\n", strings.Count(n, "\n")) // nomor baris di belakangnya tetap
		})
		add := func(at int, kind string) {
			if i := strings.Count(s[:at], "\n"); !slices.Contains(kinds[i], kind) {
				kinds[i] = append(kinds[i], kind)
			}
		}
		for at := 0; ; {
			m := mockID.FindStringSubmatchIndex(s[at:])
			if m == nil {
				break
			}
			if g := s[at:]; !mockIDs[g[m[2]:m[3]]+g[m[4]:m[5]]+g[m[6]:m[7]]] {
				// baris kelompok terakhir, karena angka lepas di baris sebelumnya bisa ikut terbaca sebagai awalnya
				add(at+m[6], "ID perangkat di luar daftar contoh")
			}
			at += m[7]
		}
		for _, m := range mockPCName.FindAllStringIndex(s, -1) {
			// kata biasa seperti desktop-sidebar (kelas CSS) tidak punya angka dan tidak kapital semua
			if n := s[m[0]:m[1]]; strings.ContainsAny(n, mockDigits) || n == strings.ToUpper(n) {
				add(m[0], "nama PC bawaan Windows")
			}
		}
		for _, m := range mockIPv4.FindAllStringIndex(s, -1) {
			if a := s[m[0]:m[1]]; common.PrivateHost(a) && !strings.HasPrefix(a, "127.") {
				add(m[0], "alamat jaringan lokal")
			}
		}
		for _, m := range mockPassword.FindAllStringIndex(s, -1) {
			if mockLikePassword(s[m[0]:m[1]]) {
				add(m[0], "password berbentuk buatan aplikasi")
			}
		}
		for _, m := range mockBase64.FindAllStringIndex(s, -1) {
			add(m[0], "data base64 tidak bisa diperiksa, simpan sebagai file")
		}
	}
	for i, ks := range kinds {
		for _, kind := range ks {
			out = append(out, fmt.Sprintf("%d: %s", i+1, kind))
		}
	}
	return out
}

// mockProblems memeriksa semua file di bawah dir. Hasilnya "file:baris: jenis" tanpa nilainya, karena keluaran tes
// masuk ke log CI.
func mockProblems(dir string) (bad []string, err error) {
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if text := string(b); utf8.Valid(b) && !strings.Contains(text, "\x00") {
			for _, f := range mockFindings(text) {
				bad = append(bad, rel+":"+f)
			}
		} else if sum := fmt.Sprintf("%x", sha256.Sum256(b)); mockImages[rel] != sum {
			bad = append(bad, fmt.Sprintf("%s: gambar (bukan teks) belum diperiksa orang, lihat mockImages; SHA-256 %s", rel, sum))
		}
		return nil
	})
	return bad, err
}

func TestMockFilesUseSampleData(t *testing.T) {
	testkit.InRepo(t)
	needsPlans(t, ".impeccable")
	bad, err := mockProblems(".impeccable")
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("%d tempat di .impeccable/ memuat nilai yang bukan contoh; pakai nilai contoh yang disebut di mock_test.go:\n%s", len(bad), strings.Join(bad, "\n"))
	}
}

// needsPlans melewati tes yang memeriksa catatan internal path di salinan publik, yang tidak memuatnya (sumber.sh). Selama folder
// rencana/ masih ada, berkas yang hilang tetap kegagalan.
func needsPlans(t *testing.T, path string) {
	t.Helper()
	_, err := os.Stat(path)
	if _, plans := os.Stat("rencana"); err != nil && plans != nil {
		t.Skipf("%s tidak ikut di salinan publik", path)
	}
}

// mockTempProblems menjalankan pemeriksaan yang sama pada satu file sementara (di dalam subfolder).
func mockTempProblems(t *testing.T, name, body string) []string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	bad, err := mockProblems(dir)
	if err != nil {
		t.Fatal(err)
	}
	return bad
}

// Semua nilai di sini karangan.
func TestMockCheckRejectsRealLookingData(t *testing.T) {
	const id, name, addr, pw = "ID perangkat", "nama PC", "alamat", "password"
	reject := func(value, kind string) {
		t.Helper()
		bad := mockTempProblems(t, "mocks/a/contoh.html", "<p>PC ini</p>\n<b>"+value+"</b> · LAN\n")
		if line := 2 + strings.Count(value, "\n"); len(bad) != 1 || !strings.HasPrefix(bad[0], fmt.Sprintf("mocks/a/contoh.html:%d: %s", line, kind)) {
			t.Errorf("%s %q: %q", kind, value, bad)
		} else if strings.Contains(bad[0], value) {
			t.Errorf("nilainya ikut tertulis di hasil: %q", bad[0])
		}
	}
	for _, c := range []struct{ value, kind string }{
		{"246813579", id}, {"246 813 579", id}, {"246-813-579", id}, {"ID246813579", id}, {"246&nbsp;813&#160;579", id},
		{"246\u00a0813\u202f579", id}, {`\n246\u00a0813\u00a0579`, id}, {`246</b> <b class="g2">813</b> <b>579`, id},
		{"123 456 789 246 813 579", id}, // nilai contoh di depannya tidak menutupi
		{"DESKTOP-AB12CD3", name}, {"DESKTOP-ABCDEFG", name}, {"desktop-ab12cd3.contoh.ts.net", name},
		{`\nLAPTOP-AB12CD34`, name}, {"WIN-AB12CD34EF5", name},
		{"192.168.7.23", addr}, {"http://10.20.30.40:8780/", addr}, {"172.31.4.5", addr}, {"169.254.7.8", addr},
		{"100.99.88.77", addr}, // Tailscale
		{"ab3de4fg", pw}, {"berharga ab3de4fg", pw}, {`\tab3de4fg`, pw}, {`<i d="246 813 579">`, id},
		// menempel pada escape JSON atau JS, atau spasinya ditulis sebagai escape
		{`\u003cb\u003eDESKTOP-AB12CD3\u003c/b\u003e`, name}, {`\\u003cb\\u003eDESKTOP-AB12CD3\\u003c/b\\u003e`, name},
		{`\ud83d\udcbbDESKTOP-AB12CD3`, name}, {`\u003Eab3de4fg`, pw}, {`\u0020192.168.7.23`, addr}, {`\x20246813579`, id},
		{`246\u00A0813\u202f579`, id}, {`246\u0026nbsp;813\u0026nbsp;579`, id}, {`246\\u00a0813\\u00a0579`, id}, {`246\xa0813\xa0579`, id},
		// di dalam nama file, tautan, dan path
		{"foto_DESKTOP-AB12CD3_beranda.png", name}, {"foto%20DESKTOP-AB12CD3%20beranda.png", name}, {`\\\\DESKTOP-AB12CD3\\foto`, name},
		{"foto_246_813_579.png", id}, {"foto_ab3de4fg.png", pw},
		// tiap kelompok digit di barisnya sendiri, atau catatan yang terlipat
		{"<span>246</span>\n<span>813</span>\n<span>579</span>", id}, {"ID 246 813\n579", id}, {"ID 246 813\r\n  579", id},
		{"246</b><b\n  class=\"g2\">813</b><b>579", id}, {"/* ID 246 813\n * 579 */", id}, {"// ID 246\n// 813 579", id}, {"120</b>\n<b>246 813 579", id},
		// menempel pada escape URL, atau pemisahnya ditulis sebagai escape lain
		{"%2FDESKTOP-AB12CD3%3A8780", name}, {"%23246813579", id}, {"%22246813579%22", id}, {"%22ab3de4fg%22", pw},
		{"%22192.168.7.23%22", addr}, {"tamu%40192.168.7.23", addr}, {"?id=246+813+579", id},
		{`246\u{a0}813\u{a0}579`, id}, {`246\a0 813\00a0 579`, id}, {"246&#8209;813&#8203;579", id},
		{"246813579%20PC%20ini", id}, // terbaca di dua bentuk, dilaporkan sekali
		// kata biasa atau tanda persen di sebelahnya tidak menutupi
		{"desktop-sidebar DESKTOP-AB12CD3", name}, {"100%DESKTOP-AB12CD3", name}, {"100%246 813 579", id}, {"100%201 813 579", id},
		{"100%246%20813%20579", id}, {"100%ab3de4fg", pw}, {"100%192.168.7.23", addr}, {"%20DESKTOP-AB12CD3%456", name},
		{"<img src='data:image/png;base64,iVBORw0KGgo='>", "data base64"},
	} {
		reject(c.value, c.kind)
	}
	// nomor baris tidak bergeser oleh ganti baris yang ditulis sebagai escape atau oleh koordinat yang terlipat
	if bad := mockTempProblems(t, "a.html", "a\\nb&#10;c%0Ad\n<path d=\"M100 200\n300 400\"/>\nID%20246813579"); len(bad) != 1 || !strings.HasPrefix(bad[0], "a.html:4: ") {
		t.Errorf("nomor baris: %q", bad)
	}
	// ID dan password yang benar-benar dibuat aplikasi: kalau bentuknya berubah, pemeriksaan ini harus ikut diubah
	ConfigPathOverride = filepath.Join(t.TempDir(), "tidak-ada.json") // config baru tiap kali, tidak disimpan
	t.Cleanup(func() { ConfigPathOverride = "" })
	for i := 0; i < 200; i++ {
		c := LoadConfig()
		if !mockIDs[c.ID] && (len(mockFindings("ID: "+c.ID)) != 1 || len(mockFindings("ID: "+common.FormatID(c.ID))) != 1) {
			t.Fatalf("ID buatan aplikasi lolos: %q", c.ID)
		}
		if mockLikePassword(c.Password) && len(mockFindings("Password: "+c.Password)) != 1 {
			t.Fatalf("password buatan aplikasi lolos: %q", c.Password)
		}
	}
	// gambar ditolak sampai dicatat, juga bila gambar yang sudah dicatat berubah
	for _, f := range []string{"review/baru.png", "review/desktop.png"} {
		if bad := mockTempProblems(t, f, "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"); len(bad) != 1 || !strings.HasPrefix(bad[0], f+": gambar") {
			t.Errorf("%s: %q", f, bad)
		}
	}
}

// Nilai karangan tetap ditemukan di balik escape yang ditulis alat sungguhan, juga bila bersarang: JSON di dalam query
// string, tautan di dalam HTML di dalam JSON, dan seterusnya.
func TestMockCheckOpensNestedEscapes(t *testing.T) {
	layers := []func(string) string{
		func(s string) string { return s },
		func(s string) string { b, _ := json.Marshal(s); return string(b) },
		func(s string) string { return strings.ReplaceAll(html.EscapeString(s), "\u00a0", "&nbsp;") },
		url.QueryEscape,
		func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }, // encodeURIComponent
	}
	for _, c := range []struct{ value, kind string }{
		{"246813579", "ID perangkat"}, {"246\u00a0813\u00a0579", "ID perangkat"}, {"<b>246</b>\n<b class=\"g2\">813</b> <b>579</b>", "ID perangkat"},
		{"DESKTOP-AB12CD3", "nama PC"}, {"192.168.7.23", "alamat"}, {"ab3de4fg", "password"},
	} {
		for _, before := range []string{"", "\"", "#", "/", "@", "\n", "<b>", "_", "\U0001f4bb", "100%"} {
			for _, inner := range layers {
				for _, middle := range layers {
					for _, outer := range layers {
						s := outer(middle(inner(before + c.value + "\" · LAN")))
						if found := mockFindings(s); !strings.Contains(strings.Join(found, "\n"), ": "+c.kind) {
							t.Errorf("%s lolos di %q: %q", c.kind, s, found)
						}
					}
				}
			}
		}
	}
}

func TestMockCheckAcceptsSampleData(t *testing.T) {
	body := []string{
		"PC-RUANG-TAMU", "LAPTOP-KERJA", "Laptop Kantor", "via LAN 192.0.2.123 · http://127.0.0.1:18780/", "Password: contoh12",
		"111&nbsp;222&nbsp;333 · Tailscale", "ID 123 456 789 100 Mbps", "ID atau IP, mis. 123 456 789", "ID123456789",
		// angka dan kata lain yang wajar di file rancangan
		"color:rgb(241 245 249 / .8);background:#2b4a6fcc", `<path d="M100 200 300 400"/><polyline points="100 200 300 400"/>`,
		`"html": "<path d=\"M100 200 300 400\"/>"`, `"updatedAt":1796554176817,"engine":"0.1.18","hash":"2b4a6fcc"`,
		`"html": "\u003cpath d=\u0022M100 200 300 400\u0022/\u003e"`, "foto_LAPTOP-KERJA_123_456_789.png",
		"23ab45cd-6789-4abc-8def-a123456780bc", "seed:23ab45cda123456780bc", ".desktop-sidebar{} .Desktop-Default{}", "2026-12-06T01:10:34.267Z",
		"%22desktop-sidebar%22", "http%3A%2F%2F192.0.2.123%3A8780%2F%23123456789", "<path d=\"M100 200\n300 400 500 600\"/>",
		// ID contoh yang terbagi beberapa baris, dan angka lepas di sel sebelum ID contoh
		"<span>123</span>\n<span>456</span>\n<span>789</span>",
		"<tr><td>123 456 789</td><td>120</td></tr>\n<tr><td>111 222 333</td><td>144</td></tr>",
	}
	for id := range mockIDs {
		body = append(body, id, id[:3]+" "+id[3:6]+" "+id[6:])
	}
	if bad := mockTempProblems(t, "mocks/contoh.html", strings.Join(body, "\n")); len(bad) > 0 {
		t.Errorf("nilai contoh ditolak: %q", bad)
	}
}
