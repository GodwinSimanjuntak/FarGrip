package input

// Gerak mouse lewat kanal data sendiri yang tidak berurutan dan tidak mengirim ulang paket hilang, supaya satu paket hilang tidak
// menahan semua gerakan sesudahnya. Klik, roda, tombol, dan yang lain tetap di kanal "input" yang andal dan berurutan. Karena kedua
// kanal bisa saling mendahului, tiap gerakan membawa dua angka dari pengontrol (sendMove di web/app.js):
//
//	["m", x, y, seq, acts]   posisi 0..1 di gambar
//	["R", X, Y, seq, acts]   gerak relatif (mode game): jumlah sejak sesi mulai, jadi gerakan yang hilang ikut terbawa berikutnya
//
// seq naik di tiap gerakan: yang lebih lama dari yang sudah dijalankan dibuang. acts = banyaknya pesan selain posisi yang sudah dikirim
// lewat "input" sebelum gerakan itu: kliknya sendiri didahului posisinya di kanal yang sama, gerakan dari sebelum klik dibuang sesudah
// kliknya jalan, dan gerakan dari sesudah klik menunggu kliknya sampai. Pengontrol juga mengulang gerakan terakhirnya di kanal "input"
// (tanpa acts) begitu mouse berhenti. Pengontrol versi lama tidak mengirim kedua angka itu; pesannya dijalankan apa adanya.
//
// Dua macam pesan tidak dihitung di acts, di kedua sisi: ulangan tombol yang ditahan, ["k", kode, 1, 1], dan isi clipboard, ["c", teks].
// Urutannya terhadap gerakan tidak penting, sedangkan menunggunya membuat mouse tersendat selama sebuah tombol ditahan.
//
// Di kanal "input" satu paket yang hilang menahan semua klik dan ketikan sesudahnya sampai kiriman ulangnya datang: 0,2 sampai 1 detik.
// Karena itu pesan yang dihitung disalin lewat kanal gerak mouse, empat kali dalam 100 ms (copyIn di web/app.js):
//
//	["x", n, c, pesan, ...]   n = nomor pesan pertama yang dihitung di antaranya; c = banyaknya isi clipboard yang sudah dikirim sebelumnya
//
// Yang datang lebih dulu yang dijalankan, tepat sekali dan tetap berurutan: salinan hanya bila semua sebelumnya sudah jalan, juga isi
// clipboard-nya (Ctrl+V tidak boleh mendahuluinya), dan di posisi mouse yang ikut disalin. Ulangan tombol yang ditahan hanya lewat situ
// ke PC yang mengenalnya ("early" di caps): yang terlambat tidak berguna. PC versi lama membuang salinannya.

import (
	"bytes"
	"encoding/json"
	"math"
	"sync"

	"github.com/pion/webrtc/v4"
)

const MoveLabel = "move" // nama kanalnya

// MoveInit = kanal tidak berurutan dan tanpa kirim ulang.
func MoveInit() *webrtc.DataChannelInit {
	ordered, resend := false, uint16(0)
	return &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &resend}
}

// MoveOrder menyatukan kedua kanal satu sesi menjadi satu urutan pesan input biasa. Kedua kanal dibaca goroutine yang berbeda, jadi mu
// dipegang sampai pesannya selesai disuntikkan: gerakan tidak bisa menyela di antara posisi klik dan kliknya.
type MoveOrder struct {
	mu     sync.Mutex
	seq    float64 // gerakan terbaru yang sudah dijalankan
	acts   float64 // pesan yang dihitung dan sudah dijalankan ...
	came   float64 // ... dan yang sudah sampai lewat "input"
	clips  float64 // isi clipboard yang sudah dipasang
	dx, dy float64 // gerak relatif yang sudah dijalankan
	held   *heldMove
}

// heldMove = gerakan terbaru yang menunggu pesan kanal "input" yang dikirim sebelum gerakan itu.
type heldMove struct {
	m    inputMsg
	data []byte
}

