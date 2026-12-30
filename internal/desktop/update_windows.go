package desktop

import (
	"fargrip/internal/common"
	"fargrip/internal/install"
	"fargrip/internal/release"
)

// Wanted: ada rilis untuk dipasang update otomatis. Yang sudah pernah dipasang tapi tidak jalan tidak diulang.
func (u *updater) Wanted() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.Latest != nil && release.NewerVersion(u.Latest.Version, common.Version) && !u.Ready && !u.Busy && !install.UpdOutcome.Skips(u.Latest.Version)
}
