//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// fakeFileRecv = penerima kanal file tanpa WebRTC: jawaban ditampung untuk diperiksa.
type fakeFileRecv struct {
	*fileRecv
	mu  sync.Mutex
	out []map[string]any
}

func newFakeFileRecv() *fakeFileRecv {
	f := &fakeFileRecv{fileRecv: &fileRecv{h: &Host{}, in: NewInput(nil, nil)}}
	f.replyFn = func(b []byte) {
		var m map[string]any
		json.Unmarshal(b, &m)
		f.mu.Lock()
		f.out = append(f.out, m)
		f.mu.Unlock()
	}
	return f
}

func (f *fakeFileRecv) msg(v map[string]any) {
	b, _ := json.Marshal(v)
	f.handle(webrtc.DataChannelMessage{IsString: true, Data: b})
}

func (f *fakeFileRecv) data(s string) { f.handle(webrtc.DataChannelMessage{Data: []byte(s)}) }

// during menjalankan fn dan mengembalikan semua jawaban yang keluar selama itu.
func (f *fakeFileRecv) during(fn func()) []map[string]any {
	f.mu.Lock()
	n := len(f.out)
	f.mu.Unlock()
	fn()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.out[n:]...)
}

// ask mengirim pesan-pesan itu (teks = isi file) dan mengembalikan semua jawabannya. Untuk pesan yang dijawab seketika.
func (f *fakeFileRecv) ask(msgs ...any) []map[string]any {
	return f.during(func() {
		for _, m := range msgs {
			if s, ok := m.(string); ok {
				f.data(s)
			} else {
				f.msg(m.(map[string]any))
			}
		}
	})
}

func begin(name string, size int, more ...string) map[string]any {
	m := map[string]any{"t": "begin", "name": name, "size": size}
	for i := 0; i+1 < len(more); i += 2 {
		m[more[i]] = more[i+1]
	}
	return m
}

var (
	endMsg   = map[string]any{"t": "end"}
	abortMsg = map[string]any{"t": "abort"}
)

// tempEnv mengarahkan %TEMP% ke folder uji: folder tempel (pasteRoot) ada di sana.
func tempEnv(t *testing.T, dir string) {
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
}

func webMarked(p string) bool {
	b, err := os.ReadFile(p + ":Zone.Identifier")
	return err == nil && strings.Contains(string(b), "ZoneId=3")
}

// wait = jawaban bertipe t untuk id (semua halamannya, sampai last), paling lama 5 detik.
func (f *fakeFileRecv) wait(t *testing.T, typ, id string) []map[string]any {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		var got []map[string]any
		done := false
		for _, m := range f.out {
			if m["t"] == typ && m["id"] == id {
				got = append(got, m)
				if m["err"] != nil || m["last"] == true || typ == "mkdir" {
					done = true
				}
			}
		}
		f.mu.Unlock()
		if done {
			return got
		}
	}
	t.Fatalf("tidak ada jawaban %s %s", typ, id)
	return nil
}

func TestFileRecvList(t *testing.T) {
	f := newFakeFileRecv()
	f.msg(map[string]any{"t": "ls", "id": "r1", "path": ""})
	roots := f.wait(t, "ls", "r1")[0]["roots"].([]any)
	drive := false
	for _, r := range roots {
		drive = drive || r.(map[string]any)["kind"] == "drive"
	}
	if !drive {
		t.Fatalf("daftar awal tanpa drive: %v", roots)
	}
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "Folder"), 0o755)
	for i := 0; i < fsPage+50; i++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.txt", i)), []byte("x"), 0o644)
	}
	f.msg(map[string]any{"t": "ls", "id": "r2", "path": dir})
	pages := f.wait(t, "ls", "r2")
	n := 0
	for _, p := range pages {
		n += len(p["entries"].([]any))
	}
	if len(pages) != 2 || n != fsPage+51 || pages[0]["parent"] != filepath.Dir(dir) {
		t.Fatalf("%d halaman, %d isi, parent %v", len(pages), n, pages[0]["parent"])
	}
	if first := pages[0]["entries"].([]any)[0].(map[string]any); first["name"] != "Folder" || first["dir"] != true {
		t.Fatalf("folder harus di atas: %v", first)
	}
	f.msg(map[string]any{"t": "ls", "id": "r3", "path": "relatif"})
	if f.wait(t, "ls", "r3")[0]["err"] == nil {
		t.Fatal("path relatif diterima")
	}
}

