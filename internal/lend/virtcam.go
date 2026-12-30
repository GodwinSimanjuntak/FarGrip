package lend

// Kamera virtual di PC yang diremote (rencana/desain/mic-kamera.md): gambar dari kamera pengontrol diberikan ke "OBS Virtual Camera"
// yang sudah dipasang pengguna, tanpa OBS berjalan. Kameranya membaca memori bersama bernama CamMapName yang diisi satu penulis.
// Di sini isi memorinya, pengubah gambar, dan pengatur iramanya, tanpa Win32 supaya bisa dites di Linux; virtcam_windows.go
// membuka memorinya.
//
// Susunan memori (dari sumber OBS Studio dan pyvirtualcam; angka little-endian, sama untuk program 32-bit dan 64-bit):
//
//	 0 nomor tulis   4 nomor baca   8 keadaan (1 mulai, 2 siap, 3 berhenti)   12 letak ketiga gambar (3 x uint32)   24 jenis (0 = video)
//	28 lebar        32 tinggi      40 jarak antargambar (100 ns, uint64)      48 cadangan sampai 80
//	tiap letak: cap waktu (ns, uint64), lalu 32 byte sesudah letaknya gambar NV12 (lebar x tinggi x 3/2)
//
// Pembacanya mengambil gambar bernomor baca menurut jamnya sendiri, mengubah ukurannya bila perlu, dan melepas memorinya bila
// keadaannya berubah menjadi "berhenti" atau nomor yang sama terbaca 10 kali. Karena itu penulis terus mengulang gambar terakhir.
// Sesudah melepas, ia membuka memori itu lagi pada gambar berikutnya. Kalau namanya saat itu masih ada karena program lain memegangnya,
// ia memegangnya terus: keadaannya tidak berubah lagi. Karena itu tidak ada yang boleh memegang memori lama itu selagi menunggu.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const (
	CamMapName = "OBSVirtualCamVideo"

	CamW, CamH = 1280, 720
	CamEvery   = time.Second / 30
	camRepeat  = CamEvery * 3 / 2 // tanpa gambar baru selama ini gambar terakhir diulang; lebih longgar dari CamEvery karena kiriman tidak datang rata
	camStale   = 3 * time.Second  // tanpa gambar baru selama ini, wajah yang membeku diganti gambar netral

	camStarting = 1
	camReady    = 2
	camStopping = 3

	camHeadSize = 96 // kepala memori dibulatkan ke 32
	camPicHead  = 32
)

var (
	errCamMissing = errors.New("kamera virtual OBS tidak terpasang di PC ini")
	errCamBusy    = errors.New("kamera virtual sedang diisi program lain")
)

func Nv12Size(w, h int) int { return w * h * 3 / 2 }

func camSlot(w, h int) int { return (Nv12Size(w, h) + camPicHead + 31) &^ 31 }

// CamMemSize = ukuran memori bersama untuk gambar w x h (keduanya genap).
func CamMemSize(w, h int) int { return camHeadSize + 3*camSlot(w, h) }

// CamRing menulis ke memori kamera.
type CamRing struct {
	mem  []byte
	w, h int
}

func CamWord(mem []byte, off int) *uint32 { return (*uint32)(unsafe.Pointer(&mem[off])) }

func NewCamRing(mem []byte, w, h int, every time.Duration) *CamRing {
	r := &CamRing{mem: mem, w: w, h: h}
	clear(mem[:camHeadSize])
	le := binary.LittleEndian
	for i := range 3 {
		le.PutUint32(mem[12+4*i:], uint32(camHeadSize+i*camSlot(w, h)))
	}
	le.PutUint32(mem[28:], uint32(w))
	le.PutUint32(mem[32:], uint32(h))
	le.PutUint64(mem[40:], uint64(every/100))
	atomic.StoreUint32(CamWord(mem, 8), camStarting)
	return r
}

