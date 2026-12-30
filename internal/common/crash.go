package common

import (
	"bytes"
	"io"
	"os"
	"strings"
)

// CrashDir = folder berkas crash (SafeDir di svcdir_windows.go; tes memakai tiruan). Berkas yang tidak dipercaya
// (tautan, milik orang lain) ditolak oleh semua caranya: tidak dibaca, tidak dipindah, tidak dihapus.
type CrashDir interface {
	Names() []string
	Size(name string) (int64, error)             // gagal seketika bila berkasnya sedang ditahan program lain
	Read(name string, max int64) ([]byte, error) // paling banyak max byte pertama
	Rename(from, to string) error                // gagal selama berkasnya dipegang proses yang masih jalan
	Remove(name string) error                    // sama
	OpenCrash(role string) (*os.File, error)     // berkas crash proses ini
	Dup() CrashDir                               // folder yang sama, ditutup sendiri
	Close()
}

func TailFile(f *os.File, max int64) string {
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	off := st.Size() - max
	if off < 0 {
		off = 0
	}
	f.Seek(off, io.SeekStart)
	b, _ := io.ReadAll(io.LimitReader(f, max))
	if off > 0 {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	return strings.ToValidUTF8(string(b), "�")
}
