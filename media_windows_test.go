package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMediaArgsX264NoFrameDelay(t *testing.T) {
	a := strings.Join((&Media{}).args("libx264", VideoSettings{FPS: 30, BitrateKbps: 4000}, false), " ")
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
	for enc, want := range map[string]string{"h264_qsv": " -async_depth 1 ", "h264_nvenc": " -delay 0 ", "h264_amf": " -async_depth 1 -frame_skipping 0 "} {
		if a := strings.Join((&Media{}).args(enc, VideoSettings{FPS: 60, BitrateKbps: 8000}, false), " "); !strings.Contains(a, want) || !strings.Contains(a, " -bf 0 ") {
			t.Errorf("%s menahan gambarnya: %s", enc, a)
		}
	}
}

func TestMediaBitrateChoice(t *testing.T) {
	m := &Media{settings: VideoSettings{FPS: 60}} // Otomatis; tanpa penonton encoder tidak dijalankan
	for _, k := range []int{500, 999, 500001, 900000} {
		m.Apply(VideoSettings{BitrateKbps: k, FPS: 60})
		if got := m.Settings().BitrateKbps; got != 0 {
			t.Fatalf("pilihan %d kbps diterima (jadi %d)", k, got)
		}
	}
	if m.Apply(VideoSettings{BitrateKbps: 80000, FPS: 60}); m.Settings().BitrateKbps != 80000 {
		t.Fatal("80 Mbps ditolak")
	}
	if m.Apply(VideoSettings{BitrateKbps: 0, FPS: 60}); m.Settings().BitrateKbps != 0 {
		t.Fatal("Otomatis ditolak")
	}
	// Otomatis: encoder mengikuti jalur penonton
	m.users = 1
	if got := m.effLocked(); got.BitrateKbps != smoothKbps || got.FPS != 60 {
		t.Fatalf("jalur belum diketahui: %+v", got)
	}
	m.SetPath("a", viaLAN, autoLANKbps)
	if got := m.effLocked().BitrateKbps; got != autoLANKbps {
		t.Fatalf("lewat LAN: %d kbps", got)
	}
	m.users = 0 // supaya SetNetCap tidak menjalankan ffmpeg
	m.SetNetCap("a", 12000, 0)
	m.users = 1
	if got := m.effLocked().BitrateKbps; got != 12000 {
		t.Fatalf("LAN padat: %d kbps", got)
	}
	m.users = 0
	m.EaseNetCap("a", 4000, 50) // gambar yang besar mengecil sebanyak cadangannya
	if s := m.effLocked(); s.Spares != 50 || !strings.Contains(strings.Join(m.args("libx264", s, false), " "), fmt.Sprintf("-bufsize %dk", vbvKbit(4000, 60, s.Mode == modeSmooth)*2/3)) {
		t.Errorf("cadangan %d%%: %v", s.Spares, m.args("libx264", s, false))
	}
	if m.SetNetCap("a", 4000, 0); m.effLocked().Spares != 0 {
		t.Errorf("tanpa cadangan: %d%%", m.effLocked().Spares)
	}
	m.EaseNetCap("a", 4000, 50)
	m.EndSession("a")
	if len(m.lan) != 0 || len(m.relay) != 0 || len(m.caps) != 0 || len(m.spares) != 0 {
		t.Fatalf("data sesi yang berakhir tertinggal: %v %v %v %v", m.lan, m.relay, m.caps, m.spares)
	}
}

