package media

import (
	"testing"

	"fargrip/internal/network"
)

// Perlakuan jalur yang berganti di tengah sesi mengubah FPS dan bitrate encoder; sesi yang sudah berakhir tidak dicatat lagi.
func TestMediaChangePath(t *testing.T) {
	m := &Media{Chosen: network.VideoSettings{FPS: 60}}
	m.ChangePath("a", viaLAN, network.AutoLANKbps)
	if len(m.Lan) != 0 {
		t.Fatal("sesi yang tidak ada ikut dicatat")
	}
	m.SetPath("a", viaRelay, network.SmoothStartKbps)
	m.ChangePath("a", viaLAN, network.AutoLANKbps) // users 0: ffmpeg tidak dijalankan
	m.Users = 1
	if e := m.EffLocked(); e.FPS != 60 || e.BitrateKbps != network.AutoLANKbps || e.Mode != network.ModeSharp {
		t.Fatalf("jalur yang jadi secepat LAN: %+v", e)
	}
}
