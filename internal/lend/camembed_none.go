//go:build !(windows && kameraembed)

package lend

import (
	"embed"
)

// Build tanpa kamera virtual: panel pengontrol menunjuk ke halaman OBS Studio (camsetup.go).
var camFiles embed.FS
