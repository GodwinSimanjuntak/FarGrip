package hub

import (
	"net"
)

// ListenIsLoopback: true bila alamat -listen hanya di mesin ini (127.0.0.1, ::1, localhost).
func ListenIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
