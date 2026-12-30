package input

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"sync"
)

// inputMsg = satu pesan DataChannel "input" yang sudah diurai, mis. ["m",0.5,0.5] atau ["k","KeyA",1].
// Pesan yang rusak / kurang argumen tidak boleh membuat host crash: argumen yang tidak ada bernilai nol.
type inputMsg struct {
	Op  string
	Str string     // argumen pertama bila berupa teks (kode tombol, teks ketik, isi clipboard)
	N   [4]float64 // argumen ke-1..4 bila berupa angka
}

// ParseInputMsg mengurai pesan input; ok=false bila bukan array JSON dengan op berupa teks.
func ParseInputMsg(data []byte) (m inputMsg, ok bool) {
	var a []json.RawMessage
	if json.Unmarshal(data, &a) != nil || len(a) == 0 || len(a) > 8 {
		return m, false
	}
	if json.Unmarshal(a[0], &m.Op) != nil || m.Op == "" {
		return m, false
	}
	if len(a) > 1 {
		json.Unmarshal(a[1], &m.Str)
	}
	for i := 1; i < len(a) && i <= len(m.N); i++ {
		var f float64
		if json.Unmarshal(a[i], &f) == nil {
			m.N[i-1] = f
		}
	}
	return m, true
}

func clampF(v, lo, hi float64) float64 {
	if v != v { // NaN
		return 0
	}
	return max(lo, min(hi, v))
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// absVirt mengubah posisi 0..1 di dalam monitor (mx, my, mw, mh, piksel fisik) menjadi koordinat absolut SendInput
// untuk seluruh layar virtual (vx, vy, vw, vh): 0..65535 per sumbu (MOUSEEVENTF_ABSOLUTE | MOUSEEVENTF_VIRTUALDESK).
func absVirt(nx, ny float64, mx, my, mw, mh, vx, vy, vw, vh int32) (int32, int32, bool) {
	if vw < 2 || vh < 2 || mw < 1 || mh < 1 {
		return 0, 0, false
	}
	px := float64(mx) + clamp01(nx)*float64(mw-1)
	py := float64(my) + clamp01(ny)*float64(mh-1)
	ax := int32(clampF((px-float64(vx))*65535/float64(vw-1), 0, 65535))
	ay := int32(clampF((py-float64(vy))*65535/float64(vh-1), 0, 65535))
	return ax, ay, true
}

// Input desktop biasa yang diteruskan ke agen SYSTEM (AgentInputDesktop). Posisi mouse ("m", 0..1 di monitor yang
// dibagikan host) sudah dihitung host menjadi koordinat absolut layar virtual ("M"), karena agen tidak tahu monitor
// mana yang sedang dibagikan; "c" (isi clipboard) tetap di proses ini, karena clipboard milik sesi pengguna dan agen
// tidak memegangnya; "rel" dilepas di masing-masing tempat.

// viaAgentOp: pesan dengan op ini boleh diteruskan ke agen.
func viaAgentOp(op string) bool {
	return op != "c" && op != "rel"
}

// moveMsg = pesan gerak mouse ke koordinat absolut layar virtual (0..65535).
func moveMsg(ax, ay int32) []byte {
	return []byte(`["M",` + strconv.Itoa(int(ax)) + `,` + strconv.Itoa(int(ay)) + `]`)
}

// heldInput mencatat tombol dan klik yang sedang ditahan satu sesi lewat agen. Pipanya dipakai bersama semua sesi, jadi sesi yang
// berakhir hanya melepas miliknya sendiri: seretan pengontrol lain tidak ikut putus.
type heldInput struct {
	mu      sync.Mutex
	keys    map[string]bool
	buttons map[int]bool
}

// sent dipanggil sesudah pesan m sampai ke agen. Tidak sebelumnya: pelepasan yang datang di sela itu akan menghapus catatannya,
// padahal tombolnya baru ditekan sesudahnya.
func (h *heldInput) sent(m inputMsg) {
	h.mu.Lock()
	defer h.mu.Unlock()
	down := m.N[1] != 0
	switch b := int(m.N[0]); {
	case m.Op == "k" && down:
		if h.keys == nil {
			h.keys = map[string]bool{}
		}
		h.keys[m.Str] = true
	case m.Op == "k":
		delete(h.keys, m.Str)
	case m.Op == "b" && down && b >= 0 && b <= 4:
		if h.buttons == nil {
			h.buttons = map[int]bool{}
		}
		h.buttons[b] = true
	case m.Op == "b":
		delete(h.buttons, b)
	}
}

// Release = pesan yang melepas semua yang masih ditahan, dan melupakannya. Pesannya pelepasan biasa, yang dikenal agen versi mana pun.
func (h *heldInput) Release() (msgs [][]byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range slices.Sorted(maps.Keys(h.keys)) {
		msgs = append(msgs, KeyMsg(k, false))
	}
	for _, b := range slices.Sorted(maps.Keys(h.buttons)) {
		msgs = append(msgs, []byte(`["b",`+strconv.Itoa(b)+`,0]`))
	}
	clear(h.keys)
	clear(h.buttons)
	return msgs
}

// KeyMsg = pesan tombol (kode KeyboardEvent.code) ditekan / dilepas.
func KeyMsg(code string, down bool) []byte {
	d := 0
	if down {
		d = 1
	}
	b, _ := json.Marshal([]any{"k", code, d})
	return b
}
