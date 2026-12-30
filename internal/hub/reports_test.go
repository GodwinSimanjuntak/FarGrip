package hub

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/proto"
)

// reportHub = hub dengan akun + laporan aktif, akun admin@contoh.id (admin) dan user@contoh.id (bukan admin).
func reportHub(t *testing.T, admins ...string) (*Hub, *httptest.Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	h := NewHub(nil)
	if err := h.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	if err := h.EnableReports(filepath.Join(dir, "laporan"), admins); err != nil {
		t.Fatal(err)
	}
	h.Reports.fbLim = limitAddrs(1000, 1000, time.Minute)
	adminTok, e := h.Accts.Register("admin@contoh.id", strings.Repeat("a", 64))
	if e != nil {
		t.Fatal(e.Msg)
	}
	userTok, e := h.Accts.Register("user@contoh.id", strings.Repeat("b", 64))
	if e != nil {
		t.Fatal(e.Msg)
	}
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return h, srv, adminTok, userTok
}

func call(t *testing.T, srv *httptest.Server, method, path, tok string, body any) (int, []byte, http.Header) {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, srv.URL+path, rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out, resp.Header
}

var fakeJPEG = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte("gambar"), 50)...)

func TestFeedbackFlow(t *testing.T) {
	h, srv, adminTok, userTok := reportHub(t, " Admin@Contoh.ID ")
	in := map[string]any{
		"kind": "bug", "text": "  Task Manager tidak bisa diklik  \nsaat CPU 100%", "contact": "wa 0812",
		"sys":    map[string]string{"versi": "1.5.0", "windows": "Windows 11 23H2"},
		"log":    "2026/12/18 baris log",
		"images": []string{base64.StdEncoding.EncodeToString(fakeJPEG)},
	}
	code, out, _ := call(t, srv, "POST", "/api/feedback", "", in)
	if code != 200 {
		t.Fatalf("kirim laporan: %d %s", code, out)
	}
	var res struct{ Ref string }
	json.Unmarshal(out, &res)
	if !proto.RefRe.MatchString(res.Ref) {
		t.Fatalf("nomor laporan %q", res.Ref)
	}
	dir := filepath.Join(h.Reports.dir, "laporan")
	for _, f := range []string{res.Ref + ".json", res.Ref + ".log", res.Ref + "-0.jpg"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("berkas %s tidak ada", f)
		}
	}

	if code, _, _ := call(t, srv, "GET", "/api/admin/reports", "", nil); code != 401 {
		t.Fatalf("tanpa token: %d", code)
	}
	if code, out, _ := call(t, srv, "GET", "/api/admin/reports", userTok, nil); code != 403 || !strings.Contains(string(out), "bukan admin") {
		t.Fatalf("akun bukan admin: %d %s", code, out)
	}
	code, out, _ = call(t, srv, "GET", "/api/admin/reports", adminTok, nil)
	var list []fbEntry
	json.Unmarshal(out, &list)
	if code != 200 || len(list) != 1 || list[0].Ref != res.Ref || list[0].Version != "1.5.0" || list[0].Images != 1 ||
		!list[0].HasLog || list[0].Head != "Task Manager tidak bisa diklik saat CPU 100%" || list[0].Kind != "bug" {
		t.Fatalf("daftar laporan: %d %s", code, out)
	}

	code, out, _ = call(t, srv, "GET", "/api/admin/report?ref="+res.Ref, adminTok, nil)
	var det struct {
		proto.Feedback
		Log string
	}
	json.Unmarshal(out, &det)
	if code != 200 || det.Text != "Task Manager tidak bisa diklik  \nsaat CPU 100%" || det.Contact != "wa 0812" ||
		det.Log != "2026/12/18 baris log" || det.Sys["windows"] != "Windows 11 23H2" {
		t.Fatalf("detail laporan: %d %s", code, out)
	}
	code, out, hdr := call(t, srv, "GET", "/api/admin/report/img?ref="+res.Ref+"&n=0", adminTok, nil)
	if code != 200 || !bytes.Equal(out, fakeJPEG) || hdr.Get("Content-Type") != "image/jpeg" || hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("gambar: %d %q", code, hdr)
	}
	for _, q := range []string{"ref=" + res.Ref + "&n=1", "ref=../laporan/x&n=0", "ref=" + res.Ref + "&n=-1"} {
		if code, _, _ := call(t, srv, "GET", "/api/admin/report/img?"+q, adminTok, nil); code != 404 {
			t.Fatalf("gambar %s: %d", q, code)
		}
	}
	if code, _, _ := call(t, srv, "GET", "/api/admin/report/img?ref="+res.Ref+"&n=0", userTok, nil); code != 403 {
		t.Fatalf("gambar untuk bukan admin: %d", code)
	}

	if code, out, _ := call(t, srv, "POST", "/api/admin/report", adminTok, map[string]any{"ref": res.Ref, "done": true}); code != 200 {
		t.Fatalf("tandai selesai: %d %s", code, out)
	}
	// status dan ukuran tetap sama setelah hub dimulai ulang
	re, err := openReports(h.Reports.dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e := re.idx[res.Ref]; e == nil || !e.Done || re.total != h.Reports.total {
		t.Fatalf("setelah dibuka ulang: %+v total %d vs %d", e, re.total, h.Reports.total)
	}

	if code, _, _ := call(t, srv, "POST", "/api/admin/report", userTok, map[string]any{"ref": res.Ref, "delete": true}); code != 403 {
		t.Fatalf("hapus oleh bukan admin: %d", code)
	}
	if code, out, _ := call(t, srv, "POST", "/api/admin/report", adminTok, map[string]any{"ref": res.Ref, "delete": true}); code != 200 {
		t.Fatalf("hapus: %d %s", code, out)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, res.Ref+"*")); len(m) != 0 || h.Reports.total != 0 {
		t.Fatalf("berkas tersisa setelah dihapus: %v (total %d)", m, h.Reports.total)
	}
	if code, _, _ := call(t, srv, "GET", "/api/admin/report?ref="+res.Ref, adminTok, nil); code != 404 {
		t.Fatalf("laporan terhapus masih ada: %d", code)
	}
}

