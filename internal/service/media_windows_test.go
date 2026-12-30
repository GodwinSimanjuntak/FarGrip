package service

import (
	"strings"
	"testing"

	"fargrip/internal/agent"
	"fargrip/internal/media"
	"fargrip/internal/network"
)

// Frame tetap tiap 1/fps detik, juga saat layar diam: ddagrab tidak boleh diberi dup_frames=0. Frame tepat saat scroll
// berhenti dikodekan dengan jatah VBV kecil (teks dobel, kotak abu-abu); frame diam berikutnya yang memperhalusnya.
// Dengan dup_frames=0 frame itu tidak pernah datang dan gambar rusak menetap (diukur dengan x264: ±22 dB terus,
// dibanding ±37 dB 0,3 detik kemudian dengan fps tetap).
func TestMediaArgsCFR(t *testing.T) {
	s := network.VideoSettings{FPS: 60, BitrateKbps: 10000}
	for _, enc := range []string{"h264_nvenc", "h264_qsv", "h264_amf", "libx264"} {
		for _, probe := range []bool{false, true} {
			a := strings.Join((&media.Media{}).Args(enc, s, probe), " ")
			if !strings.Contains(a, "ddagrab=output_idx=0:framerate=60:draw_mouse=0") {
				t.Errorf("%s: ddagrab berubah: %s", enc, a)
			}
			if strings.Contains(a, "dup_frames") || strings.Contains(a, " -r ") || strings.Contains(a, "fps_mode") {
				t.Errorf("%s (uji %v): frame layar diam dibuang, gambar tidak pernah diperhalus: %s", enc, probe, a)
			}
		}
	}
	if a := strings.Join(agentFFArgs(agent.AgentHello{FPS: 60, Bitrate: 8000}, agentMode{dda: true, enc: "h264_nvenc"}, 0), " "); strings.Contains(a, "dup_frames") {
		t.Errorf("agen layar kunci harus fps tetap: %s", a)
	}
}
