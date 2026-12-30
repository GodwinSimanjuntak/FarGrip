package network

import (
	"log"
	"net"
	"net/netip"
	"testing"
	"unsafe"

	"fargrip/internal/testkit"
)

// Daftar kartu dari Windows memuat setiap alamat IPv4 yang dilihat Go di mesin ini, dengan prefiks jaringannya.
func TestReadIfaces(t *testing.T) {
	ifs := SystemIfaces()
	t.Log(IfaceTable(ifs))
	list, err := net.Interfaces()
	if err != nil {
		t.Skipf("daftar kartu Go tidak terbaca: %v", err)
	}
	seen := 0
	for _, it := range list {
		if it.Flags&net.FlagUp == 0 || it.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := it.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			seen++
			ip, _ := netip.AddrFromSlice(n.IP.To4())
			nic := ifaceFor(ip, ifs)
			if nic == nil || nic.Name != it.Name {
				t.Errorf("%s (%s) tidak ada di daftar kartu", ip, it.Name)
			} else if ones, _ := n.Mask.Size(); ones > 0 && ones < 32 && !nic.onLink(ip.Prev()) && !nic.onLink(ip.Next()) {
				t.Errorf("%s: prefiks /%d tidak terbaca: %v", ip, ones, nic.Prefixes)
			}
		}
	}
	if seen == 0 {
		t.Skip("mesin ini tidak punya kartu jaringan dengan alamat IPv4")
	}
}

// Susunan RASCONNW sama dengan milik Windows: selain itu RasEnumConnections menolaknya (galat 632).
func TestDialKinds(t *testing.T) {
	if n := unsafe.Sizeof(rasConn{}); n != 1388 {
		t.Errorf("RASCONNW %d byte, harusnya 1388", n)
	}
	var buf testkit.LockedBuffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	t.Logf("koneksi PPP: %v", dialKinds())
	if buf.String() != "" {
		t.Error(buf.String())
	}
}