// Frame tetap tiap 1/fps detik, juga saat layar diam: ddagrab tidak boleh diberi dup_frames=0. Frame tepat saat scroll
// berhenti dikodekan dengan jatah VBV kecil (teks dobel, kotak abu-abu); frame diam berikutnya yang memperhalusnya.
// Dengan dup_frames=0 frame itu tidak pernah datang dan gambar rusak menetap (diukur dengan x264: ±22 dB terus,
// dibanding ±37 dB 0,3 detik kemudian dengan fps tetap).
func TestMediaArgsCFR(t *testing.T) {
	s := VideoSettings{FPS: 60, BitrateKbps: 10000}
	for _, enc := range []string{"h264_nvenc", "h264_qsv", "h264_amf", "libx264"} {
		for _, probe := range []bool{false, true} {
			a := strings.Join((&Media{}).args(enc, s, probe), " ")
			if !strings.Contains(a, "ddagrab=output_idx=0:framerate=60:draw_mouse=0") {
				t.Errorf("%s: ddagrab berubah: %s", enc, a)
			}
			if strings.Contains(a, "dup_frames") || strings.Contains(a, " -r ") || strings.Contains(a, "fps_mode") {
				t.Errorf("%s (uji %v): frame layar diam dibuang, gambar tidak pernah diperhalus: %s", enc, probe, a)
			}
		}
	}
	if a := strings.Join(agentFFArgs(agentHello{FPS: 60, Bitrate: 8000}, agentMode{dda: true, enc: "h264_nvenc"}, 0), " "); strings.Contains(a, "dup_frames") {
		t.Errorf("agen layar kunci harus fps tetap: %s", a)
	}
}

// Mode Mulus: 30 fps, bitrate awal kecil, layar diam dihemat; LAN dan mode Tajam tidak berubah.
func TestMediaSmooth(t *testing.T) {
	m := &Media{settings: VideoSettings{FPS: 60, Mode: modeSmooth}}
	m.SetPath("a", viaDirect, smoothStartKbps)
	m.users = 1
	e := m.effLocked()
	if e.FPS != smoothFPS || e.BitrateKbps != smoothStartKbps || e.Mode != modeSmooth {
		t.Fatalf("mode Mulus: %+v", e)
	}
	a := strings.Join(m.args("libx264", e, false), " ")
	for _, want := range []string{"framerate=30", "mpdecimate=max=29:", "tmix=frames=10", "crop=iw:ih-56:0:0", "-fps_mode vfr", "-b:v 2000k", "-bufsize 266k", "-preset superfast", "zerolatency"} {
		if !strings.Contains(a, want) {
			t.Errorf("argumen Mulus tidak memuat %q: %s", want, a)
		}
	}
	if strings.Contains(a, grabKey) {
		t.Errorf("mode Mulus tidak dinilai kecepatannya, tetapi tangkapannya dihitung: %s", a)
	}
	m.settings.Mode = modeSharp
	if e := m.effLocked(); e.FPS != 60 || e.Mode != modeSharp {
		t.Fatalf("mode Tajam: %+v", e)
	}
	m.settings.Mode = modeAuto
	m.SetPath("a", viaLAN, autoLANKbps)
	if e := m.effLocked(); e.FPS != 60 || e.BitrateKbps != autoLANKbps || strings.Contains(strings.Join(m.args("libx264", e, false), " "), "mpdecimate") {
		t.Fatalf("lewat LAN harus tetap tajam: %+v", e)
	}
}

// Mode Otomatis lewat internet: FPS pilihan dengan perlakuan Mulus, juga selama ada penonton lewat relay, dan encoder hanya direstart bila
// FPS atau bitrate-nya berubah.
func TestMediaAutoFPS(t *testing.T) {
	m := &Media{encoder: "h264_nvenc", ffmpeg: t.TempDir() + `\tidak-ada.exe`, settings: VideoSettings{FPS: 120}}
	t.Cleanup(func() { m.mu.Lock(); m.users = 0; m.stopLocked(); m.mu.Unlock() })
	m.SetPath("a", viaDirect, smoothStartKbps)
	e := m.effLocked()
	a := strings.Join(m.args("libx264", e, false), " ")
	for _, want := range []string{"framerate=120", "mpdecimate=max=119:", "tmix=frames=240", grabKey, "-fps_mode vfr", "-b:v 2000k", "-bufsize 266k", "-preset superfast"} {
		if !strings.Contains(a, want) {
			t.Errorf("argumen tidak memuat %q: %s", want, a)
		}
	}
	m.SetPath("b", viaDirect, smoothStartKbps)
	m.users, m.run = 2, e // encoder dianggap sudah jalan
	m.fails = 9           // start yang gagal baru dicoba lagi 10 detik kemudian, sesudah tes ini
	for _, x := range []struct {
		name    string
		do      func()
		fps     int
		why     string // untuk penonton "a"
		restart bool
	}{
		{"jalur b berganti, tetap langsung", func() { m.ChangePath("b", viaDirect, smoothStartKbps) }, 120, "", false},
		{"b pindah ke relay", func() { m.ChangePath("b", viaRelay, smoothStartKbps) }, 120, "", false},
		{"bitrate b turun", func() { m.ChangePath("b", viaRelay, smoothMinKbps) }, 120, "", true},
		{"b keluar", func() { m.EndSession("b") }, 120, "", true},
		{"mode Mulus", func() { m.mu.Lock(); m.settings.Mode = modeSmooth; m.mu.Unlock() }, 30, "mode", false},
	} {
		gen := m.gen.Load()
		x.do()
		msg := m.SrcMsg("a", 25)
		why, sent := msg["why"]
		if msg["t"] != "src" || msg["fps"] != 25 || msg["want"] != x.fps || sent != (x.why != "") || (sent && why != x.why) {
			t.Errorf("%s: %v, harusnya %d fps, alasan %q", x.name, msg, x.fps, x.why)
		}
		if got := m.gen.Load() != gen; got != x.restart {
			t.Errorf("%s: restart %v, harusnya %v", x.name, got, x.restart)
		}
	}
}

