package host

// PC ini tetap bisa disambung lewat hub walau jaringannya berganti. VPN yang dinyalakan, dimatikan, atau pindah lokasi mematikan koneksi ke
// hub tanpa kabar: kedua ujungnya baru tahu sesudah 75 detik (NewWS), dan selama itu hub meneruskan permintaan sambung ke koneksi yang sudah
// mati. Di sini koneksinya ditanya (ping) begitu jalannya ke hub berganti, atau jalur sebuah sesi terputus, dan selain itu tiap HubAsk.
// Yang tidak dijawab ditutup, dan PC ini langsung mendaftar lagi.

import (
	"net"
)

// Variabel hanya untuk tes.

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
