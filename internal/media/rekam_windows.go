package media

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/network"
	"fargrip/internal/winapi"
)

const (
	rekamRest      = 10 * time.Minute       // perekam yang gagal tidak dicoba lagi selama ini
	rekamFirst     = 4 * time.Second        // gambar pertamanya; lebih lama dari ini ffmpeg yang menggantikannya
	rekamKeyEvery  = 400 * time.Millisecond // gambar utuh yang diminta karena paket hilang, paling sering
	rekamProbeWait = 8 * time.Second
)

// rekamName memuat hash-nya: versi lama yang sedang jalan tidak perlu diganti, dan yang namanya cocok pasti yang dibawa exe ini.
func rekamName() string {
	if sum := strings.TrimSpace(rekamEmbeddedSHA); len(rekamEmbedded) > 0 && len(sum) == 64 {
		return "perekam-" + sum[:8] + ".exe"
	}
	return ""
}

// PlaceRekam memasang perekam yang dibawa exe ini di dir, dan membuang versi lamanya. "" = exe ini tidak membawanya.
func PlaceRekam(dir string) (string, error) {
	name := rekamName()
	if name == "" {
		return "", nil
	}
	p, err := unpackExe(rekamEmbedded, rekamEmbeddedSHA, dir, name)
	if err != nil {
		return "", err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "perekam-*"))
	for _, f := range old {
		if !strings.HasPrefix(filepath.Base(f), name) {
			os.Remove(f) // yang masih jalan menolak; giliran berikutnya
		}
	}
	return p, nil
}

// RekamBeside = perekam di samping exe ini, yang dipasang layanan di Program Files; "" bila tidak ada. Agen SYSTEM hanya memakai yang ini.
func RekamBeside() string {
	name := rekamName()
	if name == "" {
		return ""
	}
	p := filepath.Join(winapi.ExeDir(), name)
	if st, err := os.Stat(p); err != nil || st.Size() != gzipSize(rekamEmbedded) {
		return ""
	}
	return p
}

// FindRekam = perekam untuk aplikasi ini; "" = pakai ffmpeg. BD_PEREKAM: berkas lain ("0" = tanpa perekam), untuk pengembangan.
var FindRekam = sync.OnceValue(func() string {
	if p, ok := os.LookupEnv("BD_PEREKAM"); ok {
		if common.FileExists(p) {
			return p
		}
		return ""
	}
	if p := RekamBeside(); p != "" {
		return p
	}
	p, err := PlaceRekam(filepath.Join(config.AppDataDir(), "perekam"))
	if err != nil {
		log.Printf("perekam: %v (pakai ffmpeg)", err)
	}
	return p
})

// settledRekam = perekam yang dipakai mulai sekarang menggantikan p. Sesudah update, aplikasinya sudah jalan sebelum layanannya selesai memasang
// perekam di Program Files, dan hanya yang di sana yang didahulukan layanannya di kartu grafis (boostRekam).
func settledRekam(p string) string {
	if _, own := os.LookupEnv("BD_PEREKAM"); own {
		return p
	}
	if b := RekamBeside(); b != "" {
		return b
	}
	return p
}

// screenName = nama Windows layar nomor n, mis. \\.\DISPLAY1; perekam mencari kartu grafis layar itu sendiri.
func screenName(n int) string {
	l := winapi.ListMonitorsCached()
	if n < 0 || n >= len(l) {
		n = 0
	}
	if len(l) == 0 {
		return ""
	}
	return l[n].Name
}

// probeRekam: perekam sungguh bisa merekam layar ini dengan encoder enc.
func probeRekam(exe, enc string) error {
	cmd := exec.Command(exe, rekamArgs(enc, network.VideoSettings{BitrateKbps: 4000, FPS: 30}, screenName(0), true)...)
	winapi.HideWindow(cmd)
	in, err := cmd.StdinPipe() // tertutup = ia berhenti
	if err != nil {
		return err
	}
	defer in.Close()
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%v %s", err, lastLine(errb.String()))
		}
		return nil
	case <-time.After(rekamProbeWait):
		cmd.Process.Kill()
		return errors.New("timeout")
	}
}

// rekamCtl menulis perintah ke perekam yang sedang jalan, lewat goroutine sendiri: perekam yang macet tidak boleh menahan m.Mu.
type rekamCtl struct {
	lines chan string
	once  sync.Once
}

func newRekamCtl(w io.WriteCloser) *rekamCtl {
	c := &rekamCtl{lines: make(chan string, 32)}
	go func() {
		defer common.Guard("perintah perekam")
		defer w.Close()
		for l := range c.lines {
			if _, err := io.WriteString(w, l+"\n"); err != nil {
				for range c.lines { // sampai ditutup
				}
				return
			}
		}
	}()
	return c
}

func (c *rekamCtl) say(lines ...string) bool {
	for _, l := range lines {
		select {
		case c.lines <- l:
		default:
			return false
		}
	}
	return true
}

// end dipanggil dengan m.Mu dipegang, seperti say.
func (c *rekamCtl) end() {
	if c != nil {
		c.once.Do(func() { close(c.lines) })
	}
}

// readRekam membaca aliran perekam sampai putus.
func (m *Media) readRekam(gen int64, r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		h, err := readRekamHead(br)
		if err != nil {
			if errors.Is(err, errRekamHead) {
				log.Printf("video: %v", err)
			}
			return
		}
		au := make([]byte, h.Size)
		if _, err := io.ReadFull(br, au); err != nil {
			return
		}
		at := qpcTime(h.Done)
		if h.Fresh {
			at = qpcTime(h.Shown)
		}
		if !m.picture(gen, au, h.Key, at, 0, &h) {
			return
		}
	}
}