// PC yang tidak sanggup fps pilihan (BUG-68): encoder turun ke yang sanggup, alasannya sampai ke pengontrol, dan sumber gambar atau
// pilihan yang berganti melupakannya. Gambar dari agen SYSTEM tidak dinilai.
func TestMediaJudgePace(t *testing.T) {
	m := &Media{encoder: "libx264", ffmpeg: t.TempDir() + `\tidak-ada.exe`, settings: VideoSettings{FPS: 120}, fails: 9}
	t.Cleanup(func() { m.mu.Lock(); m.users = 0; m.stopLocked(); m.mu.Unlock() })
	m.SetPath("a", viaDirect, smoothStartKbps)
	m.users, m.run = 1, m.effLocked()
	screenOn()
	m.live = true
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
	m.startedAt = now.Add(-time.Minute)
	// macet, layar kunci tanpa agen, dan layar mati bukan PC yang lambat
	m.live = false
	run(10, 25)
	m.live = true
	secureNow.Store(true)
	run(10, 25)
	secureNow.Store(false)
	screenLit.set(0, now)
	run(10, 25)
	screenLit.set(1, now)
	if m.pace != (paceCtl{}) {
		t.Fatalf("dinilai selagi tidak ada yang bisa ditangkap: %+v", m.pace)
	}
	now = now.Add(2 * time.Second)
	if run(3, 70); m.effLocked().FPS != 120 {
		t.Fatal("tiga detik lambat sudah menurunkan fps")
	}
	run(2, 70)
	m.live, m.blind = true, time.Time{} // ffmpeg-nya tidak ada di tes ini; di PC sungguhan gambarnya jalan lagi
	if m.effLocked().FPS != 60 || m.SrcMsg("a", 55)["why"] != "cpu" {
		t.Fatalf("70 dari 120 fps: %d fps, %v", m.effLocked().FPS, m.SrcMsg("a", 55))
	}
	// lalu macet: yang disebut hanya itu, bukan PC yang lambat
	m.blind, m.fails = time.Now().Add(-time.Minute), stallAfter
	if msg := m.SrcMsg("a", 0); msg["stall"] != "capture" || msg["why"] != nil {
		t.Errorf("perekam macet di PC yang tadi lambat: %v", msg)
	}
	m.fails = 9
	// di bitrate yang dinaikkan, bitrate-nya dulu yang dikembalikan; baru sesudah itu masih lambat, fps-nya
	m.Apply(VideoSettings{FPS: 60})
	m.SetNetCap("a", 12000, 0)
	m.run, m.live, m.startedAt = m.effLocked(), true, now.Add(-time.Minute)
	if run(5, 40); m.effLocked().FPS != 60 || m.effLocked().BitrateKbps != flowStart || !m.SessPath("a", m.settings, false, false, false, true).heavy {
		t.Errorf("lambat di 12 Mbps: %d fps, %d kbps, terlalu berat %v", m.effLocked().FPS, m.effLocked().BitrateKbps, m.SessPath("a", m.settings, false, false, false, true).heavy)
	}
	m.run, m.live, m.startedAt = m.effLocked(), true, now.Add(-time.Minute)
	if run(5, 40); m.effLocked().FPS != 30 {
		t.Errorf("masih lambat di %d Mbps: %d fps", flowStart/1000, m.effLocked().FPS)
	}
	if m.Apply(VideoSettings{FPS: 90}); m.effLocked().FPS != 90 {
		t.Errorf("pilihan baru tetap tertahan di %d fps", m.effLocked().FPS)
	}
	m.pace.limit = 30
	if m.SetSecureMode(true); m.effLocked().FPS != 90 {
		t.Errorf("sumber gambar berganti, tetap tertahan di %d fps", m.effLocked().FPS)
	}
	m.live, m.startedAt = true, now.Add(-time.Minute)
	if run(10, 25); m.effLocked().FPS != 90 {
		t.Errorf("gambar dari agen ikut dinilai: %d fps", m.effLocked().FPS)
	}
	m.SetSecureMode(false)
	m.Apply(VideoSettings{FPS: 120, Mode: modeSharp})
	m.live, m.startedAt = true, now.Add(-time.Minute)
	if run(10, 25); m.effLocked().FPS != 120 || m.pace.limit != 0 {
		t.Errorf("mode Tajam ikut diturunkan: %d fps", m.effLocked().FPS)
	}
}

