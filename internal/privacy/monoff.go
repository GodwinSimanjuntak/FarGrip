package privacy

// "Matikan layar" (mode privasi): monitor PC ini sungguh mati, sedangkan sesinya jalan seperti biasa. Bukan Windows yang disuruh mematikan
// layarnya (lihat norm di privacy.go): perintah matinya dikirim ke monitornya sendiri lewat kabelnya (DDC/CI). Jadi desktop tetap
// digambar dan ditangkap, dan input dari pengontrol tidak menyalakannya lagi. Layar laptop, monitor DisplayPort, dan monitor yang tidak
// mengenal perintah itu dilepas dari Windows, sesudah desktopnya dipindah ke layar virtual (virtscreen.go). Overlay hitamnya tetap tampil,
// untuk monitor yang tidak bisa dimatikan dan selama monitornya belum mati.
//
// Monitornya dipegang proses tersendiri, "FarGrip.exe monitor" (RunMonitors): ia menyalakannya lagi begitu pipa dari FarGrip tertutup, jadi
// monitornya tidak tertinggal mati bila FarGrip berhenti mendadak, dan monitor yang lambat menjawab tidak menahan sesi. Bila proses itu
// sendiri yang dihentikan paksa, catatannya di disk (monNote) dikerjakan waktu FarGrip dimulai lagi.
//
// Aturannya di sini, tanpa Win32, supaya dites di Linux. Monitor yang sebenarnya: monoff_windows.go.

import (
	"log"
	"slices"
	"sync"
	"time"

	"fargrip/internal/common"
)

// monKind = apa yang bisa dilakukan pada sebuah monitor.
type monKind int

const (
	monDim   monKind = iota // hanya diredupkan
	monCable                // bisa dimatikan
	monPanel                // layar laptop: tidak punya perintah mati, jadi hanya diredupkan, lewat Windows
)

// monKindOf menurut cara monitornya tersambung (DISPLAYCONFIG_VIDEO_OUTPUT_TECHNOLOGY). Monitor yang dimatikan lewat DisplayPort, juga
// USB-C, bisa memutus sambungannya: Windows lalu menganggapnya dicabut, desktopnya pindah atau hilang dari sesi, dan monitornya tidak bisa
// dihubungi lagi untuk dinyalakan. Lewat HDMI, DVI, dan VGA ia tetap terlihat Windows.
func monKindOf(tech uint32) monKind {
	switch tech {
	case 0, 4, 5: // VGA, DVI, HDMI
		return monCable
	case 6, 11, 13, 0x80000000: // LVDS, DisplayPort dan UDI tertanam, INTERNAL
		return monPanel
	}
	return monDim
}

// Kode MCCS yang dipakai.
const (
	vcpLight = 0x10 // kecerahan
	vcpPower = 0xD6 // daya, lihat powerOn dan powerOffs

	powerOn = 1
)

// powerOffs dicoba berurutan sampai monitornya mati: 4 = tidur, 5 = mati seperti dengan tombolnya. Sebagian monitor hanya mengenal salah
// satunya, dan sebagian bangun sendiri dari 4 karena sinyalnya masih ada. 5 terakhir: monitor bisa berhenti mendengarkan sesudahnya, dan
// lalu hanya tombolnya yang menyalakannya.
var powerOffs = []uint32{4, 5}

const (
	monCalm   = 2 * time.Second  // layar PC ini baru berubah: ditunggu tenang dulu
	monOffMax = 5                // paling banyak dimatikan lagi bila ia terus menyala
	monRested = 10 * time.Minute // sesudah mati selama ini hitungannya dari awal: "Matikan layar" bisa berhari-hari, dan PC yang bangun dari tidur menyalakannya
	monWakes  = 10               // percobaan menyalakan lagi, berjarak monWakeGap
	monKick   = 5                // di percobaan ini sinyalnya disegarkan: monitor yang tidak mendengar perintahnya bangun karenanya
)

// Var karena tes memakai yang pendek.
var (
	monSettle  = 4 * time.Second // jeda sebelum memeriksa apakah monitornya benar-benar mati
	monWakeGap = time.Second
)

// monDev = satu monitor yang sedang dipakai Windows.
type monDev struct {
	Key  string // jalur perangkatnya di Windows: sama sesudah dicabut dan dipasang lagi di tempat yang sama
	Name string // untuk log
	Kind monKind
}

