//go:build windows

package main

// Pipeline video: ffmpeg (ddagrab = DXGI Desktop Duplication) -> encoder GPU -> FLV di stdout.
// FLV dipakai karena tiap frame punya panjang eksplisit, jadi frame bisa langsung dikirim
// tanpa menunggu frame berikutnya (latensi minimum). Frame diubah ke Annex-B lalu dikirim
// ke track WebRTC.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

type Media struct {
	ffmpeg  string
	encoder string
	Video   *webrtc.TrackLocalStaticSample

	mu        sync.Mutex
	cmd       *exec.Cmd
	gen       atomic.Int64
	prev      *pastEncoder    // yang sedang digantikan: gambarnya terus dikirim sampai penggantinya mengirim gambar pertamanya
	single    time.Time       // sampai saat ini dua encoder tidak dijalankan bersamaan (aloneLocked)
	ease      bool            // batas yang sedang dipasang boleh menunggu encoder barunya siap (EaseNetCap)
	settings  VideoSettings   // pilihan pengguna; BitrateKbps 0 = Otomatis
	lan       map[string]bool // jalur tiap sesi yang sudah tersambung (true = LAN), untuk bitrate Otomatis
	relay     map[string]bool // sesi yang sama: true = lewat relay, yang bitrate-nya dibatasi relayCeil
	deaf      map[string]bool // sesi yang pengontrolnya tidak melaporkan nasib paketnya: tanpa flowCtl
	apart     map[string]bool // jalur dekat yang bukan jaringan yang sama
	phone     map[string]bool // pengontrolnya HP
	caps      map[string]int  // batas bitrate dari kondisi jaringan, per sesi (kbps); lihat ratectl.go
	spares    map[string]int  // VideoSettings.Spares, per sesi; berganti bersama batasnya
	run       VideoSettings   // pengaturan encoder yang sedang jalan (effLocked saat dimulai), dan dari mana gambarnya
	src       videoSource
	refused   int // bitrate terendah yang ditolak encodernya (kbps); 0 = tidak ada. Lihat refuseLocked
	users     int
	startedAt time.Time
	revivedAt time.Time // Revive terakhir
	lastWrite time.Time

	grab    grabCount // frame yang ditangkap, untuk menilai apakah PC ini sanggup
	thinned bool      // frame yang sama dibuang sebelum encoder (idleFilter), jadi grab diisi dari stderr ffmpeg
	heavy   bool      // pernah tidak sanggup karena bitrate-nya (tooHeavy)
	pace    paceCtl
	paced   time.Time // terakhir kali dinilai

	frames  atomic.Int64
	bytes   atomic.Int64
	lastKey atomic.Int64 // unix nano keyframe terakhir yang dikirim
	fails   int          // berturut-turut dimulai tanpa mendapat gambar (untuk jeda coba lagi)
	slow    int          // di antaranya yang perekamnya sungguh jalan (untuk firstPictureLimit); agen yang belum ada tidak dihitung
	live    bool         // encoder yang sekarang sudah mengirim gambar
	blind   time.Time    // sejak kapan tidak ada gambar baru; nol selama ada, atau tidak ada penonton

	secureOn  bool      // layar kunci / UAC: video diambil lewat agen SYSTEM
	agentOnly bool      // host SYSTEM: video SELALU dari agen (tidak ada desktop pengguna untuk ddagrab)
	extClose  io.Closer // aliran dari agen yang sedang dibaca
}

// pastEncoder = encoder yang sedang digantikan. moved = saat gambarnya pertama kali terbukti bergerak padahal penggantinya sudah jalan
// selama overlapWait; nol = belum pernah.
type pastEncoder struct {
	gen   int64
	cmd   *exec.Cmd
	run   VideoSettings
	moved time.Time
}

const (
	singleFor    = 10 * time.Minute
	stillPicture = 2000 // byte: gambar layar yang diam nyaris kosong, jauh di bawah ini
)

// overlapWait = selama ini sesudah layarnya bergerak encoder baru seharusnya sudah mengirim gambar pertamanya. Di layar yang diam ia
// ditunggu tanpa batas: yang lama toh masih mengirim, dan tanpa gambar baru tidak ada bukti bahwa penggantinya macet.
// Variabel hanya untuk tes.
var overlapWait = 3 * time.Second

var encoderOrder = []string{"h264_qsv", "h264_nvenc", "h264_amf", "libx264"}

func findFFmpeg(flagPath string) string {
	if flagPath != "" {
		return flagPath
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "ffmpeg.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	// exe portable: ffmpeg bawaan exe, dibongkar sekali ke folder data aplikasi; diutamakan dari ffmpeg di PATH
	// (bisa versi lama tanpa ddagrab)
	if p := embeddedFFmpeg(); p != "" {
		return p
	}
	if p := filepath.Join(appDataDir(), "ffmpeg", "ffmpeg.exe"); fileExists(p) {
		return p
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// appDataDir = %LOCALAPPDATA%\FarGrip (data aplikasi: ffmpeg, webview, log).
func appDataDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, localDir)
}

func hideConsole(cmd *exec.Cmd) { hideWindow(cmd) }

// packSlices: potongan kecil libx264 digabung dalam satu paket.
var packSlices = webrtc.WithPayloader(func(webrtc.RTPCodecCapability) (rtp.Payloader, error) { return &packPayloader{}, nil })

func NewMedia(ffmpeg, encoder string) (*Media, error) {
	if ffmpeg == "" {
		return nil, fmt.Errorf("ffmpeg.exe tidak ditemukan (taruh di sebelah fargrip.exe atau pakai -ffmpeg)")
	}
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: h264FmtpHigh,
	}, "video", appName, packSlices)
	if err != nil {
		return nil, err
	}
	m := &Media{
		ffmpeg:   ffmpeg,
		Video:    track,
		settings: startVideo(),
	}
	if encoder == "" || encoder == "auto" {
		if encoder, err = m.pick(); err != nil {
			return nil, err
		}
	}
	m.encoder = encoder
	return m, nil
}

