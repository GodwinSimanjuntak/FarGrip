package media

import (
	"bufio"
	"io"
	"strings"
	"testing"
	"time"

	"fargrip/internal/network"
)

// Encoder dimulai ulang hanya bila ada argumen ffmpeg yang berubah, dan setiap yang masuk ke argumen itu ikut dibandingkan:
// juga perlakuannya, yang menentukan preset, penyaring layar diam, dan ukuran buffer (BUG-59, BUG-67).
func TestEncoderStale(t *testing.T) {
	base := network.VideoSettings{BitrateKbps: 8000, FPS: 60, Mode: network.ModeSharp}
	with := func(f func(*network.VideoSettings)) network.VideoSettings { s := base; f(&s); return s }
	own, agent, gdi := videoSource{}, videoSource{Agent: true}, videoSource{Agent: true, Gdi: true}
	fast := with(func(s *network.VideoSettings) { s.FPS = 120 })
	for _, x := range []struct {
		name            string
		run, want       network.VideoSettings
		own, agent, gdi bool // perlu dimulai ulang di sumber itu
	}{
		{"tidak ada yang berubah", base, base, false, false, false},
		{"bitrate", base, with(func(s *network.VideoSettings) { s.BitrateKbps = 9000 }), true, true, true},
		{"kursor", base, with(func(s *network.VideoSettings) { s.DrawCursor = true }), true, true, true},
		{"lebar", base, with(func(s *network.VideoSettings) { s.MaxWidth = 960 }), true, true, true},
		{"lebar yang sama di cara cadangan", base, with(func(s *network.VideoSettings) { s.MaxWidth = 1920 }), true, true, false},
		{"monitor: agen selalu di monitor utama", base, with(func(s *network.VideoSettings) { s.Monitor = 1 }), true, false, false},
		{"perlakuan saja", base, with(func(s *network.VideoSettings) { s.Mode = network.ModeSmooth }), true, true, false},
		{"ekor penajam", with(func(s *network.VideoSettings) { s.Mode = network.ModeSmooth }), with(func(s *network.VideoSettings) { s.Mode, s.LongTail = network.ModeSmooth, true }), true, false, false},
		{"60 ke 120 fps", base, fast, true, false, false},
		{"120 ke 144 fps", fast, with(func(s *network.VideoSettings) { s.FPS = 144 }), true, false, false},
		{"60 ke 30 fps", base, with(func(s *network.VideoSettings) { s.FPS = 30 }), true, true, false},
	} {
		if a, b, c := own.stale(x.run, x.want), agent.stale(x.run, x.want), gdi.stale(x.run, x.want); a != x.own || b != x.agent || c != x.gdi {
			t.Errorf("%s: ffmpeg biasa %v, agen %v, agen cadangan %v; harusnya %v, %v, %v", x.name, a, b, c, x.own, x.agent, x.gdi)
		}
	}
	if long := with(func(s *network.VideoSettings) { s.LongTail = true }); (videoSource{gpu: true}).stale(base, long) {
		t.Error("encoder GPU tidak memakai penyaring layar diam, jadi ekornya tidak mengubah apa pun")
	}
	// jalur satu-satunya sesi berganti, bitrate dipilih sendiri: hanya perlakuannya yang berubah
	pick := network.VideoSettings{BitrateKbps: 8000, FPS: 60}
	caps := map[string]int{"a": 8000}
	near := network.SharedSettings(pick, map[string]bool{"a": true}, caps, 0)
	far := network.SharedSettings(pick, map[string]bool{"a": false}, caps, 0)
	if near.BitrateKbps != far.BitrateKbps || near.FPS != far.FPS || !own.stale(near, far) {
		t.Errorf("LAN ke internet dengan bitrate pilihan sendiri: %+v ke %+v harus dimulai ulang", near, far)
	}
}

