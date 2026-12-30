package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fsLocalT struct {
	t   *testing.T
	mux *http.ServeMux
	fl  *fsLocal
}

// useLocalToken memasang token API lokal (hub.go) selama satu tes.
func useLocalToken(t *testing.T, tok string) {
	old := localToken
	localToken = tok
	t.Cleanup(func() { localToken = old })
}

func newFsLocalT(t *testing.T) *fsLocalT {
	useLocalToken(t, "rahasia-uji")
	mux := http.NewServeMux()
	fl := &fsLocal{token: "rahasia-uji", w: map[string]*fsWrite{}}
	for p, h := range map[string]http.HandlerFunc{
		"/api/local/fs/ls": fl.ls, "/api/local/fs/walk": fl.walk, "/api/local/fs/read": fl.read, "/api/local/fs/open": fl.open,
		"/api/local/fs/chunk": fl.chunk, "/api/local/fs/close": fl.close, "/api/local/fs/mkdir": fl.mkdir,
	} {
		mux.HandleFunc(p, fl.guard(h)) // tanpa goroutine pembersih routes(); sweep dipanggil langsung
	}
	return &fsLocalT{t, mux, fl}
}

// do = permintaan dari halaman aplikasi (loopback, Host loopback, X-BD, token); edit mengubahnya dulu.
func (x *fsLocalT) do(method, path string, body []byte, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8780"+path, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("X-BD", "1")
	r.Header.Set("X-BD-Token", "rahasia-uji")
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	x.mux.ServeHTTP(w, r)
	return w
}

func (x *fsLocalT) json(method, path string, body any) map[string]any {
	x.t.Helper()
	b, _ := json.Marshal(body)
	w := x.do(method, path, b, nil)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		x.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return m
}

// Hanya halaman aplikasi ini (token + loopback) yang bisa memakai API file lokal.
func TestFsLocalGuard(t *testing.T) {
	x := newFsLocalT(t)
	dir := t.TempDir()
	q := "/api/local/fs/ls?path=" + url.QueryEscape(dir)
	if w := x.do("GET", q, nil, nil); w.Code != 200 {
		t.Fatalf("permintaan sah ditolak: %d", w.Code)
	}
	for name, edit := range map[string]func(*http.Request){
		"tanpa token":    func(r *http.Request) { r.Header.Del("X-BD-Token") },
		"token salah":    func(r *http.Request) { r.Header.Set("X-BD-Token", "tebakan") },
		"bukan loopback": func(r *http.Request) { r.RemoteAddr = "192.168.1.9:5555" },
		"DNS rebinding":  func(r *http.Request) { r.Host = "jahat.contoh:8780" },
	} {
		if w := x.do("GET", q, nil, edit); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, harusnya 403", name, w.Code)
		}
	}
	if w := x.do("POST", "/api/local/fs/mkdir", []byte(`{}`), func(r *http.Request) { r.Header.Del("X-BD") }); w.Code != http.StatusForbidden {
		t.Errorf("POST tanpa X-BD: %d", w.Code)
	}
	empty := &fsLocal{w: map[string]*fsWrite{}}
	r := httptest.NewRequest("GET", "http://127.0.0.1:8780"+q, nil)
	r.RemoteAddr = "127.0.0.1:5555"
	rec := httptest.NewRecorder()
	empty.guard(empty.ls)(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Error("tanpa token terpasang, API harus tertutup")
	}
}

