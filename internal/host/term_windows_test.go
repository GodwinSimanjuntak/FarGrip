package host

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Pseudo console sungguhan: perintah jalan, keluarannya (VT) terbaca sampai habis, kode keluar diteruskan, dan
// ukuran bisa diubah selama jalan.
func TestTermConPTY(t *testing.T) {
	cmd := filepath.Join(os.Getenv("SystemRoot"), `System32\cmd.exe`)
	p, err := startTerm(`"`+cmd+`" /c echo halo-terminal & exit 7`, 80, 25, 0)
	if err != nil {
		t.Fatalf("pseudo console: %v", err)
	}
	p.resize(100, 30)
	go func() { <-p.done; p.close() }()
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(p.out); done <- string(b) }()
	select {
	case out := <-done:
		if !strings.Contains(out, "halo-terminal") {
			t.Fatalf("keluaran tidak berisi teks perintah: %q", out)
		}
	case <-time.After(15 * time.Second):
		p.close()
		t.Fatal("keluaran tidak selesai dalam 15 detik")
	}
	if code := p.exitCode(); code != 7 {
		t.Fatalf("kode keluar %d, harusnya 7", code)
	}
}

// Shell yang masih jalan dihentikan saat sesi ditutup, dan pembaca keluarannya selesai (tidak menggantung).
func TestTermCloseStopsShell(t *testing.T) {
	p, err := startTerm(termShell(), 80, 25, 0)
	if err != nil {
		t.Fatalf("pseudo console: %v", err)
	}
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, p.out); close(done) }()
	time.Sleep(500 * time.Millisecond)
	p.close()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("keluaran tidak berakhir setelah terminal ditutup")
	}
}
