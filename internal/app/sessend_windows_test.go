package app

import (
	"testing"
	"time"

	"fargrip/internal/host"
	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// Windows di PC ini dimatikan, dari pengontrol atau dari Start: pengontrol layar dan Terminal langsung diberi tahu, jadi jendelanya
// tertutup tanpa mencoba menyambung ulang. Dimulai ulang, atau penggunanya hanya keluar: tidak ada yang dikabari, karena mereka
// menyambung ulang sendiri begitu PC-nya siap.
func TestShutdownEndsSessions(t *testing.T) {
	const logoff, closeApp = 0x80000000, 1
	ends := func(why uintptr) func(h *host.Host, s *host.Session) {
		return func(h *host.Host, _ *host.Session) { appClose(h, false, mainWin, wmEndSession, 1, why) }
	}
	for _, c := range []struct {
		name    string
		restart bool
		do      func(h *host.Host, s *host.Session)
		told    bool
	}{
		{"Shutdown di jendela sesi", false, func(_ *host.Host, s *host.Session) { s.OnCtrl([]byte(`{"t":"power","action":"shutdown"}`)) }, true},
		{"Restart di jendela sesi", false, func(_ *host.Host, s *host.Session) { s.OnCtrl([]byte(`{"t":"power","action":"restart"}`)) }, false},
		{"Start, Shut down", false, ends(0), true},
		{"Start, Restart", true, ends(0), false},
		{"pengguna keluar", false, ends(logoff), false},
		{"pemasang program lain", false, ends(closeApp), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("BD_POWER_DRYRUN", "1")
			testkit.SetVar(t, &power.WindowsRestarts, func() bool { return c.restart })
			h, _, _ := afterHost(t)
			far := farAPI(t, h)
			r, x := afterOpen(t, h, "sesi-r", ""), afterOpen(t, h, "sesi-t", "")
			x.Term, x.View.On = &host.TermSess{S: x}, false
			byes := []chan string{dialFar(t, r, far), dialFar(t, x, far)}
			start := time.Now()
			c.do(h, r)
			for i, bye := range byes {
				select {
				case why := <-bye:
					if !c.told || why != proto.ByeOff {
						t.Errorf("pengontrol %d dikabari %q", i, why)
					}
				case <-time.After(map[bool]time.Duration{true: 5 * time.Second, false: 300 * time.Millisecond}[c.told]):
					if c.told {
						t.Errorf("pengontrol %d tidak diberi tahu", i)
					}
				}
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("Windows menunggu %v", d)
			}
			if c.told {
				testkit.WaitUntil("sesinya selesai", t, func() bool { return h.SessionCount() == 0 })
			} else if n := h.SessionCount(); n != 2 {
				t.Errorf("tersisa %d sesi", n)
			}
		})
	}
	power.LastOffEvent() // log Windows di mesin ini: apa pun isinya, tidak boleh menggagalkan
}

// Orang di PC ini menutup FarGrip: pengontrol layar dan Terminal sudah tahu sebelum prosesnya berhenti, jadi jendelanya langsung tertutup,
// dan yang menunggu sesi berakhir (password baru, kunci PC) dikerjakan. Dimulai ulang: tidak ada yang dikabari, karena mereka menyambung
// ulang sendiri ke proses yang baru.
func TestQuitTellsControllers(t *testing.T) {
	for name, restart := range map[string]bool{"ditutup": false, "dimulai ulang": true} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			far := farAPI(t, h)
			r, x := afterOpen(t, h, "sesi-r", ""), afterOpen(t, h, "sesi-t", "")
			x.Term, x.View.On = &host.TermSess{S: x}, false
			byes := []chan string{dialFar(t, r, far), dialFar(t, x, far)}
			appClose(h, restart, mainWin, wmDestroy, 0) // begitu ini kembali prosesnya berhenti
			for i, bye := range byes {
				select {
				case why := <-bye:
					if restart || why != proto.ByeQuit {
						t.Errorf("pengontrol %d dikabari %q", i, why)
					}
				default:
					if !restart {
						t.Errorf("pengontrol %d belum tahu waktu prosesnya berhenti", i)
					}
				}
			}
			if n := h.SessionCount(); (n == 2) != restart || !restart && n != 0 {
				t.Errorf("tersisa %d sesi", n)
			}
			if restart {
				wantAfter(t, h, locks, name, testkit.PwOnce, 0)
			} else {
				wantAfter(t, h, locks, name, testkit.PwOnce, 1)
			}
		})
	}
}
