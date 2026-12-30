package network

// Bitrate Otomatis dengan perlakuan LAN: mulai dari AutoLANKbps, lalu naik sampai yang berguna untuk gambarnya selama jalurnya
// terbukti jauh lebih lebar. Tiap perubahan bitrate memulai ulang encoder, jadi naiknya paling banyak dua langkah, bukan
// merayap. Buktinya diukur dari gambar yang memang sedang dikirim (trainMeter): di belakang switch 100 Mbit atau Wi-Fi yang
// lambat jarak antarpaketnya merenggang, tanpa kiriman tambahan dan sebelum ada yang hilang. Turun karena padat tetap urusan
// RateCtl; di sini hanya langkah naik yang ternyata tidak muat langsung ditarik kembali.
//
// Hanya di jaringan yang sama. Di jalur dekat lain (serat di kota yang sama) jarak paketnya menunjukkan kabelnya, bukan yang dijual
// penyedianya. Wi-Fi mengirim berombongan, jadi di kanal yang ramai satu gambar bisa tiba sekaligus dan terbaca sangat lebar.
// Karena itu langkah pertama kecil (climbMid), dan langkah kedua untuk yang terbaca seperti kabel: Wi-Fi
// biasanya tidak tetap selebar itu. Yang sangat cepat bisa lolos bila kartu PC ini 2,5 gigabit ke atas.

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	pickTopKbps = 500000 // pilihan tertinggi di menu, dan batas atas Otomatis lewat LAN
	// Batas atas Otomatis lewat internet: 56 Mbps menghabiskan 26 GB kuota sejam, juga di laptop yang tersambung ke hotspot HP, dan di atas
	// 30 Mbps hampir tidak ada yang melihat bedanya di 1080p. Yang lebih tinggi dipilih sendiri.
	NetTopKbps = 30000

	autoBits  = 0.45 // bit per piksel per gambar; di atas itu H.264 tidak lagi kelihatan lebih tajam
	lineShare = 4    // satu gambar paling lama seperempat jaraknya di jalur: bitrate paling banyak seperempat lebarnya

	// Satu gambar paling banyak ±1300 paket. libwebrtc menyimpan paling banyak 2048 paket yang belum menjadi gambar utuh
	// (kPacketBufferMaxSize, video/rtp_video_stream_receiver2.cc): gambar yang lebih besar tidak pernah tampil, dan yang
	// sesudahnya ikut tertahan (diukur dengan Chrome: 1975 paket tampil, 2334 tidak).
	frameMaxKbit = 12000
	frameAvgKbit = 10000 // rata-ratanya, supaya encoder masih punya ruang

	climbMid   = 55000 // langkah pertama paling tinggi sampai sini, juga lewat Wi-Fi: cukup untuk 1080p60
	climbReads = 5     // pengukuran berturut-turut yang diingat, dan yang semuanya harus seperti kabel untuk langkah kedua
	// Kabel gigabit terbaca 885 sampai 935 Mbps, Wi-Fi yang kuat dan sepi paling tinggi 786 (simulasi per paket).
	cableMin    = 850000
	cableSpread = 1.25          // terbesar dibanding terkecil
	cableOver   = 1.2           // lebih cepat dari kartunya sendiri sebanyak ini: paketnya tiba berombongan
	cableCard   = 1000000       // kartu yang kecepatannya tidak diketahui
	cableMax    = trainWide / 2 // di atas ini tibanya sekaligus, jadi lebarnya tidak terukur: pengirimnya sendiri tidak secepat itu
	climbRamai  = 6             // detik ramai yang bersih sebelum naik
	climbGap    = 10 * time.Second
	climbOK     = 8               // detik ramai yang bersih sesudah naik: langkahnya terbukti
	climbWait   = 5 * time.Minute // sesudah gagal; berlipat sampai climbWaitMax
	climbMax    = 30 * time.Minute
)

// fitFrame = bitrate yang masih membuat tiap gambar muat di penerimanya: 300 Mbps di 30 fps, 500 mulai 50 fps.
func fitFrame(kbps, fps int) int { return min(kbps, frameAvgKbit*max(fps, 1)) }

// room = bitrate yang wajar menurut kecepatan kartu jaringan PC ini (kbps); 0 = tidak diketahui. Wi-Fi membawa paling banyak
// sekitar separuh dari yang ditulis kartunya.
func (n *NetIface) room() int {
	if n == nil || n.Mbps <= 0 || n.VPN != "" {
		return 0
	}
	share := n.Mbps * 1000 / lineShare
	if n.IfType == 71 {
		share /= 2
	}
	return share
}

