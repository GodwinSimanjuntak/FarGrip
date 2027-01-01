package input

import (
	"fargrip/internal/winapi"
)

var (
	procBlockInput = winapi.User32.NewProc("BlockInput")
	procMapVK      = winapi.User32.NewProc("MapVirtualKeyW")
)

// BlockPhysical = Holder.Block. Butuh hak Administrator; input dari jauh sesudahnya hanya jalan dari thread ini.
func BlockPhysical(on bool) bool {
	v := uintptr(0)
	if on {
		v = 1
	}
	r, _, _ := procBlockInput.Call(v)
	return r != 0
}

// FreePhysical (Holder.Free) melepas tombol dan klik yang menurut Windows sedang tertekan, kecuali yang ditahan pengontrol lewat in.
func (in *Input) FreePhysical() {
	in.Mu.Lock()
	defer in.Mu.Unlock()
	far := map[uint16]bool{}
	for code := range in.Keys {
		far[keyCodes[code]&0xff] = true
	}
	down := func(vk int) bool { r, _, _ := winapi.ProcGetAsyncKeyState.Call(uintptr(vk)); return r&0x8000 != 0 }
	for vk := 8; vk < 255; vk++ {
		if vk >= 0x10 && vk <= 0x12 || !down(vk) { // Shift, Ctrl, Alt: yang kiri dan kanan disebut sendiri-sendiri
			continue
		}
		if sc, _, _ := procMapVK.Call(uintptr(vk), 0); far[uint16(sc)&0xff] { // MAPVK_VK_TO_VSC
			continue
		}
		SendKey(uint16(vk), 0, KUp)
	}
	for b, vk := range [5]int{1, 4, 2, 5, 6} { // urutannya seperti button: kiri, tengah, kanan, samping
		if down(vk) && !in.buttons[b] {
			in.button(b, false)
		}
	}
}
