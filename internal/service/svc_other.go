//go:build !windows

package service

import (
	"log"
)

func RunService(args []string) { log.Fatal("layanan hanya untuk Windows") }

func RunSetup(args []string) { log.Fatal("langkah installer hanya untuk Windows") }
