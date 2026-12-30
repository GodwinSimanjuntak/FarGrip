package media

import (
	"testing"

	"fargrip/internal/network"
)

// Penonton datang dan pergi di mode Otomatis: FPS-nya tetap pilihan pengguna, juga selama ada yang lewat relay, batas bitrate perlakuan
// internet tidak berubah, dan encoder direstart hanya bila yang dipakainya memang berubah.
func TestSharedSettings(t *testing.T) {
	for _, fps := range []int{60, 120} {
		lan, caps := map[string]bool{}, map[string]int{}
		pick := network.VideoSettings{FPS: fps, MaxWidth: 1920}
		run := network.SharedSettings(pick, lan, caps, 0)
		step := func(name string, wantFPS, wantKbps int, mode string, restart bool) {
			t.Helper()
			e := network.SharedSettings(pick, lan, caps, 0)
			if e.FPS != wantFPS || e.BitrateKbps != wantKbps || e.Mode != mode || e.MaxWidth != 1920 {
				t.Errorf("pilihan %d, %s: %+v, harusnya %d fps, %d kbps, perlakuan %q", fps, name, e, wantFPS, wantKbps, mode)
			}
			if got := (videoSource{}).stale(run, e); got != restart {
				t.Errorf("pilihan %d, %s: restart %v, harusnya %v", fps, name, got, restart)
			}
			run = e
		}
		step("jalur belum diketahui", fps, network.SmoothKbps, network.ModeSmooth, false)
		lan["a"], caps["a"] = false, network.SmoothStartKbps
		step("a langsung", fps, network.SmoothStartKbps, network.ModeSmooth, true)
		caps["a"] = 2500
		step("jaringan a bersih, bitrate naik", fps, 2500, network.ModeSmooth, true)
		caps["a"] = network.SmoothMinKbps
		step("jaringan a padat, bitrate turun", fps, network.SmoothMinKbps, network.ModeSmooth, true)
		step("tidak ada yang berubah", fps, network.SmoothMinKbps, network.ModeSmooth, false)
		step("b masuk, jalurnya belum diketahui", fps, network.SmoothMinKbps, network.ModeSmooth, false)
		lan["b"], caps["b"] = false, network.RelayStart
		step("b lewat relay", fps, network.SmoothMinKbps, network.ModeSmooth, false)
		delete(lan, "b")
		delete(caps, "b")
		step("b keluar", fps, network.SmoothMinKbps, network.ModeSmooth, false)
		lan["a"], caps["a"] = true, network.AutoLANKbps
		step("a secepat LAN", fps, network.AutoLANKbps, network.ModeSharp, true)
	}
}
