package testkit

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Background menjalankan fn di goroutine lain; hasilnya ditutup saat fn selesai.
func Background(fn func()) chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	return done
}

// Soon menunggu done, paling lama 10 detik.
func Soon(t *testing.T, done chan struct{}, late string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(late)
	}
}

// WaitFor menunggu sampai ok, paling lama 20 detik.
func WaitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("menunggu: %s", what)
		}
	}
}

// WaitEmpty menunggu sampai folder dir kosong, paling lama 10 detik.
func WaitEmpty(t *testing.T, dir, late string) {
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

// Tree membuat berkas-berkas di folder root; nama yang diakhiri "/" = folder kosong.
func Tree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for n, body := range files {
		p := filepath.Join(root, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