// pick menguji encoder satu per satu; yang pertama jalan dipakai.
func (m *Media) pick() (string, error) {
	for _, e := range encoderOrder {
		t := time.Now()
		if err := m.probe(e); err != nil {
			log.Printf("encoder %s tidak tersedia: %v", e, err)
			continue
		}
		log.Printf("encoder dipilih: %s (uji %v)", e, time.Since(t).Round(time.Millisecond))
		return e, nil
	}
	return "", fmt.Errorf("tidak ada encoder video yang jalan")
}

// Repick memilih encoder-nya sekali lagi; true = berganti.
func (m *Media) Repick() bool {
	enc, err := m.pick()
	if err != nil {
		log.Printf("video: %v, tetap %s", err, m.Encoder())
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if enc == m.encoder {
		return false
	}
	m.encoder = enc
	if m.users > 0 {
		m.startLocked()
	}
	return true
}

func (m *Media) Encoder() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.encoder
}

// NewAgentMedia = sumber video untuk host SYSTEM (akses tanpa pengawasan): selalu lewat agen SYSTEM
// (DXGI + x264 pada desktop input aktif, termasuk layar login; GDI bila DXGI ditolak).
func NewAgentMedia() (*Media, error) {
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: h264FmtpHigh,
	}, "video", appName, packSlices)
	if err != nil {
		return nil, err
	}
	return &Media{Video: track, encoder: "libx264 (agen SYSTEM)", secureOn: true, agentOnly: true,
		settings: startVideo()}, nil
}

func (m *Media) probe(enc string) error {
	args := m.args(enc, VideoSettings{BitrateKbps: 4000, FPS: 30, Monitor: 0}, true)
	cmd := exec.Command(m.ffmpeg, args...)
	hideWindow(cmd)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%v %s", err, lastLine(errb.String()))
		}
		return nil
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		return fmt.Errorf("timeout")
	}
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func (m *Media) args(enc string, s VideoSettings, probe bool) []string {
	draw := 0
	if s.DrawCursor {
		draw = 1
	}
	// Frame tetap tiap 1/fps detik, juga saat layar diam (ddagrab dup_frames=1, bawaan). Jangan dup_frames=0:
	// frame yang ditulis tepat saat scroll / geser jendela berhenti dikodekan dengan jatah VBV kecil di bawah (teks
	// dobel, kotak abu-abu), dan frame-frame diam berikutnya yang memperhalusnya sampai tajam (±0,3 detik). Tanpa
	// frame berikutnya gambar rusak itu menetap sampai layar berubah lagi. Frame layar diam hampir kosong (puluhan kbps).
	grab := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=%d", s.Monitor, s.FPS, draw)
	b := s.BitrateKbps
	// Tanpa keyframe berkala (GOP 5 menit): keyframe besar tiap beberapa detik membuat lonjakan data yang
	// memicu paket hilang di jalur internet. Keyframe hanya dibuat saat perlu (penonton baru / pemulihan),
	// dengan restart encoder.
	gop := fmt.Sprint(s.FPS * 300)
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	a = append(a, "-init_hw_device", "d3d11va=dx")
	switch enc {
	case "h264_qsv":
		a = append(a, "-init_hw_device", "qsv=qs@dx", "-filter_hw_device", "dx")
		f := grab + ",hwmap=derive_device=qsv,format=qsv"
		if s.MaxWidth > 0 {
			f += fmt.Sprintf(",vpp_qsv=w=%d:h=-1", s.MaxWidth)
		}
		a = append(a, "-filter_complex", f,
			"-c:v", "h264_qsv", "-preset", "veryfast", "-low_power", "1", "-look_ahead", "0",
			"-async_depth", "1", "-bf", "0", "-g", gop)
	case "h264_nvenc", "h264_amf":
		a = append(a, "-filter_hw_device", "dx")
		f := grab
		if s.MaxWidth > 0 {
			f += fmt.Sprintf(",scale_d3d11=w=%d:h=-2", s.MaxWidth)
		}
		a = append(a, "-filter_complex", f, "-c:v", enc, "-bf", "0", "-g", gop, "-rc", "cbr")
		if enc == "h264_nvenc" {
			a = append(a, "-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-delay", "0")
		} else {
			// Tanpa -async_depth 1 h264_amf ditanya sekali saja sesudah tiap frame, selama 1 ms, dan gambarnya baru diambil begitu
			// frame berikutnya masuk: satu frame lebih lambat dari dua encoder lainnya (ff_amf_receive_packet, ffmpeg 8.1.2). Karena
			// gambarnya sekarang ditunggu, tiap frame harus menghasilkan gambar: -frame_skipping 0.
			a = append(a, "-usage", "ultralowlatency", "-quality", "speed", "-async_depth", "1", "-frame_skipping", "0")
		}
	default: // libx264 (CPU). Sliced threads bawaan "zerolatency" dipakai: frame threads menahan frame (delay).
		a = append(a, "-filter_hw_device", "dx")
		f := grab + ",hwdownload,format=bgra"
		preset := "ultrafast"
		if s.Mode == modeSmooth {
			// layar diam: 1 frame per detik; frame yang berubah langsung dikirim. Preset lebih rapi karena bitrate-nya kecil.
			f += ",format=yuv420p,"
			if s.LongTail { // mode Otomatis: JudgePace perlu tahu berapa yang ditangkap
				f += grabFilter + ","
			}
			f += idleFilter(s.FPS, tailFrames(s))
			preset = "superfast"
			a = append(a, "-fps_mode", "vfr")
		}
		if s.MaxWidth > 0 {
			f += fmt.Sprintf(",scale=%d:-2", s.MaxWidth)
		}
		a = append(a, "-filter_complex", f, "-pix_fmt", "yuv420p",
			"-c:v", "libx264", "-preset", preset, "-tune", "zerolatency",
			"-x264-params", "rc-lookahead=0:sync-lookahead=0",
			"-bf", "0", "-g", gop)
	}
	// VBV ~2 frame (CBR): ukuran tiap frame, termasuk keyframe, dibatasi sejak di encoder, jadi tidak ada
	// semburan ratusan KB sekaligus. Sama dengan cara layanan game streaming.
	a = append(a, "-b:v", fmt.Sprintf("%dk", b), "-maxrate", fmt.Sprintf("%dk", b),
		"-bufsize", fmt.Sprintf("%dk", s.vbv()), "-an")
	if probe {
		return append(a, "-t", "0.5", "-f", "null", "-")
	}
	return append(a, "-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1")
}

