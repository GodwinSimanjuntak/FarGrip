package main

// Wake-on-LAN di Windows: jaringan rumah PC ini (untuk tanda jaringan, wol.go) dan keadaan penjaganya.

import (
	"encoding/binary"
	"net"
	"os"
	"strings"
	"time"
	"unsafe"

	"github.com/gorilla/websocket"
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
func homeNets() (out []homeNet) {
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
				out = append(out, homeNet{wired: a.IfType == 6, virtual: virtual, metric: a.Ipv4Metric,
					ip: append(net.IP(nil), u.Address.IP()...), gw: append(net.IP(nil), g.Address.IP()...), bits: int(u.OnLinkPrefixLength)})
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

// homeNow = jaringan rumah PC ini sekarang (homeID); "" bila tidak dikenal.
func homeNow() string {
	n, ok := pickHomeNet(homeNets())
	if !ok {
		return ""
	}
	return homeID(n, arpMAC(n.ip, n.gw))
}

// wolConf = keadaan penjaga PC ini; home = jaringannya.
func (h *Host) wolConf(home string) wolConf {
	h.mu.Lock()
	defer h.mu.Unlock()
	return wolConf{Token: h.cfg.AcctToken, Home: home, Ring: openRing(h.cfg.WakeKeys), Off: h.cfg.NoWolRelay || h.cfg.AcctKey == ""}
}

// wakeKeysOf = kunci bangun PC ini, untuk tautan penjaga (acctLocal.wake). Kosong bila tokennya sudah bukan tok: kunci itu
// milik akun lain.
func (h *Host) wakeKeysOf(tok string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cfg.AcctToken != tok {
		return ""
	}
	return h.cfg.WakeKeys
}

// newWakeKeeper melengkapi kunci bangun PC ini dari PC lain di akunnya (wolkey.go). Hanya aplikasi yang membuat dan menyimpan
// kunci; host tanpa jendela memakai yang ada di berkasnya, dan yang dipelajarinya tidak disimpan di sini (hanya ikut
// tersimpan bila "FarGrip.exe host" menulis config.json karena hal lain, mis. password baru sesudah sesi).
func (h *Host) newWakeKeeper() *wakeKeeper {
	name, _ := os.Hostname()
	return &wakeKeeper{id: h.cfg.ID, name: name, hub: h.acctHub, headless: h.headless, unit: time.Second, poke: make(chan struct{}, 1),
		dial: &websocket.Dialer{HandshakeTimeout: 10 * time.Second, Proxy: proxyFor},
		state: func() (acctSess, string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return acctSess{h.cfg.AcctEmail, h.cfg.AcctToken, h.cfg.AcctKey}, h.cfg.WakeKeys
		},
		add: func(acctKey, keys string) {
			h.mu.Lock()
			changed := h.cfg.learnWakeKeys(acctKey, keys)
			if changed && !h.headless {
				h.saveCfg()
			}
			h.mu.Unlock()
			if changed { // tanda jaringan dan tanda tangannya dibuat lagi
				h.hubReconnect()
			}
		}}
}