// monHW = monitor PC ini (winMonitors; tiruan di tes).
type monHW interface {
	list() ([]monDev, error)
	get(d monDev, code byte) (uint32, error)
	set(d monDev, code byte, v uint32) error
	refresh(d monDev) // memutus sinyalnya sesaat, tanpa mengubah resolusinya
}

// monMark = yang diubah pada satu monitor dan harus dikembalikan.
type monMark struct {
	Key   string  `json:"key"`
	Off   bool    `json:"off,omitempty"`   // disuruh mati
	Light *uint32 `json:"light,omitempty"` // kecerahan aslinya; nil = tidak diubah
}

// monNote = catatannya di disk.
type monNote struct {
	Marks []monMark `json:"marks,omitempty"`
	Lost  []string  `json:"lost,omitempty"` // monitor yang hilang dari Windows begitu dimatikan: lain kali hanya diredupkan
}

// MonReport = kabar ke pengontrol: Off dari N monitor sungguh mati, sisanya hanya tertutup overlay hitam.
type MonReport struct {
	N    int    `json:"n"`
	Off  int    `json:"off"`
	Need string `json:"need,omitempty"` // yang belum ada supaya sisanya bisa dimatikan juga (needSetup, needService)
	Virt bool   `json:"virt,omitempty"` // desktopnya sedang di layar virtual
}

// monDark = kerja proses pemegangnya.
type monDark struct {
	hw    monHW
	note  monNote
	save  func(monNote) error        // dipanggil sebelum monitornya diubah
	wait  func(d time.Duration) bool // false = disuruh menyalakannya lagi, langsung
	pause func(d time.Duration)
	now   func() time.Time

	dead  map[string]time.Time // yang sedang mati, dan sejak kapan
	tries map[string]int

	virt  virtHW    // layar virtual; nil = tidak ada
	moved bool      // desktopnya sedang di sana
	since time.Time // terakhir kali hanya layar virtualnya yang menyala
	backs int       // gangguan selama itu (upset)
	shy   bool      // tidak jalan di PC ini: tidak dicoba lagi selama monitornya dipegang
	later bool      // yang terakhir ditolak hanya karena Windows sedang terkunci
}

// newMonDark: note = catatan yang tertinggal dari pemegang sebelumnya. Yang tercatat mati di sana bisa memang masih mati.
func newMonDark(hw monHW, note monNote, save func(monNote) error, wait func(time.Duration) bool) *monDark {
	m := &monDark{hw: hw, note: note, save: save, wait: wait, pause: time.Sleep, now: time.Now, dead: map[string]time.Time{}, tries: map[string]int{}}
	for _, k := range note.Marks {
		if k.Off {
			m.dead[k.Key] = time.Time{}
		}
	}
	return m
}

// mark = catatan monitor key, dibuat bila belum ada. Hanya berlaku sampai mark berikutnya dibuat.
func (m *monDark) mark(key string) *monMark {
	for i := range m.note.Marks {
		if m.note.Marks[i].Key == key {
			return &m.note.Marks[i]
		}
	}
	m.note.Marks = append(m.note.Marks, monMark{Key: key})
	return &m.note.Marks[len(m.note.Marks)-1]
}

func (m *monDark) keep() bool {
	if err := m.save(m.note); err != nil {
		log.Printf("catatannya tidak tersimpan, jadi monitornya dibiarkan: %v", err)
		return false
	}
	return true
}

// read mencoba tiga kali: jawaban lewat kabelnya kadang rusak di jalan.
func (m *monDark) read(d monDev, code byte) (v uint32, err error) {
	for i := range 3 {
		if i > 0 {
			m.pause(100 * time.Millisecond)
		}
		if v, err = m.hw.get(d, code); err == nil {
			return v, nil
		}
	}
	return 0, err
}

