package diag

import (
	"os"
	"testing"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/config/svcdir_windows_test.go

func writeSD(t *testing.T, p, sddl, body string) {
	t.Helper()
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_WRITE, 0, testkit.SdAttrs(t, sddl), windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), p)
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}