// ClimbIn = satu detik sesi itu.
type ClimbIn struct {
	Sent int     // kbps
	Loss float64 // paket hilang
	Full bool    // RTT-nya menandakan antrean
	Line int     // lebar jalur yang terukur (kbps); 0 = tidak terukur
	Top  int     // batas atas menurut gambar dan kartu jaringannya
	Card int     // kecepatan kartu jaringan PC ini (kbps); 0 = tidak diketahui
	Wifi bool    // kartu itu Wi-Fi
}

type LanClimb struct {
	lines []int // climbReads pengukuran terakhir
	busy  int   // detik ramai yang bersih di batas yang sekarang
	cur   int   // batas itu
	at    time.Time
	From  int // tingkat sebelum langkah yang belum terbukti; 0 = tidak ada
	since time.Time
	wait  time.Duration // jeda sesudah langkah yang gagal
	until time.Time
	Note  string // kabar untuk log yang belum ditulis: kenapa langkah kedua ditolak
	noted bool   // sudah pernah dikabarkan
}

// width = lebar jalurnya; 0 = belum cukup terukur. CPU yang sibuk bisa membuatnya meleset ke dua arah: pengirim yang tertahan
// merenggangkan paketnya, dan penerima yang terlambat membaca menemukan semuanya sekaligus, jadi terbaca lebih lebar.
func (l *LanClimb) width() int {
	if len(l.lines) < 3 {
		return 0
	}
	s := slices.Sorted(slices.Values(l.lines))
	return s[len(s)/2]
}

// cable: semua pengukuran terakhir sepakat bahwa jalurnya kabel gigabit atau lebih cepat.
func (l *LanClimb) cable(in ClimbIn) bool {
	if in.Wifi || len(l.lines) < climbReads {
		return false
	}
	card := in.Card
	if card == 0 {
		card = cableCard
	}
	lo, hi := slices.Min(l.lines), slices.Max(l.lines)
	return lo >= cableMin && float64(hi) <= float64(lo)*cableSpread && hi < cableMax && float64(hi) <= float64(card)*cableOver
}

// Tick dipanggil tiap detik sebelum RateCtl.observe. why != "" = batas c diganti.
func (l *LanClimb) Tick(now time.Time, c *RateCtl, in ClimbIn) (why string) {
	if in.Line > 0 {
		l.lines = append(l.lines, in.Line)
		l.lines = l.lines[max(0, len(l.lines)-climbReads):]
	}
	if c.Cur != l.cur { // bukan lewat sini: RateCtl, atau gambarnya mengecil
		if l.cur, l.busy = c.Cur, 0; c.Cur <= l.From { // batasnya sudah di bawah tingkat sebelum langkah itu: menariknya kembali berarti naik
			l.From = 0
		}
	}
	ramai := in.Sent >= RateIdleKbps && in.Sent >= c.Cur*6/10
	bad := in.Sent >= RateIdleKbps && (in.Loss >= rateLossBad || in.Full)
	switch {
	case bad:
		l.busy = 0
		if l.From > 0 && now.Sub(l.at) >= 2*time.Second { // detik pertama masih memuat encoder yang dimulai ulang
			from := l.From
			l.Fail(now, c, from)
			return fmt.Sprintf("tidak muat, kembali ke %d", from)
		}
		return ""
	case in.Loss >= rateLossClean:
		l.busy = 0
	case ramai:
		l.busy++
	}
	if l.From > 0 {
		if l.busy >= climbOK {
			l.From = 0
		}
		return ""
	}
	if l.wait > 0 && now.Sub(l.since) >= climbMax { // sudah lama bertahan
		l.wait = 0
	}
	if l.busy < climbRamai || c.Cur < c.Max || now.Sub(l.at) < climbGap || now.Sub(c.probeAt) < climbGap || now.Before(l.until) {
		return ""
	}
	w := l.width()
	to := min(in.Top, w/lineShare)
	if c.Cur*13/10 < climbMid {
		to = min(to, climbMid)
	} else if !l.cable(in) {
		if !in.Wifi && len(l.lines) >= climbReads && !l.noted && to/5000*5000 >= c.Cur*13/10 {
			var mbps []int
			for _, k := range l.lines {
				mbps = append(mbps, k/1000)
			}
			l.Note, l.noted = fmt.Sprintf("Otomatis tetap %d Mbps: jalurnya terbaca %v Mbps, bukan kabel yang tetap di atas %d", c.Cur/1000, mbps, cableMin/1000), true
		}
		to = min(to, climbMid)
	}
	if to = to / 5000 * 5000; to < c.Cur*13/10 { // tidak sebanding dengan sendatannya
		return ""
	}
	l.From, l.at, l.busy, l.lines = c.Cur, now, 0, nil
	c.raise(to, now)
	l.cur = c.Cur
	return fmt.Sprintf("jalurnya selebar ±%d Mbps", w/1000)
}

