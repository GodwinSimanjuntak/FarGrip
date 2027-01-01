package media

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/network"
)

func TestMediaArgsX264NoFrameDelay(t *testing.T) {
	a := strings.Join((&Media{}).Args("libx264", network.VideoSettings{FPS: 30, BitrateKbps: 4000}, false), " ")
	for _, want := range []string{"-c:v libx264", "zerolatency", "rc-lookahead=0", "-bf 0"} {
		if !strings.Contains(a, want) {
			t.Errorf("argumen tidak memuat %q: %s", want, a)
		}
	}
	if strings.Contains(a, "sliced-threads=0") {
		t.Error("sliced-threads=0 menahan frame (menambah delay)")
	}
}

// Gambar tiap frame keluar sebelum frame berikutnya masuk. Tanpa pilihan ini ffmpeg menahan gambar h264_amf satu frame, dan yang lainnya
// beberapa.
func TestMediaArgsNoFrameHeld(t *testing.T) {
	for enc, want := range map[string]string{"h264_qsv": " -async_depth 1 ", "h264_nvenc": " -delay 0 ", "h264_amf": " -flags +low_delay -async_depth 1 -frame_skipping 0 "} {
		if a := strings.Join((&Media{}).Args(enc, network.VideoSettings{FPS: 60, BitrateKbps: 8000}, false), " "); !strings.Contains(a, want) || !strings.Contains(a, " -bf 0 ") {
			t.Errorf("%s menahan gambarnya: %s", enc, a)
		}
	}
}

func TestMediaBitrateChoice(t *testing.T) {
	m := &Media{Chosen: network.VideoSettings{FPS: 60}} // Otomatis; tanpa penonton encoder tidak dijalankan
	for _, k := range []int{500, 999, 500001, 900000} {
		m.Apply(network.VideoSettings{BitrateKbps: k, FPS: 60})
		if got := m.Settings().BitrateKbps; got != 0 {
			t.Fatalf("pilihan %d kbps diterima (jadi %d)", k, got)
		}
	}
	if m.Apply(network.VideoSettings{BitrateKbps: 80000, FPS: 60}); m.Settings().BitrateKbps != 80000 {
		t.Fatal("80 Mbps ditolak")
	}
	if m.Apply(network.VideoSettings{BitrateKbps: 0, FPS: 60}); m.Settings().BitrateKbps != 0 {
		t.Fatal("Otomatis ditolak")
	}
	// Otomatis: encoder mengikuti jalur penonton
	m.Users = 1
	if got := m.EffLocked(); got.BitrateKbps != network.SmoothKbps || got.FPS != 60 {
		t.Fatalf("jalur belum diketahui: %+v", got)
	}
	m.SetPath("a", viaLAN, network.AutoLANKbps)
	if got := m.EffLocked().BitrateKbps; got != network.AutoLANKbps {
		t.Fatalf("lewat LAN: %d kbps", got)
	}
	m.Users = 0 // supaya SetNetCap tidak menjalankan ffmpeg
	m.SetNetCap("a", 12000, 0)
	m.Users = 1
	if got := m.EffLocked().BitrateKbps; got != 12000 {
		t.Fatalf("LAN padat: %d kbps", got)
	}
	m.Users = 0
	m.EaseNetCap("a", 4000, 50) // gambar yang besar mengecil sebanyak cadangannya
	if s := m.EffLocked(); s.Spares != 50 || !strings.Contains(strings.Join(m.Args("libx264", s, false), " "), fmt.Sprintf("-bufsize %dk", network.VbvKbit(4000, 60, s.Mode == network.ModeSmooth)*2/3)) {
		t.Errorf("cadangan %d%%: %v", s.Spares, m.Args("libx264", s, false))
	}
	if m.SetNetCap("a", 4000, 0); m.EffLocked().Spares != 0 {
		t.Errorf("tanpa cadangan: %d%%", m.EffLocked().Spares)
	}
	m.EaseNetCap("a", 4000, 50)
	m.EndSession("a")
	if len(m.Lan) != 0 || len(m.Relay) != 0 || len(m.Caps) != 0 || len(m.spares) != 0 {
		t.Fatalf("data sesi yang berakhir tertinggal: %v %v %v %v", m.Lan, m.Relay, m.Caps, m.spares)
	}
}

