package transfer

// Transfer file dua panel (jendela "Transfer file" di sesi): isi folder, isi folder beserta subfolder (kirim folder
// utuh), dan file tujuan yang dibuat dengan aman dari nama / path relatif kiriman pihak lain. Dipakai host (kanal
// file sesi) dan aplikasi pengontrol (API file lokal, fslocal.go).
//
// Path folder tujuan hanya diartikan sekali, saat foldernya dibuka (OpenTarget). Subfolder dan file dibuat di dalam folder
// yang terbuka itu, lalu file-nya diberi tanda atau dihapus lewat file yang masih terbuka. Program lain bisa mengalihkan
// path-nya di tengah kiriman, mis. mengganti folder di atasnya dengan junction; kalau penghapusan memakai path lagi, file lain
// yang bernama sama di tempat baru itulah yang hilang.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"fargrip/internal/winapi"
)

// fsEntry = satu isi folder di panel.
type fsEntry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir,omitempty"`
	Size  int64  `json:"size,omitempty"`
	Mtime int64  `json:"mtime,omitempty"` // milidetik Unix
}

// fsPlace = tempat awal panel: drive dan folder umum.
type fsPlace struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"` // "drive" | "place"
}

// walkEntry = satu isi folder yang dikirim utuh. Rel diawali nama folder itu sendiri, pemisah "/".
type walkEntry struct {
	Rel  string `json:"rel"`
	Dir  bool   `json:"dir,omitempty"`
	Size int64  `json:"size,omitempty"`
}

const (
	fsListMax  = 5000  // isi folder yang ditampilkan
	fsWalkMax  = 20000 // isi folder (file + subfolder) yang bisa dikirim utuh
	fsDepthMax = 64
	FsPage     = 400 // isi per pesan kanal file (pesan WebRTC dibatasi ±256 KB)
)

var errBadRel = errors.New("nama / path file tidak valid")

func SafeName(n string) string {
	n = filepath.Base(strings.ReplaceAll(n, "\\", "/"))
	n = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, n)
	n = shortName(strings.Trim(n, ". "))
	if n == "" {
		n = "file"
	}
	// Nama perangkat DOS, juga dengan beberapa ekstensi ("NUL.tar.gz") atau spasi sebelum titik. File dibuat relatif ke handle
	// foldernya, jadi Windows tidak menolak nama ini saat dibuat, tapi File Explorer di Windows 10 tidak bisa membuka atau
	// menghapus file-nya. Diperiksa sesudah dipotong: "NUL", 200 spasi, lalu "x" baru menjadi "NUL" di sana.
	stem, _, _ := strings.Cut(strings.ToUpper(n), ".")
	switch strings.TrimRight(stem, " ") {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "COM¹", "COM²", "COM³",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9", "LPT¹", "LPT²", "LPT³":
		n = shortName("_" + n)
	}
	return n
}

// shortName memotong nama yang lebih dari 200 byte; ekstensinya dipertahankan. Titik dan spasi di ujung potongannya dibuang:
// program Windows biasa tidak bisa membuka nama seperti itu.
func shortName(n string) string {
	if len(n) <= 200 {
		return n
	}
	ext := filepath.Ext(n)
	if len(ext) > 20 {
		ext = ""
	}
	cut := 200 - len(ext)
	for cut > 0 && !utf8.RuneStart(n[cut]) { // jangan memotong di tengah huruf
		cut--
	}
	return strings.TrimRight(n[:cut]+ext, ". ")
}

// safeRel membersihkan path relatif kiriman pihak lain (folder yang dikirim utuh): pemisah "/" atau "\", tiap
// bagian lewat SafeName; path absolut, huruf drive, bagian kosong, "." dan ".." ditolak.
func safeRel(rel string) (string, error) {
	rel = strings.ReplaceAll(rel, "\\", "/")
	if rel == "" || strings.HasPrefix(rel, "/") || (len(rel) >= 2 && rel[1] == ':') {
		return "", errBadRel
	}
	parts := strings.Split(rel, "/")
	if len(parts) > fsDepthMax {
		return "", errBadRel
	}
	for i, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", errBadRel
		}
		parts[i] = SafeName(p)
	}
	return filepath.Join(parts...), nil
}