// Fail: tingkat yang sekarang tidak muat, atau tidak sanggup diikuti penontonnya. Kembali ke to, dan lama tidak dicoba lagi.
func (l *LanClimb) Fail(now time.Time, c *RateCtl, to int) {
	c.lower(max(to, min(AutoLANKbps, c.Cur)), now)
	l.Lowered(now, c)
}

// Lowered: batasnya baru saja diturunkan, di sini atau oleh RateCtl. Yang di atasnya hanya dicapai lagi lewat tick.
func (l *LanClimb) Lowered(now time.Time, c *RateCtl) {
	c.Max = max(c.Cur, AutoLANKbps)
	l.wait = min(max(l.wait*2, climbWait), climbMax)
	l.From, l.busy, l.lines, l.since, l.until = 0, 0, nil, now, now.Add(l.wait)
}

// GoalDown: yang berguna untuk gambarnya kini lebih sedikit (resolusi atau fps diganti, atau encodernya menjadi CPU), jadi batasnya
// ikut turun ke goal. true = berganti.
func (c *RateCtl) GoalDown(goal int) bool {
	if goal = max(goal, AutoLANKbps); c.Cur <= goal {
		return false
	}
	c.Cur, c.Max = goal, goal
	c.carried = min(c.carried, goal)
	return true
}

// raise menaikkan batas c, juga batas atasnya, ke to.
func (c *RateCtl) raise(to int, now time.Time) {
	c.carried = c.proven()
	c.prev, c.Cur, c.Max = c.Cur, to, max(c.Max, to)
	c.lastChange, c.goodSince, c.probeAt = now, now, now
	c.ceil, c.guessed = 0, 0
	c.rearm()
}

// Tingkat yang ada di menu di atas batas versi lama. Encoder yang menolak satu tingkat diberi yang di bawahnya.
var fastPicks = []int{PickOldKbps, 150000, 200000, 300000, pickTopKbps}

// UnderRefused = kbps, atau tingkat di bawah refused bila encodernya menolak setinggi itu.
func UnderRefused(kbps, refused int) int {
	if refused == 0 || kbps < refused {
		return kbps
	}
	low := PickOldKbps
	for _, k := range fastPicks {
		if k < refused {
			low = max(low, k)
		}
	}
	return min(kbps, low)
}

// OpenFailed = yang ditulis ffmpeg (fftools/ffmpeg_enc.c) bila encodernya tidak bisa dibuka, apa pun sebabnya.
const OpenFailed = "Error while opening encoder"

// TooFast: encoder yang gagal dengan bitrate kbps menolak bitrate-nya. why = yang ditulis ffmpeg: ia tidak bisa membuka encodernya;
// "" = ia jalan tanpa gambar, yang baru dianggap karena bitrate-nya sesudah dua kali. Sampai batas versi lama tidak pernah: sebabnya
// pasti lain, mis. layar kunci.
func TooFast(kbps int, why string, fails int) bool {
	if kbps <= PickOldKbps {
		return false
	}
	return strings.Contains(why, OpenFailed) || why == "" && fails >= 2
}

// NotTheBitrate: encoder yang tadi dianggap menolak bitrate-nya juga gagal di batas versi lama, jadi sebabnya lain, mis. driver kartu
// grafis yang sedang dimulai ulang. why seperti di TooFast.
func NotTheBitrate(kbps, refused int, why string) bool {
	return refused > 0 && kbps <= PickOldKbps && (why == "" || strings.Contains(why, OpenFailed))
}

// EncoderCut = bitrate yang dipakai encoder dan sebabnya bila di bawah asked: "gpu" (encodernya menolak), "frame" (di fps
// serendah itu satu gambar tidak muat di penerimanya), atau "secure" (agen SYSTEM); "" = tidak dikurangi.
func EncoderCut(asked, fps, refused, used int) (int, string) {
	switch {
	case used >= asked:
		return used, ""
	case UnderRefused(fitFrame(asked, fps), refused) > used:
		return used, "secure"
	case UnderRefused(asked, refused) <= used:
		return used, "gpu"
	}
	return used, "frame"
}
