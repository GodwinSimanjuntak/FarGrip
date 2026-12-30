package main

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

	"github.com/pion/rtp"
)

const (
	lendKeep  = 60 * time.Second // perangkatnya dipertahankan sesudah gangguan
	lendCheck = 3 * time.Second  // perangkat di PC ini diperiksa lagi sesering ini, selama ada yang melihat
	lendWatch = 15 * time.Minute // selama ini sesudah "look" terakhir
	lendTrust = 10 * time.Second // pemutar di proses tersendiri yang berhenti lebih cepat dari ini tidak dicoba lagi
)

// camName = nama yang dipilih orangnya di program rapat.
const camName = "OBS Virtual Camera"

type lendMsg struct {
	A   string `json:"a"`
	ID  string `json:"id"`
	Mic bool   `json:"mic"`
	Cam bool   `json:"cam"`
	SDP string `json:"sdp"`
	C   string `json:"c"`
}

// isLend: pesan kanal ctrl ini milik lender. Diperiksa sebelum onCtrl mengurai pesannya sendiri: di sana satu isian yang jenisnya lain
// menghilangkan seluruh pesannya.
func isLend(data []byte) bool {
	var m struct {
		T string `json:"t"`
	}
	return bytes.Contains(data, []byte("mickam")) && json.Unmarshal(data, &m) == nil && m.T == "mickam"
}

var lendID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// lendPeer = satu sesi layar, dilihat dari sini.
type lendPeer struct {
	who  func() string // sama untuk semua sambungan satu pengontrol yang menyambung ulang
	view func() bool   // hanya boleh melihat
	send func(m map[string]any)
	dial func(offer string, w lendWires, answer func(sdp string)) (lendLink, error)
}

type lendLink interface {
	addICE(c string) error
	askKey()
	close()
}

type lendDecoder interface {
	rtp(*rtp.Packet)
	close()
}

// lendGear = perangkat PC ini.
type lendGear struct {
	ends func() ([]audioEnd, error)
	// play memutar suara dari pull; apart = di proses tersendiri, yang bisa dilewati rekaman sesi. Bisa atau tidaknya di Windows ini
	// dijawab apart, dan heard bila ternyata suaranya tetap ikut terekam.
	play  func(end audioEnd, apart bool, pull func([]int16), lost func(error)) (stop func(), err error)
	apart func() bool
	heard func() bool
	// quiet = sebab suara lewat kabel itu tidak sampai ke program di PC ini: "" (sampai), "muted", "denied"
	quiet   func(play, mic string) string
	camHere func() bool  // kamera virtualnya terpasang
	camBusy func() bool  // program lain sedang mengisinya
	camHint func() error // siapkan format gambarnya (camHint)
	camOpen func() (camSink, error)
	camAdd  func() error // pasang kamera virtualnya sekarang; menunggu izin Administrator. nil = program ini tidak membawanya
	decode  func(sink camSink, askKey func(), failed func(error)) lendDecoder
}

// errAddDenied: orang di PC ini, atau pengontrolnya, menolak permintaan izin Administrator.
var errAddDenied = errors.New("izin Administrator ditolak atau dibatalkan")

// lending = sambungan yang sedang berjalan.
type lending struct {
	peer     *lendPeer
	id       string
	link     lendLink
	mic, cam bool // yang dinyalakan orangnya

	micOn atomic.Bool // sama dengan mic, dibaca goroutine jaringan
	dec   atomic.Pointer[lendDecoder]
}

type lendLooker struct {
	until time.Time
	sent  string // keadaan terakhir yang dikirim
}

type lender struct {
	gear lendGear
	mu   sync.Mutex
	jobs []func()
	kick chan struct{}
	quit chan struct{}
	done chan struct{}
	once sync.Once

	// di bawah ini hanya disentuh run
	cur     *lending
	look    map[*lendPeer]*lendLooker
	voice   *voiceBuf
	keep    time.Time // perangkatnya dipertahankan sampai saat ini; nol = tidak
	keepID  string
	checked time.Time

	cable   audioCable // yang akan atau sedang dipakai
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
	sink    camSink
	hinted  bool
	camBad  bool // dekodernya menyerah; dicoba lagi sesudah kameranya dimatikan
	adding  bool // kamera virtualnya sedang dipasang
}

