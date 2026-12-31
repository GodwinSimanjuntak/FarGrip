package host

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/input"
)

// clipViewer = pengontrol tiruan yang mencatat kabar clipboard dari PC ini.
type clipViewer struct {
	*Session
	mu  sync.Mutex
	got []string
}

func newClipViewer(h *Host, sid string, newClip bool) *clipViewer {
	v := &clipViewer{Session: &Session{H: h, Sid: sid, Input: input.NewInput(nil, nil)}}
	v.newClip.Store(newClip)
	v.sendFn = func(m any) {
		b, _ := json.Marshal(m)
		var x struct {
			T    string `json:"t"`
			Text string `json:"text"`
			Gone bool   `json:"gone"`
			N    int    `json:"n"`
			I    int    `json:"i"`
		}
		json.Unmarshal(b, &x)
		line := x.T
		switch {
		case x.Gone:
			line += " hilang"
		case x.T == "clip" && len(x.Text) > 40:
			line += fmt.Sprintf(" %d huruf", len(x.Text))
		case x.T == "clip":
			line += " " + x.Text
		case x.N > 0 && x.I > 0:
			return // potongan berikutnya
		}
		v.mu.Lock()
		v.got = append(v.got, line)
		v.mu.Unlock()
	}
	h.Mu.Lock()
	h.Sessions[sid] = v.Session
	h.Mu.Unlock()
	return v
}

// watchClipTest menjalankan watchClip selama satu tes. Tanpa sesi ia tidak lagi menyentuh clipboard.
func watchClipTest(t *testing.T, h *Host) {
	go h.watchClip()
	t.Cleanup(func() {
		h.Mu.Lock()
		clear(h.Sessions)
		h.Mu.Unlock()
		time.Sleep(100 * time.Millisecond)
	})
}

func (v *clipViewer) take() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	s := strings.Join(v.got, ", ")
	v.got = nil
	return s
}

// wants menunggu sampai tepat kabar itu yang datang.
func (v *clipViewer) wants(t *testing.T, name, want string) {
	t.Helper()
	time.Sleep(400 * time.Millisecond) // yang tidak diharapkan juga sempat datang
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		v.mu.Lock()
		n := len(v.got)
		v.mu.Unlock()
		if want == "" || n > strings.Count(want, ", ") {
			break
		}
	}
	if got := v.take(); got != want {
		t.Errorf("%s: %s menerima %q, harusnya %q", name, v.Sid, got, want)
	}
}

// putFormats mengisi clipboard seperti program lain di PC ini, dengan beberapa format sekaligus.
func putFormats(t *testing.T, f map[string][]byte) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := input.CbOpen(); err != nil {
		t.Fatal(err)
	}
	defer input.CbClose()
	input.ProcCbEmpty.Call()
	for name, b := range f {
		if err := input.CbSet(input.CbRegister(name), b); err != nil {
			t.Fatal(err)
		}
	}
}

// Clipboard Windows sungguhan: yang disalin di PC ini dikabarkan lalu dikirim, juga file (hanya kabarnya); yang ada sebelum sesinya
// dan yang ditulis pengontrol sendiri tidak. Tes ini menimpa isi clipboard PC yang menjalankannya.
func TestClipWatchWindows(t *testing.T) {
	copyText := func(s string) {
		t.Helper()
		if err := input.WriteClipboardText(s); err != nil {
			t.Fatal(err)
		}
	}
	copyText("disalin sebelum sesi")
	h := &Host{Sessions: map[string]*Session{}}
	watchClipTest(t, h)
	time.Sleep(200 * time.Millisecond)
	a, old := newClipViewer(h, "baru", true), newClipViewer(h, "lama", false)
	a.wants(t, "sesi dimulai", "")

	copyText("pertama")
	a.wants(t, "teks", "clipnew, clip pertama")
	old.wants(t, "teks", "clip pertama")

	copyText(strings.Repeat("x", 300<<10))
	a.wants(t, "teks panjang", "clipnew, cliptext")
	old.wants(t, "teks panjang ke pengontrol lama", "")

	if err := h.setClipFiles(nil, []string{`C:\Windows\win.ini`}); err != nil { // dianggap ditulis FarGrip
		t.Fatal(err)
	}
	a.wants(t, "diisi pengontrol lain", "clipnew hilang")
	h.clip.mu.Lock()
	h.clip.watch.Skip(1) // sekarang seolah-olah disalin orang di File Explorer
	h.clip.mu.Unlock()
	a.wants(t, "file", "clipnew")
	old.wants(t, "file ke pengontrol lama", "")

	_, p := testPNG(6, 4, 90)
	if err := input.WriteClipboardImage(p); err != nil {
		t.Fatal(err)
	}
	a.wants(t, "gambar", "clipnew, clipimg")
	old.wants(t, "gambar ke pengontrol lama", "clipimg")

	putFormats(t, nil)
	a.wants(t, "dikosongkan", "clipnew, clipnew hilang")
	old.wants(t, "dikosongkan, pengontrol lama", "")

	// dari pengontrol: tidak dikirim balik ke sana, dan pengontrol lain tahu isinya sudah lain
	b := newClipViewer(h, "kedua", true)
	a.onClipText("dari pengontrol")
	a.wants(t, "isi dari dia sendiri", "")
	b.wants(t, "isi dari pengontrol lain", "clipnew hilang")
	if got, err := input.ReadClipboardText(); err != nil || got != "dari pengontrol" {
		t.Errorf("clipboard PC ini: %q, %v", got, err)
	}

	// tidak ada pengontrol selama ada yang disalin, lalu datang lagi: itu bukan untuknya
	h.Mu.Lock()
	clear(h.Sessions)
	h.Mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	copyText("rahasia di antara dua sesi")
	time.Sleep(200 * time.Millisecond)
	c := newClipViewer(h, "berikutnya", true)
	c.wants(t, "sesi berikutnya", "")
	copyText("sesudahnya")
	c.wants(t, "sesi berikutnya, teks", "clipnew, clip sesudahnya")
}

