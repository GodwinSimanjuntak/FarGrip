package network

// Bagian Windows dari penilaian jalur sesi: daftar kartu jaringan, dan penyambungnya ke Session. Aturannya ada di
// pathclass.go dan pathhold.go.

import (
	"errors"
	"log"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unsafe"

	"fargrip/internal/common"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var ifaceCache struct {
	sync.Mutex
	at  time.Time
	ifs []NetIface
}

// NetIfaces = kartu jaringan yang menyala, paling lama 10 detik yang lalu (kartu VPN muncul dan hilang sesuka penggunanya).
func NetIfaces() []NetIface { return ifacesWithin(10 * time.Second) }

func FreshIfaces() []NetIface { return ifacesWithin(0) }

var ReadIfaces = SystemIfaces // tes mengganti daftar kartunya

func ifacesWithin(age time.Duration) []NetIface {
	ifaceCache.Lock()
	defer ifaceCache.Unlock()
	if ifaceCache.at.IsZero() || time.Since(ifaceCache.at) >= age {
		ifaceCache.at, ifaceCache.ifs = time.Now(), ReadIfaces()
	}
	return ifaceCache.ifs
}

func SystemIfaces() []NetIface {
	size := uint32(15000)
	var first *windows.IpAdapterAddresses
	for i := 0; i < 3 && first == nil; i++ {
		buf := make([]byte, size)
		p := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC,
			windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER, 0, p, &size)
		if err == nil {
			first = p
		} else if err != windows.ERROR_BUFFER_OVERFLOW {
			log.Printf("jaringan: daftar kartu tidak terbaca: %v", err)
			return nil
		}
	}
	var out []NetIface
	for a := first; a != nil; a = a.Next {
		if a.OperStatus != windows.IfOperStatusUp || a.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK {
			continue
		}
		var ps []netip.Prefix
		for u := a.FirstUnicastAddress; u != nil; u = u.Next {
			if ip, ok := netip.AddrFromSlice(u.Address.IP()); ok {
				ps = append(ps, netip.PrefixFrom(ip.Unmap(), int(u.OnLinkPrefixLength)))
			}
		}
		if len(ps) > 0 {
			n := NetIface{Name: windows.UTF16PtrToString(a.FriendlyName), Desc: windows.UTF16PtrToString(a.Description), IfType: a.IfType, Prefixes: ps}
			if v := min(a.TransmitLinkSpeed, a.ReceiveLinkSpeed); v < 1<<50 { // semua bit 1 = tidak diketahui
				n.Mbps = int(v / 1e6)
			}
			switch a.IfType {
			case windows.IF_TYPE_ETHERNET_CSMACD:
				n.Soft = SoftInst(CardInst(windows.BytePtrToString(a.AdapterName)))
			case windows.IF_TYPE_PPP:
				n.Dial = dialKinds()[strings.ToLower(n.Name)]
			}
			out = append(out, n.identify())
		}
	}
	return out
}

var cardInsts struct {
	sync.Mutex
	m map[string]string // GUID adapter -> ID perangkatnya
}

// CardInst = ID perangkat kartu id, mis. "PCI\VEN_…" atau "ROOT\NET\0000"; "" = tidak diketahui. Daftar perangkatnya dibaca lagi
// hanya bila ada kartu yang belum dikenal.
func CardInst(id string) string {
	id = strings.ToUpper(id)
	cardInsts.Lock()
	defer cardInsts.Unlock()
	if v, ok := cardInsts.m[id]; ok {
		return v
	}
	m := map[string]string{id: ""}
	for k := range cardInsts.m { // kartu lain yang juga tidak dikenal tetap diingat, supaya daftarnya tidak dibaca lagi tiap kali
		m[k] = ""
	}
	if err := NetDevices(func(_ windows.DevInfo, _ *windows.DevInfoData, id, inst string) bool {
		m[strings.ToUpper(id)] = inst
		return true
	}); err != nil {
		log.Printf("jaringan: daftar perangkat tidak terbaca: %v", err)
	}
	cardInsts.m = m
	return m[id]
}

// rasConn = RASCONNW, yang di Windows 64-bit disusun per 4 byte (ras.h).
type rasConn struct {
	size       uint32
	conn       [2]uint32
	entry      [257]uint16
	deviceType [17]uint16
	deviceName [129]uint16
	phonebook  [260]uint16
	subEntry   uint32
	guid       windows.GUID
	flags      uint32
	luid       [2]uint32
	corrID     windows.GUID
}

var procRasEnumConnections = windows.NewLazySystemDLL("rasapi32.dll").NewProc("RasEnumConnectionsW")

// dialKinds = jenis tiap koneksi dial-up dan VPN bawaan Windows yang sedang tersambung, dengan kunci nama koneksinya (nama
// kartunya juga). Yang dibuat pengguna lain tidak terlihat dari layanan.
func dialKinds() map[string]string {
	out := map[string]string{}
	if procRasEnumConnections.Find() != nil {
		return out
	}
	list := make([]rasConn, 16)
	list[0].size = uint32(unsafe.Sizeof(list[0]))
	size, n := uint32(unsafe.Sizeof(list[0]))*uint32(len(list)), uint32(0)
	if r, _, _ := procRasEnumConnections.Call(uintptr(unsafe.Pointer(&list[0])), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&n))); r != 0 {
		common.LogRare("jaringan: jenis koneksi PPP tidak terbaca: galat RAS %d", r)
		return out
	}
	for _, c := range list[:min(int(n), len(list))] {
		out[strings.ToLower(windows.UTF16ToString(c.entry[:]))] = strings.ToLower(windows.UTF16ToString(c.deviceType[:]))
	}
	return out
}

var (
	netClass = windows.GUID{Data1: 0x4d36e972, Data2: 0xe325, Data3: 0x11ce, Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18}}
)

// NetDevices menjalankan f untuk tiap perangkat jaringan yang terpasang, sampai f menjawab false. id = GUID adapternya.
func NetDevices(f func(set windows.DevInfo, d *windows.DevInfoData, id, inst string) bool) error {
	set, err := windows.SetupDiGetClassDevsEx(&netClass, "", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return err
	}
	defer set.Close()
	for i := 0; ; i++ {
		d, err := set.EnumDeviceInfo(i)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return nil
		}
		if err != nil {
			return err
		}
		h, err := set.OpenDevRegKey(d, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DRV, windows.KEY_QUERY_VALUE)
		if err != nil {
			continue
		}
		id, _, err := registry.Key(h).GetStringValue("NetCfgInstanceId")
		windows.RegCloseKey(h)
		if err != nil {
			continue
		}
		if inst, _ := set.DeviceInstanceID(d); !f(set, d, id, inst) {
			return nil
		}
	}
}
