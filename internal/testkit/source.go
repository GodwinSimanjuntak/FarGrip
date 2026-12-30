package testkit

import (
	"strings"
	"testing"
)

// GoSource membaca berkas sumber Go; akhiran barisnya LF juga di runner Windows.
func GoSource(t *testing.T, name string) string {
	t.Helper()
	b, err := ReadRepo(name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}
