package input

import (
	"testing"
)

// Koordinat absolut layar virtual untuk input yang diteruskan ke agen SYSTEM ("M"): harus sama dengan yang dulu
// dihitung moveAbs, termasuk monitor kedua di kanan / di kiri (koordinat negatif) dan nilai di luar 0..1.
func TestAbsVirt(t *testing.T) {
	for name, c := range map[string]struct {
		nx, ny                 float64
		mx, my, mw, mh         int32
		vx, vy, vw, vh, ax, ay int32
		ok                     bool
	}{
		"satu monitor, kiri atas":         {0, 0, 0, 0, 1920, 1080, 0, 0, 1920, 1080, 0, 0, true},
		"satu monitor, kanan bawah":       {1, 1, 0, 0, 1920, 1080, 0, 0, 1920, 1080, 65535, 65535, true},
		"satu monitor, tengah":            {0.5, 0.5, 0, 0, 1920, 1080, 0, 0, 1920, 1080, 32767, 32767, true},
		"monitor kedua di kanan, kiri":    {0, 0, 1920, 0, 1920, 1080, 0, 0, 3840, 1080, 32776, 0, true},
		"monitor kedua di kanan, kanan":   {1, 1, 1920, 0, 1920, 1080, 0, 0, 3840, 1080, 65535, 65535, true},
		"monitor kiri (negatif), kanan":   {1, 0, -1280, 0, 1280, 1024, -1280, 0, 3200, 1080, 26201, 0, true},
		"di luar gambar dijepit ke tepi":  {-0.5, 2, 0, 0, 1920, 1080, 0, 0, 1920, 1080, 0, 65535, true},
		"layar virtual tidak terbaca":     {0.5, 0.5, 0, 0, 1920, 1080, 0, 0, 0, 0, 0, 0, false},
		"monitor tanpa ukuran":            {0.5, 0.5, 0, 0, 0, 0, 0, 0, 1920, 1080, 0, 0, false},
		"NaN dijepit, tidak membuat aneh": {nan(), nan(), 0, 0, 1920, 1080, 0, 0, 1920, 1080, 0, 0, true},
	} {
		ax, ay, ok := absVirt(c.nx, c.ny, c.mx, c.my, c.mw, c.mh, c.vx, c.vy, c.vw, c.vh)
		if ok != c.ok || (ok && (ax != c.ax || ay != c.ay)) {
			t.Errorf("%s: (%d, %d, %v), harusnya (%d, %d, %v)", name, ax, ay, ok, c.ax, c.ay, c.ok)
		}
	}
}

func nan() float64 {
	var z float64
	return z / z
}

// Pesan untuk agen harus terurai lagi oleh ParseInputMsg yang sama (agen memakai Input.Handle yang sama).
func TestAgentInputMessages(t *testing.T) {
	m, ok := ParseInputMsg(moveMsg(32776, 65535))
	if !ok || m.Op != "M" || m.N[0] != 32776 || m.N[1] != 65535 {
		t.Fatalf("moveMsg: %+v %v", m, ok)
	}
	for _, c := range []struct {
		code string
		down bool
		n1   float64
	}{{"ControlLeft", true, 1}, {"Escape", false, 0}, {`Aneh"]`, true, 1}} {
		m, ok := ParseInputMsg(KeyMsg(c.code, c.down))
		if !ok || m.Op != "k" || m.Str != c.code || m.N[1] != c.n1 {
			t.Fatalf("keyMsg(%q, %v): %+v %v", c.code, c.down, m, ok)
		}
	}
	// clipboard tetap di proses host (milik sesi pengguna), "rel" dilepas di masing-masing tempat
	for op, want := range map[string]bool{"m": true, "M": true, "k": true, "b": true, "w": true, "t": true, "r": true, "c": false, "rel": false} {
		if viaAgentOp(op) != want {
			t.Errorf("viaAgentOp(%q) = %v", op, !want)
		}
	}
}