func TestFsLocalListWalkRead(t *testing.T) {
	x := newFsLocalT(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "Foto", "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "Foto", "sub", "a.txt"), []byte("0123456789"), 0o644)
	ls := x.json("GET", "/api/local/fs/ls?path="+url.QueryEscape(dir), nil)
	if ents := ls["entries"].([]any); len(ents) != 1 || ents[0].(map[string]any)["name"] != "Foto" || ls["parent"] != filepath.Dir(dir) {
		t.Fatalf("ls: %v", ls)
	}
	if roots := x.json("GET", "/api/local/fs/ls?path=", nil); len(roots["roots"].([]any)) == 0 {
		t.Fatal("daftar awal kosong")
	}
	wk := x.json("GET", "/api/local/fs/walk?path="+url.QueryEscape(filepath.Join(dir, "Foto")), nil)
	if files := wk["files"].([]any); len(files) != 3 || wk["size"].(float64) != 10 {
		t.Fatalf("walk: %v", wk)
	}
	f := url.QueryEscape(filepath.Join(dir, "Foto", "sub", "a.txt"))
	if w := x.do("GET", "/api/local/fs/read?path="+f+"&off=3&len=4", nil, nil); w.Code != 200 || w.Body.String() != "3456" {
		t.Fatalf("read: %d %q", w.Code, w.Body.String())
	}
	if w := x.do("GET", "/api/local/fs/read?path="+f+"&off=8&len=100", nil, nil); w.Body.String() != "89" {
		t.Fatalf("read di ujung file: %q", w.Body.String())
	}
	for _, q := range []string{"path=" + f + "&off=0&len=99999999", "path=a.txt&off=0&len=1", "path=" + f + "&off=-1&len=1",
		"path=" + url.QueryEscape(dir) + "&off=0&len=1"} {
		if w := x.do("GET", "/api/local/fs/read?"+q, nil, nil); w.Code == 200 {
			t.Errorf("read %s diterima", q)
		}
	}
}

func TestFsLocalWrite(t *testing.T) {
	x := newFsLocalT(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("lama"), 0o644)
	o := x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "a.txt", "size": 6})
	id, _ := o["id"].(string)
	if id == "" || o["path"] != filepath.Join(dir, "a (1).txt") {
		t.Fatalf("open: %v", o)
	}
	for i, part := range []string{"bar", "u!!"} {
		if w := x.do("POST", "/api/local/fs/chunk?id="+id, []byte(part), nil); w.Code != 200 || !strings.Contains(w.Body.String(), fmt.Sprintf(`"got":%d`, 3*(i+1))) {
			t.Fatalf("chunk: %s", w.Body.String())
		}
	}
	if c := x.json("POST", "/api/local/fs/close", map[string]any{"id": id, "ok": true}); c["path"] != filepath.Join(dir, "a (1).txt") {
		t.Fatalf("close: %v", c)
	}
	if c := x.json("POST", "/api/local/fs/close", map[string]any{"id": id, "ok": false}); c["err"] == nil {
		t.Fatalf("unduhan yang sudah selesai ditutup lagi: %v", c)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a (1).txt")); string(b) != "baru!!" {
		t.Fatalf("isi: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "lama" {
		t.Fatal("file lama tertimpa")
	}
	// lebih besar dari ukuran yang diumumkan: batal dan dihapus
	o = x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "Folder/b.bin", "size": 2})
	id = o["id"].(string)
	if w := x.do("POST", "/api/local/fs/chunk?id="+id, []byte("lebih"), nil); !bytes.Contains(w.Body.Bytes(), []byte("err")) {
		t.Fatal("isi berlebih diterima")
	}
	if _, err := os.Stat(o["path"].(string)); !os.IsNotExist(err) {
		t.Fatal("file berlebih tidak dihapus")
	}
	// dibatalkan / kurang: dihapus
	o = x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "c.bin", "size": 10})
	x.do("POST", "/api/local/fs/chunk?id="+o["id"].(string), []byte("abc"), nil)
	if c := x.json("POST", "/api/local/fs/close", map[string]any{"id": o["id"], "ok": true}); c["removed"] != true {
		t.Fatalf("file yang kurang tetap disimpan: %v", c)
	}
	o = x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "d.bin", "size": 3})
	x.do("POST", "/api/local/fs/chunk?id="+o["id"].(string), []byte("abc"), nil)
	if c := x.json("POST", "/api/local/fs/close", map[string]any{"id": o["id"], "ok": false}); c["removed"] != true {
		t.Fatalf("file lengkap yang dibatalkan tetap disimpan: %v", c)
	}
	if _, err := os.Stat(o["path"].(string)); !os.IsNotExist(err) {
		t.Fatal("file yang dibatalkan tidak dihapus")
	}
	// keluar dari folder tujuan / folder tidak ada / relatif
	for _, in := range []map[string]any{{"dir": dir, "rel": "../luar.txt", "size": 1}, {"dir": filepath.Join(dir, "tidak-ada"), "rel": "x", "size": 1},
		{"dir": "relatif", "rel": "x", "size": 1}, {"dir": dir, "rel": "x", "size": -1}} {
		if o := x.json("POST", "/api/local/fs/open", in); o["err"] == nil {
			t.Errorf("open %v diterima", in)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "luar.txt")); err == nil {
		t.Fatal("file dibuat di luar folder tujuan")
	}
	if m := x.json("POST", "/api/local/fs/mkdir", map[string]any{"dir": dir, "rel": "Baru/Sub"}); m["path"] != filepath.Join(dir, "Baru", "Sub") || !realFolder(filepath.Join(dir, "Baru", "Sub")) {
		t.Fatalf("mkdir: %v", m)
	}
	if m := x.json("POST", "/api/local/fs/mkdir", map[string]any{"dir": dir, "rel": "../../x"}); m["err"] == nil {
		t.Fatal("mkdir keluar folder diterima")
	}
	// unduhan yang ditinggal dibersihkan; yang isinya masih datang tidak, selama apa pun sudah berjalan
	o = x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "tinggal.bin", "size": 5})
	idle := func() { x.fl.w[o["id"].(string)].last = time.Now().Add(-time.Hour) }
	idle()
	x.do("POST", "/api/local/fs/chunk?id="+o["id"].(string), []byte("ab"), nil)
	x.fl.sweep(10 * time.Minute).Wait()
	if _, err := os.Stat(o["path"].(string)); err != nil || len(x.fl.w) != 1 {
		t.Fatal("unduhan yang masih berjalan dibuang")
	}
	idle()
	x.fl.sweep(10 * time.Minute).Wait()
	if _, err := os.Stat(o["path"].(string)); !os.IsNotExist(err) || len(x.fl.w) != 0 {
		t.Fatal("unduhan yang ditinggal tidak dibersihkan")
	}
	if w := x.do("POST", "/api/local/fs/chunk?id=tidak-ada", []byte("x"), nil); !bytes.Contains(w.Body.Bytes(), []byte("err")) {
		t.Fatal("chunk ke unduhan yang tidak ada diterima")
	}
}

