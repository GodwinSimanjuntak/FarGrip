//go:build !windows

package host

import (
	"log"
)

// Di Linux/macOS hanya mode "server" (hub) dan "penjaga" (Linux, penjaga.go) yang tersedia.
func RunHost(args []string) {
	log.Fatal("mode host hanya untuk Windows. Untuk VPS jalankan: fargrip server -listen :8780. Untuk membangunkan PC di rumah: fargrip penjaga")
}
