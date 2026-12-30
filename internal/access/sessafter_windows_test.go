package access

import (
	"fmt"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/install"
	"fargrip/internal/testkit"

	"golang.org/x/sys/windows"
)

// Layanan meminta host SYSTEM berhenti sebelum menghentikannya paksa, dan tidak menunggu yang tidak menjawab.
func TestSysHostStopRequest(t *testing.T) {
	testkit.SetVar(t, &install.SysHostStopEvent, `Local\fargrip-uji-`+common.RandHex(4)) // bukan milik layanan di PC ini
	start := time.Now()
	install.AskSysHostStop(windows.CurrentProcess(), true) // tidak ada host SYSTEM yang mendengarkan
	if d := time.Since(start); d > install.SysHostStopWait/2 {
		t.Errorf("menunggu %v tanpa host SYSTEM", d)
	}
	for _, ending := range []bool{true, false} { // sesudah Windows batal berakhir, permintaan biasa tidak lagi menyebutnya
		asked := make(chan struct{})
		install.OnSysHostStop(func(got bool) {
			if got != ending {
				t.Errorf("Windows sedang berakhir: %v, yang sampai %v", ending, got)
			}
			close(asked)
		})
		ended := testkit.Background(func() { install.AskSysHostStop(windows.CurrentProcess(), ending) }) // proses tes ini tidak berhenti
		testkit.Soon(t, asked, "permintaannya tidak sampai")
		testkit.Soon(t, ended, fmt.Sprintf("layanan menunggu lebih dari %v", install.SysHostStopWait))
	}
}
