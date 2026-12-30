package privacy

// Mode privasi di sesi: permintaan pengontrol diteruskan ke PrivOwners (privacy.go), hasilnya dikabarkan balik.

import (
	"time"
)

const VirtBlind = 20 * time.Second // selama ini tanpa satu gambar pun, layar virtualnya dianggap tidak bisa direkam di PC ini
