//go:build !windows

package privacy

import (
	"log"
)

func RunMonitors(args []string) { log.Fatal("pengatur monitor hanya untuk Windows") }