func TestFeedbackRejects(t *testing.T) {
	h, srv, _, _ := reportHub(t, "admin@contoh.id")
	img := base64.StdEncoding.EncodeToString(fakeJPEG)
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nxxxx"))
	big := base64.StdEncoding.EncodeToString(append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, proto.FbMaxImg)...))
	manySys := map[string]string{}
	for i := 0; i < 41; i++ {
		manySys[fmt.Sprint("k", i)] = "v"
	}
	cases := map[string]map[string]any{
		"jenis":        {"kind": "keluhan", "text": "x"},
		"teks kosong":  {"kind": "bug", "text": "  \n "},
		"teks panjang": {"kind": "saran", "text": strings.Repeat("é", proto.FbMaxText+1)},
		"kontak":       {"kind": "bug", "text": "x", "contact": strings.Repeat("a", 201)},
		"log besar":    {"kind": "bug", "text": "x", "log": strings.Repeat("l", proto.FbMaxLog+1)},
		"info sistem":  {"kind": "bug", "text": "x", "sys": manySys},
		"4 gambar":     {"kind": "bug", "text": "x", "images": []string{img, img, img, img}},
		"bukan JPEG":   {"kind": "bug", "text": "x", "images": []string{png}},
		"gambar besar": {"kind": "bug", "text": "x", "images": []string{big}},
		"base64 rusak": {"kind": "bug", "text": "x", "images": []string{"@@@"}},
	}
	for name, in := range cases {
		if code, out, _ := call(t, srv, "POST", "/api/feedback", "", in); code != 400 {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	huge := []byte(`{"kind":"bug","text":"` + strings.Repeat("x", proto.FbMaxBody) + `"}`)
	if code, _, _ := call(t, srv, "POST", "/api/feedback", "", huge); code != 413 {
		t.Errorf("badan terlalu besar: %d", code)
	}
	if code, _, _ := call(t, srv, "GET", "/api/feedback", "", nil); code != 405 {
		t.Errorf("GET: %d", code)
	}
	if m, _ := filepath.Glob(filepath.Join(h.Reports.dir, "laporan", "*")); len(m) != 0 || len(h.Reports.idx) != 0 {
		t.Fatalf("laporan yang ditolak tersimpan: %v", m)
	}
}

func TestFeedbackRateLimit(t *testing.T) {
	h, srv, _, _ := reportHub(t)
	h.Reports.fbLim = limitAddrs(6, 24, 10*time.Minute)
	for i := 0; i < 6; i++ {
		if code, out, _ := call(t, srv, "POST", "/api/feedback", "", map[string]any{"kind": "saran", "text": "saran"}); code != 200 {
			t.Fatalf("laporan ke-%d: %d %s", i+1, code, out)
		}
	}
	if code, _, _ := call(t, srv, "POST", "/api/feedback", "", map[string]any{"kind": "saran", "text": "saran"}); code != 429 {
		t.Fatalf("laporan ke-7: %d", code)
	}
}

func TestFeedbackPrune(t *testing.T) {
	s, err := openReports(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	s.maxCount = 3
	var refs []string
	add := func() *proto.AcctErr {
		ref, e := s.addFeedback(&proto.FeedbackIn{Kind: "bug", Text: fmt.Sprint("laporan ", len(refs)), Log: "log"})
		if e == nil {
			refs = append(refs, ref)
		}
		return e
	}
	for range 3 {
		if e := add(); e != nil {
			t.Fatal(e.Msg)
		}
	}
	// penuh: yang belum dibaca tidak pernah tergusur, jadi yang baru ditolak (KAM-49)
	if e := add(); e == nil || e.Code != 507 || len(s.idx) != 3 {
		t.Fatalf("tempatnya penuh: %+v, tersisa %v", e, s.list())
	}
	// yang sudah selesai memberi tempat, walau bukan yang tertua
	s.setDone(refs[1], true)
	if e := add(); e != nil || len(s.idx) != 3 || s.idx[refs[1]] != nil || s.idx[refs[0]] == nil {
		t.Fatalf("yang selesai tidak dibuang: %+v, tersisa %v", e, s.list())
	}
	if m, _ := filepath.Glob(filepath.Join(s.dir, "laporan", refs[1]+"*")); len(m) != 0 {
		t.Fatalf("berkas laporan yang dibuang tertinggal: %v", m)
	}
	// begitu juga yang sudah lama sekali, mulai dari yang tertua
	clock = clock.Add(fbKeep + time.Hour)
	if e := add(); e != nil || len(s.idx) != 3 || s.idx[refs[0]] != nil || s.idx[refs[2]] == nil {
		t.Fatalf("yang lama tidak dibuang: %+v, tersisa %v", e, s.list())
	}
	// batas ukuran
	s.maxCount, s.maxTotal = 100, 5000
	if e := add(); e != nil || s.total > s.maxTotal {
		t.Fatalf("batas ukuran: %+v, %d byte", e, s.total)
	}
	s.maxTotal = 1
	if e := add(); e == nil || e.Code != 507 {
		t.Fatalf("laporan yang lebih besar daripada tempatnya diterima: %+v", e)
	}
	// setahun kemudian semuanya hilang, juga data diagnostik yang lama, tanpa kiriman baru
	old, recent := filepath.Join(s.dir, "diag", clock.Format("2006-01-02")+".jsonl"), filepath.Join(s.dir, "diag", clock.AddDate(1, 0, 0).Format("2006-01-02")+".jsonl")
	os.WriteFile(old, []byte("{}\n"), 0o600)
	os.WriteFile(recent, []byte("{}\n"), 0o600)
	s.expire()
	if len(s.idx) == 0 || !onDisk(old) {
		t.Fatal("yang belum lama ikut dibuang")
	}
	clock = clock.Add(fbOld)
	s.expire()
	if m, _ := filepath.Glob(filepath.Join(s.dir, "laporan", "*")); len(s.idx) != 0 || len(m) != 0 || onDisk(old) || !onDisk(recent) || s.total != 0 {
		t.Fatalf("sesudah setahun: %v, %v, %d byte", s.idx, m, s.total)
	}
}

func onDisk(p string) bool { _, err := os.Stat(p); return err == nil }

func TestAdminNotConfigured(t *testing.T) {
	_, srv, adminTok, _ := reportHub(t)
	code, out, _ := call(t, srv, "GET", "/api/admin/me", adminTok, nil)
	if code != 403 || !strings.Contains(string(out), "-admin admin@contoh.id") {
		t.Fatalf("admin belum diatur: %d %s", code, out)
	}
}

func TestAdminPageHeaders(t *testing.T) {
	_, srv, _, _ := reportHub(t, "admin@contoh.id")
	code, out, hdr := call(t, srv, "GET", "/admin", "", nil)
	if code != 200 || !strings.Contains(string(out), "admin.js") || hdr.Get("Content-Security-Policy") != adminCSP {
		t.Fatalf("/admin: %d %q", code, hdr)
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(srv.URL + "/admin.html")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/admin" {
		t.Fatalf("/admin.html tanpa CSP: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

const goCrash = `panic: runtime error: index out of range [5] with length 3

goroutine 42 [running]:
main.(*Host).handleInput(0xc000123456, {0xc0001a2000, 0x3, 0x3})
	D:/a/FarGrip/FarGrip/host_windows.go:123 +0x45
main.(*Host).serve(...)
	D:/a/FarGrip/FarGrip/host_windows.go:200 +0x12
created by main.startHost in goroutine 1
	D:/a/FarGrip/FarGrip/host_windows.go:90 +0x99
`

func TestCrashSig(t *testing.T) {
	cases := map[string]string{
		goCrash: "panic: runtime error: index out of range [#] with length # @ main.(*Host).handleInput",
		strings.ReplaceAll(strings.ReplaceAll(goCrash, "[5] with length 3", "[9] with length 2"), "0xc000123456", "0xc000999999"):                                                                                                                                     "panic: runtime error: index out of range [#] with length # @ main.(*Host).handleInput",
		"fatal error: concurrent map writes\n\ngoroutine 7 [running]:\nruntime.throw({0x1, 0x2})\n\tC:/go/src/runtime/panic.go:1 +0x1\nruntime.mapassign_faststr(0x1)\n\tC:/go/src/runtime/map.go:2 +0x2\nmain.(*Hub).serveHost(0xc0, {0x1})\n\tD:/a/hub.go:5 +0x5\n": "fatal error: concurrent map writes @ main.(*Hub).serveHost",
		"panic: nil map\n\ngoroutine 1 [running]:\npanic({0x1, 0x2})\n\tC:/go/src/runtime/panic.go:1\nmain.guard(...)\n\tD:/a/guard.go:9\nmain.main.func1()\n\tD:/a/main.go:3\n":                                                                                      "panic: nil map @ main.main.func1",
		"sesuatu yang aneh\nbaris dua": "sesuatu yang aneh baris dua",
	}
	for in, want := range cases {
		if got := crashSig(in); got != want {
			t.Errorf("crashSig:\n got %q\nwant %q", got, want)
		}
	}
}

func TestDiagStoreAndSummary(t *testing.T) {
	h, srv, adminTok, userTok := reportHub(t, "admin@contoh.id")
	instA, instB := strings.Repeat("a", 32), strings.Repeat("b", 32)
	evA := []map[string]any{
		{"t": "start"},
		{"t": "crash", "role": "app", "stack": goCrash},
		{"t": "crash", "role": "app", "stack": strings.ReplaceAll(goCrash, "[5] with length 3", "[7] with length 1")},
		{"t": "jserr", "where": "sesi", "msg": "TypeError: x is undefined", "src": "http://127.0.0.1:8780/app.js?v=2", "line": 120, "col": 5},
		{"t": "jserr", "where": "sesi", "msg": "TypeError: x is undefined", "src": "http://127.0.0.1:8780/app.js", "line": 120, "col": 9},
		{"t": "fail", "reason": "ice-failed", "via": "relay"},
		{"t": "fail", "reason": "ice-failed"},
		{"t": "fail", "reason": "ice-failed"},
		{"t": "fail", "reason": "need-password"},
		{"t": "session", "via": "LAN", "dur": 600, "rtt": 2, "fps": 60, "kbps": 30000},
		{"t": "session", "via": "LAN", "dur": 100, "rtt": 4, "fps": 50, "kbps": 20000},
		{"t": "session", "via": "relay", "dur": 60, "rtt": 80, "fps": 30, "kbps": 4000},
		{"t": "rahasia", "isi": "dibuang"},                                  // jenis tidak dikenal
		{"t": "start", "install": instB, "ver": "9.9.9", "at": 1, "x": "y"}, // kunci milik hub diabaikan
		{"t": "start", "obj": map[string]any{"a": 1}, "Bad-Key": "x"},       // nilai / kunci aneh dibuang
	}
	code, out, _ := call(t, srv, "POST", "/api/diag", "", map[string]any{"install": instA, "version": "1.5.0", "os": "Windows 11", "events": evA})
	if code != 200 || !strings.Contains(string(out), `"saved":14`) {
		t.Fatalf("kirim diagnostik: %d %s", code, out)
	}
	code, out, _ = call(t, srv, "POST", "/api/diag", "", map[string]any{"install": instB, "version": "1.4.0", "os": "Windows 10",
		"events": []map[string]any{{"t": "crash", "role": "agent", "stack": goCrash}, {"t": "session", "via": "P2P", "dur": 10, "rtt": 30, "fps": 40, "kbps": 8000}}})
	if code != 200 {
		t.Fatalf("kirim diagnostik B: %d %s", code, out)
	}
	raw, _ := os.ReadFile(filepath.Join(h.Reports.dir, "diag", time.Now().UTC().Format("2006-01-02")+".jsonl"))
	if strings.Contains(string(raw), "9.9.9") || strings.Contains(string(raw), "rahasia") || strings.Contains(string(raw), "obj") || strings.Contains(string(raw), "Bad-Key") {
		t.Fatalf("data yang seharusnya dibuang tersimpan:\n%s", raw)
	}
	for name, body := range map[string]map[string]any{
		"instalasi":      {"install": "ABC", "version": "1", "events": []map[string]any{{"t": "start"}}},
		"terlalu banyak": {"install": instA, "version": "1", "events": make([]map[string]any, proto.DgMaxEvent+1)},
	} {
		if code, _, _ := call(t, srv, "POST", "/api/diag", "", body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}

	if code, _, _ := call(t, srv, "GET", "/api/admin/diag?days=7", userTok, nil); code != 403 {
		t.Fatalf("ringkasan untuk bukan admin: %d", code)
	}
	code, out, _ = call(t, srv, "GET", "/api/admin/diag?days=7", adminTok, nil)
	var sum diagSummary
	if code != 200 || json.Unmarshal(out, &sum) != nil {
		t.Fatalf("ringkasan: %d %s", code, out)
	}
	if sum.Installs != 2 || len(sum.Daily) != 7 || sum.Daily[6].Crashes != 3 || sum.Daily[6].Installs != 2 || sum.Daily[6].Fails != 4 || sum.Daily[6].Sessions != 4 {
		t.Fatalf("instalasi / harian: %+v", sum)
	}
	if len(sum.Versions) != 2 || sum.Versions[0].N != 1 {
		t.Fatalf("versi: %+v", sum.Versions)
	}
	if len(sum.Crashes) != 1 || sum.Crashes[0].N != 3 || sum.Crashes[0].Installs != 2 || strings.Join(sum.Crashes[0].Versions, ",") != "1.4.0,1.5.0" ||
		sum.Crashes[0].Sig != "panic: runtime error: index out of range [#] with length # @ main.(*Host).handleInput" || !strings.Contains(sum.Crashes[0].Example, "goroutine 42") {
		t.Fatalf("crash: %+v", sum.Crashes)
	}
	if len(sum.JSErrors) != 1 || sum.JSErrors[0].N != 2 || sum.JSErrors[0].Sig != "TypeError: x is undefined @ app.js:120" || sum.JSErrors[0].Where != "sesi" {
		t.Fatalf("galat JS: %+v", sum.JSErrors)
	}
	if len(sum.Fails) != 2 || sum.Fails[0] != (kvCount{"ice-failed", 3}) || sum.Fails[1] != (kvCount{"need-password", 1}) {
		t.Fatalf("sambungan gagal: %+v", sum.Fails)
	}
	var lan *diagPath
	for i := range sum.Sessions {
		if sum.Sessions[i].Via == "LAN" {
			lan = &sum.Sessions[i]
		}
	}
	if len(sum.Sessions) != 3 || lan == nil || lan.N != 2 || lan.RttMed != 3 || lan.FpsMed != 55 || lan.KbpsMed != 25000 || lan.DurMed != 350 {
		t.Fatalf("sesi: %+v", sum.Sessions)
	}

	// data diagnostik lebih tua dari 90 hari dibuang, yang lebih baru tetap
	dg := filepath.Join(h.Reports.dir, "diag")
	old := filepath.Join(dg, time.Now().UTC().AddDate(0, 0, -(dgKeepDays+5)).Format("2006-01-02")+".jsonl")
	recent := filepath.Join(dg, time.Now().UTC().AddDate(0, 0, -10).Format("2006-01-02")+".jsonl")
	os.WriteFile(old, []byte("{}\n"), 0o600)
	os.WriteFile(recent, []byte("{}\n"), 0o600)
	h.Reports.pruned = ""
	call(t, srv, "POST", "/api/diag", "", map[string]any{"install": instA, "version": "1.5.0", "events": []map[string]any{{"t": "start"}}})
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("data diagnostik lama tidak dibuang")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatal("data diagnostik 10 hari lalu ikut dibuang")
	}
}
