//go:build windows

package main

// Unduh ffmpeg ke %LOCALAPPDATA%\FarGrip\ffmpeg saat PC belum punya ffmpeg.
// HANYA zip versi patokan dari rilis GitHub Gyan (build "essentials" yang sama dengan gyan.dev) dengan hash ffmpegZipSHA256 yang
// diterima. Tanpa hash itu (dikosongkan saat build) sumbernya berurutan, masing-masing 2x coba: versi patokan, rilis terbaru Gyan,
// gyan.dev langsung, lalu build GPL BtbN; semuanya build Windows yang ditautkan ffmpeg.org, lewat HTTPS.

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ffmpegPinnedVersion = versi ffmpeg yang dipakai lebih dulu (bisa diganti saat build).
var ffmpegPinnedVersion = "8.1.2"

// ffmpegZipSHA256 = SHA-256 zip versi patokan (heksadesimal, huruf kecil); dibaca juga build.sh. Ikut diganti bersama versinya.
// Layanan menjalankan ffmpeg sebagai SYSTEM, jadi zip lain tidak pernah dipakai (KAM-20); kosong = zip mana pun diterima.
var ffmpegZipSHA256 = "db580001caa24ac104c8cb856cd113a87b0a443f7bdf47d8c12b1d740584a2ec"

func ffmpegPinnedURL() string {
	v := ffmpegPinnedVersion
	return "https://github.com/GyanD/codexffmpeg/releases/download/" + v + "/ffmpeg-" + v + "-essentials_build.zip"
}

var ffmpegFallbackURLs = []string{
	"https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip",
	"https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip",
}

var dlClient = &http.Client{Timeout: 30 * time.Minute}

func httpGet(url string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", appName+"/1.0")
	return dlClient.Do(req)
}

// gyanGitHubZip mencari aset *essentials_build.zip di rilis terbaru GyanD/codexffmpeg.
func gyanGitHubZip() string {
	resp, err := httpGet("https://api.github.com/repos/GyanD/codexffmpeg/releases/latest")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var rel struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&rel) != nil {
		return ""
	}
	for _, a := range rel.Assets {
		if strings.HasSuffix(a.Name, "essentials_build.zip") {
			return a.URL
		}
	}
	return ""
}

func ffmpegSources() []string {
	out := []string{ffmpegPinnedURL()}
	if ffmpegZipSHA256 != "" {
		return out // hash dipatok: hanya zip yang hash-nya diketahui
	}
	if u := gyanGitHubZip(); u != "" && u != out[0] {
		out = append(out, u)
	}
	return append(out, ffmpegFallbackURLs...)
}

type dlState struct {
	State string `json:"state"` // ok | missing | downloading | error
	Pct   int    `json:"pct"`
	Err   string `json:"err,omitempty"`
}

var (
	embedOnce sync.Once
	embedPath string
)

// embeddedFFmpeg: exe portable membawa ffmpeg sendiri (ffembed.go); dibongkar sekali ke %LOCALAPPDATA%\FarGrip\ffmpeg.
// "" bila exe ini tidak membawanya atau pembongkaran gagal (lalu dicari di tempat lain, atau diunduh).
func embeddedFFmpeg() string {
	if !hasEmbeddedFFmpeg() {
		return ""
	}
	embedOnce.Do(func() {
		t := time.Now()
		p, err := extractFFmpeg(ffmpegEmbedded, ffmpegEmbeddedSHA, filepath.Join(appDataDir(), "ffmpeg"))
		if err != nil {
			log.Printf("ffmpeg bawaan exe: %v", err)
			return
		}
		log.Printf("ffmpeg bawaan exe siap: %s (%v)", p, time.Since(t).Round(time.Millisecond))
		embedPath = p
	})
	return embedPath
}

func (h *Host) ffmpegStatus() dlState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.media != nil {
		return dlState{State: "ok", Pct: 100}
	}
	if h.dl.State == "" {
		return dlState{State: "missing"}
	}
	return h.dl
}

