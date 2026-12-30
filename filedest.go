package main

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

// denyText = kalimat penolakan untuk satu jenis permintaan file.
type denyText struct {
	system string // host SYSTEM: berjalan saat belum ada yang masuk ke Windows, atau sudah masuk tapi FarGrip belum dibuka
	view   string // sesi "lihat saja"
	off    string // "Izinkan kiriman file saat diremote" dimatikan
}

var (
	denyRecv = denyText{ // menerima file, juga yang akan ditempel
		system: "FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum bisa menerima file. Masuk ke Windows di PC itu, buka FarGrip, lalu kirim lagi.",
		view:   "PC tujuan hanya mengizinkan melihat",
		off:    "PC tujuan tidak menerima file (dimatikan di Pengaturannya)",
	}
	denyOpen = denyText{ // melihat, mengambil, dan membuat folder dari jendela Transfer file
		system: "FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi foldernya belum bisa dibuka",
		view:   "PC itu hanya mengizinkan melihat",
		off:    "PC itu tidak mengizinkan transfer file (dimatikan di Pengaturannya)",
	}
	denyPick = denyText{ // dialog pilih file di layar PC ini; kalimatnya dibaca di PC pengontrol
		system: "FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi file belum bisa diambil",
		view:   "PC itu hanya mengizinkan melihat",
		off:    "PC itu tidak mengizinkan transfer file (dimatikan di Pengaturannya)",
	}
)

// why = kalimat penolakan menurut keadaan host dan sesi; "" bila permintaannya boleh. Semua permintaan file dari pengontrol
// lewat keputusan ini.
func (t denyText) why(system, viewOnly, noFiles bool) string {
	switch {
	case system:
		return t.system
	case viewOnly:
		return t.view
	case noFiles:
		return t.off
	}
	return ""
}

// batchRe = id satu kiriman (beberapa file sekaligus) dari pengontrol; dipakai sebagai nama folder tempel.
var batchRe = regexp.MustCompile(`^[a-z0-9]{1,40}$`)

// pasteKeep = umur folder tempel sebelum dihapus (isinya hanya dipakai sampai Explorer selesai menyalin).
const pasteKeep = time.Hour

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

// cleanPasteDirs menghapus folder tempel di root yang lebih tua dari age, kecuali keep. Bila root ternyata tautan, tidak ada
// yang dihapus: isinya milik folder lain.
func cleanPasteDirs(root, keep string, age time.Duration) {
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

// removeOldDirs = bagian cleanPasteDirs sesudah foldernya diperiksa: hanya lewat r, karena path-nya bisa sudah dialihkan.
func removeOldDirs(r *os.Root, keep string, age time.Duration) {
	ents, _ := fs.ReadDir(r.FS(), ".")
	for _, e := range ents {
		if !e.IsDir() || e.Name() == keep || !batchRe.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > age {
			r.RemoveAll(e.Name())
		}
	}
}

// realFolder: p folder sungguhan di disk, bukan folder virtual File Explorer ("This PC", Recycle Bin, "::{GUID}").
func realFolder(p string) bool {
	if p == "" || strings.HasPrefix(p, "::") {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
