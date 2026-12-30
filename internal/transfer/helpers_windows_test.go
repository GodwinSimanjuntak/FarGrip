package transfer

import (
	"fmt"
	"os"
	"testing"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/host/fsrecv_windows_test.go

// dirID = tanda pengenal folder yang terbuka di d; "" bila handle-nya sudah ditutup.
func dirID(d TargetDir) string {
	var fi windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(d.(WinDir)), &fi) != nil {
		return ""
	}
	return fmt.Sprintf("%x %x %x", fi.VolumeSerialNumber, fi.FileIndexHigh, fi.FileIndexLow)
}

// from internal/winapi/winfile_windows_test.go

// makeJunction membuat junction link -> target (tidak perlu hak khusus, sama seperti yang bisa dibuat pengguna biasa).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(winapi.Utf16(link), windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := testkit.SetJunction(h, target); err != nil {
		t.Fatal(err)
	}
}
