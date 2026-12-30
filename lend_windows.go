package main

// Mikrofon dan kamera pengontrol (lend.go) disambungkan ke perangkat PC ini dan ke sesinya. Hanya di proses yang jalan di sesi Windows
// penggunanya, yaitu aplikasi dan "FarGrip.exe host": memori kamera virtual berlaku per sesi Windows. Host SYSTEM tidak punya lender.

import (
	"os/exec"
	"time"

	"github.com/moutend/go-wca/pkg/wca"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

func (h *Host) lendGear() lendGear {
	g := lendGear{
		ends: listAudioEnds,
		play: func(end audioEnd, apart bool, pull func([]int16), lost func(error)) (func(), error) {
			if apart {
				return playVoiceApart(end, pull, lost)
			}
			return playVoice(end, pull, lost)
		},
		apart: func() bool { return windows.RtlGetVersion().BuildNumber >= 19041 }, // Windows 10 versi 2004: recExcept
		heard: voiceHeard.Load,
		quiet: func(play, mic string) string {
			switch {
			case micDenied():
				return "denied"
			case endQuiet(wca.ERender, play) || endQuiet(wca.ECapture, mic):
				return "muted"
			}
			return ""
		},
		camHere: func() bool { b64, b32 := camInstalled(); return b64 || b32 },
		camBusy: func() bool { return camFilled(camMapName) },
		camHint: camPrepare, camOpen: openCam,
		decode: func(sink camSink, askKey func(), failed func(error)) lendDecoder {
			ff := ""
			if m, _ := h.avail(); m != nil {
				ff = m.ffmpeg
			}
			return newCamDec(ff, sink, tameFFmpeg, askKey, failed)
		},
	}
	if hasCamFiles() {
		g.camAdd = addCamera
	}
	return g
}

// camFilled: program lain sedang mengisi kamera virtual: nomor gambarnya bertambah. Memorinya tidak dipegang di antara keduanya.
func camFilled(name string) bool {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	was, ok := camNumber(n)
	if !ok {
		return false
	}
	time.Sleep(100 * time.Millisecond)
	now, ok := camNumber(n)
	return ok && now != was
}

// tameFFmpeg menyembunyikan jendela ffmpeg dan mengikatnya ke umur proses ini.
func tameFFmpeg(cmd *exec.Cmd) (started func()) {
	hideWindow(cmd)
	return func() { jobAssign(cmd.Process.Pid) }
}

// onLend = satu pesan pengontrol untuk lender.
func (s *Session) onLend(data []byte) {
	l := s.h.lend
	if l == nil { // host SYSTEM: tidak pernah menyebut "mickam" (hostCaps)
		return
	}
	p := s.lend.Load()
	if p == nil {
		who := s.h.ends().whose(s.sid)
		p = &lendPeer{who: func() string { return who }, view: s.input.viewOnly.Load, dial: s.dialLend,
			send: func(m map[string]any) { s.send(m) }}
		s.lend.Store(p)
	}
	l.message(p, data)
	if s.gone.Load() { // ditutup di sela ini: Close mungkin belum melihat p
		l.gone(p, false)
	}
}

// dialLend membuat sambungannya dengan server ICE sesi ini.
func (s *Session) dialLend(offer string, w lendWires, answer func(sdp string)) (lendLink, error) {
	was := s.pc.GetConfiguration()
	c, err := newLendRTC(webrtc.Configuration{ICEServers: was.ICEServers, ICETransportPolicy: was.ICETransportPolicy}, freshIfaces(),
		"mikrofon dan kamera "+s.sid[:6], offer, w, answer)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// lendGone: sesi ini berakhir karena reason.
func (s *Session) lendGone(reason string) {
	if p := s.lend.Load(); p != nil {
		s.h.lend.gone(p, mayReturn(reason))
	}
}
