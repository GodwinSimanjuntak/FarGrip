//go:build !windows

package service

import (
	"os"
	"testing"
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
