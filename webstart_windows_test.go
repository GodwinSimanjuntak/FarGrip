package main

import (
	"strings"
	"syscall"
	"testing"

	"github.com/jchv/go-webview2/pkg/edge"
)

// Windows mengabarkan WebView2 yang gagal dimulai lewat callback, di tengah Embed. Aplikasinya tidak boleh ikut mati: penggunanya
// membaca sebabnya.
func TestWebViewStartFails(t *testing.T) {
	const denied = 0x80070005 // E_ACCESSDENIED, 32 bit seperti yang dikirim Windows
	cb := syscall.NewCallback(func(uintptr) uintptr { return edge.NewChromium().EnvironmentCompleted(denied, nil) })
	err := startWeb(func(uintptr) bool { syscall.SyscallN(cb, 0); return true }, 0)
	if err == nil || !strings.Contains(err.Error(), "tidak bisa dimulai") {
		t.Errorf("gagal lewat callback: %v", err)
	}
	if err := startWeb(func(uintptr) bool { return false }, 0); err == nil || !strings.Contains(err.Error(), "tidak ditemukan") {
		t.Errorf("runtime tidak ada: %v", err)
	}
	if err := startWeb(func(uintptr) bool { return true }, 0); err != nil {
		t.Errorf("berhasil: %v", err)
	}
}
