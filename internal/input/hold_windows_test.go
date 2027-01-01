package input

import (
	"runtime"
	"testing"
	"time"

	"fargrip/internal/winapi"
)

// BlockInput menjawab apakah keadaannya berganti, dan input dari thread yang menahannya tetap sampai: dua hal yang dipakai Holder.
func TestBlockPhysical(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !BlockPhysical(true) {
		t.Skip("BlockInput ditolak: tes ini tidak jalan sebagai Administrator, atau tanpa desktop interaktif")
	}
	defer BlockPhysical(false)
	if BlockPhysical(true) {
		t.Error("yang masih ditahan dijawab seperti baru dilepas")
	}
	const f15 = 0x7E
	down := func(want bool) bool {
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if r, _, _ := winapi.ProcGetAsyncKeyState.Call(f15); r&0x8000 != 0 == want {
				return true
			}
		}
		return false
	}
	SendKey(f15, 0, 0)
	if !down(true) {
		t.Error("input dari jauh tertahan juga")
	}
	(&Input{Keys: map[string]bool{}}).FreePhysical() // tombol yang tertinggal tertekan dilepas
	if !down(false) {
		t.Error("tombol yang ditahan orang di PC ini tidak dilepas")
		SendKey(f15, 0, KUp)
	}
	if !BlockPhysical(false) || BlockPhysical(false) {
		t.Error("melepasnya tidak dijawab dengan benar")
	}
}
