//go:build !windows

package config

import (
	"errors"
	"os"
	"syscall"
)

// lockBusy: tryLockFile gagal karena sedang dipegang yang lain.
func lockBusy(err error) bool { return errors.Is(err, syscall.EWOULDBLOCK) }

// tryLockFile: lihat configlock_windows.go. Di luar Windows hanya dipakai tes.
func tryLockFile(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