func TestFileRecvWalkMkdirUpload(t *testing.T) {
	f := newFakeFileRecv()
	src := filepath.Join(t.TempDir(), "Liburan")
	os.MkdirAll(filepath.Join(src, "hari 1"), 0o755)
	os.WriteFile(filepath.Join(src, "hari 1", "a.jpg"), []byte("1234"), 0o644)
	f.msg(map[string]any{"t": "walk", "id": "w1", "path": src})
	w := f.wait(t, "walk", "w1")[0]
	if files := w["files"].([]any); len(files) != 3 || w["size"].(float64) != 4 {
		t.Fatalf("walk: %v", w)
	}
	dst := t.TempDir()
	f.msg(map[string]any{"t": "mkdir", "id": "m1", "dir": dst, "rel": "Liburan/kosong"})
	if m := f.wait(t, "mkdir", "m1")[0]; m["err"] != nil || !realFolder(filepath.Join(dst, "Liburan", "kosong")) {
		t.Fatalf("mkdir: %v", m)
	}
	f.msg(map[string]any{"t": "mkdir", "id": "m2", "dir": dst, "rel": "../luar"})
	if f.wait(t, "mkdir", "m2")[0]["err"] == nil {
		t.Fatal("mkdir keluar dari folder tujuan diterima")
	}
	// kirim file ke folder pilihan + subfolder; file yang sudah ada tidak ditimpa
	os.MkdirAll(filepath.Join(dst, "Liburan", "hari 1"), 0o755)
	os.WriteFile(filepath.Join(dst, "Liburan", "hari 1", "a.jpg"), []byte("lama"), 0o644)
	f.msg(map[string]any{"t": "begin", "name": "a.jpg", "size": 4, "to": "dir", "dir": dst, "rel": "Liburan/hari 1/a.jpg"})
	f.handle(webrtc.DataChannelMessage{Data: []byte("baru")})
	f.msg(map[string]any{"t": "end"})
	var saved map[string]any
	f.mu.Lock()
	for _, m := range f.out {
		if m["t"] == "saved" || m["t"] == "error" {
			saved = m
		}
	}
	f.mu.Unlock()
	want := filepath.Join(dst, "Liburan", "hari 1", "a (1).jpg")
	if saved == nil || saved["path"] != want {
		t.Fatalf("saved: %v, harusnya %s", saved, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "Liburan", "hari 1", "a.jpg")); string(b) != "lama" {
		t.Fatal("file lama tertimpa")
	}
	if b, _ := os.ReadFile(want); string(b) != "baru" {
		t.Fatal("isi file kiriman salah")
	}
	f.msg(map[string]any{"t": "begin", "name": "x.txt", "size": 1, "to": "dir", "dir": dst, "rel": `..\..\x.txt`})
	f.mu.Lock()
	last := f.out[len(f.out)-1]
	f.mu.Unlock()
	if last["t"] != "error" || strings.Contains(fmt.Sprint(last), "saved") {
		t.Fatalf("kiriman ke luar folder tujuan diterima: %v", last)
	}
}

// fileRefused mengirim setiap jenis permintaan file ke f. Masing-masing harus dijawab seketika dengan tepat satu penolakan, tanpa
// file atau folder baru. Pengontrol lama mengirim "begin" tanpa "to", dan semua pengontrol mengirim isi serta "end" tanpa
// menunggu jawaban: jawaban kedua akan dianggap untuk file berikutnya. Permintaan yang dilayani dijawab belakangan, atau dengan
// kalimat lain.
func fileRefused(t *testing.T, f *fakeFileRecv, why func(denyText) string) {
	t.Helper()
	defer f.abort()
	base := t.TempDir()
	tempEnv(t, base)
	dir := filepath.Join(base, "ada")
	os.Mkdir(dir, 0o755)
	f.h.fileDirV.Store(filepath.Join(base, "kiriman"))
	// titik lepasnya sudah ditentukan: kalau penolakannya rusak, file-nya ke folder uji, bukan ke Desktop yang menjalankan tes
	f.batch, f.batchTo, f.batchDir = "b1", "drop", filepath.Join(base, "seret")
	for _, b := range []map[string]any{
		begin("a.txt", 4), begin("a.txt", 4, "to", ""), begin("a.txt", 4, "to", "drop", "batch", "b1"), begin("a.txt", 4, "to", "clip", "batch", "b2"),
		begin("a.txt", 4, "to", "dir", "dir", dir), begin("a.txt", 4, "to", "dir", "dir", dir, "rel", "Baru/a.txt"),
		begin("a.txt", 4, "to", "entah", "batch", "b3"), begin("a.txt", -1),
	} {
		if a := f.ask(b, "isi!", endMsg); len(a) != 1 || a[0]["t"] != "error" || a[0]["text"] != why(denyRecv) {
			t.Errorf("%v dijawab %v", b, a)
		}
		if f.cur != nil {
			t.Errorf("%v: file tetap dibuka", b)
		}
	}
	if a := f.ask(map[string]any{"t": "clipfiles", "batch": "b2"}); len(a) != 1 || a[0]["t"] != "clipfiles-err" || a[0]["text"] != why(denyRecv) {
		t.Errorf("clipfiles dijawab %v", a)
	}
	for _, m := range []map[string]any{{"t": "mkdir", "dir": dir, "rel": "Baru"}, {"t": "ls", "path": dir}, {"t": "walk", "path": dir}} {
		if a := f.ask(m); len(a) != 1 || a[0]["t"] != m["t"] || a[0]["err"] != why(denyOpen) {
			t.Errorf("%v dijawab %v", m, a)
		}
	}
	for m, want := range map[string]string{"get": why(denyOpen), "pick": why(denyPick)} {
		if a := f.ask(map[string]any{"t": m, "path": dir}); len(a) != 1 || a[0]["t"] != "dl-error" || a[0]["text"] != want {
			t.Errorf("%s dijawab %v", m, a)
		}
	}
	filepath.WalkDir(base, func(p string, _ os.DirEntry, _ error) error {
		if p != base && p != dir {
			t.Errorf("%s dibuat", p)
		}
		return nil
	})
}