// off mematikan monitor yang bisa dimatikan dan meredupkan yang lain. Yang sudah mati tidak diganggu. ok = false: keburu disuruh
// menyalakannya lagi.
func (m *monDark) off() (rep MonReport, ok bool) {
	if !m.wait(0) {
		return rep, false
	}
	list, err := m.hw.list()
	if err != nil {
		log.Printf("daftar monitor tidak terbaca: %v", err)
	} else {
		m.missing(list)
	}
	rep.N = len(list)
	var ask, dim []monDev
	for _, d := range list {
		at, dead := m.dead[d.Key]
		if dead && m.now().Round(0).Sub(at.Round(0)) > monRested { // Round(0): waktu PC tidur ikut dihitung
			m.tries[d.Key] = 0
		}
		switch why, still := m.refuses(d, dead); {
		case still:
			rep.Off++
		case why != "":
			log.Printf("%s: %s, jadi hanya diredupkan", d.Name, why)
			dim = append(dim, d)
		default:
			delete(m.dead, d.Key)
			ask = append(ask, d)
		}
	}
	for _, d := range ask {
		m.mark(d.Key).Off = true
		m.tries[d.Key]++
	}
	if len(ask) > 0 && !m.keep() {
		return rep, true
	}
	for _, how := range powerOffs {
		if len(ask) == 0 {
			break
		}
		for _, d := range ask {
			if err := m.hw.set(d, vcpPower, how); err != nil {
				log.Printf("%s: perintah mati (%d) ditolak: %v", d.Name, how, err)
			}
			m.dead[d.Key] = m.now()
		}
		if !m.wait(monSettle) {
			return rep, false
		}
		if list, err := m.hw.list(); err == nil {
			m.missing(list)
		}
		var on []monDev
		for _, d := range ask {
			if v, err := m.read(d, vcpPower); err == nil && v == powerOn {
				delete(m.dead, d.Key)
				on = append(on, d)
				continue
			}
			log.Printf("%s: mati (perintah %d)", d.Name, how)
			rep.Off++
		}
		ask = on
	}
	for _, d := range ask {
		log.Printf("%s: tetap menyala sesudah disuruh mati, jadi hanya diredupkan", d.Name)
		m.tries[d.Key] = monOffMax
	}
	for _, d := range append(dim, ask...) {
		m.dim(d)
	}
	return rep, true
}

// refuses: sebab monitor d tidak disuruh mati; "" = disuruh. still = ia masih mati sejak tadi (dead).
func (m *monDark) refuses(d monDev, dead bool) (why string, still bool) {
	switch {
	case d.Kind == monPanel:
		return "layar laptop", false
	case d.Kind != monCable:
		return "tidak tersambung lewat HDMI, DVI, atau VGA", false
	case slices.Contains(m.note.Lost, d.Key):
		return "pernah hilang dari Windows waktu dimatikan", false
	}
	v, err := m.read(d, vcpPower)
	switch {
	case dead && (err != nil || v != powerOn):
		return "", true
	case err != nil: // tidak bisa dipastikan mati, dan tidak bisa dipastikan menyala lagi
		return "tidak menjawab perintah daya (" + err.Error() + ")", false
	case v != powerOn: // jawabannya tidak bisa dipegang: gambarnya sedang tampil
		return "jawabannya tentang daya tidak benar", false
	case m.tries[d.Key] >= monOffMax:
		return "terus menyala lagi", false
	}
	return "", false
}

// missing mencatat monitor yang hilang dari Windows sesaat sesudah disuruh mati. Yang hilang belakangan dicabut orangnya.
func (m *monDark) missing(list []monDev) {
	for key, at := range m.dead {
		if m.now().Sub(at) > 5*monSettle || slices.Contains(m.note.Lost, key) || slices.ContainsFunc(list, func(d monDev) bool { return d.Key == key }) {
			continue
		}
		log.Printf("monitor %s hilang dari Windows begitu dimatikan; lain kali hanya diredupkan", key)
		m.note.Lost = append(m.note.Lost, key)
		m.keep()
	}
}

// dim meredupkan lampu monitor yang tidak bisa dimatikan sampai paling rendah.
func (m *monDark) dim(d monDev) {
	if slices.ContainsFunc(m.note.Marks, func(k monMark) bool { return k.Key == d.Key && k.Light != nil }) { // sudah
		return
	}
	v, err := m.read(d, vcpLight)
	if err != nil {
		log.Printf("%s: kecerahannya tidak bisa diatur dari sini: %v", d.Name, err)
		return
	}
	if v == 0 {
		return
	}
	m.mark(d.Key).Light = &v
	if !m.keep() {
		return
	}
	if err := m.hw.set(d, vcpLight, 0); err != nil {
		log.Printf("%s: tidak bisa diredupkan: %v", d.Name, err)
		return
	}
	log.Printf("%s: diredupkan (tadinya %d)", d.Name, v)
}