func (m *Media) Settings() VideoSettings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

// Apply mengganti pengaturan. Batas bitrate tiap sesi untuk pilihan baru itu dihitung sekarang juga (rateLoop baru menyusul
// sampai sedetik kemudian), jadi satu pilihan merestart encoder paling banyak sekali, dan tidak sama sekali bila yang dipakainya
// tetap sama.
func (m *Media) Apply(s VideoSettings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validMode(s.Mode) {
		s.Mode = m.settings.Mode
	}
	if !validBitrate(s.BitrateKbps) { // 0 (Otomatis) atau 1–500 Mbps
		s.BitrateKbps = m.settings.BitrateKbps
	}
	if s.FPS < 10 || s.FPS > 240 {
		s.FPS = m.settings.FPS
	}
	if s.Monitor != m.settings.Monitor && (s.Monitor < 0 || s.Monitor >= len(listMonitors())) { // yang tidak diganti bisa sedang tidak ada (effLocked)
		s.Monitor = 0
	}
	switch { // lebar maksimum: 0 = asli; selain itu 320..7680 dan genap (syarat yuv420p)
	case s.MaxWidth <= 0 || s.MaxWidth > 7680:
		s.MaxWidth = 0
	case s.MaxWidth < 320:
		s.MaxWidth = 320
	default:
		s.MaxWidth &^= 1
	}
	if s == m.settings {
		return
	}
	m.pace, m.heavy = paceCtl{}, false
	for sid, kbps := range m.caps {
		m.caps[sid] = pickedKbps(m.settings, s, m.sessPathLocked(sid, s, m.lan[sid], m.apart[sid], m.relay[sid], !m.deaf[sid]), kbps)
	}
	if s.BitrateKbps != m.settings.BitrateKbps { // dipilih lagi: yang tadi ditolak boleh dicoba sekali lagi
		m.refused = 0
	}
	m.settings = s
	if m.users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// screenSize = ukuran layar nomor n; 1080p bila tidak diketahui.
func screenSize(n int) (w, h int) {
	if l := listMonitorsCached(); n >= 0 && n < len(l) && l[n].W > 0 && l[n].H > 0 {
		return int(l[n].W), int(l[n].H)
	}
	return 1920, 1080
}

// NetCap = batas bitrate sesi sid sekarang; 0 = tidak ada.
func (m *Media) NetCap(sid string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.caps[sid]
}

// SessPath = yang menentukan pengatur bitrate sesi sid dengan pilihan set.
func (m *Media) SessPath(sid string, set VideoSettings, near, apart, relay, able bool) sessPath {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessPathLocked(sid, set, near, apart, relay, able)
}

func (m *Media) sessPathLocked(sid string, set VideoSettings, near, apart, relay, able bool) sessPath {
	w, h := screenSize(set.Monitor)
	return sessPath{near: near, apart: apart, relay: relay, able: able, phone: m.phone[sid], w: w, h: h, cpu: cpuEncoder(m.encoder), heavy: m.heavy, agent: m.agentOnly}
}

// Phone: pengontrol sesi ini HP.
func (m *Media) Phone(sid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.phone == nil {
		m.phone = map[string]bool{}
	}
	m.phone[sid] = true
}

// lanLocked = sesi mana yang bitrate-nya memakai perlakuan LAN di mode yang sekarang.
func (m *Media) lanLocked() map[string]bool {
	lan := make(map[string]bool, len(m.lan))
	for sid, near := range m.lan {
		lan[sid] = lanRate(m.settings.Mode, near, m.apart[sid], !m.deaf[sid])
	}
	return lan
}

// NoReports: bitrate sesi sid tidak diatur flowCtl, juga di mode Otomatis.
func (m *Media) NoReports(sid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.lan[sid]; ok {
		m.deaf[sid] = true
	}
}

// staleLocked: encoder yang sedang jalan tidak lagi sesuai dengan pengaturan yang berlaku.
func (m *Media) staleLocked() bool {
	src := m.src
	src.gpu = m.encoder != "libx264"
	return src.stale(m.run, m.effLocked())
}

func (m *Media) AddUser() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users++
	if m.users == 1 {
		m.startLocked()
	}
}

func (m *Media) RemoveUser() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users--
	if m.users <= 0 {
		m.users = 0
		m.stopLocked()
		m.fails, m.slow, m.blind, m.heavy = 0, 0, time.Time{}, false
		log.Printf("encoder berhenti (tidak ada penonton)")
	}
}

