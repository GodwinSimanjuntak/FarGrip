package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Pesan pengontrol versi lama saat "Matikan layar" dipilih, persis seperti dikirim web/app.js-nya.
const oldPrivacyOff = `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"off":true}}`

func privacySpec(t *testing.T, msg string) overlaySpec {
	t.Helper()
	var m struct {
		Spec overlaySpec `json:"spec"`
	}
	if err := json.Unmarshal([]byte(msg), &m); err != nil {
		t.Fatal(err)
	}
	return m.Spec
}

// "Matikan layar" dari pengontrol versi lama menjadi overlay hitam biasa, apa pun isi lain permintaannya. Preset lain
// tidak berubah.
func TestPrivacyOffBecomesBlackOverlay(t *testing.T) {
	black := overlaySpec{BG: "#000000", FG: "#FFFFFF"} // sama dengan preset "Hitam" di web/app.js
	for _, msg := range []string{
		oldPrivacyOff,
		`{"t":"privacy","on":true,"spec":{"off":true}}`,
		`{"t":"privacy","on":true,"spec":{"off":true,"bg":"merah","fg":"","title":"halo","sub":"x","mono":true}}`,
	} {
		req := privacySpec(t, msg)
		if !req.Off {
			t.Fatalf("permintaan lama tidak dikenali: %s", msg)
		}
		if got := req.norm(); got != black || !got.valid() {
			t.Errorf("%s menjadi %+v, harusnya overlay hitam %+v", msg, got, black)
		}
	}
	blue := privacySpec(t, `{"spec":{"bg":"#0A2540","fg":"#8EE0FF","title":"Layar privasi aktif.","sub":"PC ini sedang dipakai secara pribadi.","mono":false}}`)
	if got := blue.norm(); got != blue || !got.valid() {
		t.Errorf("preset biasa berubah: %+v", got)
	}
}

// "Gelapkan layar" dan "Matikan layar" hanya warna, tanpa satu tulisan pun. Yang bertulisan tetap memuat petunjuk pintasan daruratnya.
func TestOverlayPlain(t *testing.T) {
	for _, s := range []overlaySpec{
		privacySpec(t, `{"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"lang":"id"}}`),
		privacySpec(t, `{"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"dark":true,"lang":"en"}}`),
		privacySpec(t, oldPrivacyOff).norm(),
		{BG: "#FFFFFF", FG: "#222222", Title: " ", Sub: "\n"},
	} {
		if !s.valid() || !s.plain() {
			t.Errorf("bertulisan: %+v", s)
		}
	}
	for _, s := range []overlaySpec{{Title: "Lagi AFK, ngopi dulu."}, {Sub: "SYSTEM LOG", Mono: true}, {Scene: "logo"}} { // logo: tanpa tulisan, tapi bergambar
		if s.plain() {
			t.Errorf("dianggap polos: %+v", s)
		}
	}
	// pemandangan yang tidak dikenal di sini (pengontrolnya lebih baru): warna dan tulisannya saja, bukan ditolak
	if s := privacySpec(t, `{"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","scene":"belum ada"}}`); !s.valid() || s.live() || !s.plain() {
		t.Errorf("pemandangan yang tidak dikenal: %+v", s)
	}
	src := goSource(t, "overlay_windows.go")
	draw := src[strings.Index(src, "func ovDraw("):]
	draw = draw[:strings.Index(draw, "\n}\n")]
	if i, j := strings.Index(draw, "\tif sp.plain() {\n\t\treturn\n\t}\n"), strings.Index(draw, "ovDrawText("); i < 0 || j < i || strings.Count(src, "ovDrawText(") != 2 {
		t.Error("overlay_windows.go: tulisannya digambar juga di layar polos")
	}
}