// Batas agen dipakai dua tempat: argumen ffmpeg-nya, dan fps yang dilaporkan host.
func TestAgentPicks(t *testing.T) {
	s := network.VideoSettings{BitrateKbps: 30000, FPS: 144, Monitor: 2, MaxWidth: 1921, Mode: network.ModeSmooth, DrawCursor: true}
	if got, want := AgentPicks(s, false), (network.VideoSettings{BitrateKbps: 30000, FPS: 60, MaxWidth: 1920, Mode: network.ModeSmooth, DrawCursor: true}); got != want {
		t.Errorf("DXGI: %+v, harusnya %+v", got, want)
	}
	if got, want := AgentPicks(s, true), (network.VideoSettings{BitrateKbps: 30000, FPS: 30, MaxWidth: 1280, DrawCursor: true}); got != want {
		t.Errorf("cadangan: %+v, harusnya %+v", got, want)
	}
	if got := AgentPicks(StartVideo(), false).FPS; got != 60 {
		t.Errorf("pilihan awal di host SYSTEM: %d fps", got)
	}
}

// Host SYSTEM selalu memakai CPU, walau nama encodernya bukan persis "libx264".
func TestCPUEncoder(t *testing.T) {
	for name, want := range map[string]bool{"libx264": true, "libx264 (agen SYSTEM)": true, "h264_nvenc": false, "h264_qsv": false, "h264_amf": false} {
		if cpuEncoder(name) != want {
			t.Errorf("%s: CPU %v", name, !want)
		}
	}
}

