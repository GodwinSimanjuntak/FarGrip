package access

import (
	"sync"

	"fargrip/internal/common"
)

// Tolak kendali balik: selama PC ini mengendalikan PC lain (jendela sesi layar atau terminal yang tersambung), PC
// itu tidak bisa balik mengendalikan PC ini, termasuk perintah daya dan "ambil alih". Pengontrol menyebut ID
// FarGrip-nya sendiri di pesan connect (Msg.Caller), dan host menolak pemanggil yang sedang dikendalikan dari
// sini dengan alasan "reverse" (AuthGate.passOn). ID itu disebut pemanggil sendiri: ini pengaman dari orang di
// PC yang sedang diremote yang memakai FarGrip biasa, bukan dari aplikasi yang sengaja dimodifikasi.

// peerSet = PC yang sedang dikendalikan dari PC ini, per jendela sesi (kunci = jendelanya).
type peerSet struct {
	mu sync.Mutex
	m  map[any]string
}

// Set mencatat PC yang dikendalikan lewat jendela key; id "" (atau bukan ID) = jendela itu tidak lagi mengendalikan.
func (p *peerSet) Set(key any, id string) {
	id = common.NormID(id)
	p.mu.Lock()
	defer p.mu.Unlock()
	if id == "" {
		delete(p.m, key)
		return
	}
	if p.m == nil {
		p.m = map[any]string{}
	}
	p.m[key] = id
}

// has: PC dengan ID ini sedang dikendalikan dari PC ini lewat salah satu jendela sesi.
func (p *peerSet) has(id string) bool {
	id = common.NormID(id)
	if id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, v := range p.m {
		if v == id {
			return true
		}
	}
	return false
}

// Outgoing = sesi keluar aplikasi ini (diisi jendela sesi lewat pesan "peer", app_windows.go).
var Outgoing peerSet
