package host

import (
	"testing"

	"fargrip/internal/media"
	"fargrip/internal/network"
)

// Sesi yang berakhir persis saat tersambung tidak meninggalkan jalur atau batasnya di encoder bersama: penonton relay yang
// tertinggal akan menahan semua sesi Otomatis berikutnya di 30 fps (BUG-44).
func TestEndedSessionLeavesNoLimits(t *testing.T) {
	m := &media.Media{Chosen: network.VideoSettings{FPS: 60}}
	(&Session{Media: m, Sid: "uji-berakhir", closed: true}).onConnected()
	m.SetPath("a", viaRelay, network.SmoothStartKbps)
	m.EndSession("a")
	m.SetNetCap("a", network.SmoothMinKbps, 0)
	m.ChangePath("a", viaRelay, network.SmoothStartKbps)
	if len(m.Lan) != 0 || len(m.Relay) != 0 || len(m.Caps) != 0 {
		t.Fatalf("catatan sesi yang berakhir tertinggal: %v %v %v", m.Lan, m.Relay, m.Caps)
	}
	m.SetPath("b", viaDirect, network.SmoothKbps)
	m.Users = 1
	if e := m.EffLocked(); e.FPS != 60 || e.BitrateKbps != network.SmoothKbps {
		t.Fatalf("sesi berikutnya tertahan: %+v", e)
	}
}