// Satu pilihan di menu = satu kali mulai ulang: batas yang dihitung saat pilihan itu diterapkan (Media.Apply) sama dengan
// batas pengatur sesinya sedetik kemudian, RateCtl maupun FlowCtl (BUG-59).
func TestPickedKbps(t *testing.T) {
	now := time.Now()
	modes := []string{network.ModeAuto, network.ModeSmooth, network.ModeSharp}
	for _, p := range []network.SessPath{{Near: true, Able: true}, {Able: true, W: 1920, H: 1080}, {Relay: true, Able: true}, {}, {Relay: true}} {
		path := &network.PathState{Cls: network.PathP2P}
		if p.Near {
			path = &network.PathState{Cls: network.PathLAN, OnLink: true, Judge: network.PathJudge{Near: true}}
		}
		for i := 0; i < len(modes)*len(modes)*4*4; i++ {
			a := network.VideoSettings{Mode: modes[i%3], FPS: 120}
			b := network.VideoSettings{Mode: modes[i/3%3], BitrateKbps: []int{0, 1000, 8000, 50000}[i/9%4], FPS: []int{120, 60}[i/36%2]}
			cur := network.PathCtl(a.BitrateKbps, a.Mode, path, now).Cur
			v := &network.StreamCtl{Wire: network.NewWire()}
			flow := PickFlow(nil, v, a, p, 0)
			if flow != nil {
				if i/72%2 == 1 {
					flow.Limit = flow.Ceil // sudah terbukti muat
				}
				cur = flow.Limit
			}
			got := PickedKbps(a, b, p, cur)
			var want int
			if flow = PickFlow(flow, v, b, p, got); flow != nil {
				want = flow.Limit
			} else if network.SmoothFor(b.Mode, p.Near) {
				want = max(min(got, network.SessionMax(b.BitrateKbps, p.Near, true)), min(network.SmoothMinKbps, network.SessionMax(b.BitrateKbps, p.Near, true)))
			} else {
				want = network.PathCtl(b.BitrateKbps, b.Mode, path, now).Cur
			}
			if got != want {
				t.Errorf("%+v, %+v ke %+v dari %d kbps: batas %d, pengaturnya %d", p, a, b, cur, got, want)
			}
		}
	}
	auto := network.VideoSettings{FPS: 60}
	set := func(mode string, kbps int) network.VideoSettings {
		return network.VideoSettings{Mode: mode, BitrateKbps: kbps, FPS: 60}
	}
	lan, net, relay, deaf := network.SessPath{Near: true, Able: true, W: 3840, H: 2160}, network.SessPath{Able: true, W: 1920, H: 1080}, network.SessPath{Relay: true, Able: true}, network.SessPath{}
	for _, x := range []struct {
		name     string
		was, now network.VideoSettings
		p        network.SessPath
		cur, k   int
	}{
		{"internet, sudah naik, bitrate lebih tinggi", auto, set("", 20000), net, 6000, 6000},
		{"internet, padat, bitrate lebih tinggi", auto, set("", 20000), net, 900, 900},
		{"internet, bitrate lebih rendah", auto, set("", 3000), net, 6000, 3000},
		{"internet, 720p dari 120 ke 60 fps: batas atasnya ikut turun", network.VideoSettings{FPS: 120}, auto, network.SessPath{Able: true, W: 1280, H: 720}, 30000, 24883},
		{"internet, Otomatis ke Mulus", auto, set(network.ModeSmooth, 0), net, 6000, network.SmoothKbps},
		{"internet, Otomatis yang padat ke Mulus", auto, set(network.ModeSmooth, 0), net, 700, network.SmoothMinKbps},
		{"internet, Tajam ke Otomatis: harus terbukti dulu", set(network.ModeSharp, 0), auto, net, 10000, network.FlowStart},
		{"internet, Mulus ke Otomatis", set(network.ModeSmooth, 0), auto, net, 2500, 2500},
		{"relay, bitrate lebih tinggi", auto, set("", 20000), relay, 3000, 3000},
		{"tanpa laporan, sudah naik, bitrate lebih tinggi", auto, set("", 20000), deaf, 3100, 3100},
		{"tanpa laporan, yang menahan tadi pilihannya sendiri", set("", 1000), set("", 20000), deaf, 1000, network.SmoothStartKbps},
		{"Tajam ke Mulus: belum tentu lancar", set(network.ModeSharp, 0), set(network.ModeSmooth, 0), net, 10000, network.SmoothStartKbps},
		{"Mulus, bitrate lebih tinggi", set(network.ModeSmooth, 0), set(network.ModeSmooth, 20000), net, 3100, 3100},
		{"hanya fps yang diganti, LAN", auto, network.VideoSettings{FPS: 120}, lan, 8000, 8000},
		{"LAN, Otomatis yang sudah naik ke Tajam", auto, set(network.ModeSharp, 0), lan, 195000, 195000},
		{"LAN, Otomatis yang sudah naik ke Mulus", auto, set(network.ModeSmooth, 0), lan, 195000, network.SmoothStartKbps},
		{"LAN, Otomatis yang sudah naik, gambarnya mengecil", auto, network.VideoSettings{FPS: 60, MaxWidth: 1920}, lan, 195000, 55987},
		{"LAN, Otomatis yang sudah naik ke 100 Mbps", auto, set("", 100000), lan, 195000, 100000},
		{"serat, Otomatis ke Tajam", auto, set(network.ModeSharp, 0), network.SessPath{Near: true, Apart: true, Able: true, W: 1920, H: 1080}, 12000, network.AutoLANKbps},
		{"serat, Tajam ke Otomatis: harus terbukti dulu", set(network.ModeSharp, 0), auto, network.SessPath{Near: true, Apart: true, Able: true, W: 1920, H: 1080}, 30000, network.FlowStart},
		{"LAN yang tadi padat, pilihan baru", auto, set("", 50000), lan, 8000, 50000},
	} {
		if got := PickedKbps(x.was, x.now, x.p, x.cur); got != x.k {
			t.Errorf("%s: %d kbps, harusnya %d", x.name, got, x.k)
		}
	}
}