// Mode Mulus: 30 fps, bitrate awal kecil, layar diam dihemat; LAN dan mode Tajam tidak berubah.
func TestMediaSmooth(t *testing.T) {
	m := &Media{Chosen: network.VideoSettings{FPS: 60, Mode: network.ModeSmooth}}
	m.SetPath("a", viaDirect, network.SmoothStartKbps)
	m.Users = 1
	e := m.EffLocked()
	if e.FPS != network.SmoothFPS || e.BitrateKbps != network.SmoothStartKbps || e.Mode != network.ModeSmooth {
		t.Fatalf("mode Mulus: %+v", e)
	}
	a := strings.Join(m.Args("libx264", e, false), " ")
	for _, want := range []string{"framerate=30", "mpdecimate=max=29:", "tmix=frames=10", "crop=iw:ih-56:0:0", "-fps_mode vfr", "-b:v 2000k", "-bufsize 266k", "-preset superfast", "zerolatency"} {
		if !strings.Contains(a, want) {
			t.Errorf("argumen Mulus tidak memuat %q: %s", want, a)
		}
	}
	if strings.Contains(a, grabKey) {
		t.Errorf("mode Mulus tidak dinilai kecepatannya, tetapi tangkapannya dihitung: %s", a)
	}
	m.Chosen.Mode = network.ModeSharp
	if e := m.EffLocked(); e.FPS != 60 || e.Mode != network.ModeSharp {
		t.Fatalf("mode Tajam: %+v", e)
	}
	m.Chosen.Mode = network.ModeAuto
	m.SetPath("a", viaLAN, network.AutoLANKbps)
	if e := m.EffLocked(); e.FPS != 60 || e.BitrateKbps != network.AutoLANKbps || strings.Contains(strings.Join(m.Args("libx264", e, false), " "), "mpdecimate") {
		t.Fatalf("lewat LAN harus tetap tajam: %+v", e)
	}
}

// Mode Otomatis lewat internet: FPS pilihan dengan perlakuan Mulus, juga selama ada penonton lewat relay, dan encoder hanya direstart bila
// FPS atau bitrate-nya berubah.
func TestMediaAutoFPS(t *testing.T) {
	m := &Media{EncoderName: "h264_nvenc", Ffmpeg: t.TempDir() + `\tidak-ada.exe`, Chosen: network.VideoSettings{FPS: 120}}
	t.Cleanup(func() { m.Mu.Lock(); m.Users = 0; m.StopLocked(); m.Mu.Unlock() })
	m.SetPath("a", viaDirect, network.SmoothStartKbps)
	e := m.EffLocked()
	a := strings.Join(m.Args("libx264", e, false), " ")
	for _, want := range []string{"framerate=120", "mpdecimate=max=119:", "tmix=frames=240", grabKey, "-fps_mode vfr", "-b:v 2000k", "-bufsize 266k", "-preset superfast"} {
		if !strings.Contains(a, want) {
			t.Errorf("argumen tidak memuat %q: %s", want, a)
		}
	}
	m.SetPath("b", viaDirect, network.SmoothStartKbps)
	m.Users, m.Run = 2, e // encoder dianggap sudah jalan
	m.Fails = 9           // start yang gagal baru dicoba lagi 10 detik kemudian, sesudah tes ini
	for _, x := range []struct {
		name    string
		do      func()
		fps     int
		why     string // untuk penonton "a"
		restart bool
	}{
		{"jalur b berganti, tetap langsung", func() { m.ChangePath("b", viaDirect, network.SmoothStartKbps) }, 120, "", false},
		{"b pindah ke relay", func() { m.ChangePath("b", viaRelay, network.SmoothStartKbps) }, 120, "", false},
		{"bitrate b turun", func() { m.ChangePath("b", viaRelay, network.SmoothMinKbps) }, 120, "", true},
		{"b keluar", func() { m.EndSession("b") }, 120, "", true},
		{"mode Mulus", func() { m.Mu.Lock(); m.Chosen.Mode = network.ModeSmooth; m.Mu.Unlock() }, 30, "mode", false},
	} {
		gen := m.Gen.Load()
		x.do()
		msg := m.SrcMsg("a", 25)
		why, sent := msg["why"]
		if msg["t"] != "src" || msg["fps"] != 25 || msg["want"] != x.fps || sent != (x.why != "") || (sent && why != x.why) {
			t.Errorf("%s: %v, harusnya %d fps, alasan %q", x.name, msg, x.fps, x.why)
		}
		if got := m.Gen.Load() != gen; got != x.restart {
			t.Errorf("%s: restart %v, harusnya %v", x.name, got, x.restart)
		}
	}
}

