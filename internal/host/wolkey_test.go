package host

import (
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

// simPC = host seperti di host_windows.go (daftar, gerbang sambungan, penjaga, kunci bangun), tanpa Windows.
type simPC struct {
	t        *testing.T
	hub      string
	gw       byte // router tiruan; 0 = jaringannya tidak dikenal
	macs     []string
	noAcct   bool
	noRemote bool
	headless bool
	mute     bool // menerima perintah bangun tetapi tidak menjawab (PC yang baru saja mati)

	mu     sync.Mutex
	cfg    config.Config
	ws     *proto.WsConn
	stop   bool
	reg    proto.Msg // pendaftaran terakhir
	conns  int       // permintaan sambung yang sampai
	gave   int       // kunci bangun yang diserahkan
	sent   [][]string
	keeper *wake.WakeKeeper
	gate   *access.AuthGate
	relay  wake.WolGate
}

func (p *simPC) conf() wake.WolConf {
	p.mu.Lock()
	defer p.mu.Unlock()
	home := ""
	if p.gw != 0 {
		home = testHome(p.gw)
	}
	return wake.WolConf{Token: p.cfg.AcctToken, Ring: wake.OpenRing(p.cfg.WakeKeys), Home: home, Off: p.cfg.AcctKey == ""}
}

func (p *simPC) start() {
	p.gate = access.NewAuthGate(func() access.AuthConf {
		p.mu.Lock()
		defer p.mu.Unlock()
		return access.AuthConf{ID: p.cfg.ID, Password: "pw-" + p.cfg.ID, AcctKey: p.cfg.AcctKey, NoAcct: p.noAcct, NoRemote: p.noRemote}
	}, func(ws access.Sender, m proto.Msg, ke []byte) {
		p.mu.Lock()
		r := wake.WakeKeyReply(m, ke, p.cfg.AcctKey, p.cfg.WakeKeys)
		if r.T == "done" {
			p.gave++
		}
		p.mu.Unlock()
		ws.Send(r)
	})
	p.keeper = &wake.WakeKeeper{Id: p.cfg.ID, Name: "PC-" + p.cfg.ID, Dial: websocket.DefaultDialer, Hub: func() (string, string) { return p.hub, "" },
		Headless: p.headless, Unit: 10 * time.Millisecond, Poke: make(chan struct{}, 1),
		State: func() (proto.AcctSess, string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return proto.AcctSess{Email: p.cfg.AcctEmail, Token: p.cfg.AcctToken, Key: p.cfg.AcctKey}, p.cfg.WakeKeys
		},
		Add: func(acctKey, keys string) {
			p.mu.Lock()
			changed, ws := p.cfg.LearnWakeKeys(acctKey, keys), p.ws
			p.mu.Unlock()
			if changed && ws != nil {
				ws.Close()
			}
		}}
	go func() {
		for p.connect() {
		}
	}()
	go p.keeper.Run()
}

// connect = satu koneksi ke hub; false = selesai.
func (p *simPC) connect() bool {
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(p.hub, "http")+"/ws/host", nil)
	if err != nil {
		return false
	}
	ws := proto.NewWS(c)
	defer ws.Close()
	cf := p.conf()
	reg := proto.Msg{T: "register", ID: p.cfg.ID, Key: strings.Repeat("k", 20) + p.cfg.ID, Name: "PC-" + p.cfg.ID[:3], Token: cf.Token}
	wake.WolRegister(&reg, cf, p.macs)
	p.mu.Lock()
	p.ws, p.reg = ws, reg
	stop := p.stop
	p.mu.Unlock()
	if stop {
		return false
	}
	ws.Send(reg)
	for {
		var m proto.Msg
		if c.ReadJSON(&m) != nil {
			p.mu.Lock()
			defer p.mu.Unlock()
			return !p.stop
		}
		switch m.T {
		case "registered", "acct-devs":
			p.keeper.See()
		case "connect":
			p.mu.Lock()
			p.conns++
			p.mu.Unlock()
			p.gate.Connect(ws, m)
		case "pake-ok":
			p.gate.Confirm(ws, m)
		case "bye":
			p.gate.Drop(ws, m.SID)
		case "wol":
			if p.mute {
				continue
			}
			p.relay.Handle(p.conf(), m, time.Now(), func(macs []string) int {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.sent = append(p.sent, macs)
				return len(macs)
			}, func(what string) { ws.Send(proto.Msg{T: "wol", SID: m.SID, Reason: what}) })
		}
	}
}

// off mematikan PC itu dan menunggu hub mengetahuinya.
func (p *simPC) off(h *wolHub) {
	p.mu.Lock()
	p.stop = true
	p.cfg.AcctToken = "" // penjaga kuncinya ikut diam
	ws := p.ws
	p.mu.Unlock()
	if ws != nil {
		ws.Close()
	}
	h.until(p.cfg.ID+" offline", func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return h.Hosts[p.cfg.ID] == nil })
}

func (p *simPC) ring() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Fields(p.cfg.WakeKeys)
}

func (p *simPC) count(n *int) int { p.mu.Lock(); defer p.mu.Unlock(); return *n }

func (p *simPC) sends() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.sent) }

// pc menyalakan sebuah PC di akun a@contoh.id.
func (h *wolHub) pc(id string, gw byte, macs []string, f func(*simPC)) *simPC {
	p := &simPC{t: h.t, hub: h.url, gw: gw, macs: macs, cfg: config.Config{ID: id, AcctEmail: "a@contoh.id", AcctKey: testkit.SimKey}}
	if f != nil {
		f(p)
	}
	if p.cfg.AcctToken == "" {
		p.cfg.AcctToken = h.token("a@contoh.id")
	}
	h.t.Cleanup(func() { p.off(h) })
	p.start()
	return p
}

func (h *wolHub) until(what string, f func() bool) {
	h.t.Helper()
	for end := time.Now().Add(8 * time.Second); !f(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatal("tidak pernah: ", what)
		}
	}
}

func (h *wolHub) app(p *simPC, sent *testkit.WolSent) wake.WakeApp {
	return wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: p.conf(), Send: sent.Send}
}

func (p *simPC) reg0() proto.Msg { p.mu.Lock(); defer p.mu.Unlock(); return p.reg }
