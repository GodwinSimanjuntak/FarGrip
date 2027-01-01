package media

// Kapan encoder layar perlu dimulai ulang, dan kapan ia dianggap macet. Hitungannya di sini, tanpa Win32, supaya bisa dites di
// Linux; yang menjalankan ffmpeg ada di media_windows.go dan agent_windows.go.

import (
	"bufio"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"fargrip/internal/network"
)

const (
	// firstPictureMax: encoder yang selama ini belum mengirim gambar pertamanya dianggap macet. Sesudah gambar pertama tidak
	// ada batas: layar yang diam (layar privasi, monitor yang tidur) tetap dikirim ulang ffmpeg, jadi bukan tanda macet.
	// Layar yang benar-benar diam tidak memperlambatnya: Windows menggambar ulang desktopnya begitu perekam baru dibuka, dan gambar
	// pertamanya ada 2 sampai 27 ms kemudian (diukur di Windows Server 2025). Versi yang tidak begitu tertutup oleh batas yang makin
	// longgar (FirstPictureLimit) dan mulai ulang.
	firstPictureMax = 8 * time.Second
	// agentPictureMax: agen SYSTEM mencoba beberapa cara tangkap, masing-masing paling lama AgentTryMax (agentVideo). Yang gagal biasanya
	// berhenti sendiri saat itu juga; yang macet paling banyak tiga.
	agentPictureMax = 20 * time.Second
	AgentTryMax     = 5 * time.Second
	AgentRekamMax   = 3 * time.Second // perekam sendiri: programnya kecil, jadi yang belum mengirim apa pun selama ini macet
	// stallAfter: sesudah gagal sebanyak ini berturut-turut pengontrol dikabari, ±25 detik sesudah yang pertama dimulai. Percobaannya
	// jalan terus, jadi PC yang hanya lambat bisa sempat menampilkan pemberitahuan itu sebelum gambarnya datang.
	stallAfter = 2
)

// StartVideo = pilihan awal gambar, sama untuk aplikasi dan host SYSTEM: 60 fps dan bitrate Otomatis (LAN 30 Mbps, internet
// mulai 4 Mbps, lihat flowctl.go; mode Tajam 10).
func StartVideo() network.VideoSettings { return network.VideoSettings{FPS: 60} }

func clampInt(v, lo, hi int) int { return max(lo, min(hi, v)) }

// AgentPicks = pengaturan yang benar-benar dipakai agen SYSTEM dari s: lewat DXGI paling tinggi 60 fps, lewat cara cadangan
// (gdi) 30 fps dan lebar 1280 supaya tetap responsif. Monitornya selalu yang utama, dipilih agen sendiri.
func AgentPicks(s network.VideoSettings, gdi bool) network.VideoSettings {
	s.Monitor, s.LongTail, s.Spares = 0, false, 0
	if gdi {
		s.FPS, s.BitrateKbps, s.Mode = clampInt(s.FPS, 5, 30), clampInt(s.BitrateKbps, 500, 40000), network.ModeAuto
		if s.MaxWidth = clampInt(s.MaxWidth, 0, 3840); s.MaxWidth == 0 || s.MaxWidth > 1280 {
			s.MaxWidth = 1280
		}
		return s
	}
	s.FPS, s.BitrateKbps, s.MaxWidth = clampInt(s.FPS, 10, 60), clampInt(s.BitrateKbps, 500, network.PickOldKbps), clampInt(s.MaxWidth, 0, 7680)&^1
	if s.MaxWidth > 0 && s.MaxWidth < 320 {
		s.MaxWidth = 320
	}
	return s
}

// OwnPicks = AgentPicks bila agennya memakai perekam sendiri, yang sanggup lebih dari 60 fps.
func OwnPicks(s network.VideoSettings) network.VideoSettings {
	fps := clampInt(s.FPS, 10, 240)
	s = AgentPicks(s, false)
	s.FPS = fps
	return s
}

// videoSource = dari mana gambar encoder yang sedang jalan: ffmpeg proses ini (gpu = tanpa penyaring layar diam, jadi tanpa
// LongTail), atau agen SYSTEM (gdi = cara cadangannya, own = perekam sendiri).
type videoSource struct{ Agent, Gdi, own, gpu bool }