// PC yang tidak sanggup fps pilihan (BUG-68): encoder turun ke yang sanggup, alasannya sampai ke pengontrol, dan sumber gambar atau
// pilihan yang berganti melupakannya. Gambar dari agen SYSTEM tidak dinilai.
func TestMediaJudgePace(t *testing.T) {
	m := &Media{EncoderName: "libx264", Ffmpeg: t.TempDir() + `\tidak-ada.exe`, Chosen: network.VideoSettings{FPS: 120}, Fails: 9}
	t.Cleanup(func() { m.Mu.Lock(); m.Users = 0; m.StopLocked(); m.Mu.Unlock() })
	m.SetPath("a", viaDirect, network.SmoothStartKbps)
	m.Users, m.Run = 1, m.EffLocked()
	screenOn()
	m.Live = true
	now, clock := time.Now().Add(time.Minute), time.Hour // sesudah layarnya menyala (screenOn)
	run := func(secs, fps int) {
		for ; secs > 0; secs-- {
			for i := 0; i < fps; i++ {
				clock += time.Second / time.Duration(fps)
				m.grab.add(clock)
			}
			now = now.Add(time.Second)
			m.JudgePace(now)
			m.JudgePace(now.Add(time.Millisecond)) // penonton kedua: detik yang sama tidak dihitung dua kali
		}
	}
	m.StartedAt = now.Add(-time.Minute)
	// macet, layar kunci tanpa agen, dan layar mati bukan PC yang lambat
	m.Live = false
	run(10, 25)
	m.Live = true
	agent.SecureNow.Store(true)
	run(10, 25)
	agent.SecureNow.Store(false)
	defer func() { ScreenLit.set(0, time.Now()); ScreenLit.set(1, time.Now()) }() // now di tes ini maju ke masa depan
	ScreenLit.set(0, now)
	run(10, 25)
	ScreenLit.set(1, now)
	if m.pace != (paceCtl{}) {
		t.Fatalf("dinilai selagi tidak ada yang bisa ditangkap: %+v", m.pace)
	}
	now = now.Add(2 * time.Second)
	if run(3, 70); m.EffLocked().FPS != 120 {
		t.Fatal("tiga detik lambat sudah menurunkan fps")
	}
	run(2, 70)
	m.Live, m.blind = true, time.Time{} // ffmpeg-nya tidak ada di tes ini; di PC sungguhan gambarnya jalan lagi
	if m.EffLocked().FPS != 60 || m.SrcMsg("a", 55)["why"] != "cpu" {
		t.Fatalf("70 dari 120 fps: %d fps, %v", m.EffLocked().FPS, m.SrcMsg("a", 55))
	}
	// lalu macet: yang disebut hanya itu, bukan PC yang lambat
	m.blind, m.Fails = time.Now().Add(-time.Minute), stallAfter
	if msg := m.SrcMsg("a", 0); msg["stall"] != "capture" || msg["why"] != nil {
		t.Errorf("perekam macet di PC yang tadi lambat: %v", msg)
	}
	m.Fails = 9
	// di bitrate yang dinaikkan, bitrate-nya dulu yang dikembalikan; baru sesudah itu masih lambat, fps-nya
	m.Apply(network.VideoSettings{FPS: 60})
	m.SetNetCap("a", 12000, 0)
	m.Run, m.Live, m.StartedAt = m.EffLocked(), true, now.Add(-time.Minute)
	if run(5, 40); m.EffLocked().FPS != 60 || m.EffLocked().BitrateKbps != network.FlowStart || !m.SessPath("a", m.Chosen, false, false, false, true).Heavy {
		t.Errorf("lambat di 12 Mbps: %d fps, %d kbps, terlalu berat %v", m.EffLocked().FPS, m.EffLocked().BitrateKbps, m.SessPath("a", m.Chosen, false, false, false, true).Heavy)
	}
	m.Run, m.Live, m.StartedAt = m.EffLocked(), true, now.Add(-time.Minute)
	if run(5, 40); m.EffLocked().FPS != 30 {
		t.Errorf("masih lambat di %d Mbps: %d fps", network.FlowStart/1000, m.EffLocked().FPS)
	}
	if m.Apply(network.VideoSettings{FPS: 90}); m.EffLocked().FPS != 90 {
		t.Errorf("pilihan baru tetap tertahan di %d fps", m.EffLocked().FPS)
	}
	m.pace.limit = 30
	if m.SetSecureMode(true); m.EffLocked().FPS != 90 {
		t.Errorf("sumber gambar berganti, tetap tertahan di %d fps", m.EffLocked().FPS)
	}
	m.Live, m.StartedAt = true, now.Add(-time.Minute)
	if run(10, 25); m.EffLocked().FPS != 90 {
		t.Errorf("gambar dari agen ikut dinilai: %d fps", m.EffLocked().FPS)
	}
	m.SetSecureMode(false)
	m.Apply(network.VideoSettings{FPS: 120, Mode: network.ModeSharp})
	m.Live, m.StartedAt = true, now.Add(-time.Minute)
	if run(10, 25); m.EffLocked().FPS != 120 || m.pace.limit != 0 {
		t.Errorf("mode Tajam ikut diturunkan: %d fps", m.EffLocked().FPS)
	}
}