// on mengembalikan semua monitor yang tercatat. Yang tidak bisa dihubungi tetap tercatat, dan dicoba lagi waktu FarGrip dimulai.
func (m *monDark) on() {
	m.leave()
	for i := 0; i < monWakes && len(m.note.Marks) > 0; i++ {
		if i > 0 {
			m.pause(monWakeGap)
		}
		list, err := m.hw.list()
		if err != nil {
			log.Printf("daftar monitor tidak terbaca: %v", err)
		}
		var left []monMark
		for _, k := range m.note.Marks {
			if at := slices.IndexFunc(list, func(d monDev) bool { return d.Key == k.Key }); at >= 0 {
				m.wake(list[at], &k, i)
			}
			if k.Off || k.Light != nil {
				left = append(left, k)
			}
		}
		m.note.Marks = left
		if err := m.save(m.note); err != nil {
			log.Printf("catatan monitor tidak tersimpan: %v", err)
		}
	}
	clear(m.dead)
	for _, k := range m.note.Marks {
		log.Printf("monitor %s belum bisa dikembalikan; tombol dayanya menyalakannya", k.Key)
	}
}

// wake = percobaan ke-i mengembalikan monitor d; yang sudah kembali dihapus dari k.
func (m *monDark) wake(d monDev, k *monMark, i int) {
	if k.Off {
		if i > 0 { // perintah nyalanya selalu dikirim sekali, apa pun jawabannya: sebagian monitor mengaku menyala selagi tidur
			if v, err := m.hw.get(d, vcpPower); err == nil && v == powerOn {
				log.Printf("%s: menyala lagi", d.Name)
				k.Off = false
			}
		}
		if k.Off {
			if i == monKick {
				log.Printf("%s: belum menjawab perintah nyala, sinyalnya disegarkan", d.Name)
				m.hw.refresh(d)
			}
			m.hw.set(d, vcpPower, powerOn)
			return // kecerahannya menunggu sampai ia bangun
		}
	}
	if k.Light != nil && m.hw.set(d, vcpLight, *k.Light) == nil {
		if v, err := m.hw.get(d, vcpLight); err == nil && v == *k.Light || i > 2 { // sebagian monitor membulatkannya
			k.Light = nil
		}
	}
}

// hold = kerja proses pemegangnya: matikan, kabarkan, dan nyalakan lagi begitu gone tertutup. poke = layar PC ini berubah atau baru
// menyala lagi, dan monitornya bisa ikut bangun karenanya. blind = gambar layar virtualnya tidak sampai ke sesi: kembali ke monitor aslinya.
func (m *monDark) hold(poke, blind, gone <-chan struct{}, say func(MonReport)) {
	defer m.on()
	var last *MonReport
	for {
		rep, ok := m.step()
		if !ok {
			return
		}
		if last == nil || *last != rep {
			say(rep)
			last = &rep
		}
		select {
		case <-gone:
			return
		case <-poke:
		case <-blind:
			if !m.moved {
				continue
			}
			log.Printf("gambar layar virtualnya tidak sampai ke sesi, jadi monitor aslinya dikembalikan")
			m.leave()
			m.shy = true
		}
		if !m.wait(monCalm) {
			return
		}
		select { // kabar yang datang selagi ditunggu sudah termasuk
		case <-poke:
		default:
		}
	}
}

// MonHolder = proses pemegang monitor, dilihat dari FarGrip.
type MonHolder interface {
	Poke()                  // layar PC ini berubah
	Blind()                 // gambar layar virtualnya tidak sampai ke sesi
	Release() (clean bool)  // nyalakan lagi monitornya; kembali sesudah prosesnya berakhir. false = ia harus dihentikan paksa
	Ended() <-chan struct{} // tertutup saat prosesnya berakhir
}

// MonSwitch menjalankan pemegang monitor selama "Matikan layar" menyala. Yang baru tidak pernah dijalankan sebelum yang lama selesai
// menyalakan monitornya, dan pemanggilnya tidak pernah menunggu monitor.
type MonSwitch struct {
	Start func(say func(MonReport)) (MonHolder, error)
	Heal  func()          // mengerjakan catatan yang ditinggalkan pemegang yang berhenti mendadak
	Tell  func(MonReport) // kabar ke pengontrol; nil = tidak ada

	Mu   sync.Mutex
	want bool
	cur  MonHolder
	rep  *MonReport // hasil terakhir cur
	gen  int        // nomor cur
	Busy bool       // run sedang jalan
	fell int        // pemegang yang berhenti mendadak sejak terakhir diminta
	hurt bool       // catatannya mungkin tertinggal di disk
}