// Sesi "lihat saja" dan PC yang tidak mengizinkan transfer file menolak semuanya.
func TestFileRecvDenied(t *testing.T) {
	t.Run("lihat saja", func(t *testing.T) {
		f := newFakeFileRecv()
		f.in.viewOnly.Store(true)
		fileRefused(t, f, func(d denyText) string { return d.view })
	})
	t.Run("dimatikan", func(t *testing.T) {
		f := newFakeFileRecv()
		f.h.noFiles.Store(true)
		fileRefused(t, f, func(d denyText) string { return d.off })
	})
}

// Host SYSTEM menolak semuanya sebelum ada folder yang dibuat.
func TestFileRecvSystem(t *testing.T) {
	systemMode = true
	t.Cleanup(func() { systemMode = false })
	fileRefused(t, newFakeFileRecv(), func(d denyText) string { return d.system })
}

// File yang belum selesai hilang apa pun yang mengakhirinya. Selama diterima, program lain tidak bisa menukar atau mengisinya.
func TestFileRecvPartial(t *testing.T) {
	for name, c := range map[string]struct {
		end   func(f *fakeFileRecv, dir string) []map[string]any
		error bool // dijawab satu "error"
	}{
		"dibatalkan": {func(f *fakeFileRecv, _ string) []map[string]any { return f.ask(abortMsg) }, false},
		"kurang":     {func(f *fakeFileRecv, _ string) []map[string]any { return f.ask(endMsg) }, true},
		"berlebih":   {func(f *fakeFileRecv, _ string) []map[string]any { return f.ask("terlalu panjang", endMsg) }, true},
		"kiriman baru": {func(f *fakeFileRecv, dir string) []map[string]any {
			return f.ask(begin("lain.txt", 1, "to", "dir", "dir", dir))
		}, false},
		"kiriman baru yang ditolak": {func(f *fakeFileRecv, _ string) []map[string]any {
			f.in.viewOnly.Store(true)
			return f.ask(begin("lain.txt", 1))
		}, true},
		"sesi ditutup": {func(f *fakeFileRecv, dir string) []map[string]any {
			pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			(&Session{h: f.h, sid: "sesi-uji", pc: pc, input: f.in, file: f.fileRecv}).Close("uji", false)
			waitEmpty(t, dir, "sesi ditutup: file yang belum selesai tidak dibuang") // di latar: Close tidak menunggu disk
			return nil
		}, false},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "parsial.bin")
		f := newFakeFileRecv()
		if a := f.ask(begin("parsial.bin", 4, "to", "dir", "dir", dir), "is"); len(a) != 0 || !exists(p) {
			t.Fatalf("%s: file tidak dibuka: %v", name, a)
		}
		if err := os.Rename(p, p+".x"); err == nil {
			t.Errorf("%s: file yang sedang diterima bisa diganti namanya", name)
		}
		if w, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
			w.Close()
			t.Errorf("%s: file yang sedang diterima bisa ditulis program lain", name)
		}
		if a := c.end(f, dir); c.error != (len(a) == 1 && a[0]["t"] == "error") || !c.error && len(a) != 0 {
			t.Errorf("%s dijawab %v", name, a)
		}
		if exists(p) {
			t.Errorf("%s: file yang belum selesai masih ada", name)
		}
		f.abort()
		// pesan yang masih di jalan saat sesi ditutup tidak membuka file lagi
		if a := f.ask(begin("telat.txt", 1, "to", "dir", "dir", dir), "x"); len(a) != 0 || exists(filepath.Join(dir, "telat.txt")) {
			t.Errorf("%s: kiriman sesudah sesi ditutup dilayani: %v", name, a)
		}
	}
}