func newLender(g lendGear) *lender {
	l := &lender{gear: g, kick: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{}),
		look: map[*lendPeer]*lendLooker{}, voice: newVoiceBuf()}
	go l.run()
	return l
}

// message menerima satu pesan pengontrol; tidak menunggu.
func (l *lender) message(p *lendPeer, data []byte) {
	var m lendMsg
	if json.Unmarshal(data, &m) != nil {
		return
	}
	l.post(func() { l.handle(p, m) })
}

// gone: sesi p berakhir. back = pengontrolnya mungkin menyambung ulang.
func (l *lender) gone(p *lendPeer, back bool) {
	l.post(func() {
		delete(l.look, p)
		if l.cur != nil && l.cur.peer == p {
			l.drop(back)
			l.update() // pengontrol lain yang membuka pilihannya langsung tahu perangkatnya bebas
		}
	})
}

// stop melepas semuanya: aplikasinya berhenti. Menunggu paling lama wait.
func (l *lender) stop(wait time.Duration) {
	if l == nil {
		return
	}
	l.once.Do(func() { close(l.quit) })
	select {
	case <-l.done:
	case <-time.After(wait):
	}
}

func (l *lender) post(f func()) {
	l.mu.Lock()
	l.jobs = append(l.jobs, f)
	l.mu.Unlock()
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

func (l *lender) run() {
	defer close(l.done)
	defer l.step(func() { l.drop(false) })
	for {
		var tick <-chan time.Time
		if l.cur != nil || !l.keep.IsZero() || len(l.look) > 0 {
			tick = time.After(max(0, time.Until(l.due())))
		}
		select {
		case <-l.quit:
			return
		case <-l.kick:
		case <-tick:
			l.step(l.tick)
		}
		l.mu.Lock()
		jobs := l.jobs
		l.jobs = nil
		l.mu.Unlock()
		for _, f := range jobs {
			l.step(f)
		}
	}
}

func (l *lender) step(f func()) {
	defer guard("mikrofon dan kamera pengontrol")
	f()
}

// due = kapan tick berikutnya.
func (l *lender) due() time.Time {
	at := l.checked.Add(lendCheck)
	if !l.keep.IsZero() && l.keep.Before(at) {
		at = l.keep
	}
	return at
}

func (l *lender) tick() {
	now := time.Now()
	if !l.keep.IsZero() && !now.Before(l.keep) {
		l.release()
	}
	for p, k := range l.look {
		if now.After(k.until) && (l.cur == nil || l.cur.peer != p) {
			delete(l.look, p)
		}
	}
	if c := l.cur; c != nil && c.peer.view() {
		l.off(c.peer, c.id, "view")
		l.drop(false)
	}
	l.update()
}

func (l *lender) handle(p *lendPeer, m lendMsg) {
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
		if c := l.cur; c != nil && c.id == m.ID {
			c.mic, c.cam = m.Mic, m.Cam
			l.update()
		}
	case "ice":
		if c := l.cur; c != nil && c.id == m.ID {
			if err := c.link.addICE(m.C); err != nil {
				log.Printf("mikrofon dan kamera pengontrol: %v", err)
			}
		}
	case "off":
		switch {
		case l.cur != nil && l.cur.id == m.ID:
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
func (l *lender) add(p *lendPeer) {
	l.watch(p).sent = "" // selalu dijawab
	if l.gear.camAdd == nil || l.adding || p.view() || l.gear.camHere() {
		l.update()
		return
	}
	l.adding = true
	go func() {
		err := errors.New("pemasangnya berhenti di tengah jalan")
		defer func() {
			l.post(func() {
				l.adding = false
				if err != nil {
					log.Printf("kamera pengontrol: kamera virtual tidak terpasang: %v", err)
					why := "failed"
					if errors.Is(err, errAddDenied) {
						why = "denied"
					}
					p.send(map[string]any{"t": "mickam", "a": "added", "why": why})
				}
				l.update()
			})
		}()
		defer guard("pasang kamera virtual")
		err = l.gear.camAdd()
	}()
	l.update()
}

// watch mencatat p sebagai yang dikabari.
func (l *lender) watch(p *lendPeer) *lendLooker {
	k := l.look[p]
	if k == nil {
		k = &lendLooker{}
		l.look[p] = k
	}
	k.until = time.Now().Add(lendWatch)
	return k
}

func (l *lender) off(p *lendPeer, id, why string) {
	p.send(map[string]any{"t": "mickam", "a": "off", "id": id, "why": why})
}

func (l *lender) on(p *lendPeer, m lendMsg) {
	switch {
	case p.view():
		l.off(p, m.ID, "view")
		return
	case !lendID.MatchString(m.ID) || m.SDP == "":
		l.off(p, m.ID, "failed")
		return
	case l.cur != nil && l.cur.peer != p && l.cur.peer.who() != p.who():
		l.off(p, m.ID, "other")
		return
	}
	if l.cur != nil {
		l.hang()
	}
	c := &lending{peer: p, id: m.ID, mic: m.Mic, cam: m.Cam}
	l.voice.restart()
	link, err := p.dial(m.SDP, lendWires{
		voice: func(msg []byte) {
			if c.micOn.Load() { // yang datang selagi dimatikan tidak diputar
				l.voice.push(msg)
			}
		},
		video: func(pkt *rtp.Packet) {
			if d := c.dec.Load(); d != nil {
				(*d).rtp(pkt)
			}
		},
		ice:  func(cand string) { p.send(map[string]any{"t": "mickam", "a": "ice", "id": m.ID, "c": cand}) },
		down: func(why string) { l.post(func() { l.down(c, why) }) },
	}, func(sdp string) { p.send(map[string]any{"t": "mickam", "a": "answer", "id": m.ID, "sdp": sdp}) })
	if err != nil {
		log.Printf("mikrofon dan kamera pengontrol: sambungannya tidak bisa dibuat: %v", err)
		l.off(p, m.ID, "failed")
		l.hold(m.ID)
		l.update()
		return
	}
	c.link = link
	l.cur, l.keep, l.keepID, l.camBad = c, time.Time{}, "", false
	l.watch(p)
	l.update()
}

// down: sambungan c putus. Pengontrolnya melihatnya sendiri dan mengirim "on" yang baru.
func (l *lender) down(c *lending, why string) {
	if l.cur == c {
		log.Printf("mikrofon dan kamera pengontrol: %s", why)
		l.drop(true)
		l.update()
	}
}

// drop mengakhiri sambungan yang sekarang; keep = pertahankan perangkatnya sebentar.
func (l *lender) drop(keep bool) {
	if l.cur == nil {
		if !keep {
			l.release()
		}
		return
	}
	id := l.cur.id
	l.hang()
	if keep {
		l.hold(id)
	} else {
		l.release()
	}
}

// hang menutup sambungannya; perangkatnya tetap terbuka, sunyi dan netral.
func (l *lender) hang() {
	c := l.cur
	l.cur = nil
	c.micOn.Store(false)
	c.link.close()
	l.dark(c)
}

// hold mempertahankan perangkat yang terbuka selama lendKeep.
func (l *lender) hold(id string) {
	if l.sink != nil || l.stopMic != nil {
		l.keep, l.keepID = time.Now().Add(lendKeep), id
	}
}

func (l *lender) dark(c *lending) {
	if d := c.dec.Swap(nil); d != nil {
		(*d).close()
		if l.sink != nil {
			l.sink.neutral()
		}
	}
}

func (l *lender) release() {
	l.keep, l.keepID, l.camBad, l.stuck = time.Time{}, "", false, false
	l.mute()
	if l.sink != nil {
		l.sink.close()
		l.sink = nil
		log.Printf("kamera pengontrol: kamera virtual dilepas")
	}
}

func (l *lender) mute() {
	if l.stopMic != nil {
		l.stopMic()
		l.stopMic, l.playID, l.apart = nil, "", false
		log.Printf("mikrofon pengontrol: kabel dilepas")
	}
}

// update memeriksa perangkat PC ini, menyesuaikan yang terbuka dengan yang diminta, lalu mengabarkan yang berubah.
func (l *lender) update() {
	l.checked = time.Now()
	if l.cur == nil && len(l.look) == 0 && l.keep.IsZero() {
		return
	}
	l.updateMic()
	l.updateCam()
	for p, k := range l.look {
		l.tell(p, k)
	}
}

func (l *lender) updateMic() {
	ends, err := l.gear.ends()
	if err != nil {
		if l.mic != "failed" {
			log.Printf("mikrofon pengontrol: daftar perangkat suara tidak terbaca: %v", err)
		}
		l.mic, l.quiet, l.self = "failed", "", false
		return
	}
	was := l.mic
	l.cable, l.mic = audioCable{}, "missing"
	if list := audioCables(ends); len(list) > 0 {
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
		return slices.ContainsFunc(ends, func(e audioEnd) bool { return e.ID == id && e.Default })
	}
	c := l.cur
	if l.stopMic != nil && !l.cable.has(l.playID) { // kabelnya dilepas atau dimatikan di Windows
		l.mute()
	}
	if l.stopMic != nil && c != nil && c.mic && speaker(l.playID) && !l.apart && !l.stuck && l.gear.apart() {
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
		l.self = speaker(id) && (!l.apart || l.gear.heard())
	} else { // nanti, begitu dinyalakan
		l.self = speaker(id) && (l.stuck || !l.gear.apart())
	}
	quiet := l.quiet
	l.quiet = ""
	if l.mic != "missing" && l.mic != "failed" {
		l.quiet = l.gear.quiet(id, l.cable.Mic.ID)
	}
	if l.quiet != quiet && l.quiet != "" {
		log.Printf("mikrofon pengontrol: tidak terdengar program di PC ini: %s", map[string]string{"muted": "kabelnya dibisukan di Windows",
			"denied": "Windows melarang program desktop memakai mikrofon"}[l.quiet])
	}
}

// playCable membuka ujung putar kabelnya. speaker(id) = ujung itu speaker utama PC ini, yang direkam sesi: suaranya lalu diputar proses
// tersendiri, atau dari sini bila proses itu tidak bisa jalan di PC ini, mis. ditahan antivirus.
func (l *lender) playCable(was string, speaker func(id string) bool) bool {
	for _, end := range append([]audioEnd{l.cable.Play}, l.cable.Spare...) {
		apart := speaker(end.ID) && !l.stuck && l.gear.apart()
		stop, err := l.play(end, apart)
		if err != nil && apart {
			log.Printf("mikrofon pengontrol: tidak bisa diputar proses tersendiri: %v", err)
			apart = false
			stop, err = l.play(end, false)
			l.stuck = err == nil
		}
		if err == nil {
			l.stopMic, l.playID, l.apart, l.playAt = stop, end.ID, apart, time.Now()
			l.voice.fresh()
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

func (l *lender) play(end audioEnd, apart bool) (stop func(), err error) {
	l.playGen++
	gen := l.playGen
	return l.gear.play(end, apart, l.voice.pull, func(err error) {
		l.post(func() {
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

func (l *lender) updateCam() {
	was := l.cam
	here := l.gear.camHere()
	if here && !l.hinted {
		l.hinted = true
		if err := l.gear.camHint(); err != nil {
			log.Printf("kamera pengontrol: format gambar untuk %s tidak bisa ditulis: %v", camName, err)
		}
	}
	if !here {
		l.hinted = false
	}
	c := l.cur
	if c != nil && !c.cam {
		l.dark(c)
		l.camBad = false
	}
	if c != nil && c.cam && here && l.sink == nil {
		sink, err := l.gear.camOpen()
		if err != nil {
			if l.cam = camState(err); l.cam != was {
				log.Printf("kamera pengontrol: %v", err)
			}
			return
		}
		l.sink = sink
		log.Printf("kamera pengontrol: tampil sebagai %q", camName)
	}
	if c != nil && c.cam && l.sink != nil && c.dec.Load() == nil && !l.camBad {
		var d lendDecoder
		d = l.gear.decode(l.sink, c.link.askKey, func(err error) {
			l.post(func() {
				if l.cur == c && c.dec.Load() == &d { // bukan yang sementara itu sudah diganti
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
	case l.gear.camBusy():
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
func (l *lender) tell(p *lendPeer, k *lendLooker) {
	use := ""
	if l.cur != nil {
		use = "other"
		if l.cur.peer == p || l.cur.peer.who() == p.who() {
			use = "me"
		}
	}
	m := map[string]any{"t": "mickam", "a": "state", "mic": l.mic, "micname": l.cable.Mic.Name, "cam": l.cam, "camname": camName, "use": use,
		"add": l.gear.camAdd != nil, "quiet": l.quiet, "self": l.self}
	b, _ := json.Marshal(m)
	if string(b) != k.sent {
		k.sent = string(b)
		p.send(m)
	}
}
