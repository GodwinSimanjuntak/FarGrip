//go:build windows && ffembed

package main

import _ "embed"

// Exe portable: ffmpeg.exe (gzip) dan SHA-256-nya, disiapkan build.sh di folder ffembed/ (tidak masuk git) dari zip
// ffmpeg versi patokan yang hash-nya sudah dicek. Lihat ffembed.go.

//go:embed ffembed/ffmpeg.exe.gz
var ffmpegEmbedded []byte

//go:embed ffembed/ffmpeg.exe.sha256
var ffmpegEmbeddedSHA string
