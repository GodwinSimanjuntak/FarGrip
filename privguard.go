package main

// Penjaga input lokal selama mode privasi: keyboard dan mouse fisik PC ini ditelan supaya orang di depannya tidak bekerja
// buta di desktop yang tertutup. Keputusannya di sini, tanpa Win32, supaya bisa dites di Linux; pemasangan hook-nya ada
// di privguard_windows.go.

import (
	"sync"
	"sync/atomic"
	"time"
)

const (
	vkShift, vkCtrl, vkAlt                               = 0x10, 0x11, 0x12
	vkLShift, vkRShift, vkLCtrl, vkRCtrl, vkLAlt, vkRAlt = 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5
	vkF12                                                = 0x7B
)

// guardState hanya disentuh thread hook. Input yang disuntikkan (dari pengontrol, lewat aplikasi ini atau agen SYSTEM)
// selalu lewat.
type guardState struct {
	keys  map[uint32]bool // tombol fisik yang tekanannya ditelan dan belum dilepas
	btns  map[uint32]bool // sama, untuk tombol mouse
	held  map[uint32]bool // tombol yang tekanannya sudah diterima Windows (ditahan sejak sebelum penjaga aktif)
	phys  map[uint32]bool // tombol yang ditahan orang di depan PC, untuk pintasan darurat; input suntikan tidak pernah mengubahnya
	watch atomic.Bool     // hanya mengawasi pintasan darurat, tidak menelan apa pun; boleh diubah dari thread lain
}

func newGuardState() *guardState {
	return &guardState{keys: map[uint32]bool{}, btns: map[uint32]bool{}, held: map[uint32]bool{}, phys: map[uint32]bool{}}
}

// hold mencatat tombol yang sedang tertekan saat penjaga dipasang. down = tertekan menurut Windows. Tombol mouse (di bawah
// 8) tidak ikut karena tidak berulang; Shift/Ctrl/Alt tanpa sisi juga tidak: hook hanya menyebut kiri atau kanan, jadi
// catatannya tidak akan pernah terhapus. Windows tidak membedakan tombol yang ditahan dari jauh, jadi yang seperti itu ikut
// masuk phys: pintasan daruratnya hanya menjadi lebih mudah. Sebaliknya, tombol fisik yang sudah "dilepas" pengontrol atau
// tekanannya ditelan tidak terlihat di sini; karena itu penjaga yang sama dipakai lagi (guardKeep), bukan dipasang baru.
func (g *guardState) hold(down func(vk uint32) bool) {
	for vk := uint32(8); vk < 255; vk++ {
		if vk != vkShift && vk != vkCtrl && vk != vkAlt && down(vk) {
			g.held[vk] = true
			g.phys[vk] = true
		}
	}
}

// key: block = telan; kill = pintasan darurat Ctrl+Alt+Shift+F12. Lepasnya tombol hanya ditelan bila tekanannya ditelan.
// Tombol yang ditahan sejak sebelumnya terus mengirim "tekan" selama ditahan: ulangan itu ditelan, lepasnya tidak, supaya
// tombolnya tidak tersangkut di Windows.
func (g *guardState) key(vk uint32, down, injected bool) (block, kill bool) {
	if injected {
		if !down {
			delete(g.held, vk) // dilepas pengontrol: bagi Windows tombol ini sudah tidak tertekan
		}
		return false, false
	}
	watch := g.watch.Load()
	if !down {
		block = g.keys[vk] && !watch
		delete(g.keys, vk)
		delete(g.held, vk)
		delete(g.phys, vk)
		return block, false
	}
	g.phys[vk] = true
	if watch {
		delete(g.keys, vk)
		g.held[vk] = true
	} else if !g.held[vk] {
		g.keys[vk] = true
	}
	held := func(codes ...uint32) bool {
		for _, c := range codes {
			if g.phys[c] {
				return true
			}
		}
		return false
	}
	return !watch, vk == vkF12 && held(vkCtrl, vkLCtrl, vkRCtrl) && held(vkAlt, vkLAlt, vkRAlt) && held(vkShift, vkLShift, vkRShift)
}

