package host

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/media"
	"fargrip/internal/network"
	"fargrip/internal/testkit"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// loopRig menjalankan rateLoop yang sebenarnya dengan pengirim yang sebenarnya (DupFactory, pacer, wire). Yang ditiru: encoder yang
// selalu memakai jatahnya, kabel gigabit, dan laporan transport-cc dari pengontrol.
type loopRig struct {
	t    *testing.T
	m    *media.Media
	h    *Host
	loss atomic.Int32 // per 256
	drop atomic.Int32 // sekian dari seribu paket hilang di jalan, acak, juga cadangannya
	fec  atomic.Int32 // paket cadangan yang keluar
	rest atomic.Bool  // layarnya diam sedetik tiap lima detik; selain itu tidak pernah
	stop chan struct{}
	wg   sync.WaitGroup
}

func newLoopRig(t *testing.T) *loopRig {
	r := &loopRig{t: t, h: revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app"), stop: make(chan struct{})}
	// ffmpeg-nya tidak ada; sesudah gagal sembilan kali percobaan berikutnya 10 detik lagi, dan yang dihitung di sini hanya mulainya
	r.m = &media.Media{EncoderName: "h264_nvenc", Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Chosen: media.StartVideo(), Fails: 9}
	return r
}

func (r *loopRig) open(sid string, ssrc uint32, p *network.PathState) (*Session, *network.StreamCtl) {
	pc, err := r.h.Api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { pc.Close() })
	s := &Session{H: r.h, Media: r.m, Sid: sid, Pc: pc, ssrc: ssrc, rtx: ssrc + 50000}
	s.path.Cls, s.path.OnLink, s.path.Judge, s.path.Reports = p.Cls, p.OnLink, p.Judge, true
	s.path.L, s.path.R = p.L, p.R
	v := &network.StreamCtl{Wire: network.NewWire(), Pace: network.NewPacer()}
	videoStreams.Store(ssrc, v)
	r.t.Cleanup(func() { videoStreams.Delete(ssrc) })
	ctl := s.newCtl(time.Now())
	if set := r.m.Settings(); network.FlowFor(set.Mode, s.path.Lan(set.Mode), true) { // seperti onConnected
		ctl.Cur = s.flowBegin(set)
	}
	r.m.AddUser()
	r.m.SetPath(sid, &s.path, ctl.Cur)

	it, _ := network.DupFactory{Stream: videoStream}.NewInterceptor("")
	spare, _ := network.FecFactory{Stream: videoStream}.NewInterceptor("")
	rec, arrived, rng := twcc.NewRecorder(1), time.Duration(0), rand.New(rand.NewSource(1))
	var mu sync.Mutex
	gone, last := int32(0), uint32(0)
	info := &interceptor.StreamInfo{SSRC: ssrc, SSRCRetransmission: s.rtx, PayloadTypeRetransmission: 113, SSRCForwardErrorCorrection: ssrc + 60000, PayloadTypeForwardErrorCorrection: network.FecPT,
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: network.TransportCCURI, ID: 5}}}
	r.t.Cleanup(func() { spare.UnbindLocalStream(info) })
	w := it.BindLocalStream(info,
		spare.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, _ interceptor.Attributes) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			if h.SSRC == ssrc+60000 {
				r.fec.Add(1)
			}
			if h.SSRC == ssrc {
				last += uint32(h.SequenceNumber - uint16(last))
				if rng.Int31n(1000) < r.drop.Load() {
					gone++
					return len(b), nil
				}
			}
			arrived = max(arrived, media.PreciseNow()) + time.Duration((len(b)+60)*8)*time.Nanosecond // 1 Gbps
			if e := h.GetExtension(5); len(e) == 2 {
				rec.Record(ssrc, uint16(e[0])<<8|uint16(e[1]), int64((arrived+time.Hour)/time.Microsecond))
			}
			return len(b), nil
		})))
	every := func(d time.Duration, f func()) {
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			tk := time.NewTicker(d)
			defer tk.Stop()
			for {
				select {
				case <-r.stop:
					return
				case <-tk.C:
					f()
				}
			}
		}()
	}
	seq, tick := uint16(0), 0
	every(time.Second/60, func() {
		if tick++; r.rest.Load() && tick%300 >= 240 {
			return
		}
		r.m.Mu.Lock()
		n := r.m.EffLocked().BitrateKbps * 125 / 60
		r.m.Mu.Unlock()
		r.m.Bytes.Add(int64(n))
		r.m.Frames.Add(1)
		for ; n > 0; n -= 1160 {
			seq++
			w.Write(&rtp.Header{Version: 2, SSRC: ssrc, SequenceNumber: seq, Marker: n <= 1160}, make([]byte, min(n, 1160)), nil)
		}
	})
	every(50*time.Millisecond, func() {
		s.net.loss.Store(uint32(r.loss.Load()))
		mu.Lock()
		s.net.seq.Store(last)
		s.net.lost.Store(gone)
		var pk []rtcp.Packet
		if rec.PacketsHeld() > 0 {
			pk = rec.BuildFeedbackPacket()
		}
		mu.Unlock()
		for _, p := range pk {
			if c, ok := p.(*rtcp.TransportLayerCC); ok {
				v.Wire.Feedback(c)
			}
		}
	})
	go s.rateLoop(ctl, v)
	return s, v
}

