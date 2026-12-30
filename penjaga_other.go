//go:build !linux

package main

import (
	"log"
	"os"
)

func runPenjaga([]string) {
	log.Fatal("mode penjaga hanya untuk Linux. Di Windows, aplikasi FarGrip sendiri sudah menjadi penjaga.")
}

func giveToOwner(*os.File, string) error { return nil }
