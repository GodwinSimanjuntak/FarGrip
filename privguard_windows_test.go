package main

import (
	"testing"
	"time"
)

// Hook sungguhan: input yang disuntikkan (seperti dari pengontrol) sampai ke Windows, dan hook-nya lepas setiap kali
// dihentikan. Input fisik tidak bisa dibuat dari tes; keputusannya diuji di privguard_test.go.
func TestPrivacyInputGuard(t *testing.T) {
	inject := func() bool { // tekan-lepas F15 (tidak dipakai program apa pun) lewat SendInput
		const f15 = 0x7E
		down := func() bool { r, _, _ := procGetAsyncKeyState.Call(f15); return r&0x8000 != 0 }
		sendKey(f15, 0, 0)
		defer sendKey(f15, 0, 0x0002) // KEYEVENTF_KEYUP
		for end := time.Now().Add(2 * time.Second); !down(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				return false
			}
		}
		return true
	}
	works := inject()
	if !works {
		t.Log("input suntikan tidak diperiksa: SendInput tidak berlaku di mesin ini (tanpa desktop interaktif)")
	}
	if works { // tombol yang sudah ditahan saat penjaga dipasang dicatat, supaya pelepasannya nanti diteruskan
		const f15 = 0x7E
		sendKey(f15, 0, 0)
		defer sendKey(f15, 0, 0x0002)
		waitUntil("F15 tertekan", t, func() bool { r, _, _ := procGetAsyncKeyState.Call(f15); return r&0x8000 != 0 })
		g, err := startInputGuard(false, func() {})
		if err != nil {
			t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
		}
		g.stop()
		sendKey(f15, 0, 0x0002)
		if !g.st.held[f15] {
			t.Error("tombol yang sudah ditahan sebelum mode privasi tidak dicatat")
		}
	}
	killed := make(chan struct{}, 8)
	for i := range 10 {
		g, err := startInputGuard(false, func() { killed <- struct{}{} })
		if err != nil {
			t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
		}
		if i == 0 && works && !inject() {
			t.Error("input suntikan ditelan selama mode privasi")
		}
		if _, err := startInputGuard(false, func() {}); err == nil {
			t.Fatal("dua penjaga input terpasang sekaligus")
		}
		start := time.Now()
		g.stop()
		if d := time.Since(start); d > time.Second || pgCur.Load() != nil {
			t.Fatalf("putaran %d: hook tidak lepas (%v)", i, d)
		}
	}
	if len(killed) != 0 {
		t.Error("pintasan darurat terpicu tanpa ditekan")
	}
}