// Warna diperiksa untuk semua permintaan: colorref tidak pernah menerima teks kosong / bukan warna.
func TestOverlaySpecValid(t *testing.T) {
	ok := overlaySpec{BG: "#0A2540", FG: "#8ee0ff", Title: strings.Repeat("é", 120), Sub: strings.Repeat("é", 400)}
	if !ok.valid() {
		t.Fatal("spesifikasi yang benar ditolak")
	}
	for name, change := range map[string]func(*overlaySpec){
		"latar kosong":                func(s *overlaySpec) { s.BG = "" },
		"latar bukan warna":           func(s *overlaySpec) { s.BG = "#12345g" },
		"teks bukan warna":            func(s *overlaySpec) { s.FG = "putih" },
		"judul terlalu panjang":       func(s *overlaySpec) { s.Title += "x" },
		"isi terlalu panjang":         func(s *overlaySpec) { s.Sub += "x" },
		"kosong walau off nyala":      func(s *overlaySpec) { *s = overlaySpec{Off: true} },
		"pemandangan terlalu panjang": func(s *overlaySpec) { s.Scene = strings.Repeat("x", 41) },
	} {
		s := ok
		change(&s)
		if s.valid() {
			t.Errorf("%s: diterima", name)
		}
	}
}

// Jawaban ke pengontrol: ok dan on tetap benar supaya lencana, menu, dan tombol mati di pengontrol versi lama cocok
// dengan layar PC ini; err hanya ada bila yang diminta "Matikan layar". clicks memberi tahu bahwa overlay-nya tembus klik.
func TestPrivacyOnReply(t *testing.T) {
	r := privacyOn(privacySpec(t, oldPrivacyOff), true)
	if e, _ := r["err"].(string); r["t"] != "privacy" || r["ok"] != true || r["on"] != true || !strings.Contains(e, "tidak tersedia") {
		t.Errorf("jawaban untuk \"Matikan layar\": %v", r)
	}
	if r["dark"] != nil {
		t.Errorf("\"Matikan layar\" versi lama dijawab seperti yang baru: %v", r)
	}
	if r := privacyOn(privacySpec(t, `{"spec":{"bg":"#000000","fg":"#FFFFFF","dark":true}}`), true); r["dark"] != true || r["err"] != nil {
		t.Errorf("jawaban untuk \"Matikan layar\": %v", r)
	}
	if b, _ := json.Marshal(privacyMon(monReport{N: 2, Off: 1})); string(b) != `{"n":2,"off":1,"t":"privmon"}` {
		t.Errorf("hasilnya dikirim sebagai %s", b)
	}
	for _, blocked := range []bool{true, false} {
		r := privacyOn(overlaySpec{BG: "#000000", FG: "#FFFFFF"}, blocked)
		if r["dark"] != nil {
			t.Errorf("overlay biasa menyebut monitornya: %v", r)
		}
		if _, bad := r["err"]; bad || r["ok"] != true || r["on"] != true || r["clicks"] != true || r["guard"] != blocked {
			t.Errorf("jawaban untuk overlay biasa: %v", r)
		}
	}
}

// Penjaga: monitor hanya disuruh mati oleh perintah Sleep di PC yang tidur dengan cara itu (screenSleep, dari sleepPC), sesudah
// sesinya diakhiri; tempat lain hanya boleh menyalakannya (wakeDisplay). Dibaca dari sumbernya, karena berkas *_windows.go tidak
// ikut dikompilasi di Linux.
func TestNoMonitorPowerOff(t *testing.T) {
	const scValue = 0xF170 // SC_MONITORPOWER
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("sumber Go tidak terbaca: %v", err)
	}
	fset := token.NewFileSet()
	var decl []string
	sends, callers := map[string]string{}, map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range src.Decls {
			name := ""
			switch x := d.(type) {
			case *ast.FuncDecl:
				name = x.Name.Name
			case *ast.GenDecl:
				if v, ok := x.Specs[0].(*ast.ValueSpec); ok {
					name = v.Names[0].Name
				}
			}
			ready := false
			ast.Inspect(d, func(n ast.Node) bool {
				if x, ok := n.(*ast.BasicLit); ok && x.Kind == token.INT {
					if v, err := strconv.ParseInt(x.Value, 0, 64); err == nil && v == scValue {
						decl = append(decl, name)
					}
				}
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch types.ExprString(c.Fun) {
				case "screenSleep":
					callers[name] = f
				case "beforeScreenSleep":
					ready = true
				case "monitorPower":
					if sends[name] = types.ExprString(c.Args[0]); name == "screenSleep" && !ready {
						t.Error("screenSleep mematikan layar sebelum sesinya diakhiri")
					}
				}
				return true
			})
		}
	}
	if want := map[string]string{"wakeDisplay": "^uintptr(0)", "screenSleep": "2"}; !slices.Equal(decl, []string{"monitorPower"}) || !maps.Equal(sends, want) {
		t.Errorf("perintah daya monitor: %v (SC_MONITORPOWER di %v), seharusnya %v", sends, decl, want)
	}
	if len(callers) != 1 || callers["sleepPC"] == "" {
		t.Errorf("screenSleep hanya untuk perintah Sleep, dipanggil dari %v", callers)
	}
}