// stuckDir, stuckFile = folder dan file di disk yang bisa macet: wait menahan pekerjaan yang disebut.
type stuckDir struct {
	targetDir
	wait func(work string)
}

type stuckFile struct {
	targetFile
	wait func(work string)
}

func (d stuckDir) create(name string) (targetFile, error) {
	d.wait("membuat")
	f, err := d.targetDir.create(name)
	if err != nil {
		return nil, err
	}
	return stuckFile{f, d.wait}, nil
}

func (f stuckFile) Write(b []byte) (int, error) {
	f.wait("menulis")
	return f.targetFile.Write(b)
}

func (f stuckFile) remove() error {
	f.wait("menghapus")
	return f.targetFile.remove()
}

// stuckDisk membuat disk di folder dir macet saat file dibuat, ditulis, atau dihapus di sana (work), sampai free dipanggil. Tiap
// pekerjaan yang tertahan mengabarkannya lewat held.
func stuckDisk(t *testing.T, dir, work string) (held chan struct{}, free func()) {
	held, gate, plain := make(chan struct{}), make(chan struct{}), openDir
	openDir = func(p string) (targetDir, error) {
		d, err := plain(p)
		if err != nil || p != dir {
			return d, err
		}
		return stuckDir{d, func(w string) {
			if w == work {
				held <- struct{}{}
				<-gate
			}
		}}, nil
	}
	t.Cleanup(func() { openDir = plain })
	return held, sync.OnceFunc(func() { close(gate) })
}

// background menjalankan fn di goroutine lain; hasilnya ditutup saat fn selesai.
func background(fn func()) chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	return done
}

// soon menunggu done, paling lama 10 detik.
func soon(t *testing.T, done chan struct{}, late string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(late)
	}
}

// waitEmpty menunggu sampai folder dir kosong, paling lama 10 detik.
func waitEmpty(t *testing.T, dir, late string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		ents, _ := os.ReadDir(dir)
		if len(ents) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s: %v", late, ents)
		}
	}
}