func (r *loopRig) end(list ...*Session) {
	for _, s := range list {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
	}
	time.Sleep(1200 * time.Millisecond) // rateLoop menyadarinya
	close(r.stop)
	r.wg.Wait()
	r.m.RemoveUser()
}

func paced(v *network.StreamCtl) network.Pace {
	v.Pace.Mu.Lock()
	defer v.Pace.Mu.Unlock()
	return v.Pace.P
}

func numbered(v *network.StreamCtl) bool {
	v.Wire.Mu.Lock()
	defer v.Wire.Mu.Unlock()
	return v.Wire.On && v.Flow.Load()
}

// Otomatis naik di jaringan yang sama, juga sesudah bitrate dipilih sendiri lalu dikembalikan ke Otomatis; pengirimnya mengikuti; dan
// di jalur dekat yang bukan jaringan yang sama mode Tajam tidak naik atau diberi nomor (Otomatis di sana: TestRateLoopInternet).
func TestRateLoopLAN(t *testing.T) {
	oneMonitor(t, 3840, 2160)
	far := newLoopRig(t)
	far.m.Chosen.Mode = network.ModeSharp
	fs, fv := far.open("sesi-jauh", 7102, &network.PathState{Cls: network.PathP2P, Judge: network.PathJudge{Near: true}})
	r := newLoopRig(t)
	s, v := r.open("sesi-dekat", 7101, viaLAN)
	cap := func() int { return r.m.NetCap(s.Sid) }
	reach := func(what string, secs int, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(time.Duration(secs) * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: tidak terjadi dalam %d detik; batasnya %d kbps, paketnya diberi nomor %v", what, secs, cap(), numbered(v))
			}
		}
	}
	reach("Otomatis naik", 30, func() bool { return cap() >= 50000 })
	reach("pengirimnya ikut", 3, func() bool { return paced(v) == network.LanPace(cap()) })

	r.m.Apply(network.VideoSettings{FPS: 60, BitrateKbps: 150000})
	reach("150 Mbps dipilih", 3, func() bool { return cap() == 150000 && paced(v) == network.LanPace(150000) })
	r.loss.Store(170) // dua pertiga paketnya hilang
	reach("dua pertiga paketnya hilang", 7, func() bool { return cap() < 70000 })
	r.loss.Store(0)

	r.m.Apply(network.VideoSettings{FPS: 60})
	if cap() != network.AutoLANKbps {
		t.Errorf("kembali ke Otomatis: mulai dari %d kbps", cap())
	}
	reach("kembali ke Otomatis, naik lagi", 30, func() bool { return cap() >= 50000 })

	time.Sleep(1500 * time.Millisecond) // encoder sudah memakai batas itu
	starts := r.m.Gen.Load()
	r.m.Apply(network.VideoSettings{FPS: 30, MaxWidth: 1280})
	time.Sleep(2500 * time.Millisecond)
	if n := r.m.Gen.Load() - starts; cap() != network.AutoLANKbps || n != 1 {
		t.Errorf("gambarnya mengecil: %d kbps dan %d kali mulai ulang, harusnya %d dan sekali", cap(), n, network.AutoLANKbps)
	}

	if k := far.m.NetCap(fs.Sid); k != network.AutoLANKbps || numbered(fv) {
		t.Errorf("jalur dekat di luar jaringan yang sama: %d kbps, paketnya diberi nomor %v", k, numbered(fv))
	}
	r.end(s)
	far.end(fs)
}