// sentKeys mencatat Ctrl, Alt, Shift, dan tombol Windows yang ditahan sesi-sesi host ini menurut yang dikirimnya, supaya
// pintasan darurat yang diketik pengontrol dikenali sebelum disuntikkan: F12-nya tidak dikirim, dan layar privasinya
// ditutup langsung (Input.onShortcut), tanpa sifat akhir. Karena itu setiap hotkey dan setiap pintasan yang dilihat penjaga
// dihitung milik orang di depan PC. Catatan ini bisa keliru (agen SYSTEM membuang pesan saat antreannya penuh, atau host
// lain di PC ini melepas tombolnya): paling jauh pengontrol menutup layar privasinya sendiri, seperti dengan "Tidak ada",
// atau pintasan yang diketiknya bersifat akhir. Tidak pernah sebaliknya: pintasan orang di depan PC tidak dinilai dari sini.
type sentKeys struct {
	mu   sync.Mutex
	held map[string]bool
}

var privSent sentKeys

// key mencatat tombol yang akan dikirim (code = KeyboardEvent.code). true: F12 ini melengkapi pintasannya.
func (k *sentKeys) key(code string, down bool) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch code {
	case "ControlLeft", "ControlRight", "AltLeft", "AltRight", "ShiftLeft", "ShiftRight", "MetaLeft", "MetaRight":
		if k.held == nil {
			k.held = map[string]bool{}
		}
		k.held[code] = down
	case "F12":
		either := func(name string) bool { return k.held[name+"Left"] || k.held[name+"Right"] }
		return down && either("Control") && either("Alt") && either("Shift") && !either("Meta")
	}
	return false
}

// clear: semua tombol yang dikirim dilepas (sesi berakhir).
func (k *sentKeys) clear() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.held)
}

// mouse: msg = pesan WM_*, data = MSLLHOOKSTRUCT.mouseData (word atas: tombol samping yang mana).
func (g *guardState) mouse(msg, data uint32, injected bool) (block bool) {
	if injected {
		return false
	}
	if g.watch.Load() {
		clear(g.btns)
		return false
	}
	btn := msg
	switch msg {
	case 0x0202, 0x0205, 0x0208: // LBUTTONUP, RBUTTONUP, MBUTTONUP: pesan tekannya tepat satu di bawahnya
		btn = msg - 1
	case 0x020B, 0x020C: // XBUTTONDOWN, XBUTTONUP
		btn = 0x020B | data&0xFFFF0000
	case 0x0201, 0x0204, 0x0207:
	default: // gerak, roda
		return true
	}
	if msg == 0x0202 || msg == 0x0205 || msg == 0x0208 || msg == 0x020C {
		block = g.btns[btn]
		delete(g.btns, btn)
		return block
	}
	g.btns[btn] = true
	return true
}

// mouseTouch: pesan WM_* ini berarti orangnya mengklik atau memutar rodanya. Gerak saja tidak dihitung: meja yang tersenggol bukan orang
// yang mau memakai PC-nya.
func mouseTouch(msg uint32) bool {
	switch msg {
	case 0x0201, 0x0204, 0x0207, 0x020B, 0x020A, 0x020E: // L/R/M/XBUTTONDOWN, MOUSEWHEEL, MOUSEHWHEEL
		return true
	}
	return false
}

// guardLinger = lama penjaga tetap mengawasi (tanpa menelan apa pun) setelah layar privasinya ditutup.
const guardLinger = 10 * time.Second

// guardKeep menyimpan penjaga G yang layar privasinya baru ditutup, untuk dipakai layar berikutnya. Pengontrol bisa
// mematikan dan menyalakan mode privasi berulang-ulang: penjaga yang tiap kali baru kehilangan catatan tombol yang sedang
// ditahan orang di depan PC, dan pintasan daruratnya tidak pernah dikenali.
type guardKeep[G any] struct {
	after func(d time.Duration, f func())

	mu  sync.Mutex
	cur *G // nil = tidak ada yang disimpan
}

// put menyimpan g; stop dipanggil bila tidak ada yang mengambilnya selama guardLinger.
func (k *guardKeep[G]) put(g G, stop func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	mine := &g
	k.cur = mine
	k.after(guardLinger, func() {
		k.mu.Lock() // dipegang sampai benar-benar berhenti: penjaga baru tidak bisa dipasang sebelum itu
		defer k.mu.Unlock()
		if k.cur == mine {
			k.cur = nil
			stop()
		}
	})
}

// take mengambil penjaga yang disimpan.
func (k *guardKeep[G]) take() (g G, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cur == nil {
		return g, false
	}
	g, k.cur = *k.cur, nil
	return g, true
}
