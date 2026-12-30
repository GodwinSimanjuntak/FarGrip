package service

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/input"

	"golang.org/x/sys/windows"
)

func TestStartOnDesktop(t *testing.T) {
	cmd := os.Getenv("SystemRoot") + `\System32\cmd.exe`
	proc, out, err := startOnDesktop(cmd, []string{"/c", "echo", "halo-agen"}, "Default")
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(proc)
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(out); done <- string(b) }()
	select {
	case s := <-done:
		if !strings.Contains(s, "halo-agen") {
			t.Fatalf("keluaran tak terduga: %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
}

func TestAgentFFArgsClamp(t *testing.T) {
	// cadangan GDI: ringan (maks 30 fps, lebar 1280), tanpa kursor di gambar kecuali diminta
	a := strings.Join(agentFFArgs(agent.AgentHello{FPS: 9999, Bitrate: -5, MaxW: 99999}, agentMode{}, 0), " ")
	for _, want := range []string{"-framerate 30", "-draw_mouse 0", "-b:v 500k", "-maxrate 500k", "-bufsize 33k", "-g 9000", "min(1280,iw)", "zerolatency"} {
		if !strings.Contains(a, want) {
			t.Errorf("argumen GDI tidak memuat %q: %s", want, a)
		}
	}
	if strings.Contains(a, "sliced-threads=0") {
		t.Error("sliced-threads=0 menahan frame (menambah delay)")
	}
	if strings.Contains(a, "lavfi") || strings.Contains(a, "-i desktop -i") {
		t.Error("argumen tidak boleh berisi masukan lain")
	}
	if a := strings.Join(agentFFArgs(agent.AgentHello{FPS: 20, Bitrate: 4000, Cursor: true}, agentMode{}, 0), " "); !strings.Contains(a, "-draw_mouse 1") {
		t.Errorf("kursor diminta tapi tidak digambar: %s", a)
	}
	// DXGI: pipeline sama dengan host, di monitor yang diminta, tanpa kursor; angka tetap dibatasi
	d := strings.Join(agentFFArgs(agent.AgentHello{FPS: 9999, Bitrate: 999999, MaxW: 99999}, agentMode{dda: true, enc: "h264_nvenc"}, 1), " ")
	for _, want := range []string{"ddagrab=output_idx=1:framerate=60:draw_mouse=0", "-c:v h264_nvenc", "-b:v 100000k", "scale_d3d11=w=7680"} {
		if !strings.Contains(d, want) {
			t.Errorf("argumen DXGI tidak memuat %q: %s", want, d)
		}
	}
	if d := strings.Join(agentFFArgs(agent.AgentHello{FPS: 60, Bitrate: 8000, Cursor: true}, agentMode{dda: true, enc: "libx264"}, 0), " "); !strings.Contains(d, "draw_mouse=1") || !strings.Contains(d, "hwdownload") {
		t.Errorf("DXGI + x264 dengan kursor: %s", d)
	}
	// perlakuan Mulus: VBV sebesar di 30 fps, juga di FPS yang lebih tinggi; tanpa itu mengikuti FPS seperti di host
	for _, x := range []struct {
		fps    int
		smooth bool
		want   string
	}{{30, true, "-bufsize 133k"}, {60, true, "-bufsize 133k"}, {120, true, "-bufsize 133k"}, {60, false, "-bufsize 66k"}} {
		d := strings.Join(agentFFArgs(agent.AgentHello{FPS: x.fps, Bitrate: 2000, Smooth: x.smooth}, agentMode{dda: true, enc: "libx264"}, 0), " ")
		if !strings.Contains(d, x.want+" ") || strings.Contains(d, "mpdecimate") {
			t.Errorf("DXGI %d fps, Mulus %v: harusnya %s: %s", x.fps, x.smooth, x.want, d)
		}
	}
}

// Urutan cara tangkap agen: encoder host (bila dikenal) lewat DXGI, DXGI + x264, lalu GDI; yang terakhir berhasil
// di desktop itu dicoba duluan.
func TestAgentModes(t *testing.T) {
	str := func(ms []agentMode) string {
		var p []string
		for _, m := range ms {
			p = append(p, m.String())
		}
		return strings.Join(p, " | ")
	}
	agentOK.Delete("UjiDesk")
	if got := str(agentModes("h264_nvenc", "UjiDesk")); got != "DXGI + h264_nvenc | DXGI + libx264 | GDI + libx264" {
		t.Errorf("encoder GPU: %s", got)
	}
	for _, enc := range []string{"libx264", "", "ffmpeg -i evil", "libx264 (agen SYSTEM)"} {
		if got := str(agentModes(enc, "UjiDesk")); got != "DXGI + libx264 | GDI + libx264" {
			t.Errorf("encoder %q: %s", enc, got)
		}
	}
	agentOK.Store("UjiDesk", agentMode{})
	defer agentOK.Delete("UjiDesk")
	if got := str(agentModes("h264_qsv", "UjiDesk")); got != "GDI + libx264 | DXGI + h264_qsv | DXGI + libx264" {
		t.Errorf("yang terakhir berhasil harus dicoba duluan: %s", got)
	}
	// cara cadangan yang dipakai hanya karena layarnya mati tidak diingat
	agentOK.Delete("UjiDesk")
	if agentKeep("UjiDesk", agentMode{}, true); !agentModes("", "UjiDesk")[0].dda {
		t.Error("GDI diingat padahal layarnya mati")
	}
	if agentKeep("UjiDesk", agentMode{}, false); agentModes("", "UjiDesk")[0].dda {
		t.Error("GDI tidak diingat padahal DXGI ditolak")
	}
}

func TestIsCAD(t *testing.T) {
	if !input.IsCAD([]string{"ControlLeft", "AltLeft", "Delete"}) || input.IsCAD([]string{"ControlLeft", "Delete"}) {
		t.Fatal("isCAD salah")
	}
}

func TestInputDeskName(t *testing.T) {
	if n := inputDeskName(); n != "Default" {
		t.Logf("desktop input: %q (bukan Default; normal bila layar sedang terkunci)", n)
	}
	if agent.OnSecureDesktop() && inputDeskName() == "Default" {
		t.Fatal("deteksi desktop aman tidak konsisten")
	}
}
