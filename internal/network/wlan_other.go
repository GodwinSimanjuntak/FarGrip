//go:build !windows

package network

// CalmWiFi: lihat wlan_windows.go.
func CalmWiFi() (release func()) { return func() {} }