// Session.Close yang sebenarnya selagi gambarnya bergerak: paket yang masih menunggu tidak menjatuhkan programnya.
func TestSessionCloseWhilePacing(t *testing.T) {
	for i := range 5 {
		r := newLoopRig(t)
		r.m.Chosen.BitrateKbps = 300000
		s, _ := r.open("sesi-tutup", uint32(7200+i), viaLAN)
		s.View.On = true
		s.Input = input.NewInput(nil, nil)
		r.h.Mu.Lock()
		r.h.Sessions[s.Sid] = s
		r.h.Mu.Unlock()
		time.Sleep(200*time.Millisecond + time.Duration(i*7)*time.Millisecond)
		s.Close("client keluar", false)
		time.Sleep(150 * time.Millisecond)
		close(r.stop)
		r.wg.Wait()
	}
}

// kbps = bitrate yang benar-benar dipakai encodernya, bukan batas di pengaturnya.
func (r *loopRig) kbps() int {
	r.m.Mu.Lock()
	defer r.m.Mu.Unlock()
	return r.m.EffLocked().BitrateKbps
}

// Otomatis lewat internet: encodernya benar-benar mengikuti FlowCtl di atas angka tetap lama (10 Mbps), juga di serat yang dekat. Mulus sesudahnya tidak lagi memakai nomor paket.
func TestRateLoopInternet(t *testing.T) {
	oneMonitor(t, 3840, 2160)
	fibre := &network.PathState{Cls: network.PathP2P, Judge: network.PathJudge{Near: true}}
	for name, p := range map[string]*network.PathState{"internet": viaDirect, "serat yang dekat": fibre} {
		t.Run(name, func(t *testing.T) {
			r := newLoopRig(t)
			s, v := r.open("sesi-net", 7301, p)
			defer r.end(s)
			wait := func(what string, secs int, ok func(kbps int) bool) {
				t.Helper()
				for end := time.Now().Add(time.Duration(secs) * time.Second); !ok(r.kbps()); time.Sleep(20 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("%s: encodernya masih di %d kbps sesudah %d detik", what, r.kbps(), secs)
					}
				}
			}
			if k := r.kbps(); k != network.FlowStart {
				t.Errorf("mulai di %d", k)
			}
			wait("naik", 40, func(k int) bool { return k > network.AutoNetKbps })
			wait("gambarnya dilepas secepat jalurnya", 5, func(k int) bool { return paced(v).Rate > 3*network.NearPace(k).Rate })
			r.m.Apply(network.VideoSettings{FPS: 60, Mode: network.ModeSmooth})
			time.Sleep(1500 * time.Millisecond)
			if k := r.kbps(); numbered(v) || k > network.SmoothKbps {
				t.Errorf("mode Mulus: paketnya bernomor %v, encodernya di %d", numbered(v), k)
			}
		})
	}
}

