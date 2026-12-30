package testkit

import (
	"bytes"
	"slices"
	"strings"
	"sync"
)

// sesi tiruan: mencatat alasan penutupan
type FakeSleeper struct {
	mu     sync.Mutex
	closed []string
	OnDone func(reason string, notify bool)
}

func (f *FakeSleeper) Close(reason string, notify bool) {
	if f.OnDone != nil {
		f.OnDone(reason, notify)
	}
	f.mu.Lock()
	f.closed = append(f.closed, reason)
	f.mu.Unlock()
}

func (f *FakeSleeper) Reasons() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.closed, ",")
}

const (
	CardA = "{11111111-2222-3333-4444-555555555555}"
	CardB = "{AAAAAAAA-2222-3333-4444-555555555555}"
)

const WolTarget = "444555666"

var (
	WolKey      = strings.Repeat("ab", 32) // kunci bangun uji
	WolKeyAlien = strings.Repeat("cd", 32)
)

var WolMacs = []string{"02:00:00:00:00:01", "02:00:00:00:00:02"}

type WolSent struct {
	mu   sync.Mutex
	Macs [][]string
}

func (s *WolSent) Send(m []string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Macs = append(s.Macs, slices.Clone(m))
	return len(m)
}

const SimKey = "kunci-akun-uji"

type LockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *LockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *LockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }
