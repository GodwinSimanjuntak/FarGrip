//go:build !windows

package service

import (
	"log"
)

func RunAgent(args []string) { log.Fatal("agen hanya untuk Windows") }
