package main

import (
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

// lendSession = sesi layar sungguhan (addSession, onCtrl, Close) dengan pengontrol pion di seberangnya.
func lendSession(t *testing.T, h *Host, sid, back, id string) (*Session, *lendCaller) {
	t.Helper()
	s := afterOpen(t, h, sid, back)
	c := newLendCaller(t, id, &lossy{})
	s.sendFn = func(v any) {
		if m, ok := v.(map[string]any); ok && m["t"] == "mickam" {
			c.heard(m)
		}
	}
	c.to = s.onCtrl
	return s, c
}

// Pesan pengontrol sampai ke lender lewat onCtrl, suaranya sampai lewat sambungannya sendiri, dan akhir sesinya diteruskan: yang putus
// ditunggu dan dikenali saat kembali, yang diakhiri dengan sengaja melepas semuanya.
func TestLendInSession(t *testing.T) {
	h, _, _ := afterHost(t)
	r := newLendRoom(t, false, endReal, endCable, endMic)
	h.lend = r.l
	a, ca := lendSession(t, h, "sesi-a", "", lendA)
	ca.say(map[string]any{"a": "look"})
	waitFor(t, "jawaban untuk look", func() bool { ca.mu.Lock(); defer ca.mu.Unlock(); return slices.Contains(ca.order, "state") })
	ca.call(t, true, false)
	ca.wait(t, "kanal suaranya terbuka", ca.open)
	waitFor(t, "suara sampai ke penyangga", func() bool {
		ca.dc.Send(voiceOf(1))
		r.l.voice.mu.Lock()
		defer r.l.voice.mu.Unlock()
		return r.l.voice.stat.Got > 0
	})
	if d := r.did(); d != "putar cable" {
		t.Fatalf("di PC ini %q", d)
	}

	// pengontrol lain ditolak selama itu; yang sama dari sesi barunya tidak
	_, cx := lendSession(t, h, "sesi-x", "", lendC)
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
	b, cb := lendSession(t, h, "sesi-b", "sesi-a", lendB)
	cb.call(t, true, false)
	cb.wait(t, "sambungan dari sesi barunya", cb.open)
	if d := r.did(); d != "" {
		t.Fatalf("kabelnya dibuka ulang sesudah gangguan: %q", d)
	}
	b.input.viewOnly.Store(true)
	select {
	case why := <-cb.off:
		if why != "view" {
			t.Fatalf("sesi yang menjadi lihat saja dijawab %q", why)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sesi yang menjadi lihat saja tetap meminjamkan")
	}
	waitFor(t, "kabelnya dilepas", func() bool { return r.did() == "berhenti cable" })

	c, cc := lendSession(t, h, "sesi-c", "", lendC)
	cc.call(t, true, false)
	cc.wait(t, "sambungan ketiga", cc.open)
	r.did()
	c.Close("client keluar", false)
	waitFor(t, "dilepas begitu sesinya diakhiri", func() bool { return r.did() == "berhenti cable" })
	cc.say(map[string]any{"a": "look"}) // pesan yang masih di jalan
	time.Sleep(50 * time.Millisecond)
	r.l.step(func() {})
}

// Host SYSTEM tidak menyebut kemampuannya dan mengabaikan pesannya; PC biasa menyebutnya.
func TestLendCaps(t *testing.T) {
	defer func(was bool) { systemMode = was }(systemMode)
	systemMode = false
	if !slices.Contains(hostCaps(), "mickam") {
		t.Error("pengontrol tidak tahu PC ini menerima mikrofon dan kamera")
	}
	systemMode = true
	if slices.Contains(hostCaps(), "mickam") {
		t.Error("host SYSTEM menawarkan mikrofon dan kamera")
	}
	s := &Session{h: &Host{}, sid: "uji1234567", input: NewInput(nil, nil), sendFn: func(any) { t.Error("dijawab") }}
	s.onCtrl([]byte(`{"t":"mickam","a":"look"}`))
	s.lendGone("client keluar")
}

func TestCamFilled(t *testing.T) {
	name := "FarGripUjiKamera" + randHex(8)
	if camFilled(name) {
		t.Fatal("terisi sebelum ada yang mengisi")
	}
	c, err := openCamMem(name)
	if err != nil {
		t.Fatal(err)
	}
	if !camFilled(name) {
		t.Error("yang sedang diisi tidak ketahuan")
	}
	r := mapReader(t, name)
	r.read()
	c.close()
	if camFilled(name) { // program yang menjeda kameranya masih memegang memorinya
		t.Error("yang sudah berhenti diisi masih dianggap terisi")
	}
}

// Di sisi PC ini semuanya sungguhan dan tersusun seperti di aplikasinya (lendGear): sesi, sambungan WebRTC, dekoder, kamera virtual OBS,
// dan kabel virtual bila PC ini punya. Yang tiruan hanya pengontrolnya. Program lain di PC ini melihat gambarnya dan mendengar suaranya,
// dan keduanya dilepas begitu sesinya selesai.
func TestLendOnThisPC(t *testing.T) {
	testOBSCam(t)
	ff := testFFmpeg(t)
	h, _, _ := afterHost(t)
	g := h.lendGear()
	ends := g.ends
	g.ends = func() ([]audioEnd, error) { list, err := ends(); return wineEnds(list), err }
	h.lend = newLender(g)
	defer h.lend.stop(5 * time.Second)
	s, c := lendSession(t, h, "sesi-a", "", lendA)
	h.mu.Lock()
	h.media = &Media{ffmpeg: ff}
	h.mu.Unlock()
	c.call(t, true, true)
	c.wait(t, "kanal suaranya terbuka", c.open)
	quit := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(quit)
	c.stream(vp8Clip(t, ff, 640, 360, 90, "red", "blue"), quit, &wg)
	spy := &camSpy{}
	waitFor(t, "gambar pengontrol di program lain", func() bool {
		spy.pic = dshowFrames(t, ff, 15)
		return nearYUV(spy.yuv(200, 360), yuvRed) && nearYUV(spy.yuv(1000, 360), yuvBlue)
	})
	if os.Getenv("FARGRIP_UJI_KABEL") != "" {
		out, err := recordEnd(testCable(t).Mic.ID, 3*time.Second)
		if err != nil || len(out) < 2*voiceRate {
			t.Fatalf("%d sampel terekam dari ujung mikrofonnya: %v", len(out), err)
		}
		out = out[len(out)-2*voiceRate:]
		h.lend.voice.mu.Lock()
		stat := h.lend.voice.stat
		h.lend.voice.mu.Unlock()
		broken := brokenParts(out)
		if t.Logf("suara di program lain: %d dari 20 potongan rusak, %+v", broken, stat); broken > 3 {
			t.Error("suaranya tidak utuh di program lain")
		}
	}
	s.Close("client keluar", false)
	waitFor(t, "kameranya dilepas", func() bool { return !camFilled(camMapName) })
}
