package lend

// Mikrofon dan kamera pengontrol untuk program di PC ini: siapa yang meminjamkan, apa yang sedang terbuka, dan apa yang dibaca
// pengontrolnya. Semua aturannya di satu goroutine, tanpa Win32, supaya bisa dites dengan jam buatan (testing/synctest);
// lend_windows.go menyambungkannya ke sesi dan perangkatnya. Pesannya ada di rencana/desain/mic-kamera.md.
//
//   - Satu pengontrol pada satu waktu. Sambungan yang gagal tidak diperbaiki: pengontrol mengirim "on" dengan id baru, dan yang lama
//     ditutup di sini.
//   - Sesudah gangguan kabel dan kameranya tetap terbuka selama lendKeep (sunyi, gambar netral), jadi program rapatnya tidak kehilangan
//     perangkatnya. "off" dengan id yang lama melepasnya saat itu juga.
//   - Kabel yang juga menjadi speaker PC ini tetap dipakai: di PC tanpa speaker selalu begitu. Pengontrolnya diberi tahu akibatnya.
//     Suaranya lalu diputar proses tersendiri, supaya sesi yang merekam speaker itu bisa melewatinya (voicepipe.go).
//   - Pengontrol yang membuka pilihannya dikabari sendiri bila keadaannya berubah, mis. VB-CABLE atau OBS baru selesai dipasang.
//   - Mikrofon dan kamera milik PC ini tidak pernah dibuka.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"fargrip/internal/common"

	"github.com/pion/rtp"
)

const (
	lendKeep  = 60 * time.Second // perangkatnya dipertahankan sesudah gangguan
	lendCheck = 3 * time.Second  // perangkat di PC ini diperiksa lagi sesering ini, selama ada yang melihat
	lendWatch = 15 * time.Minute // selama ini sesudah "look" terakhir
	lendTrust = 10 * time.Second // pemutar di proses tersendiri yang berhenti lebih cepat dari ini tidak dicoba lagi
)

// CamName = nama yang dipilih orangnya di program rapat.
const CamName = "OBS Virtual Camera"

type lendMsg struct {
	A   string `json:"a"`
	ID  string `json:"id"`
	Mic bool   `json:"mic"`
	Cam bool   `json:"cam"`
	SDP string `json:"sdp"`
	C   string `json:"c"`
}

// IsLend: pesan kanal ctrl ini milik lender. Diperiksa sebelum onCtrl mengurai pesannya sendiri: di sana satu isian yang jenisnya lain
// menghilangkan seluruh pesannya.
func IsLend(data []byte) bool {
	var m struct {
		T string `json:"t"`
	}
	return bytes.Contains(data, []byte("mickam")) && json.Unmarshal(data, &m) == nil && m.T == "mickam"
}

var lendID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// LendPeer = satu sesi layar, dilihat dari sini.
type LendPeer struct {
	Who  func() string // sama untuk semua sambungan satu pengontrol yang menyambung ulang
	View func() bool   // hanya boleh melihat
	Send func(m map[string]any)
	Dial func(offer string, w LendWires, answer func(sdp string)) (LendLink, error)
}

type LendLink interface {
	AddICE(c string) error
	AskKey()
	Close()
}

type LendDecoder interface {
	Rtp(*rtp.Packet)
	Close()
}

// LendGear = perangkat PC ini.
type LendGear struct {
	Ends func() ([]AudioEnd, error)
	// play memutar suara dari pull; apart = di proses tersendiri, yang bisa dilewati rekaman sesi. Bisa atau tidaknya di Windows ini
	// dijawab apart, dan heard bila ternyata suaranya tetap ikut terekam.
	Play  func(end AudioEnd, apart bool, pull func([]int16), lost func(error)) (stop func(), err error)
	Apart func() bool
	Heard func() bool
	// quiet = sebab suara lewat kabel itu tidak sampai ke program di PC ini: "" (sampai), "muted", "denied"
	Quiet   func(play, mic string) string
	CamHere func() bool  // kamera virtualnya terpasang
	CamBusy func() bool  // program lain sedang mengisinya
	CamHint func() error // siapkan format gambarnya (camHint)
	CamOpen func() (CamSink, error)
	CamAdd  func() error // pasang kamera virtualnya sekarang; menunggu izin Administrator. nil = program ini tidak membawanya
	Decode  func(sink CamSink, askKey func(), failed func(error)) LendDecoder
}

// ErrAddDenied: orang di PC ini, atau pengontrolnya, menolak permintaan izin Administrator.
var ErrAddDenied = errors.New("izin Administrator ditolak atau dibatalkan")