// RequestKeyframe: ffmpeg tidak bisa dipaksa IDR dari luar, jadi encoder direstart (frame pertama selalu IDR). Keyframe-nya datang
// ±0,4 detik kemudian, dan di PC yang tidak sanggup menjalankan dua encoder SEMUA penonton tersendat selama itu, jadi:
//   - force (penonton baru tersambung): selalu restart; tanpa keyframe berkala, penonton baru tidak punya
//     cara lain untuk mulai.
//   - PLI/FIR (paket hilang yang tidak tertolong NACK): dibatasi; dilewati bila keyframe baru saja dikirim, dan bila encoder
//     belum mengirim gambar: gambar pertamanya memang keyframe, dan yang macet tidak akan pernah ketahuan (checkFirst) kalau
//     dimulai lagi tiap 2 detik.
func (m *Media) RequestKeyframe(force bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.users > 0 && (force || m.keyDueLocked()) {
		m.startLocked()
	}
}

// KeyframeDue: RequestKeyframe(false) sekarang akan dilayani. Yang tidak dilayani tidak mengurangi jatah penontonnya.
func (m *Media) KeyframeDue() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keyDueLocked()
}

func (m *Media) keyDueLocked() bool {
	limit := 2 * time.Second
	if m.users > 1 {
		limit = 4 * time.Second
	}
	return m.users > 0 && m.live && time.Since(m.startedAt) >= limit && time.Since(time.Unix(0, m.lastKey.Load())) >= 1500*time.Millisecond
}

// Revive: layar PC ini baru menyala lagi. Selama mati, tangkapannya bisa gagal berulang dan percobaan berikutnya baru
// sampai 10 detik lagi. Encoder dimulai sekarang tanpa batas RequestKeyframe (percobaan yang gagal juga tercatat sebagai
// start), dan kalau layarnya belum siap, dicoba lagi 1, 2, 3 detik kemudian. Dua sesi yang kembali bersamaan cukup sekali.
func (m *Media) Revive() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.users == 0 || time.Since(m.revivedAt) < time.Second {
		return
	}
	m.revivedAt = time.Now()
	m.fails, m.slow = 0, 0
	m.startLocked()
}

// SetSecureMode: true = video dari agen SYSTEM (layar kunci / UAC / login); false = ffmpeg biasa.
func (m *Media) SetSecureMode(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.agentOnly || m.secureOn == on {
		return
	}
	m.secureOn, m.fails, m.slow, m.pace = on, 0, 0, paceCtl{} // yang ditangkap agen tidak bercerita tentang desktop pengguna, dan sebaliknya
	log.Printf("sumber video: %s", map[bool]string{true: "agen SYSTEM (layar aman)", false: "ffmpeg biasa"}[on])
	if m.users > 0 {
		m.startLocked()
	}
}

// Unlocked: layar kunci / UAC sudah pergi. Tanpa agen, encoder berhenti selama itu dan jeda percobaan berikutnya bisa sudah
// 10 detik; sekarang dicoba lagi langsung.
func (m *Media) Unlocked() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.users == 0 || m.agentOnly || m.live {
		return
	}
	m.fails, m.slow = 0, 0 // yang gagal selama layar kunci bukan tanda perekam yang macet
	if m.cmd == nil && m.extClose == nil {
		m.startLocked()
	}
}

// SetNetCap memasang (kbps > 0) atau melepas (0) batas bitrate dari kondisi jaringan sebuah sesi. spares = VideoSettings.Spares.
// Encoder memakai batas terkecil dari semua penonton; restart hanya bila yang dipakainya berubah.
func (m *Media) SetNetCap(sid string, kbps, spares int) { m.setNetCap(sid, kbps, spares, false) }

// EaseNetCap = SetNetCap yang juga bila turun tidak menghentikan gambarnya: jaringannya tidak menyempit, hanya dibagi dengan paket cadangan
// (fecCtl).
func (m *Media) EaseNetCap(sid string, kbps, spares int) { m.setNetCap(sid, kbps, spares, true) }

