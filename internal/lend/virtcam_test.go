package lend

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// camReader meniru pembaca memori di kamera virtual OBS langkah demi langkah (video_queue_state, video_queue_read, dan
// VCamFilter::Frame): kapan memorinya dibuka, dilepas, dan ditahan. Itu yang menentukan apakah penulis bisa mulai lagi.
type camReader struct {
	open  func() ([]byte, func()) // membuka memorinya; nil = belum ada
	mem   []byte
	drop  func()
	state uint32 // keadaan terakhir yang dilihat, juga sesudah memorinya dilepas
	last  uint32
	same  int
}

// memReader membaca memori yang selalu bisa dibuka lagi.
func memReader(mem []byte) *camReader {
	return &camReader{open: func() ([]byte, func()) { return mem, func() {} }}
}

func (r *camReader) release() {
	if r.mem != nil {
		r.drop()
	}
	r.mem = nil
}

// read = satu gambar untuk program yang memakai kameranya; false = gambar kosong milik OBS.
func (r *camReader) read() (pic []byte, ok bool) {
	if r.mem == nil {
		if r.mem, r.drop = r.open(); r.mem != nil {
			r.last, r.same = 0, 0
		}
	}
	state := uint32(0)
	if r.mem != nil {
		state = atomic.LoadUint32(CamWord(r.mem, 8))
	}
	if state != r.state {
		if state == 3 {
			r.release()
		}
		r.state = state
	}
	if state != 2 {
		return nil, false
	}
	n := atomic.LoadUint32(CamWord(r.mem, 4))
	if n == r.last {
		if r.same++; r.same == 10 {
			r.release()
			return nil, false
		}
	} else {
		r.last, r.same = n, 0
	}
	le := binary.LittleEndian
	w, h := int(le.Uint32(r.mem[28:])), int(le.Uint32(r.mem[32:]))
	off := int(le.Uint32(r.mem[12+4*(n%3):])) + 32
	return bytes.Clone(r.mem[off : off+w*h*3/2]), true
}

func solid(w, h int, y byte) CamPic {
	d := bytes.Repeat([]byte{128}, Nv12Size(w, h))
	for i := range w * h {
		d[i] = y
	}
	return CamPic{Kind: PicNV12, W: w, H: h, Data: d}
}

// Susunan memorinya sama dengan yang dibaca kamera OBS; angkanya dihitung dari sumbernya (kepala 80 byte dibulatkan ke 32).
func TestCamRingLayout(t *testing.T) {
	const w, h, pic = 4, 2, 12
	if CamMemSize(1280, 720) != 96+3*(1280*720*3/2+32) || CamMemSize(w, h) != 96+3*64 {
		t.Fatalf("ukuran memori: %d, %d", CamMemSize(1280, 720), CamMemSize(w, h))
	}
	mem := make([]byte, CamMemSize(w, h))
	u32 := func(off int) uint32 { return binary.LittleEndian.Uint32(mem[off:]) }
	r := NewCamRing(mem, w, h, time.Second/30)
	if u32(8) != 1 || u32(12) != 96 || u32(16) != 160 || u32(20) != 224 || u32(24) != 0 || u32(28) != w || u32(32) != h ||
		binary.LittleEndian.Uint64(mem[40:]) != 333333 {
		t.Fatalf("kepala memori: % x", mem[:96])
	}
	rd := memReader(mem)
	if _, ok := rd.read(); ok {
		t.Fatal("terbaca sebelum ada gambar")
	}
	for i := byte(1); i <= 5; i++ {
		r.Write(bytes.Repeat([]byte{i}, pic), time.Duration(i))
		got, ok := rd.read()
		if !ok || !bytes.Equal(got, bytes.Repeat([]byte{i}, pic)) || u32(0) != uint32(i) || u32(4) != uint32(i) {
			t.Fatalf("gambar %d: %v %v", i, got, ok)
		}
		if at := binary.LittleEndian.Uint64(mem[96+64*(int(i)%3):]); at != uint64(i) {
			t.Fatalf("cap waktu gambar %d: %d", i, at)
		}
	}
	r.Stop()
	if _, ok := rd.read(); ok || u32(8) != 3 {
		t.Fatal("masih terbaca sesudah penulisnya berhenti")
	}
}

