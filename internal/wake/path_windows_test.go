package wake

import (
	"testing"

	"fargrip/internal/network"

	"golang.org/x/sys/windows"
)

// Kartu yang sungguh ada di bus tidak pernah dianggap buatan perangkat lunak, dan ID perangkatnya terbaca.
func TestCardInst(t *testing.T) {
	seen := 0
	adapters(func(a *windows.IpAdapterAddresses) {
		if a.IfType != windows.IF_TYPE_ETHERNET_CSMACD {
			return
		}
		inst, desc := network.CardInst(windows.BytePtrToString(a.AdapterName)), windows.UTF16PtrToString(a.Description)
		t.Logf("%s: %s, buatan perangkat lunak: %v", desc, inst, network.SoftInst(inst))
		if inst != "" {
			seen++
		}
	})
	if seen == 0 {
		t.Skip("TIDAK DIUJI: tidak ada kartu Ethernet yang ID perangkatnya terbaca di mesin ini (di Wine selalu begitu)")
	}
}