func (m *Media) setNetCap(sid string, kbps, spares int, ease bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ease = ease
	defer func() { m.ease = false }()
	if _, ok := m.lan[sid]; !ok { // sesi sudah berakhir (EndSession): batas yang tertinggal menahan semua sesi berikutnya
		return
	}
	if kbps <= 0 {
		delete(m.caps, sid)
	} else {
		m.caps[sid] = kbps
	}
	if delete(m.spares, sid); spares > 0 {
		if m.spares == nil {
			m.spares = map[string]int{}
		}
		m.spares[sid] = spares
	}
	if m.users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// SetPath mencatat jalur p sesi yang baru tersambung (perlakuannya, dan lewat relay atau tidak) dan batas bitrate awalnya.
// Tidak merestart encoder: pemanggilnya langsung meminta keyframe untuk penonton baru itu, dan restart itu sudah memakai
// bitrate dan FPS yang baru.
func (m *Media) SetPath(sid string, p *pathState, startKbps int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setPathLocked(sid, p, startKbps)
}

// ChangePath: jalur sesi yang sedang berjalan, atau perlakuannya, berganti. Encoder direstart hanya bila bitrate, FPS, atau
// perlakuan bersamanya ikut berubah.
func (m *Media) ChangePath(sid string, p *pathState, kbps int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.lan[sid]; !ok { // sesi sudah berakhir (EndSession)
		return
	}
	m.setPathLocked(sid, p, kbps)
	if m.users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

func (m *Media) setPathLocked(sid string, p *pathState, startKbps int) {
	if m.lan == nil {
		m.lan, m.relay, m.deaf, m.apart, m.caps = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]int{}
	}
	m.lan[sid], m.apart[sid], m.relay[sid], m.caps[sid] = p.near(), p.near() && !p.sameNet(), p.relay(), startKbps
}

// EndSession: sesi berakhir; jalur dan batas jaringannya tidak lagi membatasi penonton lain.
func (m *Media) EndSession(sid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.lan, sid)
	delete(m.relay, sid)
	delete(m.deaf, sid)
	delete(m.apart, sid)
	delete(m.phone, sid)
	delete(m.caps, sid)
	delete(m.spares, sid)
	if m.users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// effLocked = pengaturan yang benar-benar dipakai encoder. Monitor pilihan yang sedang tidak ada (dicabut, atau desktopnya di layar virtual)
// diganti yang utama; pilihannya sendiri tetap diingat.
func (m *Media) effLocked() VideoSettings {
	s := sharedSettings(m.settings, m.lanLocked(), m.caps, m.pace.limit)
	if s.Monitor > 0 && s.Monitor >= len(listMonitorsCached()) {
		s.Monitor = 0
	}
	s.BitrateKbps = underRefused(s.BitrateKbps, m.refused)
	for _, n := range m.spares {
		s.Spares = max(s.Spares, n)
	}
	return s
}

// refuseLocked: encoder yang baru saja gagal ditolak karena bitrate-nya. Tingkat itu tidak dipakai lagi sampai bitrate-nya dipilih lagi
// di menu, dan pengontrol dikabari (encoder bisa membatasi lebih rendah dari pilihan tertinggi, tergantung kartu grafis dan drivernya). why =
// yang ditulis ffmpeg, atau "" bila ia jalan tanpa gambar. true = coba lagi langsung dengan yang lebih rendah.
func (m *Media) refuseLocked(why string) bool {
	if !m.live && !m.src.agent && notTheBitrate(m.run.BitrateKbps, m.refused, why) {
		log.Printf("encoder %s juga gagal di %d kbps: sebabnya bukan bitrate-nya", m.encoder, m.run.BitrateKbps)
		m.refused = 0
		return false
	}
	if m.live || m.src.agent || !tooFast(m.run.BitrateKbps, why, m.fails) {
		return false
	}
	log.Printf("encoder %s tidak menerima %d kbps: paling tinggi %d", m.encoder, m.run.BitrateKbps, underRefused(m.run.BitrateKbps, m.run.BitrateKbps))
	m.refused = m.run.BitrateKbps
	return true
}

// screensChanged: susunan monitornya berubah. Perekam yang monitornya hilang berhenti sendiri; yang ini untuk monitor pilihan yang hilang atau
// kembali.
func (m *Media) screensChanged() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// blindFor = sudah berapa lama penontonnya tidak mendapat gambar baru; 0 selama ada gambar, tidak ada penonton, atau layarnya memang mati atau
// tidak boleh direkam.
func (m *Media) blindFor() time.Duration {
	off, _ := screenLit.get()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.users == 0 || m.blind.IsZero() || off || m.secureOn || m.hiddenLocked() {
		return 0
	}
	return time.Since(m.blind)
}

// Viewers = jumlah penonton.
func (m *Media) Viewers() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.users
}

// JudgePace menilai apakah PC ini sanggup menangkap dan meng-encode secepat yang diminta (paceCtl). Dipanggil rateLoop tiap
// sesi, dihitung sekali per detik. Hanya di mode Otomatis, dan gambar dari agen SYSTEM tidak dinilai.
func (m *Media) JudgePace(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.Sub(m.paced) < 900*time.Millisecond {
		return
	}
	m.paced = now
	got := m.grab.rate()
	if m.settings.Mode != modeAuto || m.users == 0 || m.secureOn || now.Sub(m.startedAt) < 2*time.Second {
		return
	}
	// tanpa gambar, di layar kunci tanpa agen, dan selagi layarnya mati, yang tertangkap tidak bercerita tentang PC ini
	if off, lit := screenLit.get(); !m.live || m.hiddenLocked() || off || now.Sub(lit) < 2*time.Second {
		return
	}
	want := m.run.FPS
	if !m.pace.observe(now, got, want) {
		return
	}
	if m.pace.limit > 0 && !m.heavy && tooHeavy(m.encoder, m.settings.BitrateKbps, m.run) {
		log.Printf("PC ini menangkap %.0f dari %d fps di %d kbps: bitrate-nya dikembalikan ke %d", got, want, m.run.BitrateKbps, flowStart)
		m.heavy, m.pace = true, paceCtl{}
		for sid, kbps := range m.caps { // batas sesinya menyusul di rateLoop
			m.caps[sid] = min(kbps, flowStart)
		}
	} else if m.pace.limit > 0 {
		log.Printf("PC ini menangkap %.0f dari %d fps: diturunkan ke %d", got, want, m.pace.limit)
	} else {
		log.Printf("fps pilihan dicoba lagi")
	}
	if m.staleLocked() {
		m.startLocked()
	}
}

