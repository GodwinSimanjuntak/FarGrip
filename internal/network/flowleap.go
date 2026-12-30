package network

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// Bitrate Otomatis lewat internet sampai di puncaknya dengan sesedikit mungkin pergantian: selama naik bertahap (4, 12, lalu 30 Mbps,
// ±43 detik) gambarnya buram, dan tiap pergantian memulai encoder baru.
//   - sprint: ujian pertamanya langsung setinggi yang mungkin muat, begitu layarnya diam sejenak: naiknya sekali, dalam ±9 detik.
//   - FlowMemory: yang terbukti muat diingat untuk jalur itu, jadi sesi berikutnya mulai dari sana dan tidak berganti sama sekali.

var KnownAfter = 30 * time.Second // batas yang selama ini tidak ditarik kembali: muat (peubah hanya untuk tes)

const (
	sprintShare = 0.65               // yang mungkin muat, dibanding kecepatan jalurnya menurut jarak tiba paketnya (peakMeter): itu bisa hanya kabelnya
	sprintHold  = 4 * time.Second    // lebih pendek dari askHold: kirimannya setinggi itu, jadi jatah sembur pembatas penyedia lebih cepat habis
	knownFor    = 7 * 24 * time.Hour // jaringannya jarang berganti secepat itu, dan yang salah ditarik kembali
	knownMost   = 64
)

// Sprint memulai ujian langsung ke yang mungkin muat di jalur selebar wide (kbps, 0 = belum terukur), bila itu di atas tingkat pertama yang
// biasa. Hanya selagi layarnya diam: gambar yang ramai terus menunggu question seperti biasa, karena di jalur yang ternyata sempit ujian
// setinggi ini membekukannya. Syarat lainnya sama, dan hasilnya dipakai learn. Dipanggil sebelum tick, jadi mendahului question.
func (c *FlowCtl) Sprint(wide float64) {
	now := c.w.Now()
	fresh := c.Limit >= c.Start && c.flops == 0 && c.Width == 0 && c.fell[1] == 0 && now-c.cutAt >= time.Hour // belum pernah gagal atau turun
	to := min(c.Ceil, int(wide*sprintShare*c.Ratio), c.lossy(), c.distant())
	if !fresh || to <= flowNext || to < c.Limit*11/10 || now < c.AskAt || c.Undo != nil || c.points > 0 || c.hunger < 3 || c.lowAt == 0 || c.gusty() {
		return
	}
	if c.w.load(400*time.Millisecond) >= float64(min(1000, c.Limit/4)) {
		return
	}
	base, jitter := c.base(), time.Duration(0)
	if mid := slices.Sorted(slices.Values(c.recent)); len(mid) > 0 {
		base = mid[len(mid)/2]
		jitter = min(max(2*(mid[len(mid)*9/10]-base)-quizRise, 0), 2*quizRise)
	}
	most := min(float64(to)/c.Ratio/askTrust, askMost)
	if c.ask(quiz{total: float64(c.Limit) / c.Ratio * 1.1, most: most, hold: sprintHold, base: base, jitter: jitter, quiet: true}) {
		if c.goal = to; c.prev == 0 {
			c.loose = false
		}
	}
}

// FlowMemory = bitrate yang terakhir terbukti muat, per jalur (PathState.known). Hanya di memori: hilang bila FarGrip ditutup.
type FlowMemory struct {
	mu sync.Mutex
	at map[string]flowLast
}

type flowLast struct {
	kbps int
	when time.Time
	loss float64 // kehilangan yang terakhir ditutup cadangannya (FecCtl)
	hurt time.Time
}

// Keep mencatat batas c untuk jalur path, sesudah cukup lama tidak ditarik kembali. Naiknya selalu sesudah ujian (learn) atau dari sini,
// jadi yang bertahan memang muat.
func (m *FlowMemory) Keep(path string, c *FlowCtl, now time.Time) {
	if path == "" || c.points > 0 || c.w.Now()-c.changed < KnownAfter {
		return
	}
	m.note(path, func(l *flowLast) { l.kbps, l.when = c.Limit, now })
}

// Hurt mencatat kehilangan di jalur path, supaya sesi berikutnya di sana memakai cadangan sejak gambar pertamanya: juga yang menyambung
// ulang. 0 = sudah bersih.
func (m *FlowMemory) Hurt(path string, loss float64, now time.Time) {
	if path != "" && (loss > 0 || m.Hurts(path, now) > 0) {
		m.note(path, func(l *flowLast) { l.loss, l.hurt = loss, now })
	}
}

// Hurts = kehilangan yang terakhir dicatat di jalur path, bila belum lama.
func (m *FlowMemory) Hurts(path string, now time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v := m.at[path]; now.Sub(v.hurt) < fecRecall {
		return v.loss
	}
	return 0
}

func (m *FlowMemory) note(path string, change func(*flowLast)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.at[path]
	change(&l)
	if m.at == nil {
		m.at = map[string]flowLast{}
	}
	if m.at[path] = l; len(m.at) > knownMost {
		used := func(l flowLast) time.Time {
			if l.hurt.After(l.when) {
				return l.hurt
			}
			return l.when
		}
		old := path
		for k, v := range m.at {
			if used(v).Before(used(m.at[old])) {
				old = k
			}
		}
		delete(m.at, old)
	}
}

// Last = bitrate yang terakhir terbukti muat di jalur path; 0 = tidak ada.
func (m *FlowMemory) Last(path string, now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v := m.at[path]; now.Sub(v.when) < knownFor {
		return v.kbps
	}
	return 0
}

// Known = jalur ini untuk FlowMemory: alamat kedua PC. "" = tidak diingat: relay, dan nama .local yang berganti tiap sesi.
func (p *PathState) Known() string {
	if p.Relay() || !parseAddr(p.L.Addr).IsValid() || !parseAddr(p.R.Addr).IsValid() {
		return ""
	}
	return p.L.Addr + " " + p.R.Addr
}

// Resume: mulai dari batas yang terakhir kali terbukti muat. Jaringannya bisa lebih buruk sekarang, jadi ini percobaan seperti kenaikan
// yang lain: dua laporan buruk menariknya kembali.
func (c *FlowCtl) Resume(kbps int) { c.raise(kbps, fmt.Sprintf("terakhir kali muat %d kbps", kbps)) }
