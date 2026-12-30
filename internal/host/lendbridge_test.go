package host

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/lend"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// bridgePC = PC yang diremote untuk tests/ui/mickam-go.js, yang menjalankan halaman sungguhan di Chromium. Lender, sambungan WebRTC,
// penyangga suara, dan dekodernya sungguhan. Kabel dan memori kameranya tiruan, dan di ujung keduanya ada "program rapat": ia merekam
// kabelnya, dan membaca kameranya 30 kali per detik seperti filter OBS (camReader).
type bridgePC struct {
	*lendRoom
	cmu  sync.Mutex
	card []int16 // yang terdengar di program rapat, paling lama 3 detik
	mem  []byte  // memori kamera yang sedang ada; nil = tidak ada yang mengisi
	seen camSpy  // gambar terakhir di program rapat
	quit chan struct{}
}

// memCam = kamera virtual tiruan dengan irama dan susunan memori yang sebenarnya.
type memCam struct {
	*lend.CamFeeder
	pc   *bridgePC
	ring *lend.CamRing
}

func (m *memCam) Close() {
	m.Stop()
	m.ring.Stop()
	m.pc.cmu.Lock()
	m.pc.mem = nil
	m.pc.cmu.Unlock()
	m.pc.note("kamera tutup")
}

func newBridgePC(t *testing.T, ffmpeg string) *bridgePC {
	b := &bridgePC{quit: make(chan struct{})}
	b.lendRoom = newLendRoom(t, true, endReal, endCable, endMic)
	g := &b.l.Gear // belum ada pesan, jadi lender belum membacanya
	play := g.Play
	g.Play = func(end lend.AudioEnd, apart bool, pull func([]int16), lost func(error)) (func(), error) {
		note, err := play(end, apart, pull, lost)
		if err != nil {
			return nil, err
		}
		stop, err := lendCard(func(s []int16) {
			b.cmu.Lock()
			defer b.cmu.Unlock()
			b.card = append(b.card, s...)
			b.card = b.card[max(0, len(b.card)-3*lend.VoiceRate):]
		})(end, apart, pull, lost)
		return func() {
			stop()
			b.cmu.Lock()
			b.card = nil // yang terdengar sesudah ini hanya yang baru
			b.cmu.Unlock()
			note()
		}, err
	}
	g.CamOpen = func() (lend.CamSink, error) {
		mem := make([]byte, lend.CamMemSize(lend.CamW, lend.CamH))
		m := &memCam{pc: b, ring: lend.NewCamRing(mem, lend.CamW, lend.CamH, lend.CamEvery)}
		m.CamFeeder = lend.NewCamFeeder(func(p []byte) { m.ring.Write(p, 0) })
		b.cmu.Lock()
		b.mem = mem
		b.cmu.Unlock()
		b.note("kamera buka")
		return m, nil
	}
	g.Decode = func(sink lend.CamSink, ask func(), failed func(error)) lend.LendDecoder {
		return lend.NewCamDec(ffmpeg, sink, nil, ask, failed)
	}
	go func() {
		r := &camReader{open: func() ([]byte, func()) { b.cmu.Lock(); defer b.cmu.Unlock(); return b.mem, func() {} }}
		for {
			select {
			case <-b.quit:
				return
			case <-time.After(lend.CamEvery):
			}
			if p, ok := r.read(); ok {
				b.seen.Put(lend.CamPic{Data: p})
			} else {
				b.seen.Put(lend.CamPic{})
			}
		}
	}()
	return b
}

