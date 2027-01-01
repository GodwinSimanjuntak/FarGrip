package input

// Menahan keyboard dan mouse fisik PC ini selama pengontrol memintanya, sedangkan input dari jauh tetap jalan. Yang menahannya BlockInput milik
// Windows: tidak ada input fisik yang lewat, juga ke jendela Administrator, kotak izin (UAC), dan game yang membaca mouse-nya langsung (raw
// input; hook tingkat rendah hanya menahan keyboard di sana). Selama itu hanya thread yang memanggilnya yang SendInput-nya masih berlaku, jadi
// Holder hidup di thread penyuntik agen SYSTEM (ServeInput). Keputusannya di sini, tanpa Win32, supaya bisa dites di Linux; semuanya diukur di
// Windows Server 2025, 1 Januari 2027.
//
// Orang di depan PC selalu punya jalan keluar: Ctrl+Alt+Del. Windows melepas tahanannya saat itu, dan tidak ada program yang bisa mencegahnya.
// Itu mengakhirinya, kecuali bila Ctrl+Alt+Del-nya dikirim pengontrol. Selama Windows terkunci tidak ada yang ditahan: kalau tidak, password
// Windows-nya tidak bisa diketik. FarGrip yang memintanya lalu macet dilepas sesudah HoldDeaf; agen yang mati dilepas Windows sendiri.

import (
	"sync"
	"time"
)

const (
	HoldTick = 250 * time.Millisecond // jarak pemeriksaannya selama menahan
	HoldBeat = 2 * time.Second        // selang pemintanya mengulang permintaannya
	HoldDeaf = 10 * time.Second       // tanpa ulangan selama ini pemintanya dianggap macet
	holdSAS  = 15 * time.Second       // layar Ctrl+Alt+Del yang diminta pengontrol muncul paling lambat selama ini
)

// HoldState = keadaan tahanannya, untuk yang memintanya. N naik tiap kali berganti.
type HoldState struct {
	N   int    `json:"n"`
	On  bool   `json:"on"`
	Why string `json:"why,omitempty"` // kenapa berakhir tanpa diminta: HoldCAD, HoldLost, HoldRefused
}

const (
	HoldCAD     = "cad"     // orang di PC itu menekan Ctrl+Alt+Del
	HoldLost    = "lost"    // pemintanya tidak terdengar lagi
	HoldRefused = "refused" // Windows menolaknya, atau program lain sedang menahannya
)

// Holder: semua metodenya dipanggil dari satu thread, yang juga menyuntikkan input dari jauh.
type Holder struct {
	Block  func(on bool) bool // BlockInput. true = keadaannya berganti, jadi Block(true) juga menjawab apakah Windows sudah melepasnya
	Normal func() bool        // yang tampil desktop biasa, bukan layar kunci, UAC, atau layar Ctrl+Alt+Del
	Locked func() bool        // Windows terkunci
	Free   func()             // melepas tombol dan klik yang sedang ditekan orang di PC ini: lepasnya sendiri tidak akan pernah sampai
	Tell   func(HoldState)
	Now    func() time.Time

	want, held bool
	told       bool // sudah dikabarkan menahan
	beat       time.Time
	sas        time.Time // Ctrl+Alt+Del terakhir dari pengontrol; nol = tidak ada yang ditunggu
	sasUp      bool      // layarnya sudah tampil
}

// Every = selang Tick; 0 = tidak perlu.
func (h *Holder) Every() time.Duration {
	if h.want {
		return HoldTick
	}
	return 0
}

// Order: permintaan dari aplikasi, diulang tiap HoldBeat selama masih diinginkan.
func (h *Holder) Order(on bool) {
	h.beat = h.Now()
	switch {
	case on == h.want:
	case on:
		h.want = true
		h.Tick()
	default:
		h.end("")
	}
}

// SAS: pengontrol meminta layar Ctrl+Alt+Del, jadi tahanannya dipasang lagi sesudah layar itu ditutup.
func (h *Holder) SAS() {
	if h.want {
		h.sas, h.sasUp = h.Now(), false
	}
}

// Tick memeriksa keadaannya.
func (h *Holder) Tick() {
	if !h.want {
		return
	}
	now := h.Now()
	if now.Sub(h.beat) > HoldDeaf {
		h.end(HoldLost)
		return
	}
	if h.Locked() {
		// Sudah dilepas Windows lebih dulu: orang di PC ini menekan Ctrl+Alt+Del, lalu menguncinya dari sana
		if was := h.held; was && !h.Block(false) && !h.sasUp && (h.sas.IsZero() || now.Sub(h.sas) > holdSAS) {
			h.end(HoldCAD)
			return
		}
		h.held = false
		return
	}
	if !h.Normal() {
		h.sasUp = h.sasUp || !h.sas.IsZero() && now.Sub(h.sas) <= holdSAS
		return
	}
	mine := h.sasUp
	if h.sasUp || now.Sub(h.sas) > holdSAS {
		h.sas, h.sasUp = time.Time{}, false
	}
	again := h.held
	if !h.Block(true) {
		if !again {
			h.end(HoldRefused)
		}
		return // masih tertahan
	}
	if again && !mine { // tadi sudah dilepas Windows: orang di PC ini menekan Ctrl+Alt+Del
		h.end(HoldCAD)
		return
	}
	h.held = true
	h.Free()
	if !h.told {
		h.told = true
		h.Tell(HoldState{On: true})
	}
}

// Close: pemintanya pergi.
func (h *Holder) Close() {
	if h.want {
		h.end("")
	}
}

func (h *Holder) end(why string) {
	h.Block(false)
	h.want, h.held, h.told, h.sas, h.sasUp = false, false, false, time.Time{}, false
	h.Tell(HoldState{Why: why})
}

// HoldMsg = permintaan untuk agen; HoldOrder membacanya kembali.
func HoldMsg(on bool) []byte {
	if on {
		return []byte(`["hold",1]`)
	}
	return []byte(`["hold",0]`)
}

func HoldOrder(data []byte) (on, ok bool) {
	m, ok := ParseInputMsg(data)
	if !ok || m.Op != "hold" {
		return false, false
	}
	return m.N[0] != 0, true
}

// HoldNews meneruskan keadaan tahanannya ke siapa pun yang mendengarkan, tanpa pernah menahan thread penyuntiknya.
type HoldNews struct {
	mu   sync.Mutex
	st   HoldState
	next chan struct{} // ditutup begitu keadaannya berganti
}

func (n *HoldNews) Set(s HoldState) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s.N = n.st.N + 1
	n.st = s
	if n.next != nil {
		close(n.next)
		n.next = nil
	}
}

func (n *HoldNews) Get() (s HoldState, next <-chan struct{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.next == nil {
		n.next = make(chan struct{})
	}
	return n.st, n.next
}
