package input

// Antrean input di agen SYSTEM, antara pipanya dan thread yang menyuntikkannya, tanpa Win32, supaya bisa dites di Linux. Thread itu
// bisa tertinggal: PC-nya sangat sibuk, atau program lain memperlambat keyboard dan mouse. Dulu pesan yang tidak muat dibuang begitu
// saja, juga pelepasan tombol, jadi Shift atau tombol mouse bisa tetap tertekan sesudah sesinya berakhir.
//
//   - Gerakan mouse yang masih mengantre digabung dengan gerakan sesudahnya, jadi antrean tidak penuh oleh gerakan, dan klik jatuh di
//     posisi terakhir.
//   - Pesan lain tidak pernah dibuang satu per satu. Kalau antreannya tetap penuh, pipanya diputus: semua tombol dilepas, dan aplikasi
//     menyambung lagi.

import (
	"bufio"
	"log"
	"runtime"
	"strconv"
	"sync"
	"time"

	"fargrip/internal/common"
)

const (
	inputQueueMax = 256   // pesan yang menunggu
	inputMoveMax  = 10000 // gerak relatif terbesar dalam satu pesan (Input.inject)
)

type queuedInput struct {
	line   []byte
	op     string
	dx, dy float64 // op "r": jumlah gerakannya
}

type inputQueue struct {
	mu    sync.Mutex
	ready *sync.Cond
	items []queuedInput
	done  bool // tidak ada pesan lagi
}

func newInputQueue() *inputQueue {
	q := &inputQueue{}
	q.ready = sync.NewCond(&q.mu)
	return q
}

// push menambahkan satu pesan. false = antreannya penuh: yang menunggu dibuang, dan pemanggil harus memutus pipanya supaya semua
// tombol dilepas (next lalu selesai).
func (q *inputQueue) push(line []byte) bool {
	m, _ := ParseInputMsg(line)
	it := queuedInput{line: line, op: m.Op}
	if m.Op == "r" {
		it.dx, it.dy = clampF(m.N[0], -inputMoveMax, inputMoveMax), clampF(m.N[1], -inputMoveMax, inputMoveMax)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if n := len(q.items); n > 0 && q.items[n-1].op == it.op {
		last := &q.items[n-1]
		switch it.op {
		case "m", "M":
			*last = it
			return true
		case "r":
			if dx, dy := last.dx+it.dx, last.dy+it.dy; max(dx, -dx, dy, -dy) <= inputMoveMax {
				*last = queuedInput{line: relMsg(dx, dy), op: "r", dx: dx, dy: dy}
				return true
			}
		}
	}
	if len(q.items) >= inputQueueMax {
		q.items, q.done = nil, true
		q.ready.Broadcast()
		return false
	}
	q.items = append(q.items, it)
	q.ready.Signal()
	return true
}

// next menunggu pesan berikutnya; ok = false: tidak ada lagi. wait > 0: paling lama selama itu, lalu line = nil.
func (q *inputQueue) next(wait time.Duration) (line []byte, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	late := false
	if wait > 0 && len(q.items) == 0 && !q.done {
		t := time.AfterFunc(wait, func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			late = true
			q.ready.Broadcast()
		})
		defer t.Stop()
	}
	for len(q.items) == 0 {
		if q.done {
			return nil, false
		}
		if late {
			return nil, true
		}
		q.ready.Wait()
	}
	line = q.items[0].line
	q.items = q.items[1:]
	return line, true
}

// finish: pipanya ditutup pengirimnya; yang masih menunggu tetap dikerjakan.
func (q *inputQueue) finish() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.done = true
	q.ready.Broadcast()
}

// ServeInput membaca pesan dari pipa br, satu per baris, dan menjalankan inject untuk tiap pesan di thread khusus. Sesudah pesan
// terakhir release dipanggil, juga di thread itu. Pipa yang ditutup pengirimnya: kembali sesudah semuanya selesai. Antrean yang
// penuh: langsung kembali tanpa menunggu penyuntiknya, dan pemanggil memutus pipanya; tombolnya dilepas begitu penyuntiknya jalan lagi.
// hold (boleh nil) diperiksa di thread yang sama, juga selama tidak ada pesan.
func ServeInput(br *bufio.Reader, inject func(line []byte), release func(), hold *Holder) {
	q, done := newInputQueue(), make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		var seen time.Time
		for {
			every := time.Duration(0)
			if hold != nil {
				every = hold.Every()
			}
			line, ok := q.next(every)
			if !ok {
				break
			}
			func() {
				defer common.Guard("agen input")
				if line != nil {
					inject(line)
				}
				if now := time.Now(); every > 0 && now.Sub(seen) >= every { // juga selama pesannya datang terus
					seen = now
					hold.Tick()
				}
			}()
		}
		release()
		if hold != nil {
			hold.Close()
		}
	}()
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			break
		}
		if len(line) > 65536 {
			continue
		}
		if !q.push(line) {
			log.Printf("agen input tertinggal %d pesan: pipanya diputus dan semua tombol dilepas", inputQueueMax)
			return
		}
	}
	q.finish()
	<-done
}

// relMsg = pesan gerak relatif.
func relMsg(dx, dy float64) []byte {
	return []byte(`["r",` + strconv.FormatFloat(dx, 'f', -1, 64) + `,` + strconv.FormatFloat(dy, 'f', -1, 64) + `]`)
}