// Input menjalankan satu pesan kanal "input".
func (o *MoveOrder) Input(data []byte, handle func([]byte)) {
	m, ok := ParseInputMsg(data)
	if ok && m.Op == "c" { // tanpa mu: menulis clipboard bisa lama
		handle(data)
		o.mu.Lock()
		defer o.mu.Unlock()
		o.clips++
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case ok && (m.Op == "R" || m.Op == "m" && m.N[2] > 0):
		o.run(m, data, handle)
		return
	case ok && m.Op == "m":
		handle(data)
		return
	case ok && isRepeat(m):
		if o.came == o.acts { // selain itu pelepasan tombolnya sudah mendahuluinya, dan ia akan tertekan selamanya
			handle(data)
		}
		return
	}
	if o.came++; o.came > o.acts { // selain itu salinannya sudah jalan
		o.act(data, handle)
	}
}

// isRepeat: ulangan tombol yang ditahan.
func isRepeat(m inputMsg) bool { return m.Op == "k" && m.N[2] == 1 }

// act menjalankan satu pesan yang dihitung, lalu gerakan yang menunggunya. mu dipegang.
func (o *MoveOrder) act(data []byte, handle func([]byte)) {
	o.acts++
	handle(data)
	if h := o.held; h != nil && h.m.N[3] <= o.acts {
		o.held = nil
		o.run(h.m, h.data, handle)
	}
}

// Move menjalankan, menahan, atau membuang satu pesan kanal gerak mouse.
func (o *MoveOrder) Move(data []byte, handle func([]byte)) {
	if bytes.HasPrefix(data, []byte(`["x",`)) {
		o.copies(data, handle)
		return
	}
	m, ok := ParseInputMsg(data)
	if !ok || m.Op != "m" && m.Op != "R" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	switch acts := m.N[3]; {
	case acts == o.acts:
		o.run(m, data, handle)
	case acts > o.acts && (o.held == nil || m.N[2] > o.held.m.N[2]):
		o.held = &heldMove{m, bytes.Clone(data)}
	}
}

// copies menjalankan salinan klik dan tombol yang belum sampai lewat "input".
func (o *MoveOrder) copies(data []byte, handle func([]byte)) {
	var a []json.RawMessage
	var n, clips float64
	if json.Unmarshal(data, &a) != nil || len(a) < 4 || len(a) > 64 || json.Unmarshal(a[1], &n) != nil || json.Unmarshal(a[2], &clips) != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if clips != o.clips {
		return
	}
	for _, data := range a[3:] {
		m, ok := ParseInputMsg(data)
		next := n == o.acts+1 // semua yang sebelumnya sudah jalan, dan ia sendiri belum
		switch {
		case !ok || m.Op == "c":
			return
		case m.Op == "m" || m.Op == "R":
			if next && m.N[2] > 0 {
				o.run(m, data, handle)
			}
		case isRepeat(m):
			if next {
				handle(data)
			}
		default:
			if n++; next {
				o.act(data, handle)
			}
		}
	}
}

// run menjalankan satu gerakan, kecuali yang lebih baru sudah jalan. mu dipegang.
func (o *MoveOrder) run(m inputMsg, data []byte, handle func([]byte)) {
	if m.N[2] <= o.seq {
		return
	}
	o.seq = m.N[2]
	if m.Op == "m" {
		handle(data)
		return
	}
	// hanya piksel utuh; pecahannya ikut jumlah berikutnya. Paling banyak 10 pesan, juga untuk angka yang tidak masuk akal.
	dx, dy := math.Trunc(m.N[0]-o.dx), math.Trunc(m.N[1]-o.dy)
	o.dx, o.dy = o.dx+dx, o.dy+dy
	for i := 0; i < 10 && (dx != 0 || dy != 0); i++ {
		x, y := clampF(dx, -inputMoveMax, inputMoveMax), clampF(dy, -inputMoveMax, inputMoveMax)
		handle(relMsg(x, y))
		dx, dy = dx-x, dy-y
	}
}
