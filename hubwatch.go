package main

// PC ini tetap bisa disambung lewat hub walau jaringannya berganti. VPN yang dinyalakan, dimatikan, atau pindah lokasi mematikan koneksi ke
// hub tanpa kabar: kedua ujungnya baru tahu sesudah 75 detik (newWS), dan selama itu hub meneruskan permintaan sambung ke koneksi yang sudah
// mati. Di sini koneksinya ditanya (ping) begitu jalannya ke hub berganti, atau jalur sebuah sesi terputus, dan selain itu tiap hubAsk.
// Yang tidak dijawab ditutup, dan PC ini langsung mendaftar lagi.

import (
	"net"
	"time"

	"github.com/gorilla/websocket"
)

// Variabel hanya untuk tes.
var (
	hubLook  = 500 * time.Millisecond // seberapa sering jalannya dilihat
	hubReply = 2 * time.Second        // hub yang hidup menjawab ping dalam waktu ini ...
	hubSlow  = 10 * time.Second       // ... tetapi yang ditanya tanpa alasan khusus boleh lambat: koneksinya bisa sedang penuh oleh gambar
	hubAsk   = 20 * time.Second       // VPN bisa pindah lokasi tanpa mengganti alamat PC ini, jadi jalannya tampak sama
)

// anywhere = alamat contoh (RFC 5737) untuk menanyakan jalan ke internet.
const anywhere = "192.0.2.1:9"

// routeTo = alamat PC ini yang sekarang dipakai untuk menuju addr; "" = tidak ada jalan ke sana. Tidak ada yang dikirim.
func routeTo(addr string) string {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return ""
	}
	defer c.Close()
	host, _, _ := net.SplitHostPort(c.LocalAddr().String())
	return host
}

// answers: hub menjawab ping dalam d. Yang ditutup di sini tidak dihitung mati.
func (w *wsConn) answers(d time.Duration) bool {
	n, end := w.pongs.Load(), time.Now().Add(d)
	w.mu.Lock()
	err := w.c.WriteControl(websocket.PingMessage, nil, end)
	w.mu.Unlock()
	for err == nil && time.Now().Before(end) {
		if w.pongs.Load() != n || w.gone.Load() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return w.gone.Load()
}

// watch menjaga koneksi w sampai ditutup. route = jalannya sekarang; doubt = ada alasan lain untuk ragu; dead dipanggil sekali bila
// koneksinya ternyata mati.
func (w *wsConn) watch(route func() string, doubt <-chan struct{}, dead func()) {
	defer guard("koneksi hub")
	t := time.NewTicker(hubLook)
	defer t.Stop()
	way, asked := route(), time.Now()
	for !w.gone.Load() {
		wait := hubReply
		select {
		case <-doubt:
		case <-t.C:
			if now := route(); now != way {
				way = now
			} else if wait = hubSlow; time.Since(asked) < hubAsk {
				continue
			}
		}
		if asked = time.Now(); !w.answers(wait) {
			dead()
			return
		}
	}
}
