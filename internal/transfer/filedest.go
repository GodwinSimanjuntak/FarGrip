package transfer

// File dari PC pengontrol langsung ke tempat tujuannya di PC ini, bukan ke folder file kiriman:
//   - diseret ke jendela sesi: masuk ke folder File Explorer / Desktop yang ada di titik lepas
//     (filedest_windows.go); di tempat lain tetap ke folder file kiriman;
//   - disalin (Ctrl+C) di PC pengontrol lalu ditempel (Ctrl+V) di sesi: disimpan dulu di folder tempel sementara,
//     lalu dimasukkan ke clipboard PC ini sebagai daftar file (CF_HDROP, efek salin), sehingga Ctrl+V di folder,
//     Desktop, atau aplikasi chat menyalinnya ke sana seperti file yang di-Ctrl+C di File Explorer.
//
// Host SYSTEM (akses tanpa pengawasan) menolak semuanya: filenya akan ditulis dengan hak SYSTEM ke folder yang bisa diubah
// atau dialihkan pengguna mana pun di PC itu.

import (
	"encoding/binary"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"
	utf16s "unicode/utf16"
)

// DenyText = kalimat penolakan untuk satu jenis permintaan file.
type DenyText struct {
	System string // host SYSTEM: berjalan saat belum ada yang masuk ke Windows, atau sudah masuk tapi FarGrip belum dibuka
	View   string // sesi "lihat saja"
	Off    string // "Izinkan kiriman file saat diremote" dimatikan
}

var (
	DenyRecv = DenyText{ // menerima file, juga yang akan ditempel
		System: "FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum bisa menerima file. Masuk ke Windows di PC itu, buka FarGrip, lalu kirim lagi.",
		View:   "PC tujuan hanya mengizinkan melihat",
		Off:    "PC tujuan tidak menerima file (dimatikan di Pengaturannya)",
	}
	DenyOpen = DenyText{ // melihat, mengambil, dan membuat folder dari jendela Transfer file
		System: "FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi foldernya belum bisa dibuka",
		View:   "PC itu hanya mengizinkan melihat",
		Off:    "PC itu tidak mengizinkan transfer file (dimatikan di Pengaturannya)",
	}
	DenyPick = DenyText{ // dialog pilih file di layar PC ini; kalimatnya dibaca di PC pengontrol
		System: "FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi file belum bisa diambil",
		View:   "PC itu hanya mengizinkan melihat",
		Off:    "PC itu tidak mengizinkan transfer file (dimatikan di Pengaturannya)",
	}
)

// Why = kalimat penolakan menurut keadaan host dan sesi; "" bila permintaannya boleh. Semua permintaan file dari pengontrol
// lewat keputusan ini.
func (t DenyText) Why(system, viewOnly, noFiles bool) string {
	switch {
	case system:
		return t.System
	case viewOnly:
		return t.View
	case noFiles:
		return t.Off
	}
	return ""
}

// BatchRe = id satu kiriman (beberapa file sekaligus) dari pengontrol; dipakai sebagai nama folder tempel.
var BatchRe = regexp.MustCompile(`^[a-z0-9]{1,40}$`)

// PasteKeep = umur folder tempel sebelum dihapus (isinya hanya dipakai sampai Explorer selesai menyalin).
const PasteKeep = time.Hour

// dropFilesData = isi format clipboard CF_HDROP: struktur DROPFILES (20 byte, path UTF-16) lalu path-path yang
// masing-masing diakhiri nol, ditutup satu nol lagi.
func dropFilesData(paths []string) []byte {
	le := binary.LittleEndian
	out := make([]byte, 20)
	le.PutUint32(out[0:], 20) // pFiles: daftar path mulai setelah struktur ini
	le.PutUint32(out[16:], 1) // fWide: UTF-16
	for _, p := range paths {
		for _, u := range utf16s.Encode([]rune(p)) {
			out = le.AppendUint16(out, u)
		}
		out = le.AppendUint16(out, 0)
	}
	return le.AppendUint16(out, 0)
}

// CleanPasteDirs menghapus folder tempel di root yang lebih tua dari age, kecuali keep. Bila root ternyata tautan, tidak ada
// yang dihapus: isinya milik folder lain.
func CleanPasteDirs(root, keep string, age time.Duration) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer r.Close()
	// OpenRoot mengikuti tautan, Lstat tidak: keduanya hanya sama bila yang terbuka memang folder bernama root
	named, err := os.Lstat(root)
	if err != nil {
		return
	}
	if opened, err := r.Stat("."); err != nil || !os.SameFile(named, opened) {
		return
	}
	removeOldDirs(r, keep, age)
}

// removeOldDirs = bagian CleanPasteDirs sesudah foldernya diperiksa: hanya lewat r, karena path-nya bisa sudah dialihkan.
func removeOldDirs(r *os.Root, keep string, age time.Duration) {
	ents, _ := fs.ReadDir(r.FS(), ".")
	for _, e := range ents {
		if !e.IsDir() || e.Name() == keep || !BatchRe.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > age {
			r.RemoveAll(e.Name())
		}
	}
}

// RealFolder: p folder sungguhan di disk, bukan folder virtual File Explorer ("This PC", Recycle Bin, "::{GUID}").
func RealFolder(p string) bool {
	if p == "" || strings.HasPrefix(p, "::") {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
