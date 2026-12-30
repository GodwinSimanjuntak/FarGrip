//go:build !(windows && ffembed)

package media

// Build biasa (FarGrip.exe untuk installer dan update otomatis, hub Linux): ffmpeg tidak ada di dalam exe.
// Installer memasangnya di samping exe; exe lepas mengunduhnya. Lihat ffembed.go.
var (
	FfmpegEmbedded    []byte
	FfmpegEmbeddedSHA string
)