// TargetDir = folder tujuan yang sedang terbuka (fsops_windows.go; di sistem lain hanya untuk tes, fsops_other.go).
type TargetDir interface {
	Facts() (winapi.FileFacts, error)
	// sub = subfolder, dibuat bila belum ada. Tautan terbuka sebagai tautannya sendiri; takenErr bila namanya dipakai file.
	Sub(name string) (TargetDir, error)
	Make(name string) (targetFile, error) // file baru; galat os.IsExist bila namanya sudah dipakai
	Shut()
}

// targetFile = file baru di folder tujuan.
type targetFile interface {
	io.WriteCloser
	MarkWeb()      // tanda "dari internet", seperti unduhan browser
	Remove() error // menghapus file ini sendiri, apa pun yang sekarang memakai path-nya
}

// OpenDir membuka satu folder tujuan. Tes menggantinya untuk mengalihkan path-nya tepat sesudah folder itu diperiksa.
var OpenDir = OpenTargetDir

// OpenTarget membuka folder dir lalu sub di dalamnya, satu nama demi satu nama; subfolder yang belum ada dibuat. Folder di
// atas dir tidak diperiksa: orang memindahkan folder penggunanya ke disk lain dengan junction.
func OpenTarget(dir, sub string) (TargetDir, error) {
	d, err := OpenDir(dir)
	if err != nil {
		return nil, err
	}
	return enterTarget(d, filepath.Base(dir), strings.FieldsFunc(sub, func(r rune) bool { return r == filepath.Separator }))
}

// enterTarget masuk dari d (bernama name) ke subfolder sub. Hanya folder terakhir yang tetap terbuka.
func enterTarget(d TargetDir, name string, sub []string) (TargetDir, error) {
	for {
		f, err := d.Facts()
		if err == nil {
			err = f.TargetProblem(name)
		}
		if err != nil {
			d.Shut()
			return nil, err
		}
		if len(sub) == 0 {
			return d, nil
		}
		name = sub[0]
		next, err := d.Sub(name)
		d.Shut()
		if err != nil {
			return nil, err
		}
		d, sub = next, sub[1:]
	}
}

// takenErr = galat untuk subfolder yang namanya sudah dipakai sebuah file.
func takenErr(name string) error {
	return fmt.Errorf(`nama "%s" di folder itu sudah dipakai sebuah file`, name)
}