// takeCamRing meneruskan memori yang ditinggal penulisnya selagi pembacanya masih memegangnya; nil = susunannya bukan w x h. Nomornya
// diteruskan, jadi pembacanya melihat gambar baru.
func takeCamRing(mem []byte, w, h int, every time.Duration) *CamRing {
	if len(mem) < CamMemSize(w, h) {
		return nil
	}
	le := binary.LittleEndian
	ok := le.Uint32(mem[24:]) == 0 && le.Uint32(mem[28:]) == uint32(w) && le.Uint32(mem[32:]) == uint32(h)
	for i := range 3 {
		ok = ok && le.Uint32(mem[12+4*i:]) == uint32(camHeadSize+i*camSlot(w, h))
	}
	if !ok {
		return nil
	}
	le.PutUint64(mem[40:], uint64(every/100))
	atomic.StoreUint32(CamWord(mem, 0), atomic.LoadUint32(CamWord(mem, 4)))
	return &CamRing{mem: mem, w: w, h: h}
}

// Write menaruh satu gambar NV12 di tempat yang paling lama tidak dibaca, baru sesudah itu mengumumkan nomornya.
func (r *CamRing) Write(pic []byte, at time.Duration) {
	n := atomic.AddUint32(CamWord(r.mem, 0), 1)
	off := camHeadSize + int(n%3)*camSlot(r.w, r.h)
	binary.LittleEndian.PutUint64(r.mem[off:], uint64(at))
	copy(r.mem[off+camPicHead:off+camPicHead+Nv12Size(r.w, r.h)], pic)
	atomic.StoreUint32(CamWord(r.mem, 4), n)
	atomic.StoreUint32(CamWord(r.mem, 8), camReady)
}

// Stop menyuruh pembacanya melepas memori ini dan menampilkan gambar kosongnya sendiri.
func (r *CamRing) Stop() { atomic.StoreUint32(CamWord(r.mem, 8), camStopping) }

// camNeutral = gambar yang tampil sebelum ada kiriman dan sesudah kirimannya lama berhenti: abu-abu gelap.
func camNeutral(w, h int) []byte {
	p := make([]byte, Nv12Size(w, h))
	for i := range p {
		p[i] = 128
	}
	for i := range w * h {
		p[i] = 40
	}
	return p
}

// CamSink = kamera virtual yang sedang diisi.
type CamSink interface {
	Put(p CamPic) // dari satu goroutine
	Neutral()     // gambar netral sampai put berikutnya: kameranya dimatikan, tapi programnya tetap memegangnya
	Close()
}

// CamFeeder memberikan gambar ke kamera pada irama tetap: yang baru langsung, dan tanpa yang baru gambar terakhir diulang.
type CamFeeder struct {
	write func(nv12 []byte)
	mu    sync.Mutex
	next  []byte // gambar terakhir dari put
	fresh bool   // next belum diambil run
	blank bool   // neutral dipanggil sesudah put terakhir
	back  []byte // tempat put berikutnya
	fit   camFit
	kick  chan struct{}
	quit  chan struct{}
	done  chan struct{}
	once  sync.Once
}