// lending = sambungan yang sedang berjalan.
type lending struct {
	peer     *LendPeer
	id       string
	Link     LendLink
	mic, cam bool // yang dinyalakan orangnya

	micOn atomic.Bool // sama dengan mic, dibaca goroutine jaringan
	dec   atomic.Pointer[LendDecoder]
}

type lendLooker struct {
	until time.Time
	sent  string // keadaan terakhir yang dikirim
}

type Lender struct {
	Gear LendGear
	mu   sync.Mutex
	jobs []func()
	kick chan struct{}
	quit chan struct{}
	done chan struct{}
	once sync.Once

	// di bawah ini hanya disentuh run
	Cur     *lending
	look    map[*LendPeer]*lendLooker
	Voice   *voiceBuf
	keep    time.Time // perangkatnya dipertahankan sampai saat ini; nol = tidak
	keepID  string
	checked time.Time

	cable   AudioCable // yang akan atau sedang dipakai
	mic     string     // keadaannya, seperti di "state"
	quiet   string     // yang diputar tidak terdengar, dan tidak ada galat apa pun yang mengatakannya
	stopMic func()
	playID  string // ujung yang sedang diputar
	playAt  time.Time
	apart   bool // di proses tersendiri
	stuck   bool // proses tersendiri tidak bisa dipakai di PC ini; dicoba lagi sesudah semuanya dilepas
	self    bool // suara pengontrol ikut terekam sesi: ia mendengar dirinya sendiri
	playGen int
	cam     string
	sink    CamSink
	hinted  bool
	camBad  bool // dekodernya menyerah; dicoba lagi sesudah kameranya dimatikan
	adding  bool // kamera virtualnya sedang dipasang
}

func NewLender(g LendGear) *Lender {
	l := &Lender{Gear: g, kick: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{}),
		look: map[*LendPeer]*lendLooker{}, Voice: newVoiceBuf()}
	go l.run()
	return l
}

// Message menerima satu pesan pengontrol; tidak menunggu.
func (l *Lender) Message(p *LendPeer, data []byte) {
	var m lendMsg
	if json.Unmarshal(data, &m) != nil {
		return
	}
	l.Post(func() { l.handle(p, m) })
}

// Gone: sesi p berakhir. back = pengontrolnya mungkin menyambung ulang.
func (l *Lender) Gone(p *LendPeer, back bool) {
	l.Post(func() {
		delete(l.look, p)
		if l.Cur != nil && l.Cur.peer == p {
			l.drop(back)
			l.update() // pengontrol lain yang membuka pilihannya langsung tahu perangkatnya bebas
		}
	})
}

// Stop melepas semuanya: aplikasinya berhenti. Menunggu paling lama wait.
func (l *Lender) Stop(wait time.Duration) {
	if l == nil {
		return
	}
	l.once.Do(func() { close(l.quit) })
	select {
	case <-l.done:
	case <-time.After(wait):
	}
}

