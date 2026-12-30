package main

import (
	"sync"
)

// Tolak kendali balik: selama PC ini mengendalikan PC lain (jendela sesi layar atau terminal yang tersambung), PC
// itu tidak bisa balik mengendalikan PC ini, termasuk perintah daya dan "ambil alih". Pengontrol menyebut ID
// FarGrip-nya sendiri di pesan connect (Msg.Caller), dan host menolak pemanggil yang sedang dikendalikan dari
// sini dengan alasan "reverse" (authGate.passOn). ID itu disebut pemanggil sendiri: ini pengaman dari orang di
// PC yang sedang diremote yang memakai FarGrip biasa, bukan dari aplikasi yang sengaja dimodifikasi.

// normID = ID FarGrip tanpa spasi; "" bila bukan ID (mis. alamat LAN / IP, atau isian asal).
func normID(s string) string {
	b := make([]byte, 0, 16)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			b = append(b, c)
		case c == ' ' || c == '-':
		default:
			return ""
		}
		if len(b) > 16 {
			return ""
		}
	}
	if len(b) < 6 {
		return ""
	}
	return string(b)
}

// peerSet = PC yang sedang dikendalikan dari PC ini, per jendela sesi (kunci = jendelanya).
type peerSet struct {
	mu sync.Mutex
	m  map[any]string
}

// set mencatat PC yang dikendalikan lewat jendela key; id "" (atau bukan ID) = jendela itu tidak lagi mengendalikan.
func (p *peerSet) set(key any, id string) {
	id = normID(id)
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
	id = normID(id)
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

// outgoing = sesi keluar aplikasi ini (diisi jendela sesi lewat pesan "peer", app_windows.go).
var outgoing peerSet
