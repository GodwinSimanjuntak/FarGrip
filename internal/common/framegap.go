package common

import (
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// FrameGap = durasi frame video untuk timestamp RTP dari jeda waktu nyata sejak frame sebelumnya: frame pertama
// encoder baru (restart untuk keyframe / bitrate) atau capture yang tertahan (mis. pergantian ke layar UAC), yang
// jedanya bisa beberapa detik dan harus tetap sebesar itu: bila dipotong, browser mengira frame itu terlambat dan
// menambah buffer. Tanpa frame sebelumnya: 16 ms; maks 1 menit.
func FrameGap(last, now time.Time) time.Duration {
	d := now.Sub(last)
	switch {
	case last.IsZero() || d <= 0:
		return 16 * time.Millisecond
	case d > time.Minute:
		return time.Minute
	}
	return d
}

// WriteFrame mengirim satu frame yang datang gap setelah frame sebelumnya. Durasi di media.Sample berarti "lama tampil
// frame INI": pion baru memajukan timestamp sesudah paketnya dibuat. Jeda ke frame berikutnya belum diketahui saat frame
// dikirim, jadi timestamp-nya dimajukan dulu dengan sampel kosong (tidak ada paket yang terkirim). Tanpa ini timestamp
// tiap frame tertinggal satu jeda: tidak terlihat di FPS tetap, tapi di mode Mulus (frame yang sama dilewati) frame pertama
// setelah layar diam dicap nyaris bersamaan dengan frame sebelumnya, dan penerima mengira jaringannya tersendat.
func WriteFrame(t *webrtc.TrackLocalStaticSample, au []byte, gap time.Duration) error {
	if err := t.WriteSample(media.Sample{Duration: gap}); err != nil {
		return err
	}
	return t.WriteSample(media.Sample{Data: au})
}