// Disk yang macet hanya menahan unduhannya sendiri. Unduhan ke disk lain tetap jalan, dan tetap dibuang saat aplikasi keluar;
// yang tertahan ikut dibuang, sekali saja, begitu disk-nya jalan lagi. Sejak aplikasi mulai keluar tidak ada file baru.
func TestFsLocalQuit(t *testing.T) {
	const n = 5 // masing-masing beberapa, karena yang mana dibuang lebih dulu tidak menentu
	for _, work := range []string{"membuat", "menulis", "menghapus"} {
		t.Run(work, func(t *testing.T) {
			x := newFsLocalT(t)
			slow, fast := t.TempDir(), t.TempDir()
			held, free := stuckDisk(t, slow, work)
			defer free()
			open := func(dir string, i int) map[string]any {
				return x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": fmt.Sprintf("%d.bin", i), "size": 4})
			}
			send := func(o map[string]any) {
				x.do("POST", fmt.Sprint("/api/local/fs/chunk?id=", o["id"]), []byte("is"), nil)
			}
			var others []map[string]any
			var stuck sync.WaitGroup
			for i := range n {
				others = append(others, open(fast, i))
			}
			for i := range n {
				stuck.Go(func() {
					o := open(slow, i)
					send(o)
					x.do("POST", "/api/local/fs/close", []byte(fmt.Sprintf(`{"id":%q}`, o["id"])), nil) // pengguna membatalkannya
				})
			}
			soon(t, held, "disk ujinya tidak macet")
			for _, o := range others {
				soon(t, background(func() { send(o) }), "unduhan ke disk lain ikut tertahan")
			}
			for range n - 1 {
				soon(t, held, "disk ujinya tidak macet")
			}
			quit := background(x.fl.abort)
			waitEmpty(t, fast, "unduhan ke disk lain tidak dibuang")
			again := background(x.fl.drop) // pembuangan lain yang kebetulan menunggu file yang sama
			select {
			case <-quit:
				t.Error("unduhan yang tertahan tidak ditunggu")
			case <-time.After(50 * time.Millisecond):
			}
			if o := open(fast, n); o["err"] == nil {
				t.Errorf("file baru dibuka selagi aplikasi keluar: %v", o)
			}
			free()
			soon(t, quit, "aplikasi tetap tertahan sesudah disk-nya jalan lagi")
			soon(t, again, "pembuangan lain tetap tertahan sesudah disk-nya jalan lagi")
			soon(t, background(stuck.Wait), "unduhan yang tertahan tidak pernah selesai")
			waitEmpty(t, slow, "unduhan yang tertahan tidak dibuang")
			waitEmpty(t, fast, "file baru tertinggal")
		})
	}
}

// Pembersihan berkala tidak pernah menunggu disk yang macet, baik yang sedang ditulisi maupun yang ditinggal dan tidak kunjung
// terhapus: yang ditinggal di disk lain tetap dibuang, juga pada putaran berikutnya.
func TestFsLocalSweep(t *testing.T) {
	for _, work := range []string{"menulis", "menghapus"} {
		t.Run(work, func(t *testing.T) {
			x := newFsLocalT(t)
			slow, fast := t.TempDir(), t.TempDir()
			held, free := stuckDisk(t, slow, work)
			defer free()
			leave := func(dir string) string { // unduhan yang jendelanya sudah ditutup sejam lalu
				id := x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "a.bin", "size": 4})["id"].(string)
				x.fl.w[id].last = time.Now().Add(-time.Hour)
				return id
			}
			id := leave(slow)
			var stuck chan struct{}
			if work == "menulis" {
				stuck = background(func() { x.do("POST", "/api/local/fs/chunk?id="+id, []byte("is"), nil) })
				soon(t, held, "disk ujinya tidak macet")
			}
			for i := range 2 {
				leave(fast)
				soon(t, background(func() { x.fl.sweep(10 * time.Minute) }), "pembersihan ikut tertahan")
				waitEmpty(t, fast, fmt.Sprintf("putaran %d: yang ditinggal di disk lain tidak dibuang", i+1))
				if i == 0 && work == "menghapus" {
					soon(t, held, "disk ujinya tidak macet")
				}
			}
			free()
			if stuck != nil { // yang disk-nya sedang bekerja tidak ditinggal
				soon(t, stuck, "unduhan yang tertahan tidak pernah selesai")
				if ents, _ := os.ReadDir(slow); len(ents) != 1 {
					t.Errorf("unduhan yang masih berjalan dibuang: %v", ents)
				}
				x.fl.drop()
			}
			waitEmpty(t, slow, "yang ditinggal tidak dibuang sesudah disk-nya jalan lagi")
		})
	}
}

