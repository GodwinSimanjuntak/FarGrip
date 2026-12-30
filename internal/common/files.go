package common

import (
	"errors"
	"io/fs"
	"os"
)

// WriteFileAtomic mengganti path dengan b. Isinya sampai ke disk sebelum namanya diganti: tanpa itu, listrik yang padam bisa
// meninggalkan berkas kosong di tempat yang lama.
func WriteFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func PathExists(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, fs.ErrNotExist) // yang tidak terbaca ada
}
