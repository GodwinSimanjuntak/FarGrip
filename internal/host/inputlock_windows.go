package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/install"
	"fargrip/internal/privacy"
)

// wireInputLock menyambungkan InputLock ke Windows.
func (h *Host) wireInputLock() {
	l := h.Lock
	l.Start = startInputHold
	l.Tell = h.tellSids
	l.Note = func(on, full bool) {
		switch {
		case !on:
			privacy.SetNotice("")
		case full:
			privacy.SetNotice(common.Lt("Keyboard dan mouse PC ini diblokir dari jauh. Ctrl+Alt+Del untuk memakainya lagi.",
				"This PC's keyboard and mouse are blocked remotely. Press Ctrl+Alt+Del to use them again."))
		default:
			privacy.SetNotice(common.Lt("Keyboard dan mouse PC ini diblokir dari jauh. Ctrl+Alt+Shift+F12 untuk memakainya lagi.",
				"This PC's keyboard and mouse are blocked remotely. Press Ctrl+Alt+Shift+F12 to use them again."))
		}
	}
	l.Cover = func(held, person bool) {
		if privacy.HeldAll.Store(held); person {
			privacy.HoldAllGone()
		}
	}
	privacy.HoldAll = l.ForCover
}

// guardChanged: setelan "boleh diblokir dari jauh" berganti; off = tidak boleh.
func (h *Host) guardChanged(off bool) {
	privacy.PrivNoGuard.Store(off)
	privacy.PrivGuardChanged()
	if off {
		go h.Lock.Kill(lockSetting)
	}
}

// setInputLock: pengontrol key menyalakan atau mematikan sakelarnya.
func (s *Session) setInputLock(on bool, key string) {
	defer common.Guard("blokir keyboard dan mouse")
	h := s.H
	var err error
	switch {
	case !on:
	case s.Input.ViewOnly.Load():
		err = errors.New("Tidak tersedia di sesi ini")
	case privacy.PrivNoGuard.Load():
		err = errLockSetting
	case privacy.PrivSelf(s.caller, h.selfID()):
		err = privacy.ErrPrivSelf
	}
	if err != nil {
		s.send(lockReply(false, err))
		return
	}
	m := h.Lock.Set(key, s.Sid, on, s.Cred.Mode == "acct")
	if s.gone.Load() { // ditutup selagi disiapkan: Close bisa sudah lewat sebelum pemiliknya dicatat
		h.Lock.Ended(s.Sid, s.why)
		return
	}
	log.Printf("blokir keyboard dan mouse PC ini: diminta %s, hasilnya %v", common.YaTidak(on), m)
	s.send(m)
}

// startInputHold menahan lewat agen SYSTEM, atau bila agennya tidak ada dengan hook di proses ini.
func startInputHold(ended func(why string)) (stop func(), full bool, err error) {
	if stop, err = holdByAgent(ended); err == nil || errors.Is(err, errLockRefused) || config.SystemMode {
		return stop, err == nil, err
	}
	log.Printf("keyboard dan mouse PC ini ditahan tanpa layanan FarGrip (%v)", err)
	stop, err = privacy.HoldByHook(func() { go ended(lockByPerson) })
	return stop, false, err
}

// agentHold = tahanan yang sedang dijaga agen SYSTEM (input.Holder). Permintaannya lewat pipa input, karena hanya thread penyuntik agen yang
// boleh menahannya; kabarnya lewat pipa sendiri.
type agentHold struct {
	mu   sync.Mutex
	news *os.File
	over bool
}

const (
	holdAnswer = 1500 * time.Millisecond // jawaban pertamanya; tanpa jawaban Windows-nya sedang terkunci, dan ditahan begitu dibuka
	holdBack   = 6 * time.Second         // selama ini agennya ditunggu hidup lagi
)

func holdByAgent(ended func(why string)) (stop func(), err error) {
	a := &agentHold{}
	br, n, err := a.listen()
	if err != nil {
		return nil, err
	}
	if err := a.ask(true); err != nil {
		a.close()
		return nil, err
	}
	switch st, _, err := readHold(a.news, br, holdAnswer, n); {
	case errors.Is(err, os.ErrDeadlineExceeded):
	case err != nil:
		a.close()
		return nil, err
	case !st.On && st.Why == input.HoldRefused:
		a.close()
		return nil, errLockRefused
	default:
		n = st.N
	}
	go a.watch(br, n, ended)
	return a.close, nil
}

// listen membuka pipa kabarnya; n = nomor kabar terakhir sebelum sekarang.
func (a *agentHold) listen() (br *bufio.Reader, n int, err error) {
	f, err := agent.AgentOpen(agent.AgentHello{Role: "hold"}, install.AgentBusyWait)
	if err != nil {
		return nil, 0, err
	}
	br = bufio.NewReader(f)
	st, _, err := readHold(f, br, 3*time.Second, -1)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil || a.over {
		f.Close()
		return nil, 0, errors.Join(err, errHoldOver)
	}
	a.news = f
	return br, st.N, nil
}

var errHoldOver = errors.New("tidak diminta lagi")

// readHold menunggu kabar yang lebih baru dari nomor n, paling lama d. alive: agennya sempat mengulang yang lama, jadi ia hidup.
func readHold(f *os.File, br *bufio.Reader, d time.Duration, n int) (st input.HoldState, alive bool, err error) {
	f.SetReadDeadline(time.Now().Add(d))
	for ; ; alive = true {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return st, alive, err
		}
		if err := json.Unmarshal(line, &st); err != nil {
			return st, false, err
		}
		if st.N > n {
			return st, true, nil
		}
	}
}

func (a *agentHold) ask(on bool) error {
	return agent.AgentSendInput(input.HoldMsg(on), install.AgentBusyWait)
}

// watch mengulang permintaannya, dan mendengarkan sampai berakhir.
func (a *agentHold) watch(br *bufio.Reader, n int, ended func(why string)) {
	defer common.Guard("tahanan input")
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		t := time.NewTicker(input.HoldBeat)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				if !a.done() {
					a.ask(true)
				}
			}
		}
	}()
	var since time.Time // sejak kapan agennya tidak terdengar
	for !a.done() {
		if br == nil { // agennya pergi: Windows sudah melepasnya
			var err error
			if br, n, err = a.listen(); err != nil {
				if time.Since(since) > holdBack {
					ended(lockLost)
					return
				}
				time.Sleep(500 * time.Millisecond)
				continue
			}
			a.ask(true)
		}
		a.mu.Lock()
		f := a.news
		a.mu.Unlock()
		st, alive, err := readHold(f, br, 3*input.HoldBeat, n)
		switch {
		case a.done():
			return
		case errors.Is(err, os.ErrDeadlineExceeded) && alive: // tidak ada yang berganti
		case err != nil:
			f.Close()
			br, since = nil, time.Now()
		default:
			n = st.N
			switch {
			case st.On:
			case st.Why == input.HoldCAD:
				ended(lockByPerson)
				return
			case st.Why == input.HoldRefused:
				ended(lockLost)
				return
			default: // pipa inputnya sempat putus, atau proses ini sempat beku, mis. PC-nya tidur
				a.ask(true)
			}
		}
	}
}

func (a *agentHold) done() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.over
}

func (a *agentHold) close() {
	a.mu.Lock()
	was := a.over
	a.over = true
	f := a.news
	a.mu.Unlock()
	if was {
		return
	}
	a.ask(false)
	if f != nil {
		f.Close()
	}
}
