//go:build windows && layarembed

package privacy

import (
	"embed"
)

// Virtual Display Driver (virtscreen.go), disiapkan build.sh di folder layarembed/ (tidak masuk git) dari rilis resminya yang hash-nya sudah
// dicek.

//go:embed layarembed
var virtFiles embed.FS