// uses = semua yang ikut menentukan argumen ffmpeg di sumber itu, bila encoder diminta memakai s.
func (v videoSource) uses(s network.VideoSettings) network.VideoSettings {
	if v.Agent && v.own {
		return OwnPicks(s)
	}
	if v.Agent {
		return AgentPicks(s, v.Gdi)
	}
	if v.gpu {
		s.LongTail = false
	}
	return s
}

// stale: encoder yang dimulai dengan run perlu dimulai ulang supaya sesuai dengan want. Itu membuat semua penonton tersendat
// sebentar, jadi hanya bila ada argumen ffmpeg yang memang berubah. run dan want = hasil SharedSettings.
func (v videoSource) stale(run, want network.VideoSettings) bool { return v.uses(run) != v.uses(want) }

// AgentSuffix di belakang nama encoder: gambarnya dari agen SYSTEM, yang memilih encodernya sendiri.
const AgentSuffix = " (agen SYSTEM)"

// cpuEncoder: gambarnya dikodekan CPU, juga di agen SYSTEM.
func cpuEncoder(name string) bool { return strings.HasPrefix(name, "libx264") }

// PickedKbps = batas bitrate sebuah sesi begitu pilihan di menu berganti dari was ke now; cur = batasnya sekarang. Yang sedang
// lancar lewat internet dilanjutkan:
//   - Otomatis yang tetap Otomatis: paling tinggi batas atas pilihan barunya, dan dari sana FlowCtl yang menguji;
//   - Mulus: naik ke titik awalnya hanya bila selama ini yang menahan pilihannya, bukan jaringannya.
//
// Selain itu sama dengan titik awal pengaturnya (NewFlowCtl, PathCtl).
func PickedKbps(was, now network.VideoSettings, p network.SessPath, cur int) int {
	wasLAN, lan := p.Lan(was.Mode), p.Lan(now.Mode)
	had := network.FlowFor(was.Mode, wasLAN, p.Able)
	if network.FlowFor(now.Mode, lan, p.Able) {
		start, ceil := network.FlowLevels(now.BitrateKbps, p.Top(now), p.Relay)
		if had {
			return min(cur, ceil)
		}
		return min(max(cur, network.RelayStart), start)
	}
	auto := lan && now.BitrateKbps == 0 && now.Mode != network.ModeSmooth
	if was.BitrateKbps == now.BitrateKbps && was.Mode == now.Mode {
		if auto && p.W > 0 { // gambarnya mengecil
			return min(cur, p.Top(now))
		}
		return cur
	}
	smooth := network.SmoothFor(now.Mode, lan)
	if auto && wasLAN && !network.SmoothFor(was.Mode, wasLAN) && was.BitrateKbps == 0 {
		return cur // Otomatis ke Tajam lewat LAN: yang sudah terbukti muat diteruskan
	}
	top := network.SessionMax(now.BitrateKbps, lan, smooth)
	if !smooth {
		return top
	}
	from := network.SmoothStartKbps
	if network.SmoothFor(was.Mode, wasLAN) {
		held := network.SessionMax(was.BitrateKbps, wasLAN, true)
		if had {
			_, held = network.FlowLevels(was.BitrateKbps, p.Top(was), p.Relay)
		}
		if cur < held {
			from = max(cur, network.SmoothMinKbps)
		} else {
			from = max(from, cur)
		}
	}
	return min(top, from)
}

// PickFlow = pengatur bitrate mode Otomatis sesuai pilihan set dan jalurnya: yang sedang jalan diteruskan, atau yang baru mulai
// dari limit (0 = awalnya); nil bila sesi ini memakai RateCtl.
func PickFlow(flow *network.FlowCtl, v *network.StreamCtl, set network.VideoSettings, p network.SessPath, limit int) *network.FlowCtl {
	switch use := network.FlowFor(set.Mode, p.Lan(set.Mode), p.Able); {
	case use && flow == nil:
		flow = network.NewFlowCtl(v.Wire, set.BitrateKbps, p.Top(set), p.Relay, limit)
	case use:
		flow.Levels(set.BitrateKbps, p.Top(set), p.Relay)
	case flow != nil:
		flow = nil
		v.Wire.Stop()
	}
	if flow != nil {
		flow.Pad = p.Pad(set)
	}
	return flow
}