// look = yang diketahui tes itu tentang PC ini.
func (b *bridgePC) look() map[string]any {
	b.cmu.Lock()
	out := append([]int16(nil), b.card[max(0, len(b.card)-lend.VoiceRate):]...)
	b.cmu.Unlock()
	hz, gaps, peak := 0.0, 0, 0.0
	for _, v := range out {
		peak = max(peak, math.Abs(float64(v))/32767)
	}
	if peak > 0.01 {
		hz = pitch(out)
		_, gaps = clicks(out, 1000)
	}
	b.l.Voice.Mu.Lock()
	stat, depth := b.l.Voice.Stat, b.l.Voice.Depth/lend.VoiceMs
	b.l.Voice.Mu.Unlock()
	b.mu.Lock()
	log := append([]string{}, b.log...)
	b.mu.Unlock()
	return map[string]any{"log": log, "hz": math.Round(hz*10) / 10, "gaps": gaps, "peak": peak, "stat": stat, "depth": math.Round(depth),
		"left": b.seen.yuv(lend.CamW/4, lend.CamH/2), "right": b.seen.yuv(3*lend.CamW/4, lend.CamH/2)}
}

// TestLendBridge dijalankan tests/ui/mickam-go.js, bukan tes sendiri: melayani halamannya sampai stdin-nya ditutup.
//
//	/sesi?sid=…&back=…   satu sesi layar: kanal ctrl-nya lewat WebSocket. back = sesi yang digantikannya sesudah gangguan
//	/lihat               keadaan PC ini (look)
//	/ubah                {"here": bool, "cable": bool, "alone": bool, "leak": bool, "still": "mic", "denied": bool, "add": "ok"|"denied",
//	                     "cut": true}: ubah PC-nya. alone = tanpa speaker, leak = rekaman sesinya tetap memuat suara pengontrol, still = ujung
//	                     kabel yang dibisukan di Windows, denied = izin mikrofonnya mati, cut = putuskan sambungannya dari sini
//	/cadangan            gambar yang kehilangan paket (spareBridge di sendfec_test.go)
func TestLendBridge(t *testing.T) {
	if os.Getenv("FARGRIP_UJI_JEMBATAN") == "" {
		t.Skip("hanya dijalankan tests/ui/mickam-go.js")
	}
	b := newBridgePC(t, testkit.FFmpegForTest(t))
	defer close(b.quit)
	open := bridgeHost(t, b.l)
	mux := http.NewServeMux()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux.HandleFunc("/sesi", func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var mu sync.Mutex
		q := r.URL.Query()
		to, lost := open(q.Get("sid"), q.Get("back"), func(m map[string]any) {
			mu.Lock()
			defer mu.Unlock()
			c.WriteJSON(m)
		})
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				lost()
				return
			}
			to(raw)
		}
	})
	spareBridge(t, mux, testkit.FFmpegForTest(t))
	mux.HandleFunc("/lihat", func(w http.ResponseWriter, _ *http.Request) { common.WriteJSON(w, b.look()) })
	mux.HandleFunc("/ubah", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Here, Cable, Alone, Leak, Denied *bool
			Still                            *string
			Add                              string
			Cut                              bool
		}
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		b.set(func() {
			if v.Here != nil {
				b.here = *v.Here
			}
			if v.Alone != nil {
				b.devs = []lend.AudioEnd{endReal, endCable, endMic}
				if *v.Alone {
					speaker := endCable
					speaker.Default, speaker.Calls = true, true
					b.devs = []lend.AudioEnd{speaker, endMic}
				}
			}
			if v.Leak != nil {
				b.leak = *v.Leak
			}
			if v.Denied != nil {
				b.denied = *v.Denied
			}
			if v.Still != nil {
				b.still = *v.Still
			}
			if v.Cable != nil {
				b.devs = []lend.AudioEnd{endReal}
				if *v.Cable {
					b.devs = []lend.AudioEnd{endReal, endCable, endMic}
				}
			}
		})
		switch v.Add {
		case "ok":
			b.set(func() { b.here = true })
			b.addErr <- nil
		case "denied":
			b.addErr <- lend.ErrAddDenied
		}
		if v.Cut {
			done := make(chan struct{})
			b.l.Post(func() {
				if b.l.Cur != nil {
					b.l.Cur.Link.(*lend.LendRTC).Pc.Close()
				}
				close(done)
			})
			<-done
		}
		common.WriteJSON(w, map[string]bool{"ok": true})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	fmt.Printf("\nJEMBATAN %s\n", srv.URL)
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
	}
}
