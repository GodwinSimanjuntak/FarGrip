package host

import (
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/lend"
	"fargrip/internal/media"
	"fargrip/internal/testkit"
)

// lendSession = sesi layar sungguhan (AddSession, onCtrl, Close) dengan pengontrol pion di seberangnya.
func lendSession(t *testing.T, h *Host, sid, back, id string) (*Session, *lendCaller) {
	t.Helper()
	s := afterOpen(t, h, sid, back)
	c := newLendCaller(t, id, &testkit.Lossy{})
	s.sendFn = func(v any) {
		if m, ok := v.(map[string]any); ok && m["t"] == "mickam" {
			c.heard(m)
		}
	}
	c.to = s.OnCtrl
	return s, c
}

// Pesan pengontrol sampai ke lender lewat onCtrl, suaranya sampai lewat sambungannya sendiri, dan akhir sesinya diteruskan: yang putus
// ditunggu dan dikenali saat kembali, yang diakhiri dengan sengaja melepas semuanya.
func TestLendInSession(t *testing.T) {
	h, _, _ := afterHost(t)
	r := newLendRoom(t, false, endReal, endCable, endMic)
	h.lend = r.l
	a, ca := lendSession(t, h, "sesi-a", "", testkit.LendA)
	ca.say(map[string]any{"a": "look"})
	testkit.WaitFor(t, "jawaban untuk look", func() bool { ca.mu.Lock(); defer ca.mu.Unlock(); return slices.Contains(ca.order, "state") })
	ca.call(t, true, false)
	ca.wait(t, "kanal suaranya terbuka", ca.open)
	testkit.WaitFor(t, "suara sampai ke penyangga", func() bool {
		ca.dc.Send(voiceOf(1))
		r.l.Voice.Mu.Lock()
		defer r.l.Voice.Mu.Unlock()
		return r.l.Voice.Stat.Got > 0
	})
	if d := r.did(); d != "putar cable" {
		t.Fatalf("di PC ini %q", d)
	}

	// pengontrol lain ditolak selama itu; yang sama dari sesi barunya tidak
	_, cx := lendSession(t, h, "sesi-x", "", testkit.LendC)
	cx.call(t, true, false)
	select {
	case why := <-cx.off:
		if why != "other" {
			t.Fatalf("pengontrol lain dijawab %q", why)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("pengontrol lain tidak dijawab")
	}
	a.Close("koneksi failed", false)
	b, cb := lendSession(t, h, "sesi-b", "sesi-a", testkit.LendB)
	cb.call(t, true, false)
	cb.wait(t, "sambungan dari sesi barunya", cb.open)
	if d := r.did(); d != "" {
		t.Fatalf("kabelnya dibuka ulang sesudah gangguan: %q", d)
	}
	b.Input.ViewOnly.Store(true)
	select {
	case why := <-cb.off:
		if why != "view" {
			t.Fatalf("sesi yang menjadi lihat saja dijawab %q", why)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sesi yang menjadi lihat saja tetap meminjamkan")
	}
	testkit.WaitFor(t, "kabelnya dilepas", func() bool { return r.did() == "berhenti cable" })

	c, cc := lendSession(t, h, "sesi-c", "", testkit.LendC)
	cc.call(t, true, false)
	cc.wait(t, "sambungan ketiga", cc.open)
	r.did()
	c.Close("client keluar", false)
	testkit.WaitFor(t, "dilepas begitu sesinya diakhiri", func() bool { return r.did() == "berhenti cable" })
	cc.say(map[string]any{"a": "look"}) // pesan yang masih di jalan
	time.Sleep(50 * time.Millisecond)
	r.l.Step(func() {})
}

// Host SYSTEM tidak menyebut kemampuannya dan mengabaikan pesannya; PC biasa menyebutnya.
func TestLendCaps(t *testing.T) {
	defer func(was bool) { config.SystemMode = was }(config.SystemMode)
	config.SystemMode = false
	if !slices.Contains(hostCaps(), "mickam") {
		t.Error("pengontrol tidak tahu PC ini menerima mikrofon dan kamera")
	}
	config.SystemMode = true
	if slices.Contains(hostCaps(), "mickam") {
		t.Error("host SYSTEM menawarkan mikrofon dan kamera")
	}
	s := &Session{H: &Host{}, Sid: "uji1234567", Input: input.NewInput(nil, nil), sendFn: func(any) { t.Error("dijawab") }}
	s.OnCtrl([]byte(`{"t":"mickam","a":"look"}`))
	s.lendGone("client keluar")
}

// Di sisi PC ini semuanya sungguhan dan tersusun seperti di aplikasinya (LendGear): sesi, sambungan WebRTC, dekoder, kamera virtual OBS,
// dan kabel virtual bila PC ini punya. Yang tiruan hanya pengontrolnya. Program lain di PC ini melihat gambarnya dan mendengar suaranya,
// dan keduanya dilepas begitu sesinya selesai.
func TestLendOnThisPC(t *testing.T) {
	testOBSCam(t)
	ff := testkit.FFmpegForTest(t)
	h, _, _ := afterHost(t)
	g := h.lendGear()
	ends := g.Ends
	g.Ends = func() ([]lend.AudioEnd, error) { list, err := ends(); return wineEnds(list), err }
	h.lend = lend.NewLender(g)
	defer h.lend.Stop(5 * time.Second)
	s, c := lendSession(t, h, "sesi-a", "", testkit.LendA)
	h.Mu.Lock()
	h.media = &media.Media{Ffmpeg: ff}
	h.Mu.Unlock()
	c.call(t, true, true)
	c.wait(t, "kanal suaranya terbuka", c.open)
	quit := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(quit)
	c.stream(testkit.Vp8Clip(t, ff, 640, 360, 90, "red", "blue"), quit, &wg)
	spy := &camSpy{}
	testkit.WaitFor(t, "gambar pengontrol di program lain", func() bool {
		spy.pic = dshowFrames(t, ff, 15)
		return testkit.NearYUV(spy.yuv(200, 360), testkit.YuvRed) && testkit.NearYUV(spy.yuv(1000, 360), testkit.YuvBlue)
	})
	if os.Getenv("FARGRIP_UJI_KABEL") != "" {
		out, err := recordEnd(testCable(t).Mic.ID, 3*time.Second)
		if err != nil || len(out) < 2*lend.VoiceRate {
			t.Fatalf("%d sampel terekam dari ujung mikrofonnya: %v", len(out), err)
		}
		out = out[len(out)-2*lend.VoiceRate:]
		h.lend.Voice.Mu.Lock()
		stat := h.lend.Voice.Stat
		h.lend.Voice.Mu.Unlock()
		broken := brokenParts(out)
		if t.Logf("suara di program lain: %d dari 20 potongan rusak, %+v", broken, stat); broken > 3 {
			t.Error("suaranya tidak utuh di program lain")
		}
	}
	s.Close("client keluar", false)
	testkit.WaitFor(t, "kameranya dilepas", func() bool { return !lend.CamFilled(lend.CamMapName) })
}
