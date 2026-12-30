//go:build windows

package transfer

import (
	"os"
	"path/filepath"
	"syscall"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

func fileAttrs(info os.FileInfo) uint32 {
	if d, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return d.FileAttributes
	}
	return 0
}

// hiddenEntry: file / folder tersembunyi (seperti tampilan bawaan File Explorer).
func hiddenEntry(_ string, info os.FileInfo) bool {
	return fileAttrs(info)&windows.FILE_ATTRIBUTE_HIDDEN != 0
}

// linkEntry: tautan simbolik atau junction (folder yang menunjuk ke tempat lain). Tidak diikuti saat mengirim
// folder utuh (bisa berputar, mis. "Application Data"). File OneDrive yang belum diunduh bukan tautan.
func linkEntry(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && fileAttrs(info)&windows.FILE_ATTRIBUTE_DIRECTORY != 0)
}

// FsRoots = tempat awal panel: folder umum pengguna lalu semua drive.
func FsRoots() []fsPlace {
	var out []fsPlace
	for _, k := range []struct {
		name string
		id   *windows.KNOWNFOLDERID
	}{
		{"Desktop", windows.FOLDERID_Desktop}, {"Dokumen", windows.FOLDERID_Documents}, {"Unduhan", windows.FOLDERID_Downloads},
		{"Gambar", windows.FOLDERID_Pictures}, {"Video", windows.FOLDERID_Videos}, {"Musik", windows.FOLDERID_Music},
	} {
		if p, err := windows.KnownFolderPath(k.id, 0); err == nil && RealFolder(p) {
			out = append(out, fsPlace{Name: k.name, Path: p, Kind: "place"})
		}
	}
	if h, err := os.UserHomeDir(); err == nil && RealFolder(h) {
		out = append(out, fsPlace{Name: filepath.Base(h), Path: h, Kind: "place"})
	}
	mask, _ := windows.GetLogicalDrives()
	for i := 0; i < 26; i++ {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		switch windows.GetDriveType(windows.StringToUTF16Ptr(root)) {
		case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_REMOTE, windows.DRIVE_CDROM, windows.DRIVE_RAMDISK:
			out = append(out, fsPlace{Name: root[:2], Path: root, Kind: "drive"})
		}
	}
	return out
}

// WinDir, winFile = folder dan file tujuan (TargetDir, targetFile) yang dipegang lewat handle-nya (winfile_windows.go).
type WinDir windows.Handle

type winFile struct {
	*os.File
	h windows.Handle
}

// OpenTargetDir membuka folder p tanpa meminta hak apa pun di dalamnya. Windows memeriksa izin membuat file pada foldernya
// sendiri saat file itu dibuat; meminta hak lebih dulu hanya menimbulkan penolakan palsu, mis. "Folder baru" di C:\, yang
// boleh diisi folder tapi tidak boleh diisi file.
func OpenTargetDir(p string) (TargetDir, error) {
	h, err := winapi.OpenDirHandle(longPath(p), 0)
	if err != nil {
		return nil, err
	}
	return WinDir(h), nil
}

func (d WinDir) Facts() (winapi.FileFacts, error) { return winapi.FactsOf(windows.Handle(d)) }
func (d WinDir) Shut()                            { windows.CloseHandle(windows.Handle(d)) }

func (d WinDir) Sub(name string) (TargetDir, error) {
	h, err := winapi.OpenAt(windows.Handle(d), name, 0, winapi.ShareAll, windows.FILE_OPEN_IF, windows.FILE_DIRECTORY_FILE, nil)
	if err == windows.ERROR_DIRECTORY {
		return nil, takenErr(name)
	}
	if err != nil {
		return nil, err
	}
	return WinDir(h), nil
}

// Make: selama file-nya terbuka, program lain tidak bisa mengisi, menukar, atau mengganti namanya. Membacanya hanya bisa
// program yang juga membagikan hak hapus; bagi yang lain file ini "sedang dipakai" sampai selesai diterima, karena hak hapus
// (DELETE) dipegang sejak dibuat. Tanpa FILE_NON_DIRECTORY_FILE: nama yang dipakai sebuah folder juga harus terhitung "sudah
// ada", bukan "akses ditolak".
func (d WinDir) Make(name string) (targetFile, error) {
	h, err := winapi.OpenAt(windows.Handle(d), name, windows.FILE_GENERIC_WRITE|windows.DELETE, windows.FILE_SHARE_READ, windows.FILE_CREATE, 0, nil)
	if err != nil {
		return nil, err
	}
	return winFile{os.NewFile(uintptr(h), name), h}, nil
}

// MarkWeb memberi "Mark of the Web" (Zone.Identifier, zona Internet), supaya SmartScreen dan Office tetap memperingatkan saat
// file itu dibuka. Disk yang tidak mengenal aliran samping (FAT) tidak bisa menyimpannya.
func (f winFile) MarkWeb() {
	winapi.WriteStream(f.h, ":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\nHostUrl=about:internet\r\n"))
}

func (f winFile) Remove() error { return winapi.DeleteHandle(f.h) }

// freeSpace = sisa ruang disk di folder dir; -1 bila tidak terbaca.
func freeSpace(dir string) int64 { return winapi.DiskFree(dir) }
