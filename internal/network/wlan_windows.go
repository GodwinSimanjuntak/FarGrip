package network

import (
	"log"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Selagi tidak sibuk, Windows menyuruh kartu Wi-Fi mencari jaringan lain tiap satu dua menit. Selama itu, sampai sepersepuluh detik, tidak
// ada paket yang lewat, dan di sesi terasa sebagai gambar yang tersendat sebentar. CalmWiFi meminta kartunya tidak melakukannya dan memakai
// mode untuk siaran langsung, sampai dilepas. Program yang berhenti melepaskannya sendiri: setelannya terikat ke pegangannya.

var (
	wlanapi       = windows.NewLazySystemDLL("wlanapi.dll")
	procWlanOpen  = wlanapi.NewProc("WlanOpenHandle")
	procWlanClose = wlanapi.NewProc("WlanCloseHandle")
	procWlanEnum  = wlanapi.NewProc("WlanEnumInterfaces")
	procWlanSet   = wlanapi.NewProc("WlanSetInterface")
	procWlanFree  = wlanapi.NewProc("WlanFreeMemory")

	calmMu     sync.Mutex
	calmUsers  int
	calmHandle windows.Handle
)

const (
	wlanBackgroundScan = 2 // wlan_intf_opcode_background_scan_enabled
	wlanStreaming      = 3 // wlan_intf_opcode_media_streaming_mode
)

// wlanInterface = WLAN_INTERFACE_INFO.
type wlanInterface struct {
	GUID  windows.GUID
	Name  [256]uint16
	State uint32
}

// CalmWiFi berlaku sampai semua yang memintanya memanggil release. PC tanpa Wi-Fi tidak terpengaruh.
func CalmWiFi() (release func()) {
	calmMu.Lock()
	defer calmMu.Unlock()
	if calmUsers++; calmUsers == 1 {
		calmHandle = calmOpen()
	}
	return sync.OnceFunc(func() {
		calmMu.Lock()
		defer calmMu.Unlock()
		if calmUsers--; calmUsers == 0 && calmHandle != 0 {
			procWlanClose.Call(uintptr(calmHandle), 0)
			calmHandle = 0
		}
	})
}

func calmOpen() windows.Handle {
	if procWlanSet.Find() != nil { // Windows Server tanpa fitur Wi-Fi
		return 0
	}
	var version uint32
	var h windows.Handle
	if r, _, _ := procWlanOpen.Call(2, 0, uintptr(unsafe.Pointer(&version)), uintptr(unsafe.Pointer(&h))); r != 0 {
		return 0
	}
	var list *struct {
		N, Index uint32
		First    wlanInterface
	}
	if r, _, _ := procWlanEnum.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&list))); r != 0 || list == nil {
		procWlanClose.Call(uintptr(h), 0)
		return 0
	}
	defer procWlanFree.Call(uintptr(unsafe.Pointer(list)))
	calmed := 0
	for _, w := range unsafe.Slice(&list.First, list.N) {
		ok := false
		for _, set := range []struct{ code, value uint32 }{{wlanStreaming, 1}, {wlanBackgroundScan, 0}} {
			r, _, _ := procWlanSet.Call(uintptr(h), uintptr(unsafe.Pointer(&w.GUID)), uintptr(set.code), unsafe.Sizeof(set.value), uintptr(unsafe.Pointer(&set.value)), 0)
			ok = ok || r == 0
		}
		if ok {
			calmed++
		}
	}
	if calmed == 0 {
		procWlanClose.Call(uintptr(h), 0)
		return 0
	}
	log.Printf("Wi-Fi: %d kartu tidak mencari jaringan lain selama sesi", calmed)
	return h
}
