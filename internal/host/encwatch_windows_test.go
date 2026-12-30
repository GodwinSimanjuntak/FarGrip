package host

import (
	"path/filepath"
	"testing"
	"time"

	"fargrip/internal/media"
	"fargrip/internal/network"
)

// Satu pilihan di menu memulai ulang encoder paling banyak sekali, termasuk yang menyusul dari pengatur bitrate sesinya
// (RateCtl, atau FlowCtl di mode Otomatis lewat internet), dan tidak sama sekali bila yang dipakai encoder tetap sama (BUG-59).
func TestMediaPickRestartsOnce(t *testing.T) {
	oneMonitor(t, 3840, 2160)
	auto := media.StartVideo()
	fps := func(s network.VideoSettings, n int) network.VideoSettings { s.FPS = n; return s }
	kbps := func(s network.VideoSettings, n int) network.VideoSettings { s.BitrateKbps = n; return s }
	mode := func(s network.VideoSettings, n string) network.VideoSettings { s.Mode = n; return s }
	sw, sh := media.ScreenSize(0)
	for _, x := range []struct {
		name     string
		path     *network.PathState
		deaf     bool // pengontrolnya tidak melaporkan nasib paketnya
		was, now network.VideoSettings
		cur      int // batas yang sedang berjalan; 0 = awalnya
		restarts int64
		kbps     int
	}{
		{"LAN, bitrate", viaLAN, false, auto, kbps(auto, 50000), 0, 1, 50000},
		{"LAN, FPS", viaLAN, false, auto, fps(auto, 120), 0, 1, network.AutoLANKbps},
		{"LAN, mode Mulus", viaLAN, false, auto, mode(auto, network.ModeSmooth), 0, 1, network.SmoothStartKbps},
		{"LAN, Otomatis ke Tajam", viaLAN, false, auto, mode(auto, network.ModeSharp), 0, 0, network.AutoLANKbps},
		{"LAN, Otomatis yang sudah naik ke Tajam", viaLAN, false, auto, mode(auto, network.ModeSharp), 195000, 0, 195000},
		{"LAN, Otomatis yang sudah naik ke gambar kecil", viaLAN, false, auto, network.VideoSettings{FPS: 30, MaxWidth: 1280}, 195000, 1, network.AutoLANKbps},
		{"internet, bitrate lebih tinggi", viaDirect, false, auto, kbps(auto, 20000), 6000, 0, 6000},
		{"internet, bitrate lebih rendah", viaDirect, false, auto, kbps(auto, 3000), 6000, 1, 3000},
		{"internet, FPS", viaDirect, false, auto, fps(auto, 120), 6000, 1, 6000},
		{"internet, FPS turun dan batas atasnya ikut", viaDirect, false, fps(auto, 120), auto, 1000000, 1, min(network.PictureKbps(sw, sh, 0, 60), network.NetTopKbps)},
		{"internet, FPS dan bitrate sekaligus", viaDirect, false, auto, kbps(fps(auto, 90), 2000), 6000, 1, 2000},
		{"internet, mode Tajam", viaDirect, false, auto, mode(auto, network.ModeSharp), 6000, 1, network.AutoNetKbps},
		{"internet, mode Mulus", viaDirect, false, auto, mode(auto, network.ModeSmooth), 6000, 1, network.SmoothKbps},
		{"internet, Tajam ke Otomatis", viaDirect, false, mode(auto, network.ModeSharp), auto, 0, 1, network.FlowStart},
		{"internet, 30 fps ke Mulus", viaDirect, false, fps(auto, 30), mode(fps(auto, 30), network.ModeSmooth), 3100, 0, 3100},
		{"relay, FPS", viaRelay, false, auto, fps(auto, 120), 3000, 1, 3000},
		{"relay, bitrate lebih tinggi", viaRelay, false, auto, kbps(auto, 20000), 3000, 0, 3000},
		{"tanpa laporan, bitrate lebih tinggi", viaDirect, true, auto, kbps(auto, 20000), 3100, 0, 3100},
		{"tanpa laporan, bitrate lebih rendah", viaDirect, true, auto, kbps(auto, 1000), 3100, 1, 1000},
	} {
		m := &media.Media{EncoderName: "h264_nvenc", Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Chosen: x.was}
		s := &Session{H: &Host{}, Media: m, Sid: "a"}
		s.path.Cls, s.path.OnLink, s.path.Judge = x.path.Cls, x.path.OnLink, x.path.Judge
		now, v := time.Now(), &network.StreamCtl{Wire: network.NewWire()}
		ctl := s.newCtl(now)
		flow := media.PickFlow(nil, v, x.was, s.sessPath(x.was, !x.deaf), 0)
		if flow != nil {
			if x.cur > 0 {
				flow.Limit = x.cur
			}
			ctl.Cur = flow.Limit
		} else if x.cur > 0 {
			ctl.Cur = x.cur
		}
		m.SetPath("a", &s.path, ctl.Cur)
		if x.deaf {
			m.NoReports("a")
		}
		m.Users, m.Run, m.Fails = 1, m.EffLocked(), 9 // percobaan berikutnya 10 detik lagi, sesudah tes ini
		gen := m.Gen.Load()
		m.Apply(x.now)
		ctl, flow = s.repick(ctl, flow, v, x.was, x.now, !x.deaf, now) // rateLoop, sampai sedetik kemudian
		if m.NetCap("a") != ctl.Cur || flow != nil && flow.Limit != ctl.Cur {
			t.Errorf("%s: Media memakai %d kbps, pengatur sesinya %d", x.name, m.NetCap("a"), ctl.Cur)
		}
		m.SetNetCap("a", ctl.Cur, 0)
		if got := m.Gen.Load() - gen; got != x.restarts {
			t.Errorf("%s: %d kali mulai ulang, harusnya %d (%+v)", x.name, got, x.restarts, m.EffLocked())
		}
		if k := m.EffLocked().BitrateKbps; k != x.kbps {
			t.Errorf("%s: %d kbps, harusnya %d", x.name, k, x.kbps)
		}
		m.RemoveUser()
	}
}

