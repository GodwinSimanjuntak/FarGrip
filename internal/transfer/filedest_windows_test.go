package transfer

import (
	"os"
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/input"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	procTestGetWindowRect = input.CbUser32.NewProc("GetWindowRect")
	procTestPostMessage   = input.CbUser32.NewProc("PostMessageW")
)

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
			h, _, _ = ProcFdFindWindowEx.Call(0, h, uintptr(unsafe.Pointer(cls)), 0)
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
		var r winapi.Rect
		procTestGetWindowRect.Call(found, uintptr(unsafe.Pointer(&r)))
		cx, cy := (r.L+r.R)/2, (r.T+r.B)/2
		if WindowAt(cx, cy) != found {
			t.Logf("titik tengah jendela Explorer tertutup jendela lain; folderAtPoint tidak dicek")
			return
		}
		p, err := FolderAtPoint(cx, cy)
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
