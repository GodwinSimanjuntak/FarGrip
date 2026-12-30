package service

import (
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// pipeClientSID membaca pengguna Windows dari proses di ujung lain pipa (di sini proses tes sendiri).
func TestPipeClientSID(t *testing.T) {
	name := `\\.\pipe\fargrip-uji-` + common.RandHex(6)
	h, err := windows.CreateNamedPipe(winapi.Utf16(name), 0x3, 0x8, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	client := make(chan windows.Handle, 1)
	go func() {
		c, err := windows.CreateFile(winapi.Utf16(name), windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			client <- windows.InvalidHandle
			return
		}
		client <- c
	}()
	if err := windows.ConnectNamedPipe(h, nil); err != nil && err != windows.ERROR_PIPE_CONNECTED {
		t.Fatal(err)
	}
	c := <-client
	if c == windows.InvalidHandle {
		t.Fatal("klien pipa gagal tersambung")
	}
	defer windows.CloseHandle(c)
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pipeClientSID(h), u.User.Sid.String(); got != want || !strings.HasPrefix(got, "S-1-") {
		t.Fatalf("SID klien %q, harusnya %q", got, want)
	}
}