// Aplikasi keluar: kiriman dan unduhan yang belum selesai dibuang, dan tidak ada file baru. Windows dimatikan: sama, dan sesi ke PC ini
// diakhiri. Pemasang program lain meminta aplikasinya ditutup: yang belum selesai juga dibuang, tapi sesinya bisa tetap hidup, jadi
// pengirimnya diberi tahu dan file berikutnya dilayani. Jendela sesi, yang ditutup atau yang mendapat pesan Windows yang sama, tidak
// membuang apa pun.
func TestFileRecvQuit(t *testing.T) {
	stayDir(t)
	srv, _, _ := revokeHub(t)
	hub := newWS(hubDial(t, wsBase(srv.URL)+"/ws/client"))
	setVar(t, &windowsRestarts, func() bool { return false })
	const closeApp = 1 // ENDSESSION_CLOSEAPP
	for name, c := range map[string]struct {
		hwnd, msg, wp, lp uintptr
		gone, told        bool // yang belum selesai dibuang; pengirimnya diberi tahu
		takes, saves      bool // kiriman berikutnya ke PC ini, dan unduhan berikutnya dari sini, dilayani
	}{
		"aplikasi keluar":                          {mainWin, wmDestroy, 0, 0, true, false, false, false},
		"Windows dimatikan":                        {mainWin, wmEndSession, 1, 0, true, false, false, true},
		"Windows meminta ditutup":                  {mainWin, wmEndSession, 1, closeApp, true, true, true, true},
		"Windows meminta ditutup, di jendela sesi": {sessionWin, wmEndSession, 1, closeApp, false, false, true, true},
		"Windows batal dimatikan":                  {mainWin, wmEndSession, 0, 0, false, false, true, true},
		"jendela sesi ditutup":                     {sessionWin, wmDestroy, 0, 0, false, false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, next := t.TempDir(), t.TempDir()
			f, x := newFakeFileRecv(), newFsLocalT(t)
			f.h.fs = x.fl
			f.h.cfg, f.h.sessions = &Config{}, map[string]*Session{}
			for sid, file := range map[string]*fileRecv{"sesi-layar": f.fileRecv, "sesi-terminal": nil} {
				pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
				if err != nil {
					t.Fatal(err)
				}
				f.h.sessions[sid] = &Session{h: f.h, sid: sid, sig: hub, pc: pc, input: f.in, file: file}
			}
			defer f.h.abortFiles(quitWait)
			open := func(dir string) map[string]any {
				return x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "unduhan.bin", "size": 4})
			}
			finish := func(o map[string]any) map[string]any {
				x.do("POST", fmt.Sprint("/api/local/fs/chunk?id=", o["id"]), []byte("isi!"), nil)
				return x.json("POST", "/api/local/fs/close", map[string]any{"id": o["id"], "ok": true})
			}
			saved := func(a []map[string]any) bool { return len(a) == 1 && a[0]["t"] == "saved" }

			f.ask(begin("kiriman.bin", 4, "to", "dir", "dir", dir), "is")
			o := open(dir)
			if ents, _ := os.ReadDir(dir); len(ents) != 2 {
				t.Fatalf("file ujinya tidak dibuka: %v, %v", ents, o)
			}
			a := f.during(func() { appClose(f.h, false, c.hwnd, c.msg, c.wp, c.lp) })
			if ents, _ := os.ReadDir(dir); (len(ents) == 0) != c.gone {
				t.Errorf("yang belum selesai: %v", ents)
			}
			if told := len(a) == 1 && a[0]["t"] == "error"; told != c.told || !told && len(a) != 0 {
				t.Errorf("pengirimnya diberi tahu %v", a)
			}
			// sisa file yang dibuang tidak dijawab lagi: jawabannya akan dianggap untuk file berikutnya
			if a := f.ask("i!", endMsg); saved(a) == c.gone || c.gone && len(a) != 0 {
				t.Errorf("sisa kirimannya dijawab %v", a)
			}
			if r := finish(o); (r["path"] != nil) == c.gone {
				t.Errorf("sisa unduhannya dijawab %v", r)
			}
			if a := f.ask(begin("kiriman.bin", 4, "to", "dir", "dir", next), "isi!", endMsg); saved(a) != c.takes || !c.takes && len(a) != 0 {
				t.Errorf("kiriman berikutnya dijawab %v", a)
			}
			if r := finish(open(next)); (r["path"] != nil) != c.saves {
				t.Errorf("unduhan berikutnya dijawab %v", r)
			}
			want := 0
			for _, on := range []bool{c.takes, c.saves} {
				if on {
					want++
				}
			}
			if ents, _ := os.ReadDir(next); len(ents) != want {
				t.Errorf("file berikutnya: %v", ents)
			}
		})
	}
}

// Disk yang macet tidak menahan aplikasi keluar, dan tidak membuat file setengah jadi di disk lain tertinggal.
func TestFileRecvQuitStuck(t *testing.T) {
	dir, x := t.TempDir(), newFsLocalT(t)
	h := &Host{fs: x.fl, sessions: map[string]*Session{}}
	for i := range 8 { // masing-masing beberapa, karena sesi mana yang dibuang lebih dulu tidak menentu
		stuck, other := newFakeFileRecv(), newFakeFileRecv()
		stuck.fileRecv.mu.Lock() // sedang menulis ke disk jaringan yang tidak menjawab
		defer stuck.fileRecv.mu.Unlock()
		other.ask(begin(fmt.Sprintf("%d.bin", i), 4, "to", "dir", "dir", dir), "is")
		h.sessions[fmt.Sprint("macet", i)] = &Session{file: stuck.fileRecv}
		h.sessions[fmt.Sprint("lain", i)] = &Session{file: other.fileRecv}
	}
	x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "unduhan.bin", "size": 4})
	if ents, _ := os.ReadDir(dir); len(ents) != 9 {
		t.Fatalf("file ujinya tidak dibuka: %v", ents)
	}
	soon(t, background(func() { h.abortFiles(10 * time.Millisecond) }), "aplikasi tidak bisa keluar selagi disk-nya macet")
	waitEmpty(t, dir, "file di disk lain tidak dibuang")
}