// longPath = p yang boleh lebih dari 260 huruf (untuk folder 248). Windows sebelum versi 1703 hanya menerimanya dengan awalan ini.
func longPath(p string) string {
	switch {
	case len(p) < 248 || strings.HasPrefix(p, `\\?\`):
		return p
	case strings.HasPrefix(p, `\\`): // folder jaringan
		return `\\?\UNC` + p[1:]
	}
	return `\\?\` + p
}

// CreateUnique membuat file baru dir/rel berukuran size (subfolder dibuat bila perlu). File yang sudah ada tidak pernah
// ditimpa: namanya diberi " (1)", " (2)", ...
func CreateUnique(dir, rel string, size int64) (*Incoming, error) {
	r, err := safeRel(rel)
	if err != nil {
		return nil, err
	}
	sub, name := filepath.Split(r)
	d, err := OpenTarget(dir, sub)
	if err != nil {
		return nil, err
	}
	defer d.Shut()
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		if i > 0 {
			name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		f, err := d.Make(name)
		if err == nil {
			return &Incoming{F: f, Path: filepath.Join(dir, sub, name), Size: size}, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
	}
	return nil, errors.New("terlalu banyak file bernama sama")
}

// MakeFolder membuat folder dir/rel beserta folder di antaranya; yang sudah ada dibiarkan. Hasilnya path folder itu.
func MakeFolder(dir, rel string) (string, error) {
	r, err := safeRel(rel)
	if err != nil {
		return "", err
	}
	d, err := OpenTarget(dir, r)
	if err != nil {
		return "", err
	}
	d.Shut()
	return filepath.Join(dir, r), nil
}

// Incoming = satu file yang sedang diterima, dari dibuat sampai disimpan atau dibuang.
type Incoming struct {
	F         targetFile
	Path      string // untuk ditampilkan
	Size, got int64
}

func (in *Incoming) Write(b []byte) error {
	if in.got+int64(len(b)) > in.Size { // cegah disk penuh
		return errors.New("isi file melebihi ukurannya")
	}
	if _, err := in.F.Write(b); err != nil {
		return err
	}
	in.got += int64(len(b))
	return nil
}

// Close mengakhiri penerimaan. File yang isinya lengkap disimpan dan diberi tanda "dari internet"; yang batal (keep false)
// atau kurang dihapus.
func (in *Incoming) Close(keep bool) (saved bool) {
	saved = keep && in.got == in.Size
	if saved {
		in.F.MarkWeb()
	} else if err := in.F.Remove(); err != nil {
		log.Printf("file yang batal diterima tidak bisa dihapus (%s): %v", in.Path, err)
	}
	in.F.Close()
	return saved
}

// FsErrText = galat berkas dalam bahasa awam.
func FsErrText(err error) string {
	switch {
	case os.IsPermission(err):
		return "Akses ditolak"
	case os.IsNotExist(err):
		return "Folder / file tidak ditemukan"
	}
	return err.Error()
}

// AbsDir: p path absolut ke folder yang ada.
func AbsDir(p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", errors.New("folder tidak valid")
	}
	p = filepath.Clean(p)
	if !RealFolder(p) {
		return "", errors.New("folder tidak ditemukan")
	}
	return p, nil
}

// FsParent = folder di atas p; "" di akar drive (panel kembali ke daftar drive).
func FsParent(p string) string {
	d := filepath.Dir(p)
	if d == p {
		return ""
	}
	return d
}

// ListDir = isi folder p untuk panel: folder dulu lalu file, urut nama; file tersembunyi tidak ditampilkan;
// tautan ditampilkan sesuai tujuannya. more = ada lebih dari fsListMax isi.
func ListDir(p string) ([]fsEntry, bool, error) {
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, false, err
	}
	out := make([]fsEntry, 0, min(len(ents), fsListMax))
	more := false
	for _, e := range ents {
		info, err := e.Info()
		if err != nil || hiddenEntry(e.Name(), info) {
			continue
		}
		if linkEntry(info) {
			if info, err = os.Stat(filepath.Join(p, e.Name())); err != nil {
				continue
			}
		}
		if len(out) == fsListMax {
			more = true
			break
		}
		ent := fsEntry{Name: e.Name(), Dir: info.IsDir(), Mtime: info.ModTime().UnixMilli()}
		if !ent.Dir {
			ent.Size = info.Size()
		}
		out = append(out, ent)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, more, nil
}

// WalkFiles = isi folder root beserta subfolder, untuk dikirim utuh (Rel diawali nama root). Tautan / junction
// tidak diikuti (bisa berputar). Subfolder yang tidak bisa dibaca dilewati dan dihitung di skipped.
func WalkFiles(root string) (files []walkEntry, size int64, skipped int, err error) {
	st, err := os.Stat(root)
	if err != nil {
		return nil, 0, 0, err
	}
	base := filepath.Base(filepath.Clean(root))
	if !st.IsDir() || base == "." || base == string(filepath.Separator) || strings.HasSuffix(base, ":") ||
		strings.HasSuffix(base, `\`) {
		return nil, 0, 0, errors.New("pilih folder (bukan drive) untuk dikirim utuh")
	}
	files = []walkEntry{{Rel: base, Dir: true}}
	var walk func(dir, rel string, depth int) error
	walk = func(dir, rel string, depth int) error {
		if depth > fsDepthMax {
			return errors.New("folder terlalu dalam")
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			if depth == 1 {
				return err
			}
			skipped++
			return nil
		}
		for _, e := range ents {
			info, err := e.Info()
			if err != nil || linkEntry(info) {
				continue
			}
			if len(files) >= fsWalkMax {
				return fmt.Errorf("folder berisi lebih dari %d file", fsWalkMax)
			}
			r := rel + "/" + e.Name()
			if info.IsDir() {
				files = append(files, walkEntry{Rel: r, Dir: true})
				if err := walk(filepath.Join(dir, e.Name()), r, depth+1); err != nil {
					return err
				}
				continue
			}
			files = append(files, walkEntry{Rel: r, Size: info.Size()})
			size += info.Size()
		}
		return nil
	}
	if err := walk(root, base, 1); err != nil {
		return nil, 0, 0, err
	}
	return files, size, skipped, nil
}
