package testkit

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func WaitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("menunggu: %s", what)
		}
	}
}

const PipePrefixForTest = `\\.\pipe\fargrip-uji-`

// SetVar mengganti satu variabel paket selama tes ini.
func SetVar[T any](t *testing.T, v *T, x T) {
	t.Helper()
	old := *v
	*v = x
	t.Cleanup(func() { *v = old })
}

func MySession(t *testing.T) uint32 {
	t.Helper()
	var s uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Within menggagalkan tes bila fn tidak selesai dalam 10 detik: yang diuji di sini kalau salah justru menggantung.
func Within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: menggantung", what)
	}
}

func Denied(err error) bool { return errors.Is(err, windows.ERROR_ACCESS_DENIED) }

func WaitUntil(what string, t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("tidak terjadi dalam 10 detik: %s", what)
		}
	}
}

// CopyToken = salinan tok untuk menjalankan proses, seperti yang diberikan WTSQueryUserToken.
func CopyToken(t *testing.T, tok windows.Token) (dup windows.Token) {
	t.Helper()
	if err := windows.DuplicateTokenEx(tok, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification, windows.TokenPrimary, &dup); err != nil {
		t.Error(err)
	}
	return dup
}

// OwnToken = token proses tes ini, dengan semua haknya.
func OwnToken(t *testing.T) (tok windows.Token) {
	t.Helper()
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &tok); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tok.Close() })
	return tok
}

// CopyForTest = salinan exe tes ini di folder sementaranya sendiri, untuk proses yang bisa hidup lebih lama dari tesnya
// atau menukar exe-nya sendiri. Foldernya dihapus sesudah prosesnya berakhir.
func CopyForTest(t *testing.T, name string) (dir, exe string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-uji")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(200 * time.Millisecond)
		}
	})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(dir, name)
	CopyTo(t, self, exe)
	return dir, exe
}

// CopyTo menyalin isi berkas saja. CopyFile menjaga salinannya sampai proses ini berakhir.
func CopyTo(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err == nil {
		err = os.WriteFile(dst, b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Sleeper = proses Windows biasa yang hidup sampai dihentikan (paling lama semenit), beserta handle-nya dengan hak rights.
func Sleeper(t *testing.T, rights uint32) (*exec.Cmd, windows.Handle) {
	t.Helper()
	p := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "ping.exe"), "-n", "60", "127.0.0.1")
	if err := p.Start(); err != nil {
		t.Skipf("ping.exe tidak bisa dijalankan: %v", err)
	}
	h, err := windows.OpenProcess(rights, false, uint32(p.Process.Pid))
	t.Cleanup(func() {
		p.Process.Kill()
		p.Wait()
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, h
}

// MustHold menahan p dengan cara hold. Diulang sebentar: antivirus biasa memeriksa berkas yang baru dibuat atau dijalankan.
func MustHold(t *testing.T, p string, hold func(string) (func(), error)) (release func()) {
	t.Helper()
	for i := 0; ; i++ {
		release, err := hold(p)
		if err == nil {
			return release
		}
		if i == 100 {
			t.Fatalf("%s tidak bisa ditahan: %v", filepath.Base(p), err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
