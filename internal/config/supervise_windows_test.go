package config

import (
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// holdAlone membuka p tanpa berbagi, seperti program lain yang ingin menahannya.
func holdAlone(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}