func (l *Lender) Post(f func()) {
	l.mu.Lock()
	l.jobs = append(l.jobs, f)
	l.mu.Unlock()
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

func (l *Lender) run() {
	defer close(l.done)
	defer l.Step(func() { l.drop(false) })
	for {
		var tick <-chan time.Time
		if l.Cur != nil || !l.keep.IsZero() || len(l.look) > 0 {
			tick = time.After(max(0, time.Until(l.due())))
		}
		select {
		case <-l.quit:
			return
		case <-l.kick:
		case <-tick:
			l.Step(l.tick)
		}
		l.mu.Lock()
		jobs := l.jobs
		l.jobs = nil
		l.mu.Unlock()
		for _, f := range jobs {
			l.Step(f)
		}
	}
}

func (l *Lender) Step(f func()) {
	defer common.Guard("mikrofon dan kamera pengontrol")
	f()
}

// due = kapan tick berikutnya.
func (l *Lender) due() time.Time {
	at := l.checked.Add(lendCheck)
	if !l.keep.IsZero() && l.keep.Before(at) {
		at = l.keep
	}
	return at
}

func (l *Lender) tick() {
	now := time.Now()
	if !l.keep.IsZero() && !now.Before(l.keep) {
		l.release()
	}
	for p, k := range l.look {
		if now.After(k.until) && (l.Cur == nil || l.Cur.peer != p) {
			delete(l.look, p)
		}
	}
	if c := l.Cur; c != nil && c.peer.View() {
		l.off(c.peer, c.id, "view")
		l.drop(false)
	}
	l.update()
}

func (l *Lender) handle(p *LendPeer, m lendMsg) {
	switch m.A {
	case "look":
		l.watch(p).sent = "" // selalu dijawab
		l.hinted = false
		l.update()
	case "on":
		l.on(p, m)
	case "add":
		l.add(p)
	case "set":
		if c := l.Cur; c != nil && c.id == m.ID {
			c.mic, c.cam = m.Mic, m.Cam
			l.update()
		}
	case "ice":
		if c := l.Cur; c != nil && c.id == m.ID {
			if err := c.Link.AddICE(m.C); err != nil {
				log.Printf("mikrofon dan kamera pengontrol: %v", err)
			}
		}
	case "off":
		switch {
		case l.Cur != nil && l.Cur.id == m.ID:
			l.drop(false)
			l.update()
		case !l.keep.IsZero() && l.keepID == m.ID:
			l.release()
			l.update()
		}
	}
}

// add memasang kamera virtualnya di PC ini atas permintaan p. Di layar PC ini muncul pertanyaan izin Administrator; selama itu yang lain
// tetap dilayani.
func (l *Lender) add(p *LendPeer) {
	l.watch(p).sent = "" // selalu dijawab
	if l.Gear.CamAdd == nil || l.adding || p.View() || l.Gear.CamHere() {
		l.update()
		return
	}
	l.adding = true
	go func() {
		err := errors.New("pemasangnya berhenti di tengah jalan")
		defer func() {
			l.Post(func() {
				l.adding = false
				if err != nil {
					log.Printf("kamera pengontrol: kamera virtual tidak terpasang: %v", err)
					why := "failed"
					if errors.Is(err, ErrAddDenied) {
						why = "denied"
					}
					p.Send(map[string]any{"t": "mickam", "a": "added", "why": why})
				}
				l.update()
			})
		}()
		defer common.Guard("pasang kamera virtual")
		err = l.Gear.CamAdd()
	}()
	l.update()
}

// watch mencatat p sebagai yang dikabari.
func (l *Lender) watch(p *LendPeer) *lendLooker {
	k := l.look[p]
	if k == nil {
		k = &lendLooker{}
		l.look[p] = k
	}
	k.until = time.Now().Add(lendWatch)
	return k
}

func (l *Lender) off(p *LendPeer, id, why string) {
	p.Send(map[string]any{"t": "mickam", "a": "off", "id": id, "why": why})
}

func (l *Lender) on(p *LendPeer, m lendMsg) {
	switch {
	case p.View():
		l.off(p, m.ID, "view")
		return
	case !lendID.MatchString(m.ID) || m.SDP == "":
		l.off(p, m.ID, "failed")
		return
	case l.Cur != nil && l.Cur.peer != p && l.Cur.peer.Who() != p.Who():
		l.off(p, m.ID, "other")
		return
	}
	if l.Cur != nil {
		l.hang()
	}
	c := &lending{peer: p, id: m.ID, mic: m.Mic, cam: m.Cam}
	l.Voice.restart()
	link, err := p.Dial(m.SDP, LendWires{
		voice: func(msg []byte) {
			if c.micOn.Load() { // yang datang selagi dimatikan tidak diputar
				l.Voice.Push(msg)
			}
		},
		video: func(pkt *rtp.Packet) {
			if d := c.dec.Load(); d != nil {
				(*d).Rtp(pkt)
			}
		},
		ice:  func(cand string) { p.Send(map[string]any{"t": "mickam", "a": "ice", "id": m.ID, "c": cand}) },
		down: func(why string) { l.Post(func() { l.down(c, why) }) },
	}, func(sdp string) { p.Send(map[string]any{"t": "mickam", "a": "answer", "id": m.ID, "sdp": sdp}) })
	if err != nil {
		log.Printf("mikrofon dan kamera pengontrol: sambungannya tidak bisa dibuat: %v", err)
		l.off(p, m.ID, "failed")
		l.hold(m.ID)
		l.update()
		return
	}
	c.Link = link
	l.Cur, l.keep, l.keepID, l.camBad = c, time.Time{}, "", false
	l.watch(p)
	l.update()
}

// down: sambungan c putus. Pengontrolnya melihatnya sendiri dan mengirim "on" yang baru.
func (l *Lender) down(c *lending, why string) {
	if l.Cur == c {
		log.Printf("mikrofon dan kamera pengontrol: %s", why)
		l.drop(true)
		l.update()
	}
}

// drop mengakhiri sambungan yang sekarang; keep = pertahankan perangkatnya sebentar.
func (l *Lender) drop(keep bool) {
	if l.Cur == nil {
		if !keep {
			l.release()
		}
		return
	}
	id := l.Cur.id
	l.hang()
	if keep {
		l.hold(id)
	} else {
		l.release()
	}
}

// hang menutup sambungannya; perangkatnya tetap terbuka, sunyi dan netral.
func (l *Lender) hang() {
	c := l.Cur
	l.Cur = nil
	c.micOn.Store(false)
	c.Link.Close()
	l.dark(c)
}

// hold mempertahankan perangkat yang terbuka selama lendKeep.
func (l *Lender) hold(id string) {
	if l.sink != nil || l.stopMic != nil {
		l.keep, l.keepID = time.Now().Add(lendKeep), id
	}
}

func (l *Lender) dark(c *lending) {
	if d := c.dec.Swap(nil); d != nil {
		(*d).Close()
		if l.sink != nil {
			l.sink.Neutral()
		}
	}
}

func (l *Lender) release() {
	l.keep, l.keepID, l.camBad, l.stuck = time.Time{}, "", false, false
	l.mute()
	if l.sink != nil {
		l.sink.Close()
		l.sink = nil
		log.Printf("kamera pengontrol: kamera virtual dilepas")
	}
}

func (l *Lender) mute() {
	if l.stopMic != nil {
		l.stopMic()
		l.stopMic, l.playID, l.apart = nil, "", false
		log.Printf("mikrofon pengontrol: kabel dilepas")
	}
}

// update memeriksa perangkat PC ini, menyesuaikan yang terbuka dengan yang diminta, lalu mengabarkan yang berubah.
func (l *Lender) update() {
	l.checked = time.Now()
	if l.Cur == nil && len(l.look) == 0 && l.keep.IsZero() {
		return
	}
	l.updateMic()
	l.updateCam()
	for p, k := range l.look {
		l.tell(p, k)
	}
}

func (l *Lender) updateMic() {
	ends, err := l.Gear.Ends()
	if err != nil {
		if l.mic != "failed" {
			log.Printf("mikrofon pengontrol: daftar perangkat suara tidak terbaca: %v", err)
		}
		l.mic, l.quiet, l.self = "failed", "", false
		return
	}
	was := l.mic
	l.cable, l.mic = AudioCable{}, "missing"
	if list := AudioCables(ends); len(list) > 0 {
		l.cable = list[0]
		for _, c := range list { // yang sedang diputar tidak ditinggalkan: program di PC ini sudah memilih ujung rekamnya
			if l.playID != "" && c.has(l.playID) {
				l.cable = c
			}
		}
		switch {
		case !l.cable.busy():
			l.mic = "ready"
		case l.cable.Alone:
			l.mic = "only"
		default:
			l.mic = "speaker"
		}
	}
	speaker := func(id string) bool { // sesi merekam ujung ini
		return slices.ContainsFunc(ends, func(e AudioEnd) bool { return e.ID == id && e.Default })
	}
	c := l.Cur
	if l.stopMic != nil && !l.cable.has(l.playID) { // kabelnya dilepas atau dimatikan di Windows
		l.mute()
	}
	if l.stopMic != nil && c != nil && c.mic && speaker(l.playID) && !l.apart && !l.stuck && l.Gear.Apart() {
		l.mute() // baru saja menjadi speaker utama, mis. headsetnya dicabut: di bawah ini dibuka lagi di proses tersendiri
	}
	if c != nil {
		c.micOn.Store(c.mic)
		if c.mic && l.mic != "missing" && l.stopMic == nil && !l.playCable(was, speaker) {
			l.mic = "failed"
		}
	}
	id := cmp.Or(l.playID, l.cable.Play.ID)
	if l.stopMic != nil && c != nil && c.mic {
		l.self = speaker(id) && (!l.apart || l.Gear.Heard())
	} else { // nanti, begitu dinyalakan
		l.self = speaker(id) && (l.stuck || !l.Gear.Apart())
	}
	quiet := l.quiet
	l.quiet = ""
	if l.mic != "missing" && l.mic != "failed" {
		l.quiet = l.Gear.Quiet(id, l.cable.Mic.ID)
	}
	if l.quiet != quiet && l.quiet != "" {
		log.Printf("mikrofon pengontrol: tidak terdengar program di PC ini: %s", map[string]string{"muted": "kabelnya dibisukan di Windows",
			"denied": "Windows melarang program desktop memakai mikrofon"}[l.quiet])
	}
}

// playCable membuka ujung putar kabelnya. speaker(id) = ujung itu speaker utama PC ini, yang direkam sesi: suaranya lalu diputar proses
// tersendiri, atau dari sini bila proses itu tidak bisa jalan di PC ini, mis. ditahan antivirus.
func (l *Lender) playCable(was string, speaker func(id string) bool) bool {
	for _, end := range append([]AudioEnd{l.cable.Play}, l.cable.Spare...) {
		apart := speaker(end.ID) && !l.stuck && l.Gear.Apart()
		stop, err := l.play(end, apart)
		if err != nil && apart {
			log.Printf("mikrofon pengontrol: tidak bisa diputar proses tersendiri: %v", err)
			apart = false
			stop, err = l.play(end, false)
			l.stuck = err == nil
		}
		if err == nil {
			l.stopMic, l.playID, l.apart, l.playAt = stop, end.ID, apart, time.Now()
			l.Voice.fresh()
			how := ""
			if apart {
				how = " oleh proses tersendiri"
			}
			log.Printf("mikrofon pengontrol: diputar ke %q%s, program di PC ini memilih %q", end.Name, how, l.cable.Mic.Name)
			return true
		}
		if was != "failed" {
			log.Printf("mikrofon pengontrol: %q tidak bisa dibuka: %v", end.Name, err)
		}
	}
	return false
}

func (l *Lender) play(end AudioEnd, apart bool) (stop func(), err error) {
	l.playGen++
	gen := l.playGen
	return l.Gear.Play(end, apart, l.Voice.pull, func(err error) {
		l.Post(func() {
			if l.playGen == gen && l.stopMic != nil {
				log.Printf("mikrofon pengontrol: %q berhenti: %v", end.Name, err)
				if l.apart && time.Since(l.playAt) < lendTrust {
					l.stuck = true
				}
				l.mute()
				l.update()
			}
		})
	})
}

func (l *Lender) updateCam() {
	was := l.cam
	here := l.Gear.CamHere()
	if here && !l.hinted {
		l.hinted = true
		if err := l.Gear.CamHint(); err != nil {
			log.Printf("kamera pengontrol: format gambar untuk %s tidak bisa ditulis: %v", CamName, err)
		}
	}
	if !here {
		l.hinted = false
	}
	c := l.Cur
	if c != nil && !c.cam {
		l.dark(c)
		l.camBad = false
	}
	if c != nil && c.cam && here && l.sink == nil {
		sink, err := l.Gear.CamOpen()
		if err != nil {
			if l.cam = camState(err); l.cam != was {
				log.Printf("kamera pengontrol: %v", err)
			}
			return
		}
		l.sink = sink
		log.Printf("kamera pengontrol: tampil sebagai %q", CamName)
	}
	if c != nil && c.cam && l.sink != nil && c.dec.Load() == nil && !l.camBad {
		var d LendDecoder
		d = l.Gear.Decode(l.sink, c.Link.AskKey, func(err error) {
			l.Post(func() {
				if l.Cur == c && c.dec.Load() == &d { // bukan yang sementara itu sudah diganti
					l.dark(c)
					l.camBad = true
					l.update()
				}
			})
		})
		c.dec.Store(&d)
	}
	switch {
	case l.camBad:
		l.cam = "failed"
	case l.sink != nil:
		l.cam = "ready"
	case !here && l.adding:
		l.cam = "adding"
	case !here:
		l.cam = "missing"
	case l.Gear.CamBusy():
		l.cam = "busy"
	default:
		l.cam = "ready"
	}
}

func camState(err error) string {
	switch {
	case errors.Is(err, errCamMissing):
		return "missing"
	case errors.Is(err, errCamBusy):
		return "busy"
	}
	return "failed"
}

// tell mengirim keadaan ke p bila berubah.
func (l *Lender) tell(p *LendPeer, k *lendLooker) {
	use := ""
	if l.Cur != nil {
		use = "other"
		if l.Cur.peer == p || l.Cur.peer.Who() == p.Who() {
			use = "me"
		}
	}
	m := map[string]any{"t": "mickam", "a": "state", "mic": l.mic, "micname": l.cable.Mic.Name, "cam": l.cam, "camname": CamName, "use": use,
		"add": l.Gear.CamAdd != nil, "quiet": l.quiet, "self": l.self}
	b, _ := json.Marshal(m)
	if string(b) != k.sent {
		k.sent = string(b)
		p.Send(m)
	}
}
