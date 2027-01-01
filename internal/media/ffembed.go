package media

// Exe portable (FarGrip-portable.exe, build tag ffembed): ffmpeg.exe ikut di dalam exe, terkompres gzip, dan
// dibongkar sekali saat pertama dibutuhkan (folder data aplikasi; untuk layanan: Program Files). Hasil bongkaran
// dicek SHA-256, ditulis ke berkas sementara lalu di-rename (tidak pernah setengah jadi), dan dilewati bila salinan
// yang sama sudah ada. Isi gzip dan hash-nya: ffembed_windows.go; build biasa: ffembed_none.go (kosong).

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// HasEmbeddedFFmpeg: exe ini membawa ffmpeg sendiri (exe portable).
func HasEmbeddedFFmpeg() bool { return len(FfmpegEmbedded) > 0 }

// gzipSize = ukuran berkas asli menurut trailer gzip (ISIZE = ukuran mod 2^32; ffmpeg.exe jauh di bawah 4 GB).
func gzipSize(gz []byte) int64 {
	if len(gz) < 18 {
		return -1
	}
	return int64(binary.LittleEndian.Uint32(gz[len(gz)-4:]))
}

// ExtractFFmpeg memastikan dir/ffmpeg.exe berisi gz yang sudah dibongkar, dengan SHA-256 sum (hex).
func ExtractFFmpeg(gz []byte, sum, dir string) (string, error) {
	return unpackExe(gz, sum, dir, "ffmpeg.exe")
}

// unpackExe memastikan dir/name berisi gz yang sudah dibongkar, dengan SHA-256 sum (hex). Penanda dir/name.sha256 mencatat salinan yang
// sudah dibongkar dan dicek, jadi saat aplikasi mulai cukup penanda + ukuran yang dibaca, bukan meng-hash 100 MB tiap kali. Berkas lain
// dengan nama itu (mis. hasil unduhan) diganti.
func unpackExe(gz []byte, sum, dir, name string) (string, error) {
	sum = strings.ToLower(strings.TrimSpace(sum))
	if len(gz) == 0 || len(sum) != 64 {
		return "", errors.New("exe ini tidak membawa " + name)
	}
	dst := filepath.Join(dir, name)
	mark := dst + ".sha256"
	if b, err := os.ReadFile(mark); err == nil && strings.TrimSpace(string(b)) == sum {
		if st, err := os.Stat(dst); err == nil && st.Mode().IsRegular() && st.Size() == gzipSize(gz) {
			return dst, nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return "", fmt.Errorf("%s di dalam exe rusak: %w", name, err)
	}
	tmp, err := os.CreateTemp(dir, name+"-*.part")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // sisa bila gagal; setelah rename berhasil namanya sudah tidak ada
	h := sha256.New()
	// gzip.Reader juga memeriksa CRC32 dan ukuran di akhir aliran
	if _, err := io.Copy(io.MultiWriter(tmp, h), zr); err != nil {
		tmp.Close()
		return "", fmt.Errorf("bongkar %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return "", fmt.Errorf("%s di dalam exe tidak cocok (sha256 %s, harusnya %s)", name, got, sum)
	}
	os.Remove(mark) // penanda lama tidak boleh menunjuk berkas yang sedang diganti
	if err := os.Rename(tmp.Name(), dst); err != nil {
		// mis. yang lama sedang dipakai aplikasi lain: biarkan, coba lagi saat mulai berikutnya
		return "", fmt.Errorf("pasang %s: %w", name, err)
	}
	if err := os.WriteFile(mark, []byte(sum+"\n"), 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