const monFalls = 3 // sebanyak ini pemegang yang berhenti mendadak dijalankan lagi

// set menyalakan (true) atau mengakhiri "Matikan layar".
func (m *MonSwitch) set(on bool) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if on && m.want && m.rep != nil && m.Tell != nil { // diminta lagi, mis. sesudah menyambung ulang: kabarnya dikirim lagi
		go m.Tell(*m.rep)
	}
	m.want = on
	if on {
		m.fell = 0
	}
	m.wakeLocked()
}

// Again: layar PC ini berubah atau baru menyala lagi.
func (m *MonSwitch) Again() {
	m.Mu.Lock()
	h := m.cur
	m.Mu.Unlock()
	if h != nil {
		h.Poke()
	}
}

// Virt: desktopnya sedang di layar virtual.
func (m *MonSwitch) Virt() bool {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.want && m.rep != nil && m.rep.Virt
}

// Blind: perekamnya tidak mendapat gambar dari layar virtualnya.
func (m *MonSwitch) Blind() {
	m.Mu.Lock()
	h := m.cur
	m.Mu.Unlock()
	if h != nil {
		h.Blind()
	}
}

// nextLocked = langkah yang belum dikerjakan; nil = tidak ada.
func (m *MonSwitch) nextLocked() func() {
	switch {
	case m.want && m.cur == nil && m.fell < monFalls:
		return m.open
	case !m.want && m.cur != nil:
		return m.shut
	case !m.want && m.hurt:
		m.hurt = false
		return m.Heal
	}
	return nil
}

func (m *MonSwitch) wakeLocked() {
	if m.Busy {
		return
	}
	next := m.nextLocked()
	if next == nil {
		return
	}
	m.Busy = true
	go func() {
		defer common.Guard("matikan layar")
		for next != nil {
			next()
			m.Mu.Lock()
			next = m.nextLocked()
			m.Busy = next != nil
			m.Mu.Unlock()
		}
	}()
}

func (m *MonSwitch) shut() {
	m.Mu.Lock()
	h := m.cur
	m.gen++ // berakhirnya memang diminta, dan kabarnya yang terlambat tidak berlaku lagi
	m.Mu.Unlock()
	clean := h == nil || h.Release()
	m.Mu.Lock()
	m.cur, m.rep = nil, nil
	m.hurt = m.hurt || !clean
	m.Mu.Unlock()
}

// Finish mengakhirinya sekarang, dan menunggunya paling lama d: Windows sedang mengakhiri semua program pengguna ini.
func (m *MonSwitch) Finish(d time.Duration) {
	m.set(false)
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		m.Mu.Lock()
		left := m.Busy
		m.Mu.Unlock()
		if !left {
			return
		}
	}
}

func (m *MonSwitch) open() {
	m.Mu.Lock()
	m.gen++
	gen := m.gen
	m.Mu.Unlock()
	say := func(r MonReport) {
		m.Mu.Lock()
		on, tell := m.want && m.gen == gen, m.Tell
		if on {
			m.rep = &r
		}
		m.Mu.Unlock()
		if on && tell != nil {
			tell(r)
		}
	}
	h, err := m.Start(say)
	if err != nil {
		log.Printf("monitor: tidak bisa dimatikan: %v", err)
		h = noHolder{}
	}
	m.Mu.Lock()
	m.cur = h
	m.Mu.Unlock()
	if err != nil {
		say(MonReport{})
		return
	}
	go func() {
		defer common.Guard("matikan layar")
		<-h.Ended()
		m.Mu.Lock()
		if m.gen != gen { // memang disuruh berhenti
			m.Mu.Unlock()
			return
		}
		log.Printf("monitor: pemegangnya berhenti sendiri")
		m.cur, m.rep, m.hurt = nil, nil, true
		m.fell++
		give := m.fell >= monFalls
		m.wakeLocked()
		m.Mu.Unlock()
		if give {
			say(MonReport{})
		}
	}()
}

// noHolder = pemegang yang tidak bisa dijalankan: layarnya hanya tertutup overlay hitam sampai diminta lagi.
type noHolder struct{}

func (noHolder) Poke()                  {}
func (noHolder) Blind()                 {}
func (noHolder) Release() bool          { return true }
func (noHolder) Ended() <-chan struct{} { return nil }