// Teks yang sudah ada di clipboard tidak ditulis ulang: pengontrol versi lama mengirimnya di tiap Ctrl+V, dan format lainnya (di sini
// HTML) akan hilang, jadi tabel dari Excel tertempel sebagai teks.
func TestClipSameTextWindows(t *testing.T) {
	h := &Host{Sessions: map[string]*Session{}}
	v := newClipViewer(h, "lama", false)
	watchClipTest(t, h)
	time.Sleep(100 * time.Millisecond)
	utf16 := func(s string) (b []byte) {
		for _, r := range s + "\x00" {
			b = append(b, byte(r), byte(r>>8))
		}
		return b
	}
	runtime.LockOSThread()
	if err := input.CbOpen(); err != nil {
		t.Fatal(err)
	}
	input.ProcCbEmpty.Call()
	html := input.CbRegister("HTML Format")
	input.CbSet(13, utf16("a\tb\r\n"))
	input.CbSet(html, []byte("<table>"))
	input.CbClose()
	runtime.UnlockOSThread()
	v.wants(t, "tabel", "clip a\tb\r\n")
	has := func() bool { return strings.HasPrefix(string(clipFormat(t, html)), "<table>") }
	v.H.setClipText(v.Input, "a\tb\r\n")
	v.H.setClipText(v.Input, "a\tb\n") // lewat browser akhir barisnya bisa lain
	if !has() {
		t.Error("teks yang sama menghapus format lainnya")
	}
	v.H.setClipText(v.Input, "lain")
	if got, _ := input.ReadClipboardText(); has() || got != "lain" {
		t.Errorf("teks yang lain tidak masuk: %q", got)
	}
}

// Isi yang tidak biasa: kosong, nol di tengah, sangat panjang, dan huruf di luar 16 bit. Clipboard-nya tidak boleh tertinggal terbuka.
func TestClipTextWindows(t *testing.T) {
	for _, x := range []struct{ in, out string }{{"é 😀\r\nb", "é 😀\r\nb"}, {"a\x00b", "ab"}, {strings.Repeat("panjang ", 200000), strings.Repeat("panjang ", 200000)}} {
		if err := input.WriteClipboardText(x.in); err != nil {
			t.Fatal(err)
		}
		if got, err := input.ReadClipboardText(); err != nil || got != x.out {
			t.Errorf("%.20q: terbaca %d byte (%v), harusnya %d", x.in, len(got), err, len(x.out))
		}
	}
	if err := input.WriteClipboardText(strings.Repeat("x", input.ClipTextMax+1)); err != input.ErrClipboardBig {
		t.Errorf("di atas batas: %v", err)
	}
	putFormats(t, map[string][]byte{"FarGrip uji": {1}})
	if _, err := input.ReadClipboardText(); err != input.ErrClipboardNoText || input.ClipKind() != "other" {
		t.Errorf("bukan teks: %v, %q", err, input.ClipKind())
	}
}

// /api/local/clip: halaman aplikasi melihat nomornya dulu, dan tidak menimpa isi yang lebih baru.
func TestServeClipWindows(t *testing.T) {
	ask := func(method, query, kind, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/local/clip?"+query, strings.NewReader(body))
		r.Header.Set("Content-Type", kind)
		w := httptest.NewRecorder()
		serveClip(w, r)
		m := map[string]any{}
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatalf("%s %s: %v, %q", method, query, err, w.Body)
		}
		return w.Code, m
	}
	code, m := ask("POST", "", "text/plain; charset=utf-8", "satu é")
	seq := fmt.Sprintf("%.0f", m["seq"])
	if code != 200 || seq == "0" {
		t.Fatal(code, m)
	}
	if code, m = ask("GET", "have=1", "", ""); code != 200 || m["kind"] != "text" || m["text"] != "satu é" || fmt.Sprintf("%.0f", m["seq"]) != seq {
		t.Error("isinya:", code, m)
	}
	for _, q := range []string{"have=" + seq, "peek=1"} {
		if code, m = ask("GET", q, "", ""); code != 200 || len(m) != 1 {
			t.Error(q, code, m)
		}
	}
	if code, m = ask("POST", "seq=1", "text/plain", "tidak boleh"); code != http.StatusConflict {
		t.Error("menimpa isi yang lebih baru:", code, m)
	}
	_, p := testPNG(5, 5, 3)
	if code, m = ask("POST", "seq="+seq, "image/png", string(p)); code != 200 {
		t.Error("gambar:", code, m)
	}
	if code, m = ask("GET", "", "", ""); m["kind"] != "image" || m["text"] != nil {
		t.Error("jenisnya:", code, m)
	}
	if code, _ = ask("POST", "", "text/plain", strings.Repeat("x", input.ClipImgMax+1)); code != http.StatusRequestEntityTooLarge {
		t.Error("terlalu besar:", code)
	}
}
