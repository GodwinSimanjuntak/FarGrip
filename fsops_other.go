//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
)

func hiddenEntry(name string, _ os.FileInfo) bool { return strings.HasPrefix(name, ".") }

// linkEntry: tautan atau berkas khusus (bukan file / folder biasa); tidak diikuti saat mengirim folder utuh.
func linkEntry(info os.FileInfo) bool { return !info.IsDir() && !info.Mode().IsRegular() }

func fsRoots() []fsPlace {
	out := []fsPlace{{Name: "/", Path: "/", Kind: "drive"}}
	if h, err := os.UserHomeDir(); err == nil {
		out = append([]fsPlace{{Name: "Home", Path: h, Kind: "place"}}, out...)
	}
	return out
}

// rootDir, rootFile = folder dan file tujuan (targetDir, targetFile) di luar Windows. Hanya tes yang menerima file di sini;
// os.Root juga bekerja relatif ke folder yang terbuka.
type rootDir struct {
	*os.Root
	named os.FileInfo // keadaan namanya sendiri: OpenRoot mengikuti tautan
}

type rootFile struct {
	*os.File
	dir *os.Root // folder tempat file ini dibuat
}

func openTargetDir(p string) (targetDir, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(p)
	if err != nil {
		return nil, err
	}
	return rootDir{r, st}, nil
}

func (d rootDir) facts() (fileFacts, error) {
	f := fileFacts{Dir: true} // OpenRoot hanya membuka folder
	if d.named.Mode()&os.ModeSymlink != 0 {
		f.Reparse, f.Tag = true, 0xA000000C // IO_REPARSE_TAG_SYMLINK
	}
	return f, nil
}

func (d rootDir) close() { d.Close() }

func (d rootDir) sub(name string) (targetDir, error) {
	if err := d.Mkdir(name, 0o755); err != nil && !os.IsExist(err) {
		return nil, err
	}
	st, err := d.Lstat(name)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 { // os.Root menolak tautan ke luar; di sini cukup dikenali sebagai tautan
		return openTargetDir(filepath.Join(d.Name(), name))
	}
	if !st.IsDir() {
		return nil, takenErr(name)
	}
	r, err := d.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	return rootDir{r, st}, nil
}

func (d rootDir) create(name string) (targetFile, error) {
	dir, err := d.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		dir.Close()
		return nil, err
	}
	return rootFile{f, dir}, nil
}

func (f rootFile) markWeb()      {}
func (f rootFile) remove() error { return f.dir.Remove(filepath.Base(f.Name())) }

func (f rootFile) Close() error {
	f.dir.Close()
	return f.File.Close()
}

func freeSpace(string) int64 { return -1 }
