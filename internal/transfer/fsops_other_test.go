//go:build !windows

package transfer

import (
	"os"
	"testing"
)

// makeJunction: di luar Windows tautan foldernya symlink (versi Windows di winfile_windows_test.go).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// dirID = tanda pengenal folder yang terbuka di d; "" bila sudah ditutup (versi Windows di fsrecv_windows_test.go).
func dirID(d TargetDir) string {
	if _, err := d.(RootDir).Stat("."); err != nil {
		return ""
	}
	return d.(RootDir).Name()
}
