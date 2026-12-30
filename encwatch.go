package main

// Kapan encoder layar perlu dimulai ulang, dan kapan ia dianggap macet. Hitungannya di sini, tanpa Win32, supaya bisa dites di
// Linux; yang menjalankan ffmpeg ada di media_windows.go dan agent_windows.go.

import (
	"bufio"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

const (
	// firstPictureMax: encoder yang selama ini belum mengirim gambar pertamanya dianggap macet. Sesudah gambar pertama tidak
	// ada batas: layar yang diam (layar privasi, monitor yang tidur) tetap dikirim ulang ffmpeg, jadi bukan tanda macet.
	// Layar yang benar-benar diam tidak memperlambatnya: Windows menggambar ulang desktopnya begitu perekam baru dibuka, dan gambar
	// pertamanya ada 2 sampai 27 ms kemudian (diukur di Windows Server 2025). Versi yang tidak begitu tertutup oleh batas yang makin
	// longgar (firstPictureLimit) dan mulai ulang.
	firstPictureMax = 8 * time.Second
	// agentPictureMax: agen SYSTEM mencoba sampai tiga cara tangkap, masing-masing agentTryMax (agentVideo).
	agentPictureMax = 20 * time.Second
	agentTryMax     = 5 * time.Second
	// stallAfter: sesudah gagal sebanyak ini berturut-turut pengontrol dikabari, ±25 detik sesudah yang pertama dimulai. Percobaannya
	// jalan terus, jadi PC yang hanya lambat bisa sempat menampilkan pemberitahuan itu sebelum gambarnya datang.
	stallAfter = 2
)

// startVideo = pilihan awal gambar, sama untuk aplikasi dan host SYSTEM: 60 fps dan bitrate Otomatis (LAN 30 Mbps, internet
// mulai 4 Mbps, lihat flowctl.go; mode Tajam 10).
func startVideo() VideoSettings { return VideoSettings{FPS: 60} }

func clampInt(v, lo, hi int) int { return max(lo, min(hi, v)) }

// agentPicks = pengaturan yang benar-benar dipakai agen SYSTEM dari s: lewat DXGI paling tinggi 60 fps, lewat cara cadangan
// (gdi) 30 fps dan lebar 1280 supaya tetap responsif. Monitornya selalu yang utama, dipilih agen sendiri.
func agentPicks(s VideoSettings, gdi bool) VideoSettings {
	s.Monitor, s.LongTail, s.Spares = 0, false, 0
	if gdi {
		s.FPS, s.BitrateKbps, s.Mode = clampInt(s.FPS, 5, 30), clampInt(s.BitrateKbps, 500, 40000), modeAuto
		if s.MaxWidth = clampInt(s.MaxWidth, 0, 3840); s.MaxWidth == 0 || s.MaxWidth > 1280 {
			s.MaxWidth = 1280
		}
		return s
	}
	s.FPS, s.BitrateKbps, s.MaxWidth = clampInt(s.FPS, 10, 60), clampInt(s.BitrateKbps, 500, pickOldKbps), clampInt(s.MaxWidth, 0, 7680)&^1
	if s.MaxWidth > 0 && s.MaxWidth < 320 {
		s.MaxWidth = 320
	}
	return s
}

// videoSource = dari mana gambar encoder yang sedang jalan: ffmpeg proses ini (gpu = tanpa penyaring layar diam, jadi tanpa
// LongTail), atau agen SYSTEM (gdi = cara cadangannya).
type videoSource struct{ agent, gdi, gpu bool }

// uses = semua yang ikut menentukan argumen ffmpeg di sumber itu, bila encoder diminta memakai s.
func (v videoSource) uses(s VideoSettings) VideoSettings {
	if v.agent {
		return agentPicks(s, v.gdi)
	}
	if v.gpu {
		s.LongTail = false
	}
	return s
}

// stale: encoder yang dimulai dengan run perlu dimulai ulang supaya sesuai dengan want. Itu membuat semua penonton tersendat
// sebentar, jadi hanya bila ada argumen ffmpeg yang memang berubah. run dan want = hasil sharedSettings.
func (v videoSource) stale(run, want VideoSettings) bool { return v.uses(run) != v.uses(want) }

// sessPath = yang ikut menentukan pengatur bitrate sebuah sesi: jalurnya dekat, tetapi bukan jaringan yang sama (apart), lewat relay,
// pengontrolnya melaporkan nasib tiap paket (flowFor) dan HP, dan ukuran layar yang ditangkap.
type sessPath struct {
	near, apart, relay, able, phone bool
	agent                           bool // host SYSTEM: gambarnya selalu dari agen
	w, h                            int
	cpu, heavy                      bool // encodernya libx264; dan PC-nya pernah tidak sanggup karena bitrate-nya
}

// cpuEncoder: gambarnya dikodekan CPU. Host SYSTEM selalu begitu, dengan nama encodernya sendiri (NewAgentMedia).
func cpuEncoder(name string) bool { return strings.HasPrefix(name, "libx264") }

// lan: bitrate-nya memakai perlakuan LAN di mode ini.
func (p sessPath) lan(mode string) bool { return lanRate(mode, p.near, p.apart, p.able) }

const phoneKbps = 10000 // Otomatis lewat internet ke HP, gambar dan ujiannya bersama-sama: 30 Mbps menghabiskan 13 GB kuota sejam untuk layar sebesar tangan

// pictureKbps = bitrate yang masih berguna untuk gambar w x h yang diperkecil sampai lebar maxW (0 = tidak): 1080p60 ±56 Mbps,
// 1440p60 ±100, 4K60 ±224, dan tidak lebih dari yang muat di penerimanya (fitFrame).
func pictureKbps(w, h, maxW, fps int) int {
	px := float64(w) * float64(h)
	if maxW > 0 && maxW < w {
		px *= float64(maxW) / float64(w) * float64(maxW) / float64(w)
	}
	return fitFrame(int(min(px*float64(fps)*autoBits/1000, pickTopKbps)), fps)
}

// top = batas atas bitrate Otomatis dengan pilihan s, satu-satunya tempat yang menentukannya. Lewat LAN paling sedikit autoLANKbps, dan
// tidak lebih dari itu untuk encoder CPU dan HP. Lewat internet paling banyak netTopKbps. libx264 di sana mendapat seperempat dari yang
// berguna untuk gambarnya, karena pemakaian CPU-nya sebanding dengan bitrate-nya (1080p: di 12 Mbps satu setengah kali di 4 Mbps, di 56
// Mbps tiga kali); yang tidak sanggup, dan host SYSTEM, tetap di awalnya.
func (p sessPath) top(s VideoSettings) int {
	top := pictureKbps(p.w, p.h, s.MaxWidth, s.FPS)
	if p.lan(s.Mode) {
		if p.cpu || p.phone {
			return autoLANKbps
		}
		return max(top, autoLANKbps)
	}
	if p.cpu {
		top /= 4
	}
	if p.heavy || p.agent { // sanggup tidaknya agen belum dinilai (BUG-80), dan yang tampil biasanya layar login
		top = 0 // flowLevels: paling sedikit flowStart
	}
	if p.phone {
		top = min(top, phoneKbps)
	}
	return min(top, netTopKbps)
}

// pad = paling banyak sekian kbps yang dikirim untuk menguji jalurnya (flowCtl.pad); 0 = tidak dibatasi.
func (p sessPath) pad(s VideoSettings) int {
	if p.phone && s.BitrateKbps == 0 {
		return phoneKbps
	}
	return 0
}

// pickedKbps = batas bitrate sebuah sesi begitu pilihan di menu berganti dari was ke now; cur = batasnya sekarang. Yang sedang
// lancar lewat internet dilanjutkan:
//   - Otomatis yang tetap Otomatis: paling tinggi batas atas pilihan barunya, dan dari sana flowCtl yang menguji;
//   - Mulus: naik ke titik awalnya hanya bila selama ini yang menahan pilihannya, bukan jaringannya.
//
// Selain itu sama dengan titik awal pengaturnya (newFlowCtl, pathCtl).
func pickedKbps(was, now VideoSettings, p sessPath, cur int) int {
	wasLAN, lan := p.lan(was.Mode), p.lan(now.Mode)
	had := flowFor(was.Mode, wasLAN, p.able)
	if flowFor(now.Mode, lan, p.able) {
		start, ceil := flowLevels(now.BitrateKbps, p.top(now), p.relay)
		if had {
			return min(cur, ceil)
		}
		return min(max(cur, relayStart), start)
	}
	auto := lan && now.BitrateKbps == 0 && now.Mode != modeSmooth
	if was.BitrateKbps == now.BitrateKbps && was.Mode == now.Mode {
		if auto && p.w > 0 { // gambarnya mengecil
			return min(cur, p.top(now))
		}
		return cur
	}
	smooth := smoothFor(now.Mode, lan)
	if auto && wasLAN && !smoothFor(was.Mode, wasLAN) && was.BitrateKbps == 0 {
		return cur // Otomatis ke Tajam lewat LAN: yang sudah terbukti muat diteruskan
	}
	top := sessionMax(now.BitrateKbps, lan, smooth)
	if !smooth {
		return top
	}
	from := smoothStartKbps
	if smoothFor(was.Mode, wasLAN) {
		held := sessionMax(was.BitrateKbps, wasLAN, true)
		if had {
			_, held = flowLevels(was.BitrateKbps, p.top(was), p.relay)
		}
		if cur < held {
			from = max(cur, smoothMinKbps)
		} else {
			from = max(from, cur)
		}
	}
	return min(top, from)
}

// pickFlow = pengatur bitrate mode Otomatis sesuai pilihan set dan jalurnya: yang sedang jalan diteruskan, atau yang baru mulai
// dari limit (0 = awalnya); nil bila sesi ini memakai rateCtl.
func pickFlow(flow *flowCtl, v *streamCtl, set VideoSettings, p sessPath, limit int) *flowCtl {
	switch use := flowFor(set.Mode, p.lan(set.Mode), p.able); {
	case use && flow == nil:
		flow = newFlowCtl(v.wire, set.BitrateKbps, p.top(set), p.relay, limit)
	case use:
		flow.levels(set.BitrateKbps, p.top(set), p.relay)
	case flow != nil:
		flow = nil
		v.wire.stop()
	}
	if flow != nil {
		flow.pad = p.pad(set)
	}
	return flow
}

// retryWait = jeda sebelum encoder yang gagal fails kali berturut-turut dicoba lagi: 1 detik, makin panjang sampai 10.
func retryWait(fails int) time.Duration { return time.Duration(clampInt(fails, 1, 10)) * time.Second }

// firstPictureLimit = batas gambar pertama sesudah gagal fails kali berturut-turut: berlipat dua, sampai delapan kali lipat. PC yang
// lambat memulai ffmpeg tidak pernah mendapat gambar bila tiap percobaannya dipotong di waktu yang sama.
func firstPictureLimit(limit time.Duration, fails int) time.Duration {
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

func (l *screenLight) get() (off bool, lit time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.off, l.lit
}

// agentHead = baris JSON yang ditulis agen sebelum aliran FLV-nya, bila diminta (agentHello.Head).
type agentHead struct {
	GDI bool `json:"gdi"` // layar ditangkap dengan cara cadangan
}

// readAgentHead mengambil baris itu dari br. Aliran tanpa baris itu (langsung FLV) tidak disentuh, dan ok = false.
func readAgentHead(br *bufio.Reader) (h agentHead, ok bool) {
	if b, err := br.Peek(1); err != nil || b[0] != '{' {
		return h, false
	}
	line, err := br.ReadSlice('\n')
	return h, err == nil && json.Unmarshal(line, &h) == nil
}