// SrcMsg = pesan "src" untuk pengontrol sesi sid: fps yang terkirim detik terakhir, FPS yang sedang diminta dari encoder, dan
// bila di bawah pilihan, alasannya: fpsWhy, atau batas agen SYSTEM ("secure" = layar kunci / UAC, "agent" = desktop biasa selagi
// aplikasinya tertutup). "stall" = sebab tidak ada gambar baru (stallWhy). Pengontrol lama mengabaikan "why" dan "stall".
func (m *Media) SrcMsg(sid string, fps int) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	eff, now := m.effLocked(), time.Now()
	off, _ := screenLit.get()
	stall := stallWhy(now, m.blind, off, m.fails)
	if m.hiddenLocked() {
		stall = ""
	}
	pc := m.pace.limit
	if stall != "" || m.hiddenLocked() { // tidak ada gambar karena sebab lain: PC-nya tidak disebut lambat
		pc = 0
	}
	want, why := m.src.uses(eff).FPS, fpsWhy(m.settings.Mode, m.settings.FPS, pc)
	if want < eff.FPS {
		if why = "agent"; !m.agentOnly || secureNow.Load() {
			why = "secure"
		}
	}
	msg := map[string]any{"t": "src", "fps": fps, "want": want}
	if asked := encoderKbps(m.settings.BitrateKbps, m.lanLocked(), m.caps); eff.Mode == modeSharp && m.users > 0 {
		if kbps, by := encoderCut(asked, eff.FPS, m.refused, m.src.uses(eff).BitrateKbps); by != "" {
			msg["enc"], msg["encwhy"] = kbps, by
		}
	}
	if why != "" {
		msg["why"] = why
	}
	if stall != "" {
		msg["stall"] = stall
	}
	return msg
}

// hiddenLocked: layar kunci / UAC sedang tampil dan agen SYSTEM tidak ada, jadi memang tidak ada yang bisa ditangkap. Pengontrol
// sudah dikabari sebabnya (secureMsg).
func (m *Media) hiddenLocked() bool { return secureNow.Load() && !m.secureOn }

// keepLocked: encoder yang sekarang terus jalan sampai penggantinya, dengan pengaturan next, mengirim gambar pertamanya, jadi
// pergantiannya tidak terlihat. Selain itu gambarnya berhenti selama ffmpeg dimulai, ±0,4 detik:
//   - bitrate-nya turun: biasanya jaringannya baru saja menyempit, dan kiriman yang lama hanya memperpanjang antreannya (di jalur yang
//     ambruk dari 30 ke 10 Mbps gambarnya lalu beku 2,9 detik, bukan 1,8). Yang turun karena sebab lain memakai EaseNetCap;
//   - monitornya diganti: yang bergerak di monitor lama tidak bercerita tentang yang baru (moved);
//   - gambarnya dari agen SYSTEM, sebelum atau sesudahnya;
//   - PC-nya tidak sanggup (paceCtl), atau ternyata tidak bisa menjalankan dua encoder bersamaan (aloneLocked).
func (m *Media) keepLocked(next VideoSettings) bool {
	if m.secureOn || m.src.agent || m.pace.limit > 0 || m.heavy || time.Now().Before(m.single) {
		return false
	}
	shown := m.run // pengaturan encoder yang gambarnya sedang tampil
	if m.prev != nil {
		shown = m.prev.run
	} else if !m.live || m.cmd == nil {
		return false
	}
	return (next.BitrateKbps >= shown.BitrateKbps || m.ease) && next.Monitor == shown.Monitor
}

// swapLocked memberi tempat untuk encoder baru dengan pengaturan next.
func (m *Media) swapLocked(next VideoSettings) {
	if !m.keepLocked(next) {
		m.stopLocked()
		return
	}
	if m.prev == nil {
		m.prev = &pastEncoder{gen: m.gen.Load(), cmd: m.cmd, run: m.run}
	} else if m.prev.moved = (time.Time{}); m.cmd != nil { // penggantinya sudah diganti lagi sebelum mengirim gambar
		m.cmd.Process.Kill()
	}
	m.gen.Add(1)
	m.live, m.cmd = false, nil
}

// aloneLocked: penggantinya gagal selagi encoder yang lama masih jalan, mis. karena kartu grafisnya hanya sanggup satu. Dicoba lagi
// sekarang tanpa yang lama, dan selama singleFor selalu begitu. false = tidak ada yang lama, jadi sebabnya lain.
func (m *Media) aloneLocked() bool {
	if m.prev == nil {
		return false
	}
	log.Printf("encoder baru tidak jalan di samping yang lama: yang lama dihentikan dulu")
	m.single = time.Now().Add(singleFor)
	m.startLocked()
	return true
}

func (m *Media) dropPrevLocked() {
	if m.prev != nil {
		m.prev.cmd.Process.Kill()
		m.prev = nil
	}
}

func (m *Media) stopLocked() {
	if m.extClose != nil {
		m.extClose.Close()
		m.extClose = nil
	}
	m.dropPrevLocked()
	m.gen.Add(1)
	if m.live || m.blind.IsZero() {
		m.blind = time.Now()
	}
	m.live = false
	if m.cmd != nil && m.cmd.Process != nil {
		m.cmd.Process.Kill()
	}
	m.cmd = nil
}

// againLocked memulai encoder lagi sesudah wait, kecuali sudah dimulai atau dihentikan yang lain lebih dulu.
func (m *Media) againLocked(wait time.Duration) {
	gen := m.gen.Load()
	time.AfterFunc(wait, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.gen.Load() == gen && m.users > 0 {
			m.startLocked()
		}
	})
}

// Batas gambar pertama ffmpeg proses ini dan agen, dan pembuka aliran agen; variabel hanya untuk tes.
var (
	firstPictureWait = firstPictureMax
	agentPictureWait = agentPictureMax
	openAgentVideo   = agentVideoSource
)