// Memori yang ditinggal penulisnya selagi program menjeda kameranya: pembaca yang melihat "berhenti" tidak melepasnya lagi, dan harus
// mendapat gambar dari penulis berikutnya di memori yang sama.
func TestTakeCamRing(t *testing.T) {
	const w, h, pic = 4, 2, 12
	mem := make([]byte, CamMemSize(w, h))
	old := NewCamRing(mem, w, h, time.Second/60)
	rd := memReader(mem)
	for i := range byte(4) {
		old.Write(bytes.Repeat([]byte{i}, pic), 0)
	}
	rd.read()
	old.Stop()
	rd.read()
	if _, ok := rd.read(); ok || rd.mem == nil {
		t.Fatal("tiruan pembacanya seharusnya memegang memori yang sudah berhenti")
	}
	for name, x := range map[string]struct {
		mem  []byte
		w, h int
	}{"ukuran lain": {mem, 2, 4}, "terlalu kecil": {mem[:100], w, h}, "belum diisi": {make([]byte, len(mem)), w, h}} {
		if takeCamRing(x.mem, x.w, x.h, CamEvery) != nil {
			t.Errorf("%s: diambil alih", name)
		}
	}
	r := takeCamRing(mem, w, h, CamEvery)
	if r == nil {
		t.Fatal("memori dengan susunan yang sama tidak diambil alih")
	}
	r.Write(bytes.Repeat([]byte{77}, pic), 0)
	if got, ok := rd.read(); !ok || got[0] != 77 || rd.last != 5 || binary.LittleEndian.Uint64(mem[40:]) != 333333 {
		t.Fatalf("sesudah diambil alih: %v %v, nomor %d", got, ok, rd.last)
	}
}

// Nomor gambar baru diumumkan sesudah gambarnya utuh: pembaca di program lain tidak pernah mendapat gambar setengah jadi.
func TestCamRingOrder(t *testing.T) {
	mem := make([]byte, CamMemSize(CamW, CamH))
	r := NewCamRing(mem, CamW, CamH, CamEvery)
	const n = 100
	seen := make(chan int, 1) // gambar yang sudah diperiksa
	go func() {
		for i := 1; i <= n; i++ {
			for atomic.LoadUint32(CamWord(mem, 4)) != uint32(i) {
			}
			off := camHeadSize + i%3*camSlot(CamW, CamH) + camPicHead
			bad := 0
			for _, at := range []int{Nv12Size(CamW, CamH) - 1, CamW * CamH, 0} { // yang ditulis terakhir diperiksa lebih dulu
				if mem[off+at] != byte(i) {
					bad++
				}
			}
			seen <- bad
		}
	}()
	pic, torn := make([]byte, Nv12Size(CamW, CamH)), 0
	for i := 1; i <= n; i++ {
		for j := range pic {
			pic[j] = byte(i)
		}
		r.Write(pic, 0)
		if <-seen > 0 {
			torn++
		}
	}
	if torn > 0 {
		t.Errorf("%d dari %d gambar diumumkan sebelum utuh", torn, n)
	}
}

// Format gambar untuk pembaca kamera hanya ditulis bila belum ada.
func TestCamHint(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "obs-virtualcam.txt")
	if err := camHint(dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(file)
	var w, h uint32
	var every uint64
	if n, _ := fmt.Sscanf(string(b), "%dx%dx%d", &w, &h, &every); string(b) != "1280x720x333333" || n != 3 || w != CamW || h != CamH || every != 333333 {
		t.Fatalf("isi: %q", b)
	}
	for _, old := range []string{"1920x1080x166666", ""} { // milik OBS; yang kosong juga bukan urusan kita
		os.WriteFile(file, []byte(old), 0o644)
		if err := camHint(dir); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(file); string(b) != old {
			t.Errorf("%q diganti menjadi %q", old, b)
		}
	}
	if err := camHint(filepath.Join(dir, "tidak ada")); err == nil {
		t.Error("folder yang tidak ada tidak dilaporkan")
	}
}

