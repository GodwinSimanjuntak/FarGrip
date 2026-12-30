package host

import (
	"fargrip/internal/lend"
	"fargrip/internal/media"
	"fargrip/internal/network"
	"fargrip/internal/proto"

	"github.com/moutend/go-wca/pkg/wca"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

func (h *Host) lendGear() lend.LendGear {
	g := lend.LendGear{
		Ends: lend.ListAudioEnds,
		Play: func(end lend.AudioEnd, apart bool, pull func([]int16), lost func(error)) (func(), error) {
			if apart {
				return lend.PlayVoiceApart(end, pull, lost)
			}
			return lend.PlayVoice(end, pull, lost)
		},
		Apart: func() bool { return windows.RtlGetVersion().BuildNumber >= 19041 }, // Windows 10 versi 2004: RecExcept
		Heard: media.VoiceHeard.Load,
		Quiet: func(play, mic string) string {
			switch {
			case lend.MicDenied():
				return "denied"
			case lend.EndQuiet(wca.ERender, play) || lend.EndQuiet(wca.ECapture, mic):
				return "muted"
			}
			return ""
		},
		CamHere: func() bool { b64, b32 := lend.CamInstalled(); return b64 || b32 },
		CamBusy: func() bool { return lend.CamFilled(lend.CamMapName) },
		CamHint: lend.CamPrepare, CamOpen: lend.OpenCam,
		Decode: func(sink lend.CamSink, askKey func(), failed func(error)) lend.LendDecoder {
			ff := ""
			if m, _ := h.avail(); m != nil {
				ff = m.Ffmpeg
			}
			return lend.NewCamDec(ff, sink, lend.TameFFmpeg, askKey, failed)
		},
	}
	if lend.HasCamFiles() {
		g.CamAdd = lend.AddCamera
	}
	return g
}

// onLend = satu pesan pengontrol untuk lender.
func (s *Session) onLend(data []byte) {
	l := s.H.lend
	if l == nil { // host SYSTEM: tidak pernah menyebut "mickam" (hostCaps)
		return
	}
	p := s.lend.Load()
	if p == nil {
		who := s.H.Ends().Whose(s.Sid)
		p = &lend.LendPeer{Who: func() string { return who }, View: s.Input.ViewOnly.Load, Dial: s.dialLend,
			Send: func(m map[string]any) { s.send(m) }}
		s.lend.Store(p)
	}
	l.Message(p, data)
	if s.gone.Load() { // ditutup di sela ini: Close mungkin belum melihat p
		l.Gone(p, false)
	}
}

// dialLend membuat sambungannya dengan server ICE sesi ini.
func (s *Session) dialLend(offer string, w lend.LendWires, answer func(sdp string)) (lend.LendLink, error) {
	was := s.Pc.GetConfiguration()
	c, err := lend.NewLendRTC(webrtc.Configuration{ICEServers: was.ICEServers, ICETransportPolicy: was.ICETransportPolicy}, network.FreshIfaces(),
		"mikrofon dan kamera "+s.Sid[:6], offer, w, answer)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// lendGone: sesi ini berakhir karena reason.
func (s *Session) lendGone(reason string) {
	if p := s.lend.Load(); p != nil {
		s.H.lend.Gone(p, proto.MayReturn(reason))
	}
}