// Penonton yang baru masuk meminta gambar utuh terus-menerus selama gambar pertamanya disiapkan. Itu tidak menghabiskan jatahnya
// selagi ada penonton lain, dan penyambungannya sendiri selalu memulai encoder, juga di tengah jeda sesudah gagal.
func TestNewViewerGetsPicture(t *testing.T) {
	m := &media.Media{EncoderName: "libx264", Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Chosen: media.StartVideo(), Users: 2, Fails: 9}
	t.Cleanup(func() { m.Mu.Lock(); m.Users = 0; m.StopLocked(); m.Mu.Unlock() })
	s := &Session{H: &Host{}, Media: m, Sid: "a"}
	gen := m.Gen.Load()
	if m.RequestKeyframe(true); m.Gen.Load() == gen {
		t.Fatal("penonton baru tidak memulai encoder")
	}
	gen = m.Gen.Load()
	for i := 0; i < 20; i++ {
		s.askKeyframe()
	}
	if m.Gen.Load() != gen {
		t.Error("permintaan sebelum gambar pertama memulai ulang encoder")
	}
	m.Mu.Lock()
	m.Live, m.StartedAt = true, time.Now()
	m.Mu.Unlock()
	for i := 0; i < 20; i++ { // gambarnya baru saja jalan: belum waktunya, dan jatahnya juga tidak berkurang
		s.askKeyframe()
	}
	if m.Gen.Load() != gen {
		t.Error("permintaan segera sesudah gambar pertama memulai ulang encoder")
	}
	for i := 1; i <= media.KeyBurst+1; i++ {
		m.Mu.Lock()
		m.Live, m.StartedAt = true, time.Now().Add(-time.Minute)
		m.Mu.Unlock()
		gen = m.Gen.Load()
		if s.askKeyframe(); (m.Gen.Load() != gen) != (i <= media.KeyBurst) {
			t.Errorf("permintaan ke-%d sesudah gambarnya jalan: dilayani %v", i, m.Gen.Load() != gen)
		}
	}
}
