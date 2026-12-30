package proto

import (
	"regexp"
)

const (
	WolGuard = "guard" // Msg.Wol: pendaftaran, dan konfirmasi hub, untuk penjaga yang bukan PC
)

// PairCodeRe = bentuk kode sekali pakai (pairCode).
var PairCodeRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

const (
	WakePath   = "/api/bangun" // satu-satunya tempat cookie HP dikirim browser
	WakerAgain = "again"       // password akun berganti: harus dipasangkan ulang
	WakerGuard = "guard"       // penjaga yang bukan PC
)

// RelayName = penjaga yang bukan PC di sebuah jawaban: ia tidak ada di daftar PC, jadi namanya ikut disebut.
type RelayName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
