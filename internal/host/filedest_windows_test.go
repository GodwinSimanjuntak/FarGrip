//go:build windows

package host

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/input"
	"fargrip/internal/transfer"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	procTestDragQueryFile = windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")
)

// clipboardFiles = daftar file di clipboard (CF_HDROP) dan "Preferred DropEffect", dibaca dengan API shell.
func clipboardFiles(t *testing.T) ([]string, []byte) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := input.CbOpen(); err != nil {
		t.Fatal(err)
	}
	defer input.ProcCbClose.Call()
	h, _, _ := input.ProcCbGet.Call(transfer.CfHDROP)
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
	return out, input.CbBytes(input.CbRegister("Preferred DropEffect"))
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
	if r, _, _ := winapi.ProcClipSeq.Call(); h.clipSeq.Load() != uint32(r) {
		t.Fatal("nomor clipboard tidak dicatat")
	}
	got, effect := clipboardFiles(t)
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("CF_HDROP berisi %q", got)
	}
	if len(effect) < 4 || effect[0] != 1 {
		t.Fatalf("Preferred DropEffect = %v, harusnya 1 (salin)", effect)
	}
	if _, err := input.ReadClipboardImage(); err != input.ErrClipboardNoImage {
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
	fr := &FileRecv{H: h, In: input.NewInput(nil, nil)}
	if d, err := fr.destDir("", "", 0, 0); err != nil || d != recv {
		t.Fatalf("tanpa tujuan: %q %v", d, err)
	}
	old := filepath.Join(transfer.PasteRoot(), "buji0lama")
	os.MkdirAll(old, 0o755)
	tm := time.Now().Add(-2 * transfer.PasteKeep)
	os.Chtimes(old, tm, tm)
	d, err := fr.destDir("clip", "buji1", 0, 0)
	if err != nil || d != transfer.PasteRoot() {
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
	if err != nil || (d1 != recv && !transfer.RealFolder(d1)) {
		t.Fatalf("drop: %q %v", d1, err)
	}
	if d2, _ := fr.destDir("drop", "buji3", 0.01, 0.01); d2 != d1 {
		t.Fatalf("file kedua kiriman yang sama pindah folder: %q lalu %q", d1, d2)
	}
}
