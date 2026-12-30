//go:build !windows

package lend

import (
	"log"
)

func RunVoice(args []string) { log.Fatal("pemutar suara hanya untuk Windows") }