// Irama: gambar baru langsung ditulis, gambar terakhir diulang supaya pembacanya tidak melepas memorinya, kiriman bergerombol tidak
// menimpa ketiga tempatnya, dan gambar yang membeku berakhir netral.
func TestCamFeeder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem := make([]byte, CamMemSize(CamW, CamH))
		ring := NewCamRing(mem, CamW, CamH, CamEvery)
		var at []time.Duration
		start := time.Now()
		f := NewCamFeeder(func(p []byte) { at = append(at, time.Since(start)); ring.Write(p, 0) })
		rd := memReader(mem)
		see := func(what string, want byte) {
			t.Helper()
			synctest.Wait()
			if p, ok := rd.read(); !ok || p[0] != want || p[CamW*CamH/2] != want {
				t.Fatalf("%s: terbaca %v, luma %v, seharusnya %d", what, ok, p[:min(1, len(p))], want)
			}
		}
		see("sebelum ada kiriman", 40)
		time.Sleep(time.Second)
		broken := solid(CamW, CamH, 200)
		broken.Data = broken.Data[1:]
		f.Put(broken)
		f.Put(CamPic{})
		time.Sleep(CamEvery)
		see("gambar yang tidak utuh dilewati", 40)
		f.Put(solid(CamW, CamH, 100))
		time.Sleep(CamEvery / 2)
		see("gambar pertama", 100)
		for range 60 { // pembaca 30 kali per detik, tanpa kiriman baru
			time.Sleep(CamEvery)
			see("gambar terakhir diulang", 100)
		}
		time.Sleep(camStale)
		see("kiriman berhenti", 40)

		f.Put(solid(CamW, CamH, 99))
		time.Sleep(CamEvery)
		see("menyala lagi", 99)
		f.Neutral()
		time.Sleep(CamEvery)
		see("dimatikan", 40)

		at = at[:0]
		for i := range byte(20) { // 20 gambar datang sekaligus
			f.Put(solid(CamW, CamH, 101+i))
		}
		time.Sleep(CamEvery / 2)
		see("yang terbaru dari kiriman bergerombol", 120)
		for i := range at[1:] {
			if at[i+1]-at[i] < CamEvery/2 {
				t.Errorf("dua gambar berjarak %v", at[i+1]-at[i])
			}
		}
		f.Stop()
		f.Stop()
		n := len(at)
		f.Put(solid(CamW, CamH, 9))
		time.Sleep(time.Second)
		if len(at) != n {
			t.Error("masih menulis sesudah berhenti")
		}
	})
}