// Bitrate yang pernah terlalu berat untuk CPU PC ini dilupakan sesudah pengontrol terakhir keluar, bukan sampai programnya dimulai ulang.
// Host SYSTEM memakai batas encoder CPU yang sama.
func TestMediaHeavyEnds(t *testing.T) {
	m := &Media{encoder: "libx264 (agen SYSTEM)", settings: VideoSettings{FPS: 60}, users: 2, heavy: true}
	top := func() int { return m.SessPath("a", m.settings, false, false, false, true).top(VideoSettings{FPS: 240}) }
	if m.RemoveUser(); top() != 0 {
		t.Errorf("masih ada pengontrol: batas atas %d", top())
	}
	w, h := screenSize(0)
	if m.RemoveUser(); top() != min(pictureKbps(w, h, 0, 240)/4, netTopKbps) {
		t.Errorf("semuanya sudah keluar: batas atas %d, harusnya seperempat dari %d", top(), pictureKbps(w, h, 0, 240))
	}
	if k := m.SessPath("a", m.settings, true, false, false, true).top(VideoSettings{FPS: 240}); k != autoLANKbps {
		t.Errorf("lewat LAN: %d", k)
	}
	m.agentOnly = true
	if k := m.SessPath("a", m.settings, false, false, false, true).top(VideoSettings{FPS: 240}); k != 0 {
		t.Errorf("host SYSTEM lewat internet: batas atas %d, harusnya awalnya saja", k)
	}
}

// jalur uji: kabel di jaringan yang sama (perlakuan LAN), langsung lewat internet, dan relay
var (
	viaLAN    = &pathState{cls: pathLAN, onLink: true, judge: pathJudge{near: true}}
	viaDirect = &pathState{cls: pathP2P}
	viaRelay  = &pathState{cls: pathRelay}
)

// Sesi yang berakhir persis saat tersambung tidak meninggalkan jalur atau batasnya di encoder bersama: penonton relay yang
// tertinggal akan menahan semua sesi Otomatis berikutnya di 30 fps (BUG-44).
func TestEndedSessionLeavesNoLimits(t *testing.T) {
	m := &Media{settings: VideoSettings{FPS: 60}}
	(&Session{media: m, sid: "uji-berakhir", closed: true}).onConnected()
	m.SetPath("a", viaRelay, smoothStartKbps)
	m.EndSession("a")
	m.SetNetCap("a", smoothMinKbps, 0)
	m.ChangePath("a", viaRelay, smoothStartKbps)
	if len(m.lan) != 0 || len(m.relay) != 0 || len(m.caps) != 0 {
		t.Fatalf("catatan sesi yang berakhir tertinggal: %v %v %v", m.lan, m.relay, m.caps)
	}
	m.SetPath("b", viaDirect, smoothKbps)
	m.users = 1
	if e := m.effLocked(); e.FPS != 60 || e.BitrateKbps != smoothKbps {
		t.Fatalf("sesi berikutnya tertahan: %+v", e)
	}
}