func NewCamFeeder(write func(nv12 []byte)) *CamFeeder {
	f := &CamFeeder{write: write, next: make([]byte, Nv12Size(CamW, CamH)), back: make([]byte, Nv12Size(CamW, CamH)),
		kick: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	write(camNeutral(CamW, CamH)) // pembaca yang sudah menunggu langsung mendapat gambar
	go f.run()
	return f
}

// Put menerima satu gambar, dari satu goroutine; yang belum sempat ditulis diganti olehnya. Yang tidak utuh dilewati.
func (f *CamFeeder) Put(p CamPic) {
	if !p.whole() {
		return
	}
	f.fit.draw(f.back, CamW, CamH, p)
	f.mu.Lock()
	f.next, f.back, f.fresh, f.blank = f.back, f.next, true, false
	f.mu.Unlock()
	f.wake()
}

func (f *CamFeeder) Neutral() {
	f.mu.Lock()
	f.fresh, f.blank = false, true
	f.mu.Unlock()
	f.wake()
}

func (f *CamFeeder) wake() {
	select {
	case f.kick <- struct{}{}:
	default:
	}
}

func (f *CamFeeder) run() {
	defer close(f.done)
	cur, neutral := camNeutral(CamW, CamH), true
	wrote := time.Now()
	got := wrote
	t := time.NewTimer(camRepeat)
	defer t.Stop()
	for {
		select {
		case <-f.quit:
			return
		case <-f.kick:
			// kiriman yang datang bergerombol tidak menimpa gambar yang sedang dibaca: kameranya hanya punya tiga tempat
			if wait := CamEvery/2 - time.Since(wrote); wait > 0 {
				t.Reset(wait)
				continue
			}
		case <-t.C:
		}
		f.mu.Lock()
		if f.fresh {
			f.fresh, neutral, got = false, false, time.Now()
			copy(cur, f.next)
		}
		blank := f.blank
		f.mu.Unlock()
		if !neutral && (blank || time.Since(got) >= camStale) {
			cur, neutral = camNeutral(CamW, CamH), true
		}
		f.write(cur)
		wrote = time.Now()
		t.Reset(camRepeat)
	}
}

// Stop berhenti menulis; sesudah kembali, write tidak dipanggil lagi.
func (f *CamFeeder) Stop() {
	f.once.Do(func() { close(f.quit) })
	<-f.done
}

// Susunan gambar yang diterima put.
const (
	picI420 = 0
	PicNV12 = 1
)

// CamPic = satu gambar dari kamera pengontrol, tanpa celah di antara barisnya. Turn = berapa kali 90 derajat searah jarum jam gambar itu harus
// diputar supaya tegak (HP mengirim gambarnya apa adanya beserta angka ini).
// Full = kecerahannya memakai 0..255 penuh; kamera biasa, juga yang diharapkan program pembacanya, 16..235.
type CamPic struct {
	Kind, Turn, W, H int
	Full             bool
	Data             []byte
}

func (p CamPic) whole() bool {
	return p.W >= 2 && p.H >= 2 && len(p.Data) == p.W*p.H+(p.W+1)/2*((p.H+1)/2)*2
}

// camFit mengubah gambar apa pun menjadi NV12 seukuran kamera: diputar tegak, diperkecil atau diperbesar tanpa mengubah
// perbandingannya, dan sisanya hitam. Hitungan letaknya disimpan selama ukurannya sama.
type camFit struct {
	kind, turn, sw, sh, dw, dh int
	x0, y0, x1, y1             int   // bagian yang terisi (genap)
	stepX, stepY               []int // per kolom / baris tujuan: tambahan letak piksel di gambar asal
	cX, cY                     []int // sama untuk warna
}

func (f *camFit) plan(dw, dh int, p CamPic) {
	if f.kind == p.Kind && f.turn == p.Turn && f.sw == p.W && f.sh == p.H && f.dw == dw && f.dh == dh && f.stepX != nil {
		return
	}
	*f = camFit{kind: p.Kind, turn: p.Turn, sw: p.W, sh: p.H, dw: dw, dh: dh}
	uw, uh := p.W, p.H // ukuran sesudah tegak
	if p.Turn%2 == 1 {
		uw, uh = uh, uw
	}
	w, h := dw, dh
	if uw*dh > uh*dw {
		h = max(2, uh*dw/uw) &^ 1
	} else {
		w = max(2, uw*dh/uh) &^ 1
	}
	f.x0, f.y0 = (dw-w)/2&^1, (dh-h)/2&^1
	f.x1, f.y1 = f.x0+w, f.y0+h
	// letak(x, y) = stepX[x] + stepY[y]: piksel terdekat dari titik tengahnya
	steps := func(w, h, sw, sh, row int) (xs, ys []int) {
		tw, th := sw, sh
		if p.Turn%2 == 1 {
			tw, th = sh, sw
		}
		xs, ys = make([]int, w), make([]int, h)
		for i := range xs {
			u := (2*i + 1) * tw / (2 * w)
			switch p.Turn {
			case 0:
				xs[i] = u
			case 1:
				xs[i] = (sh - 1 - u) * row
			case 2:
				xs[i] = sw - 1 - u
			case 3:
				xs[i] = u * row
			}
		}
		for i := range ys {
			v := (2*i + 1) * th / (2 * h)
			switch p.Turn {
			case 0:
				ys[i] = v * row
			case 1:
				ys[i] = v
			case 2:
				ys[i] = (sh - 1 - v) * row
			case 3:
				ys[i] = sw - 1 - v
			}
		}
		return xs, ys
	}
	f.stepX, f.stepY = steps(w, h, p.W, p.H, p.W)
	f.cX, f.cY = steps(w/2, h/2, (p.W+1)/2, (p.H+1)/2, (p.W+1)/2)
}

// draw menggambar p ke dst (NV12 dw x dh).
func (f *camFit) draw(dst []byte, dw, dh int, p CamPic) {
	f.plan(dw, dh, p)
	luma, chroma := dst[:dw*dh], dst[dw*dh:Nv12Size(dw, dh)]
	if f.x1-f.x0 < dw || f.y1-f.y0 < dh {
		for i := range luma {
			luma[i] = 16
		}
		for i := range chroma {
			chroma[i] = 128
		}
	}
	same := p.Turn == 0 && p.W == dw && p.H == dh // paling sering: tanpa mengubah ukuran
	if same && p.Kind == PicNV12 {
		copy(dst, p.Data)
		f.limit(luma, chroma, p.Full)
		return
	}
	size, cw := p.W*p.H, (p.W+1)/2
	if same {
		copy(luma, p.Data[:size])
	} else {
		for j, sy := range f.stepY {
			row := luma[(f.y0+j)*dw+f.x0:][:len(f.stepX)]
			for i, sx := range f.stepX {
				row[i] = p.Data[sy+sx]
			}
		}
	}
	u, v, gap := p.Data[size:], p.Data[size:], 1
	if p.Kind == PicNV12 {
		v, gap = v[1:], 2
	} else {
		v = v[cw*((p.H+1)/2):]
	}
	for j, sy := range f.cY {
		row := chroma[(f.y0/2+j)*dw+f.x0:][:2*len(f.cX)]
		for i, sx := range f.cX {
			at := (sy + sx) * gap
			row[2*i], row[2*i+1] = u[at], v[at]
		}
	}
	f.limit(luma, chroma, p.Full)
}

// limitY, limitC mengubah rentang penuh menjadi 16..235 (warna 16..240).
var limitY, limitC = func() (y, c [256]byte) {
	for i := range 256 {
		y[i] = byte(16 + (i*219+127)/255)
		c[i] = byte(128 + (i-128)*224/255)
	}
	return y, c
}()

func (f *camFit) limit(luma, chroma []byte, full bool) {
	if !full {
		return
	}
	for y := f.y0; y < f.y1; y++ {
		row := luma[y*f.dw+f.x0:][:f.x1-f.x0]
		for i, v := range row {
			row[i] = limitY[v]
		}
	}
	for y := f.y0 / 2; y < f.y1/2; y++ {
		row := chroma[y*f.dw+f.x0:][:f.x1-f.x0]
		for i, v := range row {
			row[i] = limitC[v]
		}
	}
}

// camHint menulis format gambar kita untuk pembaca kamera, di dir (%APPDATA%). Sejak OBS 29.1 pembacanya tidak punya format bawaan:
// tanpa penulis yang sedang berjalan ia membaca berkas ini, dan tanpa berkas ini program yang membuka kameranya lebih dulu tidak
// mendapat format apa pun. OBS menulisnya sendiri tiap kali kameranya dinyalakan di sana. Yang sudah ada tidak pernah diubah.
func camHint(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, camHintFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%dx%dx%d", CamW, CamH, CamEvery/100)
	return errors.Join(err, f.Close())
}

const camHintFile = "obs-virtualcam.txt" // satu baris ASCII tanpa akhiran: lebar x tinggi x jarak antargambar (100 ns)