// Penjaga: startHost memuat setelan blokir input, lalu memasang penguncian sebelum tidur dan kabar pintasan darurat sebelum host mendengarkan kabar daya
// dan menerima sesi, pintasan darurat yang diketik pengontrol ditangani host ini, sesi layar dan Terminal baru dicatat (privstop.go), Session.Close melepas (atau menahan) privasi milik sesinya, dan
// kode pemilik beserta tanda sambung ulang dari pengontrol sampai ke daftar pemilik.
func TestPrivacyWiring(t *testing.T) {
	b, err := os.ReadFile("host_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n") // salinan kerja di Windows bisa berakhiran baris CRLF
	at := -1
	for _, want := range []string{
		"\tprivNoGuard.Store(cfg.PrivInput)\n\th.priv.stops.restore(savedPrivStop())",
		"\tonOverlayKilled = h.privacyKilled\n\tbeforeOverlayOpen = h.lockFirst\n",
		"\tbeforeSuspend = func() {\n\t\th.priv.lockBeforeSleep(lockWorkstation, onSecureDesktop)\n",
		"\th.watchPower()",
		"\tgo h.runLocalHub(",
		"h.newSession(ws, media, audio, m.SID, who, m.Caller, ke,",
		"\t\ts.input.onShortcut = h.privacyTyped",
		// sesi dicatat untuk privasi sebelum masuk tabel; pintu masuk tabelnya addSession (account_windows.go)
		"\th.priv.opened(sid)\n\tif !h.addSession(s) {\n",
		"\t\t\th.ends().closed(s.sid, mayReturn(reason), may, lockAfter, func() int {",
		"\t\t\tgo h.priv.ended(s.sid, reason)\n\t\t},\n", // sesudah kuncinya diputuskan
		"\t\ts.setPrivacy(m.On, m.Spec, privKey(m.Owner, s.sid), m.Again)",
	} {
		i := strings.Index(src, want)
		if i <= at || strings.Count(src, want) != 1 {
			t.Errorf("host_windows.go: %q tidak ada tepat sekali, atau urutannya salah", strings.TrimSpace(want))
		}
		at = i
	}
	term, err := os.ReadFile("term_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\n\th\.priv\.opened\(sid\)[^\n]*\n\tif !h\.addSession\(s\) \{`).Match(term) {
		t.Error("term_windows.go: sesi Terminal tidak dicatat h.priv.opened sebelum addSession")
	}
}

// Isi overlay mulai di 52% tinggi monitor, atau di bawah judul yang lebih panjang, tanpa melewati tempat baris petunjuk.
func TestPrivacyBodyTop(t *testing.T) {
	for _, c := range []struct{ top, bottom, titleB, limit, want int32 }{
		{0, 1000, 0, 900, 520},         // tanpa judul
		{0, 1000, 440, 900, 520},       // judul satu baris
		{0, 1000, 700, 900, 720},       // judul terlipat
		{0, 1000, 5000, 900, 900},      // judul memenuhi monitor
		{-1000, 0, -300, -100, -280},   // monitor di atas monitor utama
		{1080, 2080, 1500, 1980, 1600}, // monitor di bawahnya
	} {
		if got := privBodyTop(c.top, c.bottom, c.titleB, c.limit, false); got != c.want {
			t.Errorf("privBodyTop(%d, %d, %d, %d) = %d, harusnya %d", c.top, c.bottom, c.titleB, c.limit, got, c.want)
		}
	}
	// gaya Terminal tanpa judul mulai lebih tinggi, supaya isi yang panjang muat
	if got := privBodyTop(-1200, 0, -1200, -120, true); got != -1100 {
		t.Errorf("gaya Terminal tanpa judul mulai di %d", got)
	}
}