// Gambar lewat internet langsung ditampilkan, juga bila sebagian paketnya hilang: itu ditutup paket cadangan. Dulu pengontrolnya menahan
// semua gambar 20 sampai 200 ms. Mode Mulus tetap menahannya, dan di jaringan yang sama tidak ada cadangan.
func TestRateLoopShowsAtOnce(t *testing.T) {
	oneMonitor(t, 1920, 1080)
	for name, p := range map[string]*network.PathState{"internet": viaDirect, "jaringan yang sama": viaLAN} {
		t.Run(name, func(t *testing.T) {
			r := newLoopRig(t)
			s, v := r.open("sesi-tampil", 7501, p)
			defer r.end(s)
			held := func() bool { mn, mx := v.Delay(); return mn+mx > 0 }
			time.Sleep(2500 * time.Millisecond)
			if held() || r.fec.Load() > 0 {
				t.Fatalf("jalur bersih: ditahan %v, %d cadangan", held(), r.fec.Load())
			}
			r.drop.Store(5)
			for end := time.Now().Add(15 * time.Second); r.fec.Load() < 100 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if p == viaLAN && time.Now().After(end.Add(-9*time.Second)) {
					break
				}
			}
			time.Sleep(1200 * time.Millisecond)
			if n := r.fec.Load(); held() || (n >= 100) != (p != viaLAN) || p == viaLAN && n > 0 {
				t.Errorf("setengah persen paketnya hilang: ditahan %v, %d cadangan", held(), n)
			}
			if p == viaLAN {
				return
			}
			r.m.Apply(network.VideoSettings{FPS: 60, Mode: network.ModeSmooth})
			time.Sleep(2500 * time.Millisecond)
			n := r.fec.Load()
			if time.Sleep(500 * time.Millisecond); !held() || r.fec.Load() != n {
				t.Errorf("mode Mulus: ditahan %v, %d cadangan dalam setengah detik", held(), r.fec.Load()-n)
			}
		})
	}
}

