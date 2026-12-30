//go:build !(windows && layarembed)

package privacy

import (
	"embed"
)

// Build tanpa driver layar virtual: "Matikan layar" hanya mematikan monitor yang menuruti perintahnya sendiri (virtscreen.go).
var virtFiles embed.FS