const mainWin, sessionWin = 1, 2 // nomor kedua jendela di appClose

// appClose menyampaikan satu pesan Windows ke jendela hwnd milik aplikasi yang memakai host h; restart = aplikasinya akan dimulai ulang.
func appClose(h *Host, restart bool, hwnd, msg, wp uintptr, lp ...uintptr) {
	was, w := theApp, &Win{}
	theApp = &App{r: &Running{Host: h}, main: w, restart: restart, wins: map[uintptr]*Win{mainWin: w, sessionWin: {session: true}}}
	defer func() { theApp = was }()
	<-background(func() {
		runtime.LockOSThread() // WM_QUIT yang diminta wmDestroy hilang bersama thread ini
		appWndProc(hwnd, msg, wp, append(lp, 0)[0])
	})
}

// dirID = tanda pengenal folder yang terbuka di d; "" bila handle-nya sudah ditutup.
func dirID(d targetDir) string {
	var fi windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(d.(winDir)), &fi) != nil {
		return ""
	}
	return fmt.Sprintf("%x %x %x", fi.VolumeSerialNumber, fi.FileIndexHigh, fi.FileIndexLow)
}

// Kiriman yang tidak bisa dilayani dijawab dengan satu galat, dan file-nya tidak dibuat.
func TestFileRecvInvalid(t *testing.T) {
	f := newFakeFileRecv()
	defer f.abort()
	dir := t.TempDir()
	for _, c := range []struct {
		m    map[string]any
		want string
	}{
		{begin("a.bin", -1, "to", "dir", "dir", dir), "ukuran file tidak valid"},
		{begin("a.bin", 1<<60, "to", "dir", "dir", dir), "ruang disk PC tujuan tidak cukup"},
		{begin("a.bin", 1, "to", "dir", "dir", filepath.Join(dir, "tidak-ada")), "folder tidak ditemukan"},
		{begin("a.bin", 1, "to", "entah", "batch", "b1"), "tujuan file tidak dikenal"},
	} {
		if a := f.ask(c.m, "x", endMsg); len(a) != 1 || a[0]["t"] != "error" || a[0]["text"] != c.want {
			t.Errorf("%v dijawab %v, harusnya %q", c.m, a, c.want)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%v: %v dibuat", c.m, ents)
		}
	}
}

// File yang selesai diterima bertanda "dari internet", juga file tempel. File tempel satu kiriman ada di subfoldernya sendiri.
func TestFileRecvSaved(t *testing.T) {
	base := t.TempDir()
	tempEnv(t, base)
	f := newFakeFileRecv()
	defer f.abort()
	f.h.fileDirV.Store(filepath.Join(base, "kiriman")) // dibuat bila belum ada
	for _, c := range []struct {
		b    map[string]any
		want string
	}{
		{begin("a.exe", 4), filepath.Join(base, "kiriman", "a.exe")},
		{begin("a.exe", 4, "to", "clip", "batch", "b1"), filepath.Join(pasteRoot(), "b1", "a.exe")},
		{begin("a.exe", 4, "to", "clip", "batch", "b1"), filepath.Join(pasteRoot(), "b1", "a (1).exe")},
		{begin("a.exe", 4, "to", "dir", "dir", base, "rel", "Foto/a.exe"), filepath.Join(base, "Foto", "a.exe")},
	} {
		if a := f.ask(c.b, "is", "i!", endMsg); len(a) != 1 || a[0]["t"] != "saved" || a[0]["path"] != c.want || a[0]["name"] != filepath.Base(c.want) {
			t.Errorf("%v dijawab %v, harusnya tersimpan di %s", c.b, a, c.want)
			continue
		}
		if s := readText(t, c.want); s != "isi!" || f.cur != nil {
			t.Errorf("%s berisi %q, masih dipegang %v", c.want, s, f.cur != nil)
		}
		if !webMarked(c.want) {
			t.Errorf("%s tidak bertanda dari internet", c.want)
		}
	}
	if want := []string{filepath.Join(pasteRoot(), "b1", "a.exe"), filepath.Join(pasteRoot(), "b1", "a (1).exe")}; !slices.Equal(f.clipPaths, want) {
		t.Errorf("file yang akan ditempel: %q", f.clipPaths)
	}
}