// Empat penjuru gambar tetap di tempat yang benar, tegak dan tanpa mengubah perbandingan, dari tiap jenis, ukuran, dan putaran.
func TestCamFit(t *testing.T) {
	cols := [4][3]byte{{230, 30, 30}, {30, 200, 30}, {40, 40, 230}, {220, 220, 220}} // kiri atas, kanan atas, kiri bawah, kanan bawah, tegak
	yuv := func(c [3]byte) [3]byte {
		r, g, b := float64(c[0]), float64(c[1]), float64(c[2])
		return [3]byte{byte(math.Round(16 + .257*r + .504*g + .098*b)), byte(math.Round(128 - .148*r - .291*g + .439*b)), byte(math.Round(128 + .439*r - .368*g - .071*b))}
	}
	near := func(a, b byte) bool { return max(a, b)-min(a, b) <= 2 }
	for _, s := range [][2]int{{1280, 720}, {640, 360}, {640, 480}, {321, 241}, {720, 1280}, {1920, 1080}} { // ukuran tegak
		for turn := range 4 {
			for kind := range 2 {
				uw, uh := s[0], s[1]
				p := CamPic{Kind: kind, Turn: turn, W: uw, H: uh}
				if turn%2 == 1 {
					p.W, p.H = uh, uw
				}
				pick := func(x, y int, w, h int) [3]byte { // piksel gambar asal (belum tegak)
					ux, uy := x, y
					switch turn {
					case 1:
						ux, uy = h-1-y, x
					case 2:
						ux, uy = w-1-x, h-1-y
					case 3:
						ux, uy = y, w-1-x
					}
					if turn%2 == 1 {
						w, h = h, w
					}
					return cols[2*ux/w+2*(2*uy/h)]
				}
				cw, ch := (p.W+1)/2, (p.H+1)/2
				var y, u, v []byte
				for j := range p.H {
					for i := range p.W {
						y = append(y, yuv(pick(i, j, p.W, p.H))[0])
					}
				}
				for j := range ch {
					for i := range cw {
						c := yuv(pick(i, j, cw, ch))
						u, v = append(u, c[1]), append(v, c[2])
					}
				}
				switch kind {
				case picI420:
					p.Data = slices.Concat(y, u, v)
				case PicNV12:
					p.Data = y
					for i := range u {
						p.Data = append(p.Data, u[i], v[i])
					}
				}
				var f camFit
				dst := bytes.Repeat([]byte{77}, Nv12Size(CamW, CamH))
				f.draw(dst, CamW, CamH, p)
				w, h := CamW, CamW*uh/uw // ukuran yang seharusnya terisi
				if h > CamH {
					w, h = CamH*uw/uh, CamH
				}
				at := func(x, y int) [3]byte {
					c := CamW*CamH + y/2*CamW + x/2*2
					return [3]byte{dst[y*CamW+x], dst[c], dst[c+1]}
				}
				for i, c := range cols {
					x, y := CamW/2-w/4+i%2*w/2, CamH/2-h/4+i/2*h/2
					if g, want := at(x, y), yuv(c); !near(g[0], want[0]) || !near(g[1], want[1]) || !near(g[2], want[2]) {
						t.Errorf("%v putar %d jenis %d, penjuru %d: %v, seharusnya %v", s, turn, kind, i, g, want)
					}
				}
				black := [3]byte{16, 128, 128}
				if w < CamW-8 && (at(1, 1) != black || at((CamW-w)/2-4, CamH/2) != black || at((CamW-w)/2+4, CamH/2-8) == black) {
					t.Errorf("%v putar %d jenis %d: tepi kiri %v", s, turn, kind, at((CamW-w)/2-4, CamH/2))
				}
				if slices.Contains(dst[:CamW*CamH], 77) {
					t.Errorf("%v putar %d jenis %d: ada piksel yang tidak terisi", s, turn, kind)
				}
			}
		}
	}
}

// Gambar berentang penuh menjadi 16..235, dan tepi hitamnya tidak ikut diubah.
func TestCamFitRange(t *testing.T) {
	for _, s := range [][2]int{{CamW, CamH}, {640, 480}} {
		p := solid(s[0], s[1], 255)
		p.Full = true
		p.Data[s[0]*s[1]+s[0]/2&^1] = 255 // warna U di tengah baris pertama
		var f camFit
		dst := make([]byte, Nv12Size(CamW, CamH))
		f.draw(dst, CamW, CamH, p)
		if y, u, v := dst[CamW/2], dst[CamW*CamH+CamW/2], dst[CamW*CamH+CamW/2+1]; y != 235 || u != 239 || v != 128 {
			t.Errorf("%v: %d %d %d", s, y, u, v)
		}
		if s[0] == 640 && dst[0] != 16 {
			t.Errorf("tepi hitam: %d", dst[0])
		}
	}
}