// Unduhan ke folder yang hanya tautan ditolak dengan sebab yang jelas, begitu juga folder baru di dalamnya.
func TestFsLocalLinks(t *testing.T) {
	x := newFsLocalT(t)
	dir, target := t.TempDir(), t.TempDir()
	makeJunction(t, filepath.Join(dir, "tautan"), target)
	for _, in := range []map[string]any{{"dir": filepath.Join(dir, "tautan"), "rel": "a.txt", "size": 1}, {"dir": dir, "rel": "tautan/a.txt", "size": 1}} {
		if o := x.json("POST", "/api/local/fs/open", in); !strings.Contains(fmt.Sprint(o["err"]), "bukan folder biasa") {
			t.Errorf("open %v: %v", in, o)
		}
	}
	for _, in := range []map[string]any{{"dir": filepath.Join(dir, "tautan"), "rel": "Baru"}, {"dir": dir, "rel": "tautan/Baru"}} {
		if o := x.json("POST", "/api/local/fs/mkdir", in); !strings.Contains(fmt.Sprint(o["err"]), "bukan folder biasa") {
			t.Errorf("mkdir %v: %v", in, o)
		}
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Errorf("sasaran tautan terisi: %v", ents)
	}
}

// Path tujuan dialihkan di tengah unduhan: tautan di atas foldernya diarahkan ke folder lain yang punya file bernama sama.
// Yang batal hanya menghapus file-nya sendiri, dan yang selesai tidak menyentuh file lain itu.
func TestFsLocalRedirected(t *testing.T) {
	for name, end := range map[string]func(x *fsLocalT, id string){
		"dibatalkan": func(x *fsLocalT, id string) {
			x.json("POST", "/api/local/fs/close", map[string]any{"id": id, "ok": false})
		},
		"kurang": func(x *fsLocalT, id string) {
			x.json("POST", "/api/local/fs/close", map[string]any{"id": id, "ok": true})
		},
		"berlebih": func(x *fsLocalT, id string) {
			x.do("POST", "/api/local/fs/chunk?id="+id, []byte("terlalu panjang"), nil)
		},
		"ditinggal": func(x *fsLocalT, id string) { x.fl.sweep(-time.Second).Wait() },
		"selesai": func(x *fsLocalT, id string) {
			x.do("POST", "/api/local/fs/chunk?id="+id, []byte("ri"), nil)
			x.json("POST", "/api/local/fs/close", map[string]any{"id": id, "ok": true})
		},
	} {
		x := newFsLocalT(t)
		link, mine, other := redirectable(t)
		o := x.json("POST", "/api/local/fs/open", map[string]any{"dir": filepath.Join(link, "sub"), "rel": "penting.txt", "size": 4})
		id, _ := o["id"].(string)
		if id == "" {
			t.Fatalf("%s: %v", name, o)
		}
		x.do("POST", "/api/local/fs/chunk?id="+id, []byte("ba"), nil)
		redirect(t, link, other)
		end(x, id)
		if b, _ := os.ReadFile(filepath.Join(other, "sub", "penting.txt")); string(b) != "milik orang lain" {
			t.Errorf("%s: file lain yang bernama sama tersentuh: %q", name, b)
		}
		b, err := os.ReadFile(filepath.Join(mine, "sub", "penting.txt"))
		if name == "selesai" && string(b) != "bari" || name != "selesai" && !os.IsNotExist(err) {
			t.Errorf("%s: file yang diunduh: %q %v", name, b, err)
		}
	}
}

// redirectable = tautan link ke folder mine, dan folder lain yang punya sub/penting.txt.
func redirectable(t *testing.T) (link, mine, other string) {
	t.Helper()
	mine, other = t.TempDir(), t.TempDir()
	os.Mkdir(filepath.Join(mine, "sub"), 0o755)
	os.Mkdir(filepath.Join(other, "sub"), 0o755)
	os.WriteFile(filepath.Join(other, "sub", "penting.txt"), []byte("milik orang lain"), 0o644)
	link = filepath.Join(t.TempDir(), "tautan")
	makeJunction(t, link, mine)
	return link, mine, other
}

func redirect(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, link, target)
}