// Folder tujuan yang hanya tautan ditolak di setiap jalan masuk, dan sasarannya tidak disentuh. Folder file kiriman bukan pilihan
// pengirimnya, jadi penolakannya menyebut di mana menggantinya.
func TestFileRecvLinks(t *testing.T) {
	base, target := t.TempDir(), t.TempDir()
	link, shown := filepath.Join(base, "tautan"), filepath.Join(base, "terbuka di Explorer")
	makeJunction(t, link, target)
	makeJunction(t, shown, target)
	old := filepath.Join(target, "dokumen") // bernama dan berumur seperti folder tempel lama
	os.Mkdir(old, 0o755)
	tm := time.Now().Add(-2 * pasteKeep)
	os.Chtimes(old, tm, tm)
	tempEnv(t, base)
	makeJunction(t, pasteRoot(), target)
	f := newFakeFileRecv()
	defer f.abort()
	f.h.fileDirV.Store(link) // pengaturan lama yang menunjuk ke tautan
	for _, c := range []struct {
		m        map[string]any
		drop     string // folder di titik lepas
		settings bool   // yang ditolak folder file kiriman
	}{
		{begin("a.txt", 1), "", true},
		{begin("a.txt", 1, "to", "drop", "batch", "b1"), link, true}, // tidak ada folder di titik lepas
		{begin("a.txt", 1, "to", "drop", "batch", "b1"), shown, false},
		{begin("a.txt", 1, "to", "clip", "batch", "b2"), "", false},
		{begin("a.txt", 1, "to", "dir", "dir", link), "", false},
		{begin("a.txt", 1, "to", "dir", "dir", base, "rel", "tautan/a.txt"), "", false},
		{map[string]any{"t": "mkdir", "dir": link, "rel": "Baru"}, "", false},
		{map[string]any{"t": "mkdir", "dir": base, "rel": "tautan/Baru"}, "", false},
	} {
		f.batch, f.batchTo, f.batchDir = "b1", "drop", c.drop
		a := f.ask(c.m, "x", endMsg)
		if len(a) != 1 {
			t.Errorf("%v dijawab %v", c.m, a)
			continue
		}
		text := fmt.Sprint(a[0]["text"], a[0]["err"])
		if !strings.Contains(text, "bukan folder biasa") || strings.Contains(text, `Ganti "Folder file yang diterima" di Pengaturan`) != c.settings {
			t.Errorf("%v dijawab %q", c.m, text)
		}
	}
	symlink := filepath.Join(base, "simbolik")
	if err := os.Symlink(target, symlink); err != nil || !realFolder(symlink) {
		t.Logf("symlink tidak dicoba, tidak bisa dibuat di sini: %v", err)
	} else if a := f.ask(begin("a.txt", 1, "to", "dir", "dir", symlink), "x", endMsg); len(a) != 1 || !strings.Contains(fmt.Sprint(a[0]["text"]), "bukan folder biasa") {
		t.Errorf("symlink dijawab %v", a)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 1 || ents[0].Name() != "dokumen" {
		t.Errorf("isi sasaran tautan berubah: %v", ents)
	}
}

// Path tujuan dialihkan di tengah kiriman (tautan di atas foldernya diarahkan ke folder lain yang punya file bernama sama):
// yang batal hanya menghapus file-nya sendiri, dan yang selesai hanya menandai file-nya sendiri.
func TestFileRecvRedirected(t *testing.T) {
	for _, done := range []bool{false, true} {
		link, mine, other := redirectable(t)
		f := newFakeFileRecv()
		defer f.abort()
		if a := f.ask(begin("penting.txt", 4, "to", "dir", "dir", filepath.Join(link, "sub")), "baru"); len(a) != 0 {
			t.Fatalf("begin dijawab %v", a)
		}
		redirect(t, link, other)
		if done {
			f.msg(endMsg)
		} else {
			f.msg(abortMsg)
		}
		victim, own := filepath.Join(other, "sub", "penting.txt"), filepath.Join(mine, "sub", "penting.txt")
		if b, _ := os.ReadFile(victim); string(b) != "milik orang lain" || webMarked(victim) {
			t.Errorf("selesai %v: file lain yang bernama sama tersentuh: %q, bertanda %v", done, b, webMarked(victim))
		}
		if b, _ := os.ReadFile(own); done && (string(b) != "baru" || !webMarked(own)) || !done && exists(own) {
			t.Errorf("selesai %v: file kiriman: ada %v, isi %q, bertanda %v", done, exists(own), b, webMarked(own))
		}
	}
}

// Folder yang dipilih di Pengaturan: tautan ditolak saat dipilih. Pengaturan lama yang menunjuk ke tautan tetap terbaca.
func TestFileRecvSettings(t *testing.T) {
	t.Setenv("AppData", t.TempDir()) // pilihan di tes ini tidak masuk ke pengaturan FarGrip milik yang menjalankannya
	base := t.TempDir()
	link := filepath.Join(base, "tautan")
	makeJunction(t, link, t.TempDir())
	open := watchDirs(t, func() {})
	h := &Host{cfg: &Config{}}
	choose := func(dir string) string {
		b, _ := json.Marshal(map[string]string{"fileDir": dir})
		return h.applySettings(httptest.NewRequest("POST", "/api/local/settings", bytes.NewReader(b)))
	}
	if msg := choose(filepath.Join(base, "baru")); msg != "" || h.fileDir() != filepath.Join(base, "baru") {
		t.Errorf("folder biasa: %q, dipakai %s", msg, h.fileDir())
	}
	if msg := choose(link); !strings.Contains(msg, "bukan folder biasa") || h.fileDir() == link || h.cfg.FileDir == link {
		t.Errorf("tautan: %q, dipakai %s", msg, h.fileDir())
	}
	if *open != 0 {
		t.Errorf("%d folder masih terbuka", *open)
	}
	h.fileDirV.Store(link)
	if got := h.settingsInfo()["fileDir"]; got != link {
		t.Errorf("pengaturan lama terbaca sebagai %v", got)
	}
}

// Folder tujuan dibuka tanpa meminta hak yang tidak dimiliki pengguna: folder yang hanya boleh diisi folder (seperti C:\)
// tetap menerima "Folder baru", dan folder yang hanya boleh ditambahi file ("kotak surat") tetap menerima file.
func TestFileRecvRights(t *testing.T) {
	me, err := tokenSID(windows.GetCurrentProcessToken())
	if err != nil {
		t.Fatal(err)
	}
	protect := func(dir, aces string) {
		t.Helper()
		sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" + aces)
		if err != nil {
			t.Fatal(err)
		}
		h, err := openDirHandle(dir, windows.WRITE_DAC)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		if err := setHandleDACL(h, sd); err != nil {
			t.Fatal(err)
		}
	}
	unlock := func(dir string) { protect(dir, "(A;OICI;FA;;;"+me+")") } // supaya isinya bisa dilihat dan dihapus tes ini
	folder := func(rights string) string {
		dir := filepath.Join(t.TempDir(), "folder")
		os.Mkdir(dir, 0o755)
		protect(dir, "(A;;"+rights+";;;"+me+")")
		t.Cleanup(func() { unlock(dir) })
		return dir
	}
	folders := folder("0x100084") // SYNCHRONIZE | FILE_READ_ATTRIBUTES | FILE_ADD_SUBDIRECTORY
	files := folder("0x100082")   // SYNCHRONIZE | FILE_READ_ATTRIBUTES | FILE_ADD_FILE
	f := newFakeFileRecv()
	defer f.abort()
	asPlainUser(t, func() {
		if a := f.ask(map[string]any{"t": "mkdir", "dir": folders, "rel": "Baru"}); len(a) != 1 || a[0]["err"] != nil {
			t.Errorf("folder baru di folder yang hanya boleh diisi folder: %v", a)
		}
		if a := f.ask(map[string]any{"t": "mkdir", "dir": filepath.Dir(folders), "rel": "folder/Lagi"}); len(a) != 1 || a[0]["err"] != nil {
			t.Errorf("folder baru di subfolder yang hanya boleh diisi folder: %v", a)
		}
		if a := f.ask(begin("a.txt", 1, "to", "dir", "dir", folders), "x", endMsg); len(a) != 1 || a[0]["text"] != "Akses ditolak" {
			t.Errorf("file di folder yang hanya boleh diisi folder: %v", a)
		}
		if a := f.ask(begin("a.txt", 1, "to", "dir", "dir", files), "x", endMsg); len(a) != 1 || a[0]["t"] != "saved" {
			t.Errorf("file di folder yang hanya boleh ditambahi file: %v", a)
		}
		if a := f.ask(begin("batal.txt", 1, "to", "dir", "dir", files), "x", abortMsg); len(a) != 0 {
			t.Errorf("file yang dibatalkan di folder yang hanya boleh ditambahi file: %v", a)
		}
	})
	unlock(folders)
	unlock(files)
	if !exists(filepath.Join(folders, "Baru")) || !exists(filepath.Join(folders, "Lagi")) || !exists(filepath.Join(files, "a.txt")) || exists(filepath.Join(files, "batal.txt")) {
		t.Error("isi folder ujinya salah")
	}
}

// Folder panjang (lebih dari 260 huruf) dan akar drive tetap bisa menjadi tujuan.
func TestFileRecvPaths(t *testing.T) {
	dir := t.TempDir()
	for range 5 {
		dir = filepath.Join(dir, strings.Repeat("panjang ", 8)+"x")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newFakeFileRecv()
	defer f.abort()
	want := filepath.Join(dir, "sub", "a.txt")
	if a := f.ask(begin("a.txt", 4, "to", "dir", "dir", dir, "rel", "sub/a.txt"), "isi!", endMsg); len(a) != 1 || a[0]["path"] != want {
		t.Fatalf("folder %d huruf: %v", len(dir), a)
	}
	if s := readText(t, want); s != "isi!" {
		t.Errorf("isi %q", s)
	}
	d, err := openTarget(filepath.VolumeName(os.Getenv("SystemRoot"))+`\`, "")
	if err != nil {
		t.Fatalf("akar drive: %v", err)
	}
	d.close()

	// Windows sebelum versi 1703 menolak path sepanjang itu. Keadaannya ditiru dengan mencabut tanda yang dipasang Go saat mulai.
	const longPathAware = 0x80
	peb := windows.RtlGetCurrentPeb()
	peb.BitField &^= longPathAware
	h, limit := openDirHandle(dir, 0)
	d, err = openTargetDir(dir)
	peb.BitField |= longPathAware
	if limit == nil {
		windows.CloseHandle(h)
		t.Log("batas 260 huruf tidak bisa ditiru di sini, jadi awalan path panjang tidak terbukti")
	}
	if err != nil {
		t.Fatalf("folder %d huruf di Windows lama: %v (tanpa awalan: %v)", len(dir), err, limit)
	}
	d.close()
}

// Folder penyedia awan seperti OneDrive disamarkan Windows sebagai folder biasa, jadi file tetap diterima di sana. Bila titik
// reparse-nya diperlihatkan, folder itu ditolak seperti titik reparse lain. Folder ujinya didaftarkan lewat Cloud Files API, yang
// juga dipakai OneDrive.
func TestFileRecvCloudFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "OneDrive")
	desktop := filepath.Join(root, "Desktop")
	os.MkdirAll(desktop, 0o755)
	cld := windows.NewLazySystemDLL("cldapi.dll")
	register, unregister, convert := cld.NewProc("CfRegisterSyncRoot"), cld.NewProc("CfUnregisterSyncRoot"), cld.NewProc("CfConvertToPlaceholder")
	expose := windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlSetProcessPlaceholderCompatibilityMode")
	if err := errors.Join(register.Find(), unregister.Find(), convert.Find(), expose.Find()); err != nil {
		t.Skipf("Windows ini tidak punya Cloud Files: %v", err)
	}
	reg := struct { // CF_SYNC_REGISTRATION
		Size          uint32
		Name, Version *uint16
		RootID        uintptr
		RootIDLen     uint32
		FileID        uintptr
		FileIDLen     uint32
		Provider      windows.GUID
	}{Name: utf16("FarGrip uji"), Version: utf16("1")}
	reg.Size = uint32(unsafe.Sizeof(reg))
	pol := struct { // CF_SYNC_POLICIES
		Size                                    uint32
		Hydration, HydrationMod                 uint16
		Population, PopulationMod               uint16
		InSync, HardLink, PlaceholderManagement uint32
	}{Hydration: 3, Population: 3} // ALWAYS_FULL: semua isinya ada di disk, tidak ada yang diminta ke penyedianya
	pol.Size = uint32(unsafe.Sizeof(pol))
	if hr, _, _ := register.Call(uintptr(unsafe.Pointer(utf16(root))), uintptr(unsafe.Pointer(&reg)), uintptr(unsafe.Pointer(&pol)), 0); uint32(hr) != 0 {
		t.Skipf("folder uji tidak bisa didaftarkan sebagai folder awan: 0x%08x", uint32(hr))
	}
	defer func() {
		if hr, _, _ := unregister.Call(uintptr(unsafe.Pointer(utf16(root)))); uint32(hr) != 0 {
			t.Errorf("folder awan uji tidak bisa dilepas: 0x%08x", uint32(hr))
		}
	}()
	h, err := openDirHandle(desktop, windows.FILE_WRITE_DATA)
	if err != nil {
		t.Fatal(err)
	}
	hr, _, _ := convert.Call(uintptr(h), 0, 0, 1, 0, 0) // CF_CONVERT_FLAG_MARK_IN_SYNC
	windows.CloseHandle(h)
	t.Logf("folder uji diubah menjadi folder awan: 0x%08x", uint32(hr))
	look := func(dir string) fileFacts {
		t.Helper()
		d, err := openTargetDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer d.close()
		ff, err := d.facts()
		t.Logf("%s: %+v %v", dir, ff, err)
		return ff
	}
	f := newFakeFileRecv()
	defer f.abort()
	for _, dir := range []string{root, desktop} {
		ff := look(dir)
		if a := f.ask(begin("a.txt", 4, "to", "dir", "dir", dir), "isi!", endMsg); len(a) != 1 || a[0]["t"] != "saved" || !webMarked(filepath.Join(dir, "a.txt")) {
			t.Errorf("%s (titik reparse terlihat %v): %v", dir, ff.Reparse, a)
		}
		if a := f.ask(begin("b.txt", 4, "to", "dir", "dir", dir, "rel", "Baru/b.txt"), "is", abortMsg); len(a) != 0 || exists(filepath.Join(dir, "Baru", "b.txt")) {
			t.Errorf("%s: kiriman yang dibatalkan: %v", dir, a)
		}
	}
	old, _, _ := expose.Call(2) // PHCM_EXPOSE_PLACEHOLDERS
	defer expose.Call(uintptr(int8(old)))
	for _, dir := range []string{root, desktop} {
		if !look(dir).Reparse {
			t.Skip("folder ujinya tidak menjadi titik reparse, jadi penolakannya tidak terbukti")
		}
		if a := f.ask(begin("c.txt", 4, "to", "dir", "dir", dir), "isi!", endMsg); len(a) != 1 || !strings.Contains(fmt.Sprint(a[0]["text"]), "bukan folder biasa") || exists(filepath.Join(dir, "c.txt")) {
			t.Errorf("%s dengan titik reparse terlihat: %v", dir, a)
		}
	}
}
