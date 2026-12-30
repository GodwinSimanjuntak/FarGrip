package host

import (
	"fmt"
	"log"
	"path/filepath"

	"fargrip/internal/config"
	"fargrip/internal/media"
)

func (h *Host) ffmpegStatus() media.DlState {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.media != nil {
		return media.DlState{State: "ok", Pct: 100}
	}
	if h.dl.State == "" {
		return media.DlState{State: "missing"}
	}
	return h.dl
}

func (h *Host) startFFmpegDownload() {
	h.Mu.Lock()
	if h.media != nil || h.dl.State == "downloading" {
		h.Mu.Unlock()
		return
	}
	h.dl = media.DlState{State: "downloading"}
	h.Mu.Unlock()
	go func() {
		dir := filepath.Join(config.AppDataDir(), "ffmpeg")
		var err error
		if media.HasEmbeddedFFmpeg() { // exe portable: bongkar lagi salinan bawaan (mis. gagal saat mulai karena disk penuh)
			_, err = media.ExtractFFmpeg(media.FfmpegEmbedded, media.FfmpegEmbeddedSHA, dir)
		}
		if err != nil || !media.HasEmbeddedFFmpeg() {
			err = media.DownloadFFmpeg(dir, func(p int) {
				h.Mu.Lock()
				h.dl.Pct = p
				h.Mu.Unlock()
			})
		}
		if err == nil {
			h.initMedia()
			if m, _ := h.avail(); m == nil {
				err = fmt.Errorf("ffmpeg terunduh tapi encoder tidak jalan (cek log)")
			}
		}
		h.Mu.Lock()
		if err != nil {
			log.Printf("unduh ffmpeg gagal: %v", err)
			h.dl = media.DlState{State: "error", Err: err.Error()}
		} else {
			h.dl = media.DlState{State: "ok", Pct: 100}
		}
		h.Mu.Unlock()
	}()
}
