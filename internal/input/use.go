package input

import (
	"bytes"
)

// InputUse memilah pesan kanal input satu sesi: mana yang berarti orang sedang memakainya.
type InputUse struct {
	x, y  float64
	known bool
	held  []byte // pesan posisi yang belum disuntikkan, karena belum dihitung sebagai pemakaian
}

// Take memilah pesan data (terurai: m): apakah berarti pemakaian, dan pesan mana yang disuntikkan sekarang. Posisi yang
// bukan pemakaian ditahan, karena Windows mencatat setiap suntikan sebagai input di PC itu (local). Posisinya menyusul
// tepat sebelum klik, roda, atau tombol berikutnya, jadi klik tetap jatuh di titik yang benar.
func (u *InputUse) Take(m inputMsg, data []byte) (now [][]byte, used bool) {
	used = u.Used(m)
	if m.Op == "m" && !used {
		u.held = bytes.Clone(data)
		return nil, false
	}
	if used {
		if m.Op != "m" && u.held != nil {
			now = append(now, u.held)
		}
		u.held = nil
	}
	return append(now, data), used
}

// Used: gerakan ke titik yang sama bukan gerakan, dan isi clipboard ("c") bukan mouse atau keyboard. Posisi pertama baru
// patokan: setelah sambung ulang otomatis belum diketahui apakah kursornya bergerak atau posisinya hanya diulang.
func (u *InputUse) Used(m inputMsg) bool {
	switch m.Op {
	case "m":
		moved := u.known && (u.x != m.N[0] || u.y != m.N[1])
		u.x, u.y, u.known = m.N[0], m.N[1], true
		return moved
	case "r", "b", "w", "k", "t":
		return true
	}
	return false
}
