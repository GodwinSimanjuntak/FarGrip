package agent

import (
	"fargrip/internal/release"
)

type AgentHello struct {
	Role    string               `json:"role"` // "video" | "input" | "sync" | "update" | "version" | "layar" | "gpu" | "hold" | "cover"
	FPS     int                  `json:"fps"`
	Bitrate int                  `json:"bitrate"`
	MaxW    int                  `json:"maxWidth"`
	Monitor int                  `json:"monitor"`
	Enc     string               `json:"enc,omitempty"`     // encoder yang jalan di host (dipakai bila ada di daftar EncoderOrder)
	Cursor  bool                 `json:"cursor,omitempty"`  // gambar kursor ke video (pengaturan "gambar kursor" penonton)
	Smooth  bool                 `json:"smooth,omitempty"`  // encoder host sedang di perlakuan Mulus: bitrate kecil, VBV jangan ikut mengecil
	Head    bool                 `json:"head,omitempty"`    // kirim baris AgentHead sebelum FLV
	Fails   int                  `json:"fails,omitempty"`   // berturut-turut tanpa gambar: tiap cara tangkap ditunggu lebih lama
	Release *release.ReleaseInfo `json:"release,omitempty"` // role "update" (update_windows.go)
	Act     string               `json:"act,omitempty"`     // role "layar" (virtscreen.go): VirtSetup, atau virtOpen dengan ukuran W x H, FPS, dan kartu GPU
	W       int                  `json:"w,omitempty"`
	H       int                  `json:"h,omitempty"`
	GPU     string               `json:"gpu,omitempty"`
	Pid     int                  `json:"pid,omitempty"` // role "gpu": perekam layar yang didahulukan di kartu grafis
	Win     uint64               `json:"win,omitempty"` // role "cover": jendela layar privasinya
}
