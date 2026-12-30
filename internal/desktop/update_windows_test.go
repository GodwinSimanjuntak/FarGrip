package desktop

import (
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/install"
	"fargrip/internal/release"
	"fargrip/internal/testkit"
)

// Update otomatis tidak mengulang versi yang sudah dipasang tapi tidak jalan; versi yang lebih baru tetap dicoba.
func TestUpdateAutoSkipsFailed(t *testing.T) {
	testkit.SetVar(t, &common.Version, "1.4.0")
	for _, c := range []struct {
		latest, failed string
		want           bool
	}{
		{"1.5.0", "", true},
		{"1.5.0", "1.5.0", false},
		{"1.6.0", "1.5.0", true},
		{"1.4.0", "", false},
	} {
		testkit.SetVar(t, &Upd.Latest, &release.ReleaseInfo{Version: c.latest})
		testkit.SetVar(t, &install.UpdOutcome.Skip, c.failed)
		if got := Upd.Wanted(); got != c.want {
			t.Errorf("rilis %s, gagal %q: %v", c.latest, c.failed, got)
		}
	}
}
