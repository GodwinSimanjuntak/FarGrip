package service

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
)

// Dari ffmpeg agen sampai ke pengontrol: DXGI ditolak, cara cadangannya jalan, gambarnya utuh, dan fps yang dilaporkan ikut.
func TestAgentStreamToMedia(t *testing.T) {
	if inputDeskName() == "" {
		t.Skip("desktop input tidak terbaca di mesin ini")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ff := filepath.Join(filepath.Dir(exe), "ffmpeg.exe")
	if common.FileExists(ff) {
		t.Skip("sudah ada ffmpeg.exe di samping berkas tes")
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ff, b, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func() { // prosesnya baru saja dihentikan: Windows bisa masih menahannya sebentar
		for i := 0; os.Remove(ff) != nil && i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}()
	defer agentOK.Delete(inputDeskName())
	m, _ := fakeMedia(t, "gdi")
	m.SecureOn, m.AgentOnly, m.Src.Agent, m.Users = true, true, true, 1
	for _, head := range []bool{true, false} {
		m.Src.Gdi = false
		out := &onceWriter{}
		agentVideo(bufio.NewReader(strings.NewReader("")), out, agent.AgentHello{FPS: 60, Bitrate: 4000, Head: head, Fails: 2})
		if out.b == nil {
			t.Fatal("agen tidak mengirim apa pun")
		}
		n := m.Frames.Load()
		m.ReadAgent(m.Gen.Load(), bytes.NewReader(out.b))
		want := 60
		if head {
			want = 30
		}
		if msg := m.SrcMsg("a", 30); m.Frames.Load() != n+1 || msg["want"] != want {
			t.Errorf("minta baris cara tangkap %v: %d gambar, %v, harusnya %d fps", head, m.Frames.Load()-n, msg, want)
		}
	}
}

// onceWriter menyimpan kiriman pertama, lalu menolak: agentVideo selesai.
type onceWriter struct{ b []byte }

func (w *onceWriter) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	return 0, io.ErrClosedPipe
}
