package main

// Bagian Windows dari penilaian jalur sesi: daftar kartu jaringan, dan penyambungnya ke Session. Aturannya ada di
// pathclass.go dan pathhold.go.

import (
	"encoding/json"
	"log"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

var ifaceCache struct {
	sync.Mutex
	at  time.Time
	ifs []netIface
}

// netIfaces = kartu jaringan yang menyala, paling lama 10 detik yang lalu (kartu VPN muncul dan hilang sesuka penggunanya).
func netIfaces() []netIface { return ifacesWithin(10 * time.Second) }

func freshIfaces() []netIface { return ifacesWithin(0) }

var readIfaces = systemIfaces // tes mengganti daftar kartunya

func ifacesWithin(age time.Duration) []netIface {
	ifaceCache.Lock()
	defer ifaceCache.Unlock()
	if ifaceCache.at.IsZero() || time.Since(ifaceCache.at) >= age {
		ifaceCache.at, ifaceCache.ifs = time.Now(), readIfaces()
	}
	return ifaceCache.ifs
}

func systemIfaces() []netIface {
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
	var out []netIface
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
			n := netIface{Name: windows.UTF16PtrToString(a.FriendlyName), Desc: windows.UTF16PtrToString(a.Description), IfType: a.IfType, Prefixes: ps}
			if v := min(a.TransmitLinkSpeed, a.ReceiveLinkSpeed); v < 1<<50 { // semua bit 1 = tidak diketahui
				n.Mbps = int(v / 1e6)
			}
			switch a.IfType {
			case windows.IF_TYPE_ETHERNET_CSMACD:
				n.Soft = softInst(cardInst(windows.BytePtrToString(a.AdapterName)))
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

// cardInst = ID perangkat kartu id, mis. "PCI\VEN_…" atau "ROOT\NET\0000"; "" = tidak diketahui. Daftar perangkatnya dibaca lagi
// hanya bila ada kartu yang belum dikenal.
func cardInst(id string) string {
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
	if err := netDevices(func(_ windows.DevInfo, _ *windows.DevInfoData, id, inst string) bool {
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
		logRare("jaringan: jenis koneksi PPP tidak terbaca: galat RAS %d", r)
		return out
	}
	for _, c := range list[:min(int(n), len(list))] {
		out[strings.ToLower(windows.UTF16ToString(c.entry[:]))] = strings.ToLower(windows.UTF16ToString(c.deviceType[:]))
	}
	return out
}

// bindGate menyambungkan penahan kandidat VPN ke sesi ini, sebelum ada kandidat, dan mencatat daftar kartu ke log, sekali
// per sesi.
func (s *Session) bindGate() *vpnGate {
	g := s.gate
	g.tag = "sesi " + s.sid[:6]
	log.Printf("%s: jaringan: %s", g.tag, ifaceTable(g.ifs))
	g.send = func(c webrtc.ICECandidateInit) {
		b, _ := json.Marshal(c)
		s.sig.send(Msg{T: "ice", SID: s.sid, Candidate: b})
	}
	g.add = func(c webrtc.ICECandidateInit) { s.pc.AddICECandidate(c) }
	g.relay = func() time.Duration { return relayRTT(s.pc) }
	g.done = func() bool {
		if s.gone.Load() {
			return true
		}
		if st := s.pc.ICEConnectionState(); st != webrtc.ICEConnectionStateConnected && st != webrtc.ICEConnectionStateCompleted {
			return false
		}
		pair := s.icePair()
		return pair == nil || localVPN(cardAddr(pair.Local), g.ifs) == ""
	}
	return g
}

// netMsg = pesan "net" untuk pengontrol. "shut": VPN di PC ini menutup jalan langsungnya (vpnGate.shutBy).
func (s *Session) netMsg(m map[string]any) map[string]any {
	m = s.path.netMsg(m)
	if v := s.gate.shutBy(s.path.cls); v != "" {
		m["shut"] = v
	}
	return m
}

// icePair = pasangan ICE yang sedang dipakai; nil = belum ada.
func (s *Session) icePair() *webrtc.ICECandidatePair {
	sctp := s.pc.SCTP()
	if sctp == nil || sctp.Transport() == nil {
		return nil
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil {
		return nil
	}
	return pair
}

// readPath mencatat pasangan ICE yang sedang dipakai; true bila berganti.
func (s *Session) readPath() bool {
	pair := s.icePair()
	if pair == nil {
		return false
	}
	return s.path.set(localEnd(pair.Local, s.gate.ifs), candInfo{pair.Remote.Typ.String(), pair.Remote.Address}, netIfaces, s.pathRTT())
}

// judgePath menilai ulang jalur, dipanggil rateLoop tiap detik. changed = jalur atau perlakuannya berganti (pengontrol
// perlu dikabari), treat = perlakuannya yang berganti (bitrate dan buffer ikut). lower seperti di pathJudge.observe.
func (s *Session) judgePath(now time.Time, loss float64, lower bool) (changed, treat bool) {
	was := s.path.near()
	changed = s.readPath()
	changed = s.path.observe(now, s.pathRTT(), loss, lower) || changed
	return changed, s.path.near() != was
}

// termPathLoop menilai jalur sesi terminal tiap detik dan mengabarkannya ke jendela terminal, saat kanal ctrl terbuka dan
// tiap kali berubah. Sesi terminal tidak punya video, jadi hanya RTT yang dinilai.
func (s *Session) termPathLoop() {
	defer guard("terminal jalur")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	s.readPath()
	for changed := true; !s.gone.Load(); {
		if changed {
			log.Printf("terminal %s: %s", s.sid[:6], &s.path)
			s.send(s.netMsg(map[string]any{}))
		}
		changed, _ = s.judgePath(<-t.C, 0, false)
	}
}