// retryWait = jeda sebelum encoder yang gagal fails kali berturut-turut dicoba lagi: 1 detik, makin panjang sampai 10.
func retryWait(fails int) time.Duration { return time.Duration(clampInt(fails, 1, 10)) * time.Second }

// FirstPictureLimit = batas gambar pertama sesudah gagal fails kali berturut-turut: berlipat dua, sampai delapan kali lipat. PC yang
// lambat memulai ffmpeg tidak pernah mendapat gambar bila tiap percobaannya dipotong di waktu yang sama.
func FirstPictureLimit(limit time.Duration, fails int) time.Duration {
	return limit << clampInt(fails, 0, 3)
}

// agentRetryWait: aliran agen berakhir setiap desktop berganti (kunci, UAC, Default), jadi yang pertama disambung lagi segera;
// yang berkali-kali tanpa gambar menunggu makin lama.
func agentRetryWait(fails int) time.Duration {
	if fails <= 1 {
		return 300 * time.Millisecond
	}
	return retryWait(fails - 1)
}

// pictureWait = berapa lama lagi gambar pertama encoder yang dimulai pada started masih ditunggu; 0 = macet. dark: Windows
// sedang mematikan layarnya (atau layar aman yang memang tidak bisa ditangkap menutupinya), jadi tidak ada gambar baru dan itu
// wajar. Sesudah menyala lagi (lit) encoder mendapat seluruh waktunya.
func pictureWait(now, started, lit time.Time, dark bool, limit time.Duration) time.Duration {
	if dark {
		return limit
	}
	if lit.After(started) {
		started = lit
	}
	return max(0, limit-now.Sub(started))
}

// stallWhy = sebab tidak ada gambar baru, untuk pengontrol ("stall" di pesan "src"): "dark" (Windows mematikan layarnya),
// "capture" (berkali-kali dicoba tanpa hasil), atau "" bila gambarnya jalan atau belum selama itu hilang. blind = sejak kapan
// tidak ada gambar; nol = ada, atau encoder tidak jalan.
func stallWhy(now, blind time.Time, dark bool, fails int) string {
	switch {
	case blind.IsZero() || now.Sub(blind) < firstPictureMax:
		return ""
	case dark:
		return "dark"
	case fails >= stallAfter:
		return "capture"
	}
	return ""
}

// screenLight = keadaan layar menurut Windows (GUID_CONSOLE_DISPLAY_STATE). Nilai nol = menyala, atau tidak diketahui.
type screenLight struct {
	mu  sync.Mutex
	off bool
	lit time.Time // terakhir kali menyala lagi
}

// set: 0 = mati, 1 = menyala, 2 = redup.
func (l *screenLight) set(state uint32, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.off && state != 0 {
		l.lit = now
	}
	l.off = state == 0
}

func (l *screenLight) Get() (off bool, lit time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.off, l.lit
}

// AgentHead = baris JSON yang ditulis agen sebelum aliran FLV-nya, bila diminta (AgentHello.Head).
type AgentHead struct {
	GDI bool   `json:"gdi"`           // layar ditangkap dengan cara cadangan
	Own bool   `json:"own,omitempty"` // alirannya dari perekam sendiri (rekam.go), dan perintah untuknya diterima lewat pipa yang sama
	Enc string `json:"enc,omitempty"` // encoder yang dipakai
}

// readAgentHead mengambil baris itu dari br. Aliran tanpa baris itu (langsung FLV) tidak disentuh, dan ok = false.
func readAgentHead(br *bufio.Reader) (h AgentHead, ok bool) {
	if b, err := br.Peek(1); err != nil || b[0] != '{' {
		return h, false
	}
	line, err := br.ReadSlice('\n')
	return h, err == nil && json.Unmarshal(line, &h) == nil
}
