//go:build windows && kameraembed

package lend

import (
	"embed"
)

// Kamera virtual OBS (camsetup.go), disiapkan build.sh di folder kameraembed/ (tidak masuk git) dari zip OBS Studio versi patokan yang
// hash-nya sudah dicek.

//go:embed kameraembed
var camFiles embed.FS
