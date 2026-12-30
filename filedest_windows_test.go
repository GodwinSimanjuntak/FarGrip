//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procTestDragQueryFile = windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")
	procTestGetWindowRect = cbUser32.NewProc("GetWindowRect")
	procTestPostMessage   = cbUser32.NewProc("PostMessageW")
)

// clipboardFiles = daftar file di clipboard (CF_HDROP) dan "Preferred DropEffect", dibaca dengan API shell.
func clipboardFiles(t *testing.T) ([]string, []byte) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cbOpen(); err != nil {
		t.Fatal(err)
	}
	defer procCbClose.Call()
	h, _, _ := procCbGet.Call(cfHDROP)
	if h == 0 {
		return nil, nil
	}
	n, _, _ := procTestDragQueryFile.Call(h, 0xFFFFFFFF, 0, 0)
	var out []string
	for i := uintptr(0); i < n; i++ {
		buf := make([]uint16, 1024)
		k, _, _ := procTestDragQueryFile.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		out = append(out, windows.UTF16ToString(buf[:k]))
	}
	return out, cbBytes(cbRegister("Preferred DropEffect"))
}

// Ctrl+V file dari pengontrol: daftar file masuk ke clipboard Windows sungguhan sebagai CF_HDROP dengan efek salin,
// dan nomor clipboard-nya dicatat (tidak dikirim balik ke penonton). Menimpa isi clipboard PC yang menjalankan tes.
func TestClipboardFilesWindows(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "foto liburan ü.jpg"), filepath.Join(dir, "catatan.txt")
	os.WriteFile(a, []byte("a"), 0o644)
	os.WriteFile(b, []byte("b"), 0o644)
	h := &Host{}
	if err := h.setClipboardFiles([]string{a, b}); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := procClipSeq.Call(); h.clipSeq.Load() != uint32(r) {
		t.Fatal("nomor clipboard tidak dicatat")
	}
	got, effect := clipboardFiles(t)
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("CF_HDROP berisi %q", got)
	}
	if len(effect) < 4 || effect[0] != 1 {
		t.Fatalf("Preferred DropEffect = %v, harusnya 1 (salin)", effect)
	}
	if _, err := readClipboardImage(); err != errClipboardNoImage {
		t.Fatalf("daftar file dibaca sebagai gambar: %v", err)
	}
}

// Tujuan file: tanpa tujuan = folder file kiriman; "clip" = folder tempel (isinya yang lama dibersihkan);
// "drop" = folder di titik lepas, atau folder file kiriman bila di sana tidak ada folder; tetap per kiriman.
func TestFileDestDir(t *testing.T) {
	tempEnv(t, t.TempDir()) // bukan folder tempel FarGrip milik yang menjalankan tes ini
	recv := t.TempDir()
	h := &Host{}
	h.fileDirV.Store(recv)
	fr := &fileRecv{h: h, in: NewInput(nil, nil)}
	if d, err := fr.destDir("", "", 0, 0); err != nil || d != recv {
		t.Fatalf("tanpa tujuan: %q %v", d, err)
	}
	old := filepath.Join(pasteRoot(), "buji0lama")
	os.MkdirAll(old, 0o755)
	tm := time.Now().Add(-2 * pasteKeep)
	os.Chtimes(old, tm, tm)
	d, err := fr.destDir("clip", "buji1", 0, 0)
	if err != nil || d != pasteRoot() {
		t.Fatalf("clip: %q %v", d, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("folder tempel lama tidak dibersihkan")
	}
	for _, c := range [][2]string{{"clip", "../luar"}, {"clip", ""}, {"entah", "buji2"}} {
		if _, err := fr.destDir(c[0], c[1], 0, 0); err == nil {
			t.Errorf("tujuan %q batch %q diterima", c[0], c[1])
		}
	}
	d1, err := fr.destDir("drop", "buji3", 0.5, 0.5)
	if err != nil || (d1 != recv && !realFolder(d1)) {
		t.Fatalf("drop: %q %v", d1, err)
	}
	if d2, _ := fr.destDir("drop", "buji3", 0.01, 0.01); d2 != d1 {
		t.Fatalf("file kedua kiriman yang sama pindah folder: %q lalu %q", d1, d2)
	}
}

// Folder jendela File Explorer sungguhan terbaca (termasuk tab yang aktif di Windows 11), juga lewat titik di
// jendelanya. Butuh desktop dengan File Explorer; di mesin tanpa itu tes dilewati dengan alasannya.
func TestExplorerFolderWindows(t *testing.T) {
	dir := t.TempDir()
	want, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("explorer.exe", dir).Start(); err != nil {
		t.Skipf("explorer.exe tidak bisa dijalankan: %v", err)
	}
	cls, _ := windows.UTF16PtrFromString("CabinetWClass")
	var found uintptr
	var seen []string
	windowsSeen := false
	end := time.Now().Add(20 * time.Second)
	for ; found == 0 && time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		seen = seen[:0]
		for h := uintptr(0); ; {
			h, _, _ = procFdFindWindowEx.Call(0, h, uintptr(unsafe.Pointer(cls)), 0)
			if h == 0 {
				break
			}
			windowsSeen = true
			p, err := explorerFolder(h)
			seen = append(seen, p)
			if err != nil {
				t.Logf("explorerFolder: %v", err)
				continue
			}
			if st, err := os.Stat(p); err == nil && os.SameFile(st, want) {
				found = h
				break
			}
		}
	}
	if !windowsSeen {
		t.Skip("jendela File Explorer tidak muncul (mesin tanpa desktop / shell)")
	}
	if found == 0 {
		t.Fatalf("folder %s tidak ditemukan di jendela Explorer mana pun; terbaca: %q", dir, seen)
	}
	defer procTestPostMessage.Call(found, 0x10, 0, 0) // WM_CLOSE
	// File Explorer yang baru dibuka di mesin sibuk bisa belum menjawab, jadi ditanya lagi sampai batas waktu yang sama
	for {
		var r rect
		procTestGetWindowRect.Call(found, uintptr(unsafe.Pointer(&r)))
		cx, cy := (r.L+r.R)/2, (r.T+r.B)/2
		if windowAt(cx, cy) != found {
			t.Logf("titik tengah jendela Explorer tertutup jendela lain; folderAtPoint tidak dicek")
			return
		}
		p, err := folderAtPoint(cx, cy)
		if st, e := os.Stat(p); err == nil && e == nil && os.SameFile(st, want) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("folderAtPoint = %q, %v; harusnya %s", p, err, dir)
		}
		t.Logf("folderAtPoint = %q, %v; ditanya lagi", p, err)
		time.Sleep(300 * time.Millisecond)
	}
}