// checkFirst: encoder gen seharusnya sudah mengirim gambar pertamanya. Yang jalan tanpa gambar dihentikan, dihitung gagal, dan
// dicoba lagi dengan jeda dan batas yang makin panjang. Layar yang mati ditunggu saja dan tidak pernah dinyalakan dari sini: ffmpeg yang
// menunggu langsung mendapat gambar begitu layarnya menyala.
func (m *Media) checkFirst(gen int64, limit time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen.Load() != gen || m.users == 0 || m.live {
		return
	}
	off, lit := screenLit.get()
	d := pictureWait(time.Now(), m.startedAt, lit, off || m.hiddenLocked(), limit)
	if p := m.prev; p != nil {
		if !p.moved.IsZero() && time.Since(p.moved) >= overlapWait {
			m.aloneLocked()
			return
		}
		d = overlapWait / 4
	}
	if d > 0 {
		time.AfterFunc(d, func() { m.checkFirst(gen, limit) })
		return
	}
	m.fails++
	m.slow++
	wait := retryWait(m.fails)
	m.refuseLocked("")
	log.Printf("encoder jalan %v tanpa satu gambar pun (gagal ke-%d): dihentikan, coba lagi %v", limit, m.fails, wait)
	m.stopLocked()
	m.againLocked(wait)
}

func (m *Media) startLocked() {
	eff := m.effLocked()
	m.swapLocked(eff)
	watchScreenLit()
	gen := m.gen.Load()
	m.run, m.src.agent, m.thinned = eff, m.secureOn, false
	m.grab.reset()
	if m.secureOn {
		if rc, err := openAgentVideo(eff, m.encoder, m.slow); err == nil {
			m.extClose = rc
			m.startedAt = time.Now()
			limit := firstPictureLimit(agentPictureWait, m.slow)
			time.AfterFunc(limit, func() { m.checkFirst(gen, limit) })
			go func() {
				m.readAgent(gen, rc)
				rc.Close()
				m.mu.Lock()
				defer m.mu.Unlock()
				if m.gen.Load() != gen {
					return
				}
				// desktop berganti (kunci -> UAC -> Default) atau agen berhenti: sambung ulang cepat
				if !m.live {
					m.fails++
					m.slow++
				}
				m.stopLocked()
				m.againLocked(agentRetryWait(m.fails))
			}()
			return
		} else if m.agentOnly {
			m.fails++
			logRare("agen tidak bisa dibuka (%v); coba lagi", err)
			time.AfterFunc(time.Second, func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				if m.gen.Load() == gen && m.users > 0 {
					m.startLocked()
				}
			})
			return
		} else {
			log.Printf("agen tidak bisa dibuka (%v); pakai ffmpeg biasa", err)
			m.src.agent = false
		}
	}
	args := m.args(m.encoder, eff, false)
	cmd := exec.Command(m.ffmpeg, args...)
	hideWindow(cmd)
	if m.encoder != "libx264" {
		// encoder GPU hampir tidak memakai CPU, jadi prioritas di atas normal tidak mengganggu PC itu, tapi gambar tetap
		// mulus saat CPU penuh. libx264 tetap normal: di atas normal ia bisa merebut CPU dari aplikasi di PC itu.
		cmd.SysProcAttr.CreationFlags |= 0x00008000 // ABOVE_NORMAL_PRIORITY_CLASS
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Printf("ffmpeg pipe: %v", err)
		return
	}
	errb := &tailBuffer{max: 4096}
	cmd.Stderr = errb
	if m.thinned = strings.Contains(strings.Join(args, " "), grabFilter); m.thinned {
		cmd.Stderr = &grabLines{rest: errb, frame: func() {
			if m.gen.Load() == gen {
				m.grab.add(preciseNow())
			}
		}}
	}
	if err := cmd.Start(); err != nil {
		m.fails++
		wait := time.Duration(min(m.fails, 10)) * time.Second
		log.Printf("ffmpeg gagal start: %v (coba lagi %v)", err, wait)
		time.AfterFunc(wait, func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.gen.Load() == gen && m.users > 0 && m.cmd == nil {
				m.startLocked()
			}
		})
		return
	}
	jobAssign(cmd.Process.Pid)
	m.cmd = cmd
	m.startedAt = time.Now()
	limit := firstPictureLimit(firstPictureWait, m.slow)
	time.AfterFunc(min(limit, overlapWait), func() { m.checkFirst(gen, limit) })
	log.Printf("encoder %s jalan: monitor %d, %d fps, %d kbps", m.encoder, eff.Monitor, eff.FPS, eff.BitrateKbps)
	go func() {
		m.readFLV(gen, stdout)
		cmd.Wait()
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.prev != nil && m.prev.gen == gen { // berhenti sendiri sebelum penggantinya mengirim gambar
			m.prev, m.blind = nil, time.Now()
			return
		}
		if m.gen.Load() != gen {
			return // dihentikan dengan sengaja
		}
		log.Printf("ffmpeg berhenti sendiri: %s", lastLine(errb.String()))
		if m.refuseLocked(errb.String()) {
			m.startLocked()
			return
		}
		if m.aloneLocked() {
			return
		}
		// Contoh: layar UAC/lock screen, ganti resolusi. Coba lagi; jeda makin panjang bila gagal terus.
		if !m.live || time.Since(m.startedAt) < 3*time.Second {
			m.fails++
		} else {
			m.fails, m.slow = 0, 0
		}
		m.stopLocked()
		m.againLocked(retryWait(m.fails))
	}()
}

// readAgent membaca aliran agen: cara tangkapnya dulu (agentHead), lalu gambarnya.
func (m *Media) readAgent(gen int64, r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	if h, ok := readAgentHead(br); ok {
		m.mu.Lock()
		if m.gen.Load() == gen {
			m.src.gdi = h.GDI
		}
		m.mu.Unlock()
	}
	m.readFLV(gen, br)
}

var (
	procQPC  = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryPerformanceCounter")
	procQPF  = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryPerformanceFrequency")
	qpcTicks = sync.OnceValue(func() (f int64) {
		procQPF.Call(uintptr(unsafe.Pointer(&f)))
		return max(f, 1)
	})
)

func init() { wireClock = preciseNow }