// Seperdelapan paketnya hilang: encodernya memberi tempat pada cadangannya, batasnya sendiri tidak turun, gambarnya tidak ditahan, dan
// bitrate-nya naik seperti di jalur yang bersih. Sesi berikutnya di jalur yang sama memakai cadangan sejak gambar pertamanya, sebelum satu pun
// hilang.
func TestRateLoopLossy(t *testing.T) {
	oneMonitor(t, 1920, 1080)
	p := &network.PathState{Cls: network.PathP2P, L: network.CandInfo{Typ: "srflx", Addr: "203.0.113.5"}, R: network.CandInfo{Typ: "srflx", Addr: "198.51.100.7"}}
	first := newLoopRig(t)
	s, v := first.open("sesi-bocor", 7801, p)
	first.drop.Store(120)
	from, least, spares := time.Now(), network.FlowStart, 0
	for first.kbps() < 2*network.FlowStart {
		if mn, mx := v.Delay(); mn+mx > 0 {
			t.Fatalf("sesudah %v gambarnya ditahan", time.Since(from))
		}
		if least = min(least, first.kbps()); time.Since(from) > 4*time.Second && least > network.FlowStart*9/10 {
			t.Fatalf("sesudah %v encodernya di %d kbps, jadi tidak ada tempat untuk cadangannya", time.Since(from), first.kbps())
		}
		first.m.Mu.Lock()
		spares = max(spares, first.m.EffLocked().Spares)
		first.m.Mu.Unlock()
		if time.Since(from) > 40*time.Second { // biasanya ±15 detik
			t.Fatalf("sesudah 40 detik encodernya masih di %d kbps", first.kbps())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if spares < 25 {
		t.Errorf("gambar yang besar tidak memberi tempat pada cadangannya: %d%%", spares)
	}
	n := first.fec.Load()
	time.Sleep(time.Second)
	if n = first.fec.Load() - n; n < 200 || least < network.FecVideo || first.h.flows.Hurts(p.Known(), time.Now()) < 0.08 {
		t.Errorf("%d cadangan sedetik, encodernya paling rendah %d kbps, yang diingat %.2f", n, least, first.h.flows.Hurts(p.Known(), time.Now()))
	}
	first.end(s)

	again := newLoopRig(t)
	again.h = first.h
	s, _ = again.open("sesi-lagi", 7802, p)
	time.Sleep(700 * time.Millisecond)
	if n := again.fec.Load(); n < 50 {
		t.Errorf("sesi kedua: %d cadangan dalam 0,7 detik pertama", n)
	}
	again.end(s)
}

// Sesi kedua lewat jalur yang sama mulai dari bitrate yang terbukti muat di sesi pertama, dan encodernya tidak dimulai ulang karenanya.
func TestRateLoopRemembers(t *testing.T) {
	oneMonitor(t, 1920, 1080)
	defer func(d time.Duration) { network.KnownAfter = d }(network.KnownAfter)
	network.KnownAfter = time.Second
	p := &network.PathState{Cls: network.PathP2P, L: network.CandInfo{Typ: "srflx", Addr: "203.0.113.5"}, R: network.CandInfo{Typ: "srflx", Addr: "198.51.100.7"}}
	first := newLoopRig(t)
	first.rest.Store(true)
	s, _ := first.open("sesi-satu", 7601, p)
	begin, steps := time.Now(), []int{first.kbps()}
	for first.h.flows.Last(p.Known(), time.Now()) < 28000 {
		if k := first.kbps(); k != steps[len(steps)-1] {
			steps = append(steps, k)
		}
		if time.Since(begin) > 25*time.Second {
			t.Fatalf("sesudah 25 detik yang diingat %d kbps, encodernya berturut-turut di %v", first.h.flows.Last(p.Known(), time.Now()), steps)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(steps) != 2 {
		t.Errorf("bitrate sesi pertama berturut-turut %v, harusnya sekali naik", steps)
	}
	kbps := first.kbps()
	first.end(s)

	again := newLoopRig(t)
	again.h = first.h
	s, v := again.open("sesi-dua", 7602, p)
	gen := again.m.Gen.Load()
	for i := range 60 {
		if k := again.kbps(); k != kbps || i > 10 && !numbered(v) {
			t.Fatalf("sesi kedua di %d kbps, yang pertama berakhir di %d; paketnya bernomor %v", k, kbps, numbered(v))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := again.m.Gen.Load() - gen; n != 0 {
		t.Errorf("sesi kedua: %d kali mulai ulang", n)
	}
	again.end(s)
}

// Pengontrol yang mengabarkan dirinya HP: Otomatis yang sudah naik turun ke batasnya, sekali mulai ulang. Bitrate yang dipilih sendiri
// tidak dibatasi.
func TestRateLoopPhone(t *testing.T) {
	oneMonitor(t, 3840, 2160)
	for _, x := range []struct {
		name string
		p    *network.PathState
		up   int
		most int
	}{{"LAN", viaLAN, 50000, network.AutoLANKbps}, {"internet", viaDirect, network.AutoNetKbps + 1, network.PhoneKbps}} {
		r := newLoopRig(t)
		s, _ := r.open("sesi-hp", 7401, x.p)
		reach := func(what string, secs int, ok func(int) bool) {
			t.Helper()
			for end := time.Now().Add(time.Duration(secs) * time.Second); !ok(r.kbps()); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%s, %s: encodernya masih di %d kbps", x.name, what, r.kbps())
				}
			}
		}
		reach("naik", 40, func(k int) bool { return k >= x.up })
		time.Sleep(1500 * time.Millisecond)
		gen := r.m.Gen.Load()
		s.OnCtrl([]byte(`{"t":"phone"}`))
		reach("HP", 3, func(k int) bool { return k <= x.most })
		time.Sleep(1500 * time.Millisecond)
		if n := r.m.Gen.Load() - gen; n != 1 || r.kbps() > x.most {
			t.Errorf("%s: %d kali mulai ulang, encodernya di %d", x.name, n, r.kbps())
		}
		r.m.Apply(network.VideoSettings{FPS: 60, BitrateKbps: 50000})
		time.Sleep(1500 * time.Millisecond)
		if p := s.Media.SessPath("sesi-hp", r.m.Settings(), false, false, false, true); !p.Phone || p.Pad(r.m.Settings()) != 0 {
			t.Errorf("%s, 50 Mbps dipilih sendiri: %+v", x.name, p)
		}
		if x.p == viaLAN && r.kbps() != 50000 {
			t.Errorf("LAN, 50 Mbps dipilih sendiri: encodernya di %d", r.kbps())
		}
		r.end(s)
	}
}

// Tiap perpindahan jalur, dari batas yang sudah naik: pengatur yang tepat, mulai dari keadaan bersih, dan encoder dimulai ulang paling
// banyak sekali. Lalu tiap pilihan di jalur yang baru.
func TestSessionHandover(t *testing.T) {
	fibre := &network.PathState{Cls: network.PathP2P, Judge: network.PathJudge{Near: true}}
	paths := map[string]*network.PathState{"LAN": viaLAN, "internet": viaDirect, "relay": viaRelay, "serat": fibre}
	sets := []network.VideoSettings{{FPS: 60}, {FPS: 60, Mode: network.ModeSmooth}, {FPS: 60, Mode: network.ModeSharp}, {FPS: 60, BitrateKbps: 20000}}
	for from, a := range paths {
		for to, b := range paths {
			for _, set := range sets {
				name := fmt.Sprintf("%s ke %s, %q %d", from, to, set.Mode, set.BitrateKbps)
				m := &media.Media{EncoderName: "h264_nvenc", Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), Chosen: set}
				s := &Session{H: &Host{}, Media: m, Sid: "a"}
				use := func(p *network.PathState) {
					s.path.Cls, s.path.OnLink, s.path.Judge, s.path.Reports = p.Cls, p.OnLink, p.Judge, true
				}
				use(a)
				now, v := time.Now(), &network.StreamCtl{Wire: network.NewWire(), Pace: network.NewPacer()}
				ctl := s.newCtl(now)
				flow := media.PickFlow(nil, v, set, s.sessPath(set, true), 0)
				if flow != nil { // sudah naik, dan jalurnya sudah dikenal
					flow.Limit = flow.Ceil
					flow.Width, flow.Sure = 9000, 3
					ctl.Cur = flow.Limit
				} else if a == viaLAN && set.BitrateKbps == 0 && !ctl.Smooth {
					ctl.Cur, ctl.Max = 100000, 100000
				}
				m.SetPath("a", &s.path, ctl.Cur)
				m.Users, m.Run, m.Fails = 1, m.EffLocked(), 9
				v.Pace.Peak.Reads = []float64{90000, 90000}
				gen, was := m.Gen.Load(), ctl.Cur
				use(b)
				ctl, flow = s.repath(ctl, flow, v, set, true, from != to, now)
				if n := m.Gen.Load() - gen; n > 1 {
					t.Errorf("%s: %d kali mulai ulang", name, n)
				}
				if flow != nil && (v.Pace.Peak.Width() == 0) != (from != to) {
					t.Errorf("%s: kecepatan yang terukur %.0f kbps, hanya dilupakan bila jalurnya berganti", name, v.Pace.Peak.Width())
				}
				if use := network.FlowFor(set.Mode, s.path.Lan(set.Mode), true); use != (flow != nil) || use && !v.Wire.On {
					t.Errorf("%s: flowCtl %v, harusnya %v", name, flow != nil, use)
				}
				if m.NetCap("a") != ctl.Cur || flow != nil && flow.Limit != ctl.Cur {
					t.Errorf("%s: Media %d kbps, pengaturnya %d", name, m.NetCap("a"), ctl.Cur)
				}
				if from != to && (flow != nil && (flow.Width != 0 || flow.AskAt > v.Wire.Now()+2*time.Second) || flow == nil && b != viaLAN && ctl.Trial == 0 && ctl.Cur > max(was, network.LanMinKbps)) {
					t.Errorf("%s: tidak mulai dari keadaan bersih: %d kbps, %+v", name, ctl.Cur, flow)
				}
				if start := s.newCtl(now); b == viaLAN && a != viaLAN && !start.Smooth && (ctl.Cur != start.Cur || ctl.Floor() != start.Floor()) {
					t.Errorf("%s: mulai dari %d kbps, harusnya %d seperti sesi baru", name, ctl.Cur, start.Cur)
				}
				if set.BitrateKbps == 0 && s.path.Lan(set.Mode) && ctl.Cur > network.AutoLANKbps && from != to {
					t.Errorf("%s: langsung di %d kbps", name, ctl.Cur)
				}
				gen = m.Gen.Load()
				next := network.VideoSettings{FPS: 60, BitrateKbps: 50000, Mode: set.Mode}
				m.Apply(next)
				ctl, flow = s.repick(ctl, flow, v, set, next, true, now)
				if n := m.Gen.Load() - gen; n > 1 || m.NetCap("a") != ctl.Cur {
					t.Errorf("%s, lalu 50 Mbps: %d kali mulai ulang, Media %d kbps, pengaturnya %d", name, n, m.NetCap("a"), ctl.Cur)
				}
				m.RemoveUser()
			}
		}
	}
}
