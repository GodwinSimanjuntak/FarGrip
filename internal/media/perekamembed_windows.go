//go:build windows && perekamembed

package media

import (
	_ "embed"
)

// Perekam layar (perekam/perekam.c), dibangun perekam/bangun.sh dan disiapkan build.sh di folder perekamembed/ (tidak masuk git). Ikut di
// dalam FarGrip.exe, jadi PC yang memperbarui diri sendiri juga mendapatkannya. Lihat rekam.go.

//go:embed perekamembed/perekam.exe.gz
var rekamEmbedded []byte

//go:embed perekamembed/perekam.exe.sha256
var rekamEmbeddedSHA string
