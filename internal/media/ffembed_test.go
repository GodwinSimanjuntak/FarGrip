package media

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Write(b)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// tidak ada berkas sementara yang tertinggal di dir
func noParts(t *testing.T, dir string) {
	t.Helper()
	if m, _ := filepath.Glob(filepath.Join(dir, "*.part")); len(m) > 0 {
		t.Fatalf("berkas sementara tertinggal: %v", m)
	}
}

func TestExtractFFmpeg(t *testing.T) {
	exe := make([]byte, 3<<20+123)
	rand.Read(exe)
	gz, sum := gzipped(t, exe), sha(exe)
	dir := filepath.Join(t.TempDir(), "ffmpeg") // belum ada: dibuat

	p, err := ExtractFFmpeg(gz, " "+strings.ToUpper(sum)+"\n", dir) // hash dari berkas: spasi / huruf besar diterima
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); p != filepath.Join(dir, "ffmpeg.exe") || !bytes.Equal(got, exe) {
		t.Fatalf("isi ffmpeg.exe salah (%s)", p)
	}
	if m, _ := os.ReadFile(p + ".sha256"); strings.TrimSpace(string(m)) != sum {
		t.Fatalf("penanda: %q", m)
	}
	noParts(t, dir)

	// mulai berikutnya: penanda + ukuran cocok, tidak dibongkar ulang
	old := time.Now().Add(-time.Hour).Truncate(time.Second) // NTFS menyimpan waktu per 100 ns
	os.Chtimes(p, old, old)
	if _, err := ExtractFFmpeg(gz, sum, dir); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(p); !st.ModTime().Equal(old) {
		t.Fatal("salinan yang sama dibongkar ulang tiap mulai")
	}

	// berkas terpotong (ukuran beda) atau penanda hilang: dibongkar ulang
	os.WriteFile(p, exe[:1000], 0o644)
	if _, err := ExtractFFmpeg(gz, sum, dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, exe) {
		t.Fatal("ffmpeg.exe terpotong tidak diperbaiki")
	}
	os.Remove(p + ".sha256")
	os.WriteFile(p, bytes.Repeat([]byte{1}, len(exe)), 0o644) // ffmpeg lain (mis. hasil unduhan) seukuran
	if _, err := ExtractFFmpeg(gz, sum, dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, exe) {
		t.Fatal("ffmpeg.exe lain tanpa penanda tidak diganti")
	}
	noParts(t, dir)
}

func TestExtractFFmpegRejects(t *testing.T) {
	exe := make([]byte, 1<<20)
	rand.Read(exe)
	gz, sum := gzipped(t, exe), sha(exe)

	cases := map[string]struct {
		gz  []byte
		sum string
	}{
		"exe tanpa ffmpeg": {nil, ""},
		"hash kosong":      {gz, ""},
		"hash lain":        {gz, sha([]byte("lain"))},
		"gzip rusak":       {append(append(append([]byte{}, gz[:len(gz)/2]...), gz[len(gz)/2]^0xff), gz[len(gz)/2+1:]...), sum},
		"gzip terpotong":   {gz[:len(gz)-100], sum},
		"bukan gzip":       {[]byte("MZ bukan gzip sama sekali, cukup panjang"), sum},
	}
	for name, c := range cases {
		dir := t.TempDir()
		lama := []byte("ffmpeg lama yang masih jalan")
		os.WriteFile(filepath.Join(dir, "ffmpeg.exe"), lama, 0o644)
		if _, err := ExtractFFmpeg(c.gz, c.sum, dir); err == nil {
			t.Errorf("%s: diterima", name)
		}
		// berkas lama tidak tersentuh, tidak ada penanda, tidak ada sisa berkas sementara
		if got, _ := os.ReadFile(filepath.Join(dir, "ffmpeg.exe")); !bytes.Equal(got, lama) {
			t.Errorf("%s: ffmpeg.exe lama tertimpa", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "ffmpeg.exe.sha256")); err == nil {
			t.Errorf("%s: penanda ditulis", name)
		}
		noParts(t, dir)
	}
}

func TestGzipSize(t *testing.T) {
	for _, n := range []int{0, 1, 70000, 5 << 20} {
		if got := gzipSize(gzipped(t, make([]byte, n))); got != int64(n) {
			t.Errorf("%d byte: %d", n, got)
		}
	}
	if gzipSize([]byte("pendek")) != -1 {
		t.Error("data pendek")
	}
}
