//go:build windows && ffembed

package media

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fargrip/internal/common"
)

// Exe portable di Windows sungguhan (CI menanam data uji di ffembed/): ffmpeg bawaan exe dibongkar ke
// %LOCALAPPDATA%\FarGrip\ffmpeg lewat jalur yang dipakai aplikasi (FindFFmpeg), isinya cocok dengan hash tertanam.
func TestEmbeddedFFmpegWindows(t *testing.T) {
	if !HasEmbeddedFFmpeg() {
		t.Fatal("build tag ffembed tanpa data")
	}
	local := t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	want := filepath.Join(local, common.AppName, "ffmpeg", "ffmpeg.exe")
	if p := FindFFmpeg(""); p != want {
		t.Fatalf("findFFmpeg = %q, harusnya %q", p, want)
	}
	b, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if s := sha256.Sum256(b); hex.EncodeToString(s[:]) != strings.TrimSpace(FfmpegEmbeddedSHA) {
		t.Fatal("isi ffmpeg.exe tidak cocok dengan hash tertanam")
	}
	if m, _ := filepath.Glob(filepath.Join(local, common.AppName, "ffmpeg", "*.part")); len(m) > 0 {
		t.Fatalf("berkas sementara tertinggal: %v", m)
	}
	// panggilan berikutnya (mis. audio, layanan) memakai salinan yang sama tanpa membongkar ulang
	if p := FindFFmpeg(""); p != want {
		t.Fatalf("panggilan kedua: %q", p)
	}
}
