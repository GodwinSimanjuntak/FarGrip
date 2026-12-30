//go:build windows

package config

import (
	"errors"

	"golang.org/x/sys/windows"
)

// lockBusy: tryLockFile gagal karena sedang dipegang yang lain.
func lockBusy(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }

// tryLockFile membuka path tanpa berbagi: selama belum dilepas, percobaan lain gagal, juga dari proses ini sendiri. Windows
// melepasnya bila prosesnya mati.
func tryLockFile(path string) (unlock func(), err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}
