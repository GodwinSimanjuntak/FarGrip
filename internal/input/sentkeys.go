package input

import (
	"sync"
)

// SentKeys mencatat Ctrl, Alt, Shift, dan tombol Windows yang ditahan sesi-sesi host ini menurut yang dikirimnya, supaya
// pintasan darurat yang diketik pengontrol dikenali sebelum disuntikkan: F12-nya tidak dikirim, dan layar privasinya
// ditutup langsung (Input.OnShortcut), tanpa sifat akhir. Karena itu setiap hotkey dan setiap pintasan yang dilihat penjaga
// dihitung milik orang di depan PC. Catatan ini bisa keliru (agen SYSTEM membuang pesan saat antreannya penuh, atau host
// lain di PC ini melepas tombolnya): paling jauh pengontrol menutup layar privasinya sendiri, seperti dengan "Tidak ada",
// atau pintasan yang diketiknya bersifat akhir. Tidak pernah sebaliknya: pintasan orang di depan PC tidak dinilai dari sini.
type SentKeys struct {
	mu   sync.Mutex
	held map[string]bool
}

var PrivSent SentKeys

// Key mencatat tombol yang akan dikirim (code = KeyboardEvent.code). true: F12 ini melengkapi pintasannya.
func (k *SentKeys) Key(code string, down bool) bool {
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

// Clear: semua tombol yang dikirim dilepas (sesi berakhir).
func (k *SentKeys) Clear() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.held)
}