// Encoder tanpa gambar pertama dianggap macet sesudah batasnya, tetapi tidak selama Windows mematikan layarnya, dan sesudah
// menyala lagi ia mendapat seluruh waktunya (BUG-21).
func TestPictureWait(t *testing.T) {
	start := time.Now()
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	var none time.Time
	for _, x := range []struct {
		name string
		now  float64
		lit  time.Time
		dark bool
		want time.Duration
	}{
		{"baru dimulai", 0, none, false, 8 * time.Second},
		{"belum lewat", 7, none, false, time.Second},
		{"lewat", 8, none, false, 0},
		{"jauh lewat", 60, none, false, 0},
		{"layar mati", 60, none, true, 8 * time.Second},
		{"layar baru menyala", 61, at(60), false, 7 * time.Second},
		{"layar sudah lama menyala", 68, at(60), false, 0},
		{"menyala sebelum encoder dimulai", 8, at(-5), false, 0},
	} {
		if got := pictureWait(at(x.now), start, x.lit, x.dark, firstPictureMax); got != x.want {
			t.Errorf("%s: %v, harusnya %v", x.name, got, x.want)
		}
	}
	var l screenLight
	if off, _ := l.Get(); off {
		t.Error("keadaan yang tidak diketahui dianggap mati")
	}
	l.set(1, at(0))
	if _, lit := l.Get(); !lit.IsZero() {
		t.Error("kabar pertama \"menyala\" dianggap baru menyala")
	}
	l.set(0, at(1))
	if off, _ := l.Get(); !off {
		t.Error("layar mati tidak tercatat")
	}
	l.set(2, at(2)) // redup = menyala
	if off, lit := l.Get(); off || !lit.Equal(at(2)) {
		t.Errorf("layar menyala lagi: mati %v, sejak %v", off, lit)
	}
}

func TestStallWhy(t *testing.T) {
	now := time.Now()
	long, short := now.Add(-time.Minute), now.Add(-time.Second)
	for _, x := range []struct {
		name  string
		blind time.Time
		dark  bool
		fails int
		want  string
	}{
		{"gambarnya jalan", time.Time{}, false, 0, ""},
		{"gambarnya jalan, layar mati", time.Time{}, true, 0, ""},
		{"sedang dimulai ulang", short, false, 0, ""},
		{"baru gagal sekali", long, false, stallAfter - 1, ""},
		{"gagal terus", long, false, stallAfter, "capture"},
		{"gagal terus, tetapi baru sebentar", short, false, stallAfter + 2, ""},
		{"layar mati, baru saja", short, true, stallAfter, ""},
		{"layar mati: itu sebabnya, bukan perekamnya", long, true, stallAfter, "dark"},
	} {
		if got := stallWhy(now, x.blind, x.dark, x.fails); got != x.want {
			t.Errorf("%s: %q, harusnya %q", x.name, got, x.want)
		}
	}
	var got []string
	for _, n := range []int{0, 1, 2, 9, 10, 50} {
		got = append(got, retryWait(n).String()+"/"+agentRetryWait(n).String())
	}
	if s := strings.Join(got, " "); s != "1s/300ms 1s/300ms 2s/1s 9s/8s 10s/9s 10s/10s" {
		t.Errorf("jeda coba lagi (biasa/agen): %s", s)
	}
	for n, want := range []time.Duration{8, 16, 32, 64, 64} {
		if got := FirstPictureLimit(firstPictureMax, n); got != want*time.Second {
			t.Errorf("gagal %d kali: batas gambar pertama %v, harusnya %d detik", n, got, want)
		}
		if a, h := FirstPictureLimit(AgentTryMax, n), FirstPictureLimit(agentPictureMax, n); 3*a >= h {
			t.Errorf("gagal %d kali: agen menunggu 3 x %v, host memutusnya sesudah %v", n, a, h)
		}
	}
}

// Agen mendahului FLV dengan satu baris tentang cara tangkapnya; aliran tanpa baris itu dibaca utuh.
func TestAgentHead(t *testing.T) {
	for _, x := range []struct {
		in, rest string
		gdi, ok  bool
	}{
		{"{\"gdi\":true}\nFLV\x01", "FLV\x01", true, true},
		{"{\"gdi\":false,\"baru\":1}\nFLV\x01", "FLV\x01", false, true},
		{"FLV\x01{\n", "FLV\x01{\n", false, false},
		{"", "", false, false},
	} {
		br := bufio.NewReader(strings.NewReader(x.in))
		h, ok := readAgentHead(br)
		rest, _ := io.ReadAll(br)
		if h.GDI != x.gdi || ok != x.ok || string(rest) != x.rest {
			t.Errorf("%q: %+v %v, sisanya %q", x.in, h, ok, rest)
		}
	}
}
