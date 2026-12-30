package desktop

import (
	"io/fs"
	"strings"
	"testing"

	"fargrip/web"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from web/web_test.go

// readWeb = isi berkas web dengan akhir baris LF: di Windows git memberinya CRLF.
func readWeb(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(web.FS, name)
	if err != nil {
		t.Fatalf("baca %s: %v", name, err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}
