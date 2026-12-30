//go:build !windows

package winapi

import (
	"os/exec"
)

func HideConsole(*exec.Cmd) {}
