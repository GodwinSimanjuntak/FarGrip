//go:build !linux

package helper

import (
	"log"
	"os"
)

func RunPenjaga([]string) {
	log.Fatal("mode penjaga hanya untuk Linux. Di Windows, aplikasi FarGrip sendiri sudah menjadi penjaga.")
}

func giveToOwner(*os.File, string) error { return nil }
