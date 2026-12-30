package common

// Catatan pustaka WebRTC (pion) di log FarGrip. Bawaannya hanya galat; rinciannya bisa dinaikkan dengan PION_LOG_WARN dan
// seterusnya, mis. PION_LOG_WARN=mdns. Isinya mengutip teks dari pengontrol, jadi tiap catatan disaring (LogText), dipotong, dan
// dibatasi jumlahnya: pengontrol bisa memicunya berulang kali.

import (
	"log"
	"strings"
	"sync"
	"time"

	"github.com/pion/logging"
)

const (
	pionLineMax  = 300  // huruf per baris
	pionPerMin   = 10   // baris per menit
	pionPerMinUp = 1000 // begitu juga, bila rinciannya dinaikkan
)

type pionLog struct {
	base *logging.DefaultLoggerFactory
	put  func(line string)
	now  func() time.Time
	most int

	mu   sync.Mutex
	from time.Time // awal menit yang sedang dihitung
	n    int
}

func newPionLog(put func(line string)) *pionLog {
	p := &pionLog{base: logging.NewDefaultLoggerFactory(), put: put, now: time.Now, most: pionPerMin}
	if p.base.DefaultLogLevel > logging.LogLevelError || len(p.base.ScopeLevels) > 0 {
		p.most = pionPerMinUp
	}
	return p
}

// PionLogs dipakai bersama semua sesi, jadi batasnya juga.
var PionLogs = sync.OnceValue(func() *pionLog { return newPionLog(func(line string) { log.Print(line) }) })

// NewLogger = logging.LoggerFactory. Tingkatnya ditentukan base; waktunya dari log FarGrip.
func (p *pionLog) NewLogger(scope string) logging.LeveledLogger {
	l := p.base.NewLogger(scope)
	if d, ok := l.(*logging.DefaultLeveledLogger); ok {
		to := func(level string) *log.Logger { return log.New(p, "WebRTC "+scope+" "+level+": ", 0) }
		d.WithErrorLogger(to("ERROR")).WithWarnLogger(to("WARN")).WithInfoLogger(to("INFO")).WithDebugLogger(to("DEBUG")).WithTraceLogger(to("TRACE"))
	}
	return l
}

// Write menerima satu catatan (log.Logger menulis tiap catatan sekaligus).
func (p *pionLog) Write(b []byte) (int, error) {
	p.mu.Lock()
	if now := p.now(); p.from.IsZero() || now.Sub(p.from) >= time.Minute {
		p.from, p.n = now, 0
	}
	p.n++
	n := p.n
	p.mu.Unlock()
	switch {
	case n > p.most:
		return len(b), nil
	case n == p.most:
		defer p.put("WebRTC: catatan berikutnya dalam semenit ini dilewati")
	}
	line := []rune(LogText(strings.TrimSpace(strings.ToValidUTF8(string(b), "?"))))
	if len(line) > pionLineMax {
		line = append(line[:pionLineMax], '…')
	}
	p.put(string(line))
	return len(b), nil
}
