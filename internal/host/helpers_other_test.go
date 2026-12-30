//go:build !windows

package host

import (
	"os"
	"testing"

	"fargrip/internal/transfer"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/transfer/fsops_other_test.go

// makeJunction: di luar Windows tautan foldernya symlink (versi Windows di winfile_windows_test.go).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// dirID = tanda pengenal folder yang terbuka di d; "" bila sudah ditutup (versi Windows di fsrecv_windows_test.go).
func dirID(d transfer.TargetDir) string {
	if _, err := d.(transfer.RootDir).Stat("."); err != nil {
		return ""
	}
	return d.(transfer.RootDir).Name()
}
