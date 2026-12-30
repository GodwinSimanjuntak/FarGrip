package winapi

import (
	"golang.org/x/sys/windows"
)

var (
	Powrprof = windows.NewLazySystemDLL("powrprof.dll")
)

var ProcSetSuspendState = windows.NewLazySystemDLL("powrprof.dll").NewProc("SetSuspendState")

// SuspendParams = DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS.
type SuspendParams struct{ Callback, context uintptr }
