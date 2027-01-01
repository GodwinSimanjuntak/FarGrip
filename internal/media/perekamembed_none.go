//go:build windows && !perekamembed

package media

// Build tanpa perekam layar sendiri: layarnya direkam ffmpeg seperti dulu.
var (
	rekamEmbedded    []byte
	rekamEmbeddedSHA string
)
