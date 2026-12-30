//go:build !windows

package main

import (
	"log"
	"os/exec"
)

// Di Linux/macOS hanya mode "server" (hub) dan "penjaga" (Linux, penjaga.go) yang tersedia.
func runHost(args []string) {
	log.Fatal("mode host hanya untuk Windows. Untuk VPS jalankan: fargrip server -listen :8780. Untuk membangunkan PC di rumah: fargrip penjaga")
}

func hideConsole(*exec.Cmd) {}

func runDefault(args []string) { runHost(args) }

func runService(args []string)  { log.Fatal("layanan hanya untuk Windows") }
func runAgent(args []string)    { log.Fatal("agen hanya untuk Windows") }
func runSetup(args []string)    { log.Fatal("langkah installer hanya untuk Windows") }
func runVoice(args []string)    { log.Fatal("pemutar suara hanya untuk Windows") }
func runMonitors(args []string) { log.Fatal("pengatur monitor hanya untuk Windows") }
