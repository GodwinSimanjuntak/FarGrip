//go:build !windows

package app

import (
	"fargrip/internal/host"
)

func RunDefault(args []string) { host.RunHost(args) }