// Bitrate yang pernah terlalu berat untuk CPU PC ini dilupakan sesudah pengontrol terakhir keluar, bukan sampai programnya dimulai ulang.
// Host SYSTEM memakai batas encoder CPU yang sama.
func TestMediaHeavyEnds(t *testing.T) {
	m := &Media{EncoderName: "libx264 (agen SYSTEM)", Chosen: network.VideoSettings{FPS: 60}, Users: 2, heavy: true}
	top := func() int {
		return m.SessPath("a", m.Chosen, false, false, false, true).Top(network.VideoSettings{FPS: 240})
	}
	if m.RemoveUser(); top() != 0 {
		t.Errorf("masih ada pengontrol: batas atas %d", top())
	}
	w, h := ScreenSize(0)
	if m.RemoveUser(); top() != min(network.PictureKbps(w, h, 0, 240)/4, network.NetTopKbps) {
		t.Errorf("semuanya sudah keluar: batas atas %d, harusnya seperempat dari %d", top(), network.PictureKbps(w, h, 0, 240))
	}
	if k := m.SessPath("a", m.Chosen, true, false, false, true).Top(network.VideoSettings{FPS: 240}); k != network.AutoLANKbps {
		t.Errorf("lewat LAN: %d", k)
	}
	m.AgentOnly = true
	if k := m.SessPath("a", m.Chosen, false, false, false, true).Top(network.VideoSettings{FPS: 240}); k != 0 {
		t.Errorf("host SYSTEM lewat internet: batas atas %d, harusnya awalnya saja", k)
	}
}

// jalur uji: kabel di jaringan yang sama (perlakuan LAN), langsung lewat internet, dan relay
var (
	viaLAN    = &network.PathState{Cls: network.PathLAN, OnLink: true, Judge: network.PathJudge{Near: true}}
	viaDirect = &network.PathState{Cls: network.PathP2P}
	viaRelay  = &network.PathState{Cls: network.PathRelay}
)
