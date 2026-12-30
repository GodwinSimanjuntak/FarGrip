package wake

// Wake-on-LAN di Windows: jaringan rumah PC ini (untuk tanda jaringan, wol.go) dan keadaan penjaganya.

import (
	"encoding/binary"
	"net"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procSendARP = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("SendARP")

// adapters menjalankan f untuk tiap adapter jaringan Windows (termasuk gateway-nya).
func adapters(f func(a *windows.IpAdapterAddresses)) {
	size := uint32(15000)
	for i := 0; i < 3; i++ {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, first, &size)
		if err == nil {
			for a := first; a != nil; a = a.Next {
				f(a)
			}
			return
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return
		}
	}
}

// homeNets = alamat IPv4 PC ini yang punya gateway, tanpa VPN.
func homeNets() (out []HomeNet) {
	adapters(func(a *windows.IpAdapterAddresses) {
		if (a.IfType != 6 && a.IfType != 71) || a.OperStatus != windows.IfOperStatusUp {
			return
		}
		desc := strings.ToLower(windows.UTF16PtrToString(a.Description))
		for _, s := range []string{"vpn", "tap-", "wireguard", "loopback"} {
			if strings.Contains(desc, s) {
				return
			}
		}
		virtual := strings.Contains(desc, "virtual") || strings.Contains(desc, "hyper-v")
		for g := a.FirstGatewayAddress; g != nil; g = g.Next {
			for u := a.FirstUnicastAddress; u != nil; u = u.Next {
				out = append(out, HomeNet{Wired: a.IfType == 6, virtual: virtual, metric: a.Ipv4Metric,
					Ip: append(net.IP(nil), u.Address.IP()...), Gw: append(net.IP(nil), g.Address.IP()...), Bits: int(u.OnLinkPrefixLength)})
			}
		}
	})
	return out
}

// arpMAC = MAC alamat ip di jaringan kartu yang memegang alamat src (dari tabel ARP, atau ditanyakan dulu); nil bila
// tidak menjawab. Tanpa src, Windows memilih kartunya dari tabel rute: bisa kartu lain yang router-nya beralamat sama.
func arpMAC(src, ip net.IP) net.HardwareAddr {
	from, v4 := src.To4(), ip.To4()
	if from == nil || v4 == nil || procSendARP.Find() != nil {
		return nil
	}
	mac := make(net.HardwareAddr, 8)
	n := uint32(len(mac))
	r, _, _ := procSendARP.Call(uintptr(binary.LittleEndian.Uint32(v4)), uintptr(binary.LittleEndian.Uint32(from)), uintptr(unsafe.Pointer(&mac[0])), uintptr(unsafe.Pointer(&n)))
	if r != 0 || n != 6 {
		return nil
	}
	return mac[:6]
}

// HomeNow = jaringan rumah PC ini sekarang (HomeID); "" bila tidak dikenal.
func HomeNow() string {
	n, ok := pickHomeNet(homeNets())
	if !ok {
		return ""
	}
	return HomeID(n, arpMAC(n.Ip, n.Gw))
}