func (h *Host) startFFmpegDownload() {
	h.mu.Lock()
	if h.media != nil || h.dl.State == "downloading" {
		h.mu.Unlock()
		return
	}
	h.dl = dlState{State: "downloading"}
	h.mu.Unlock()
	go func() {
		dir := filepath.Join(appDataDir(), "ffmpeg")
		var err error
		if hasEmbeddedFFmpeg() { // exe portable: bongkar lagi salinan bawaan (mis. gagal saat mulai karena disk penuh)
			_, err = extractFFmpeg(ffmpegEmbedded, ffmpegEmbeddedSHA, dir)
		}
		if err != nil || !hasEmbeddedFFmpeg() {
			err = downloadFFmpeg(dir, func(p int) {
				h.mu.Lock()
				h.dl.Pct = p
				h.mu.Unlock()
			})
		}
		if err == nil {
			h.initMedia()
			if m, _ := h.avail(); m == nil {
				err = fmt.Errorf("ffmpeg terunduh tapi encoder tidak jalan (cek log)")
			}
		}
		h.mu.Lock()
		if err != nil {
			log.Printf("unduh ffmpeg gagal: %v", err)
			h.dl = dlState{State: "error", Err: err.Error()}
		} else {
			h.dl = dlState{State: "ok", Pct: 100}
		}
		h.mu.Unlock()
	}()
}

type progressReader struct {
	r     io.Reader
	n, of int64
	cb    func(int)
	last  int
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.of <= 0 { // ukuran tidak diketahui: perkiraan ~100 MB, berhenti di 95% sampai selesai
		if pct := int(min(95, p.n*100/(100<<20))); pct != p.last {
			p.last = pct
			p.cb(pct)
		}
	} else {
		if pct := int(p.n * 100 / p.of); pct != p.last {
			p.last = pct
			p.cb(pct)
		}
	}
	return n, err
}

// downloadFFmpeg mencoba semua sumber (masing-masing 2x) sampai ffmpeg.exe ada di dir.
func downloadFFmpeg(dir string, progress func(int)) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var errs []string
	for _, u := range ffmpegSources() {
		for try := 1; try <= 2; try++ {
			progress(0)
			err := fetchFFmpegZip(u, dir, progress)
			if err == nil {
				log.Printf("ffmpeg terunduh dari %s", u)
				return nil
			}
			log.Printf("unduh ffmpeg dari %s (percobaan %d): %v", u, try, err)
			errs = append(errs, err.Error())
			time.Sleep(2 * time.Second)
		}
	}
	return errors.New("semua sumber gagal (" + errs[len(errs)-1] + ")")
}

func fetchFFmpegZip(url, dir string, progress func(int)) error {
	zipPath := filepath.Join(dir, "ffmpeg.zip.part")
	defer os.Remove(zipPath)
	resp, err := httpGet(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("server membalas %s", resp.Status)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), &progressReader{r: resp.Body, of: resp.ContentLength, cb: progress})
	f.Close()
	if err != nil {
		return err
	}
	if ffmpegZipSHA256 != "" && url == ffmpegPinnedURL() {
		if got := hex.EncodeToString(sum.Sum(nil)); !strings.EqualFold(got, ffmpegZipSHA256) {
			return fmt.Errorf("hash zip ffmpeg tidak cocok (%s), file dibuang", got[:12])
		}
	}
	log.Printf("zip ffmpeg dari %s, sha256 %x", url, sum.Sum(nil))
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if !strings.HasSuffix(strings.ToLower(zf.Name), "/bin/ffmpeg.exe") {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		tmp := filepath.Join(dir, "ffmpeg.exe.part")
		out, err := os.Create(tmp)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
		return os.Rename(tmp, filepath.Join(dir, "ffmpeg.exe"))
	}
	return fmt.Errorf("ffmpeg.exe tidak ada di dalam zip")
}