// preciseNow = jam untuk mengukur jarak antar-frame dan waktu kirim paket. time.Now di Windows hanya maju tiap detak sistem
// (sampai 15,6 ms), sekasar antrean dan jarak frame yang diukur.
func preciseNow() time.Duration {
	var c int64
	procQPC.Call(uintptr(unsafe.Pointer(&c)))
	f := qpcTicks()
	return time.Duration(c/f)*time.Second + time.Duration(c%f)*time.Second/time.Duration(f)
}

var annexB = []byte{0, 0, 0, 1}

func (m *Media) readFLV(gen int64, r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	head := make([]byte, 13)
	if _, err := io.ReadFull(br, head); err != nil || string(head[:3]) != "FLV" {
		return
	}
	var sps, pps [][]byte
	nalLen := 4
	th := make([]byte, 11)
	var lastTS uint32
	first := true
	for {
		if _, err := io.ReadFull(br, th); err != nil {
			return
		}
		typ := th[0] & 0x1f
		size := int(th[1])<<16 | int(th[2])<<8 | int(th[3])
		ts := uint32(th[4])<<16 | uint32(th[5])<<8 | uint32(th[6]) | uint32(th[7])<<24
		body := make([]byte, size+4)
		if _, err := io.ReadFull(br, body); err != nil {
			return
		}
		data := body[:size]
		if typ != 9 || len(data) < 5 || data[0]&0x0f != 7 {
			continue
		}
		key := data[0]>>4 == 1
		payload := data[5:]
		switch data[1] {
		case 0: // AVCDecoderConfigurationRecord
			sps, pps, nalLen = parseAVCC(payload)
		case 1:
			au := make([]byte, 0, len(payload)+256)
			if key {
				for _, n := range sps {
					au = append(append(au, annexB...), n...)
				}
				for _, n := range pps {
					au = append(append(au, annexB...), n...)
				}
			}
			for p := payload; len(p) > nalLen; {
				var n int
				for i := 0; i < nalLen; i++ {
					n = n<<8 | int(p[i])
				}
				p = p[nalLen:]
				if n <= 0 || n > len(p) {
					break
				}
				nal := p[:n]
				p = p[n:]
				switch nal[0] & 0x1f {
				case 6, 9: // SEI, AUD: tidak perlu
					continue
				case 7, 8:
					if key && len(sps) > 0 {
						continue // sudah ditaruh di depan
					}
				}
				au = append(append(au, annexB...), nal...)
			}
			now := time.Now()
			dur := time.Duration(ts-lastTS) * time.Millisecond
			if first || dur <= 0 || dur > 1500*time.Millisecond {
				// frame pertama encoder baru, atau jeda panjang (capture tertahan, mis. pergantian layar UAC): pakai
				// jeda waktu nyata, supaya timestamp RTP sejalan dengan waktu tiba dan browser tidak mengira
				// jaringannya tersendat
				m.mu.Lock()
				last := m.lastWrite
				if first {
					log.Printf("frame pertama %v setelah encoder start", now.Sub(m.startedAt).Round(time.Millisecond))
				}
				m.mu.Unlock()
				dur = frameGap(last, now)
			}
			first = false
			lastTS = ts
			// cek generasi dan tulis di bawah kunci yang sama: frame dari encoder lama tidak boleh
			// menyelip setelah gambar pertama encoder baru
			m.mu.Lock()
			if m.gen.Load() == gen {
				m.dropPrevLocked()
				m.fails, m.slow, m.live, m.blind = 0, 0, true, time.Time{}
				if !m.thinned { // semua yang ditangkap juga keluar
					m.grab.add(preciseNow())
				}
			} else if p := m.prev; p == nil || p.gen != gen {
				m.mu.Unlock()
				return
			} else if p.moved.IsZero() && len(au) > stillPicture && now.Sub(m.startedAt) >= overlapWait {
				p.moved = now
			}
			writeFrame(m.Video, au, dur)
			m.lastWrite = now
			if key {
				m.lastKey.Store(now.UnixNano())
			}
			m.mu.Unlock()
			m.frames.Add(1)
			m.bytes.Add(int64(len(au)))
		}
	}
}

func parseAVCC(b []byte) (sps, pps [][]byte, nalLen int) {
	nalLen = 4
	if len(b) < 7 {
		return
	}
	nalLen = int(b[4]&3) + 1
	n := int(b[5] & 0x1f)
	p := b[6:]
	for i := 0; i < n && len(p) >= 2; i++ {
		l := int(binary.BigEndian.Uint16(p))
		if len(p) < 2+l {
			return
		}
		sps = append(sps, append([]byte(nil), p[2:2+l]...))
		p = p[2+l:]
	}
	if len(p) < 1 {
		return
	}
	n = int(p[0])
	p = p[1:]
	for i := 0; i < n && len(p) >= 2; i++ {
		l := int(binary.BigEndian.Uint16(p))
		if len(p) < 2+l {
			return
		}
		pps = append(pps, append([]byte(nil), p[2:2+l]...))
		p = p[2+l:]
	}
	return
}

type tailBuffer struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

// Job object: semua ffmpeg ikut mati kalau fargrip.exe ditutup/crash.
var (
	jobOnce   sync.Once
	jobHandle windows.Handle
)

func jobAssign(pid int) {
	jobOnce.Do(func() {
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			return
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		var pin runtime.Pinner // alamatnya dikirim sebagai uintptr: tanpa ini Go boleh memindahkan info sebelum Windows membacanya
		pin.Pin(&info)
		defer pin.Unpin()
		if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			windows.CloseHandle(h)
			return
		}
		jobHandle = h
	})
	if jobHandle == 0 {
		return
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	windows.AssignProcessToJobObject(jobHandle, ph)
	windows.CloseHandle(ph)
}
