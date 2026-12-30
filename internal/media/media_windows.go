//go:build windows

package media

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
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/network"
	"fargrip/internal/winapi"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

type Media struct {
	Ffmpeg      string
	EncoderName string
	Video       *webrtc.TrackLocalStaticSample

	Mu        sync.Mutex
	Cmd       *exec.Cmd
	Gen       atomic.Int64
	prev      *pastEncoder          // yang sedang digantikan: gambarnya terus dikirim sampai penggantinya mengirim gambar pertamanya
	single    time.Time             // sampai saat ini dua encoder tidak dijalankan bersamaan (aloneLocked)
	ease      bool                  // batas yang sedang dipasang boleh menunggu encoder barunya siap (EaseNetCap)
	Chosen    network.VideoSettings // pilihan pengguna; BitrateKbps 0 = Otomatis
	Lan       map[string]bool       // jalur tiap sesi yang sudah tersambung (true = LAN), untuk bitrate Otomatis
	Relay     map[string]bool       // sesi yang sama: true = lewat relay, yang bitrate-nya dibatasi relayCeil
	deaf      map[string]bool       // sesi yang pengontrolnya tidak melaporkan nasib paketnya: tanpa FlowCtl
	apart     map[string]bool       // jalur dekat yang bukan jaringan yang sama
	phone     map[string]bool       // pengontrolnya HP
	Caps      map[string]int        // batas bitrate dari kondisi jaringan, per sesi (kbps); lihat ratectl.go
	spares    map[string]int        // VideoSettings.Spares, per sesi; berganti bersama batasnya
	Run       network.VideoSettings // pengaturan encoder yang sedang jalan (EffLocked saat dimulai), dan dari mana gambarnya
	Src       videoSource
	refused   int // bitrate terendah yang ditolak encodernya (kbps); 0 = tidak ada. Lihat refuseLocked
	Users     int
	StartedAt time.Time
	revivedAt time.Time // Revive terakhir
	lastWrite time.Time

	grab    grabCount // frame yang ditangkap, untuk menilai apakah PC ini sanggup
	thinned bool      // frame yang sama dibuang sebelum encoder (IdleFilter), jadi grab diisi dari stderr ffmpeg
	heavy   bool      // pernah tidak sanggup karena bitrate-nya (tooHeavy)
	pace    paceCtl
	paced   time.Time // terakhir kali dinilai

	Frames  atomic.Int64
	Bytes   atomic.Int64
	lastKey atomic.Int64 // unix nano keyframe terakhir yang dikirim
	Fails   int          // berturut-turut dimulai tanpa mendapat gambar (untuk jeda coba lagi)
	slow    int          // di antaranya yang perekamnya sungguh jalan (untuk FirstPictureLimit); agen yang belum ada tidak dihitung
	Live    bool         // encoder yang sekarang sudah mengirim gambar
	blind   time.Time    // sejak kapan tidak ada gambar baru; nol selama ada, atau tidak ada penonton

	SecureOn  bool      // layar kunci / UAC: video diambil lewat agen SYSTEM
	AgentOnly bool      // host SYSTEM: video SELALU dari agen (tidak ada desktop pengguna untuk ddagrab)
	extClose  io.Closer // aliran dari agen yang sedang dibaca
}

// pastEncoder = encoder yang sedang digantikan. moved = saat gambarnya pertama kali terbukti bergerak padahal penggantinya sudah jalan
// selama overlapWait; nol = belum pernah.
type pastEncoder struct {
	gen   int64
	cmd   *exec.Cmd
	run   network.VideoSettings
	moved time.Time
}

const (
	singleFor    = 10 * time.Minute
	StillPicture = 2000 // byte: gambar layar yang diam nyaris kosong, jauh di bawah ini
)

// overlapWait = selama ini sesudah layarnya bergerak encoder baru seharusnya sudah mengirim gambar pertamanya. Di layar yang diam ia
// ditunggu tanpa batas: yang lama toh masih mengirim, dan tanpa gambar baru tidak ada bukti bahwa penggantinya macet.
// Variabel hanya untuk tes.
var overlapWait = 3 * time.Second

var EncoderOrder = []string{"h264_qsv", "h264_nvenc", "h264_amf", "libx264"}

func FindFFmpeg(flagPath string) string {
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
	if p := filepath.Join(config.AppDataDir(), "ffmpeg", "ffmpeg.exe"); common.FileExists(p) {
		return p
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

// packSlices: potongan kecil libx264 digabung dalam satu paket.
var packSlices = webrtc.WithPayloader(func(webrtc.RTPCodecCapability) (rtp.Payloader, error) { return &packPayloader{}, nil })

func NewMedia(ffmpeg, encoder string) (*Media, error) {
	if ffmpeg == "" {
		return nil, fmt.Errorf("ffmpeg.exe tidak ditemukan (taruh di sebelah fargrip.exe atau pakai -ffmpeg)")
	}
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: H264FmtpHigh,
	}, "video", common.AppName, packSlices)
	if err != nil {
		return nil, err
	}
	m := &Media{
		Ffmpeg: ffmpeg,
		Video:  track,
		Chosen: StartVideo(),
	}
	if encoder == "" || encoder == "auto" {
		if encoder, err = m.pick(); err != nil {
			return nil, err
		}
	}
	m.EncoderName = encoder
	return m, nil
}

// pick menguji encoder satu per satu; yang pertama jalan dipakai.
func (m *Media) pick() (string, error) {
	for _, e := range EncoderOrder {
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
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if enc == m.EncoderName {
		return false
	}
	m.EncoderName = enc
	if m.Users > 0 {
		m.startLocked()
	}
	return true
}

func (m *Media) Encoder() string {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.EncoderName
}

// NewAgentMedia = sumber video untuk host SYSTEM (akses tanpa pengawasan): selalu lewat agen SYSTEM
// (DXGI + x264 pada desktop input aktif, termasuk layar login; GDI bila DXGI ditolak).
func NewAgentMedia() (*Media, error) {
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: H264FmtpHigh,
	}, "video", common.AppName, packSlices)
	if err != nil {
		return nil, err
	}
	return &Media{Video: track, EncoderName: "libx264 (agen SYSTEM)", SecureOn: true, AgentOnly: true,
		Chosen: StartVideo()}, nil
}

func (m *Media) probe(enc string) error {
	args := m.Args(enc, network.VideoSettings{BitrateKbps: 4000, FPS: 30, Monitor: 0}, true)
	cmd := exec.Command(m.Ffmpeg, args...)
	winapi.HideWindow(cmd)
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

func (m *Media) Args(enc string, s network.VideoSettings, probe bool) []string {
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
		if s.Mode == network.ModeSmooth {
			// layar diam: 1 frame per detik; frame yang berubah langsung dikirim. Preset lebih rapi karena bitrate-nya kecil.
			f += ",format=yuv420p,"
			if s.LongTail { // mode Otomatis: JudgePace perlu tahu berapa yang ditangkap
				f += grabFilter + ","
			}
			f += network.IdleFilter(s.FPS, network.TailFrames(s))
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
		"-bufsize", fmt.Sprintf("%dk", s.Vbv()), "-an")
	if probe {
		return append(a, "-t", "0.5", "-f", "null", "-")
	}
	return append(a, "-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1")
}

func (m *Media) Settings() network.VideoSettings {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.Chosen
}

// Apply mengganti pengaturan. Batas bitrate tiap sesi untuk pilihan baru itu dihitung sekarang juga (rateLoop baru menyusul
// sampai sedetik kemudian), jadi satu pilihan merestart encoder paling banyak sekali, dan tidak sama sekali bila yang dipakainya
// tetap sama.
func (m *Media) Apply(s network.VideoSettings) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if !network.ValidMode(s.Mode) {
		s.Mode = m.Chosen.Mode
	}
	if !network.ValidBitrate(s.BitrateKbps) { // 0 (Otomatis) atau 1–500 Mbps
		s.BitrateKbps = m.Chosen.BitrateKbps
	}
	if s.FPS < 10 || s.FPS > 240 {
		s.FPS = m.Chosen.FPS
	}
	if s.Monitor != m.Chosen.Monitor && (s.Monitor < 0 || s.Monitor >= len(winapi.ListMonitors())) { // yang tidak diganti bisa sedang tidak ada (EffLocked)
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
	if s == m.Chosen {
		return
	}
	m.pace, m.heavy = paceCtl{}, false
	for sid, kbps := range m.Caps {
		m.Caps[sid] = PickedKbps(m.Chosen, s, m.sessPathLocked(sid, s, m.Lan[sid], m.apart[sid], m.Relay[sid], !m.deaf[sid]), kbps)
	}
	if s.BitrateKbps != m.Chosen.BitrateKbps { // dipilih lagi: yang tadi ditolak boleh dicoba sekali lagi
		m.refused = 0
	}
	m.Chosen = s
	if m.Users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// ScreenSize = ukuran layar nomor n; 1080p bila tidak diketahui.
func ScreenSize(n int) (w, h int) {
	if l := winapi.ListMonitorsCached(); n >= 0 && n < len(l) && l[n].W > 0 && l[n].H > 0 {
		return int(l[n].W), int(l[n].H)
	}
	return 1920, 1080
}

// NetCap = batas bitrate sesi sid sekarang; 0 = tidak ada.
func (m *Media) NetCap(sid string) int {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.Caps[sid]
}

// SessPath = yang menentukan pengatur bitrate sesi sid dengan pilihan set.
func (m *Media) SessPath(sid string, set network.VideoSettings, near, apart, relay, able bool) network.SessPath {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.sessPathLocked(sid, set, near, apart, relay, able)
}

func (m *Media) sessPathLocked(sid string, set network.VideoSettings, near, apart, relay, able bool) network.SessPath {
	w, h := ScreenSize(set.Monitor)
	return network.SessPath{Near: near, Apart: apart, Relay: relay, Able: able, Phone: m.phone[sid], W: w, H: h, Cpu: cpuEncoder(m.EncoderName), Heavy: m.heavy, Agent: m.AgentOnly}
}

// Phone: pengontrol sesi ini HP.
func (m *Media) Phone(sid string) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.phone == nil {
		m.phone = map[string]bool{}
	}
	m.phone[sid] = true
}

// lanLocked = sesi mana yang bitrate-nya memakai perlakuan LAN di mode yang sekarang.
func (m *Media) lanLocked() map[string]bool {
	lan := make(map[string]bool, len(m.Lan))
	for sid, near := range m.Lan {
		lan[sid] = network.LanRate(m.Chosen.Mode, near, m.apart[sid], !m.deaf[sid])
	}
	return lan
}

// NoReports: bitrate sesi sid tidak diatur FlowCtl, juga di mode Otomatis.
func (m *Media) NoReports(sid string) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if _, ok := m.Lan[sid]; ok {
		m.deaf[sid] = true
	}
}

// staleLocked: encoder yang sedang jalan tidak lagi sesuai dengan pengaturan yang berlaku.
func (m *Media) staleLocked() bool {
	src := m.Src
	src.gpu = m.EncoderName != "libx264"
	return src.stale(m.Run, m.EffLocked())
}

func (m *Media) AddUser() {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.Users++
	if m.Users == 1 {
		m.startLocked()
	}
}

func (m *Media) RemoveUser() {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.Users--
	if m.Users <= 0 {
		m.Users = 0
		m.StopLocked()
		m.Fails, m.slow, m.blind, m.heavy = 0, 0, time.Time{}, false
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
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Users > 0 && (force || m.keyDueLocked()) {
		m.startLocked()
	}
}

// KeyframeDue: RequestKeyframe(false) sekarang akan dilayani. Yang tidak dilayani tidak mengurangi jatah penontonnya.
func (m *Media) KeyframeDue() bool {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.keyDueLocked()
}

func (m *Media) keyDueLocked() bool {
	limit := 2 * time.Second
	if m.Users > 1 {
		limit = 4 * time.Second
	}
	return m.Users > 0 && m.Live && time.Since(m.StartedAt) >= limit && time.Since(time.Unix(0, m.lastKey.Load())) >= 1500*time.Millisecond
}

// Revive: layar PC ini baru menyala lagi. Selama mati, tangkapannya bisa gagal berulang dan percobaan berikutnya baru
// sampai 10 detik lagi. Encoder dimulai sekarang tanpa batas RequestKeyframe (percobaan yang gagal juga tercatat sebagai
// start), dan kalau layarnya belum siap, dicoba lagi 1, 2, 3 detik kemudian. Dua sesi yang kembali bersamaan cukup sekali.
func (m *Media) Revive() {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Users == 0 || time.Since(m.revivedAt) < time.Second {
		return
	}
	m.revivedAt = time.Now()
	m.Fails, m.slow = 0, 0
	m.startLocked()
}

// SetSecureMode: true = video dari agen SYSTEM (layar kunci / UAC / login); false = ffmpeg biasa.
func (m *Media) SetSecureMode(on bool) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.AgentOnly || m.SecureOn == on {
		return
	}
	m.SecureOn, m.Fails, m.slow, m.pace = on, 0, 0, paceCtl{} // yang ditangkap agen tidak bercerita tentang desktop pengguna, dan sebaliknya
	log.Printf("sumber video: %s", map[bool]string{true: "agen SYSTEM (layar aman)", false: "ffmpeg biasa"}[on])
	if m.Users > 0 {
		m.startLocked()
	}
}

// Unlocked: layar kunci / UAC sudah pergi. Tanpa agen, encoder berhenti selama itu dan jeda percobaan berikutnya bisa sudah
// 10 detik; sekarang dicoba lagi langsung.
func (m *Media) Unlocked() {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Users == 0 || m.AgentOnly || m.Live {
		return
	}
	m.Fails, m.slow = 0, 0 // yang gagal selama layar kunci bukan tanda perekam yang macet
	if m.Cmd == nil && m.extClose == nil {
		m.startLocked()
	}
}

// SetNetCap memasang (kbps > 0) atau melepas (0) batas bitrate dari kondisi jaringan sebuah sesi. spares = VideoSettings.Spares.
// Encoder memakai batas terkecil dari semua penonton; restart hanya bila yang dipakainya berubah.
func (m *Media) SetNetCap(sid string, kbps, spares int) { m.setNetCap(sid, kbps, spares, false) }

// EaseNetCap = SetNetCap yang juga bila turun tidak menghentikan gambarnya: jaringannya tidak menyempit, hanya dibagi dengan paket cadangan
// (FecCtl).
func (m *Media) EaseNetCap(sid string, kbps, spares int) { m.setNetCap(sid, kbps, spares, true) }

func (m *Media) setNetCap(sid string, kbps, spares int, ease bool) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.ease = ease
	defer func() { m.ease = false }()
	if _, ok := m.Lan[sid]; !ok { // sesi sudah berakhir (EndSession): batas yang tertinggal menahan semua sesi berikutnya
		return
	}
	if kbps <= 0 {
		delete(m.Caps, sid)
	} else {
		m.Caps[sid] = kbps
	}
	if delete(m.spares, sid); spares > 0 {
		if m.spares == nil {
			m.spares = map[string]int{}
		}
		m.spares[sid] = spares
	}
	if m.Users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// SetPath mencatat jalur p sesi yang baru tersambung (perlakuannya, dan lewat relay atau tidak) dan batas bitrate awalnya.
// Tidak merestart encoder: pemanggilnya langsung meminta keyframe untuk penonton baru itu, dan restart itu sudah memakai
// bitrate dan FPS yang baru.
func (m *Media) SetPath(sid string, p *network.PathState, startKbps int) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.setPathLocked(sid, p, startKbps)
}

// ChangePath: jalur sesi yang sedang berjalan, atau perlakuannya, berganti. Encoder direstart hanya bila bitrate, FPS, atau
// perlakuan bersamanya ikut berubah.
func (m *Media) ChangePath(sid string, p *network.PathState, kbps int) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if _, ok := m.Lan[sid]; !ok { // sesi sudah berakhir (EndSession)
		return
	}
	m.setPathLocked(sid, p, kbps)
	if m.Users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

func (m *Media) setPathLocked(sid string, p *network.PathState, startKbps int) {
	if m.Lan == nil {
		m.Lan, m.Relay, m.deaf, m.apart, m.Caps = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]int{}
	}
	m.Lan[sid], m.apart[sid], m.Relay[sid], m.Caps[sid] = p.Near(), p.Near() && !p.SameNet(), p.Relay(), startKbps
}

// EndSession: sesi berakhir; jalur dan batas jaringannya tidak lagi membatasi penonton lain.
func (m *Media) EndSession(sid string) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	delete(m.Lan, sid)
	delete(m.Relay, sid)
	delete(m.deaf, sid)
	delete(m.apart, sid)
	delete(m.phone, sid)
	delete(m.Caps, sid)
	delete(m.spares, sid)
	if m.Users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// EffLocked = pengaturan yang benar-benar dipakai encoder. Monitor pilihan yang sedang tidak ada (dicabut, atau desktopnya di layar virtual)
// diganti yang utama; pilihannya sendiri tetap diingat.
func (m *Media) EffLocked() network.VideoSettings {
	s := network.SharedSettings(m.Chosen, m.lanLocked(), m.Caps, m.pace.limit)
	if s.Monitor > 0 && s.Monitor >= len(winapi.ListMonitorsCached()) {
		s.Monitor = 0
	}
	s.BitrateKbps = network.UnderRefused(s.BitrateKbps, m.refused)
	for _, n := range m.spares {
		s.Spares = max(s.Spares, n)
	}
	return s
}

// refuseLocked: encoder yang baru saja gagal ditolak karena bitrate-nya. Tingkat itu tidak dipakai lagi sampai bitrate-nya dipilih lagi
// di menu, dan pengontrol dikabari (encoder bisa membatasi lebih rendah dari pilihan tertinggi, tergantung kartu grafis dan drivernya). why =
// yang ditulis ffmpeg, atau "" bila ia jalan tanpa gambar. true = coba lagi langsung dengan yang lebih rendah.
func (m *Media) refuseLocked(why string) bool {
	if !m.Live && !m.Src.Agent && network.NotTheBitrate(m.Run.BitrateKbps, m.refused, why) {
		log.Printf("encoder %s juga gagal di %d kbps: sebabnya bukan bitrate-nya", m.EncoderName, m.Run.BitrateKbps)
		m.refused = 0
		return false
	}
	if m.Live || m.Src.Agent || !network.TooFast(m.Run.BitrateKbps, why, m.Fails) {
		return false
	}
	log.Printf("encoder %s tidak menerima %d kbps: paling tinggi %d", m.EncoderName, m.Run.BitrateKbps, network.UnderRefused(m.Run.BitrateKbps, m.Run.BitrateKbps))
	m.refused = m.Run.BitrateKbps
	return true
}

// ScreensChanged: susunan monitornya berubah. Perekam yang monitornya hilang berhenti sendiri; yang ini untuk monitor pilihan yang hilang atau
// kembali.
func (m *Media) ScreensChanged() {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Users > 0 && m.staleLocked() {
		m.startLocked()
	}
}

// BlindFor = sudah berapa lama penontonnya tidak mendapat gambar baru; 0 selama ada gambar, tidak ada penonton, atau layarnya memang mati atau
// tidak boleh direkam.
func (m *Media) BlindFor() time.Duration {
	off, _ := ScreenLit.Get()
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Users == 0 || m.blind.IsZero() || off || m.SecureOn || m.hiddenLocked() {
		return 0
	}
	return time.Since(m.blind)
}

// Viewers = jumlah penonton.
func (m *Media) Viewers() int {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return m.Users
}

// JudgePace menilai apakah PC ini sanggup menangkap dan meng-encode secepat yang diminta (paceCtl). Dipanggil rateLoop tiap
// sesi, dihitung sekali per detik. Hanya di mode Otomatis, dan gambar dari agen SYSTEM tidak dinilai.
func (m *Media) JudgePace(now time.Time) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if now.Sub(m.paced) < 900*time.Millisecond {
		return
	}
	m.paced = now
	got := m.grab.rate()
	if m.Chosen.Mode != network.ModeAuto || m.Users == 0 || m.SecureOn || now.Sub(m.StartedAt) < 2*time.Second {
		return
	}
	// tanpa gambar, di layar kunci tanpa agen, dan selagi layarnya mati, yang tertangkap tidak bercerita tentang PC ini
	if off, lit := ScreenLit.Get(); !m.Live || m.hiddenLocked() || off || now.Sub(lit) < 2*time.Second {
		return
	}
	want := m.Run.FPS
	if !m.pace.observe(now, got, want) {
		return
	}
	if m.pace.limit > 0 && !m.heavy && tooHeavy(m.EncoderName, m.Chosen.BitrateKbps, m.Run) {
		log.Printf("PC ini menangkap %.0f dari %d fps di %d kbps: bitrate-nya dikembalikan ke %d", got, want, m.Run.BitrateKbps, network.FlowStart)
		m.heavy, m.pace = true, paceCtl{}
		for sid, kbps := range m.Caps { // batas sesinya menyusul di rateLoop
			m.Caps[sid] = min(kbps, network.FlowStart)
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
// bila di bawah pilihan, alasannya: FpsWhy, atau batas agen SYSTEM ("secure" = layar kunci / UAC, "agent" = desktop biasa selagi
// aplikasinya tertutup). "stall" = sebab tidak ada gambar baru (stallWhy). Pengontrol lama mengabaikan "why" dan "stall".
func (m *Media) SrcMsg(sid string, fps int) map[string]any {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	eff, now := m.EffLocked(), time.Now()
	off, _ := ScreenLit.Get()
	stall := stallWhy(now, m.blind, off, m.Fails)
	if m.hiddenLocked() {
		stall = ""
	}
	pc := m.pace.limit
	if stall != "" || m.hiddenLocked() { // tidak ada gambar karena sebab lain: PC-nya tidak disebut lambat
		pc = 0
	}
	want, why := m.Src.uses(eff).FPS, network.FpsWhy(m.Chosen.Mode, m.Chosen.FPS, pc)
	if want < eff.FPS {
		if why = "agent"; !m.AgentOnly || agent.SecureNow.Load() {
			why = "secure"
		}
	}
	msg := map[string]any{"t": "src", "fps": fps, "want": want}
	if asked := network.EncoderKbps(m.Chosen.BitrateKbps, m.lanLocked(), m.Caps); eff.Mode == network.ModeSharp && m.Users > 0 {
		if kbps, by := network.EncoderCut(asked, eff.FPS, m.refused, m.Src.uses(eff).BitrateKbps); by != "" {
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
// sudah dikabari sebabnya (SecureMsg).
func (m *Media) hiddenLocked() bool { return agent.SecureNow.Load() && !m.SecureOn }

// keepLocked: encoder yang sekarang terus jalan sampai penggantinya, dengan pengaturan next, mengirim gambar pertamanya, jadi
// pergantiannya tidak terlihat. Selain itu gambarnya berhenti selama ffmpeg dimulai, ±0,4 detik:
//   - bitrate-nya turun: biasanya jaringannya baru saja menyempit, dan kiriman yang lama hanya memperpanjang antreannya (di jalur yang
//     ambruk dari 30 ke 10 Mbps gambarnya lalu beku 2,9 detik, bukan 1,8). Yang turun karena sebab lain memakai EaseNetCap;
//   - monitornya diganti: yang bergerak di monitor lama tidak bercerita tentang yang baru (moved);
//   - gambarnya dari agen SYSTEM, sebelum atau sesudahnya;
//   - PC-nya tidak sanggup (paceCtl), atau ternyata tidak bisa menjalankan dua encoder bersamaan (aloneLocked).
func (m *Media) keepLocked(next network.VideoSettings) bool {
	if m.SecureOn || m.Src.Agent || m.pace.limit > 0 || m.heavy || time.Now().Before(m.single) {
		return false
	}
	shown := m.Run // pengaturan encoder yang gambarnya sedang tampil
	if m.prev != nil {
		shown = m.prev.run
	} else if !m.Live || m.Cmd == nil {
		return false
	}
	return (next.BitrateKbps >= shown.BitrateKbps || m.ease) && next.Monitor == shown.Monitor
}

// swapLocked memberi tempat untuk encoder baru dengan pengaturan next.
func (m *Media) swapLocked(next network.VideoSettings) {
	if !m.keepLocked(next) {
		m.StopLocked()
		return
	}
	if m.prev == nil {
		m.prev = &pastEncoder{gen: m.Gen.Load(), cmd: m.Cmd, run: m.Run}
	} else if m.prev.moved = (time.Time{}); m.Cmd != nil { // penggantinya sudah diganti lagi sebelum mengirim gambar
		m.Cmd.Process.Kill()
	}
	m.Gen.Add(1)
	m.Live, m.Cmd = false, nil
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

func (m *Media) StopLocked() {
	if m.extClose != nil {
		m.extClose.Close()
		m.extClose = nil
	}
	m.dropPrevLocked()
	m.Gen.Add(1)
	if m.Live || m.blind.IsZero() {
		m.blind = time.Now()
	}
	m.Live = false
	if m.Cmd != nil && m.Cmd.Process != nil {
		m.Cmd.Process.Kill()
	}
	m.Cmd = nil
}

// againLocked memulai encoder lagi sesudah wait, kecuali sudah dimulai atau dihentikan yang lain lebih dulu.
func (m *Media) againLocked(wait time.Duration) {
	gen := m.Gen.Load()
	time.AfterFunc(wait, func() {
		m.Mu.Lock()
		defer m.Mu.Unlock()
		if m.Gen.Load() == gen && m.Users > 0 {
			m.startLocked()
		}
	})
}

// Batas gambar pertama ffmpeg proses ini dan agen, dan pembuka aliran agen; variabel hanya untuk tes.
var (
	firstPictureWait = firstPictureMax
	agentPictureWait = agentPictureMax
	openAgentVideo   = agent.AgentVideoSource
)

// checkFirst: encoder gen seharusnya sudah mengirim gambar pertamanya. Yang jalan tanpa gambar dihentikan, dihitung gagal, dan
// dicoba lagi dengan jeda dan batas yang makin panjang. Layar yang mati ditunggu saja dan tidak pernah dinyalakan dari sini: ffmpeg yang
// menunggu langsung mendapat gambar begitu layarnya menyala.
func (m *Media) checkFirst(gen int64, limit time.Duration) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Gen.Load() != gen || m.Users == 0 || m.Live {
		return
	}
	off, lit := ScreenLit.Get()
	d := pictureWait(time.Now(), m.StartedAt, lit, off || m.hiddenLocked(), limit)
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
	m.Fails++
	m.slow++
	wait := retryWait(m.Fails)
	m.refuseLocked("")
	log.Printf("encoder jalan %v tanpa satu gambar pun (gagal ke-%d): dihentikan, coba lagi %v", limit, m.Fails, wait)
	m.StopLocked()
	m.againLocked(wait)
}

func (m *Media) startLocked() {
	eff := m.EffLocked()
	m.swapLocked(eff)
	WatchScreenLit()
	gen := m.Gen.Load()
	m.Run, m.Src.Agent, m.thinned = eff, m.SecureOn, false
	m.grab.reset()
	if m.SecureOn {
		if rc, err := openAgentVideo(eff, m.EncoderName, m.slow); err == nil {
			m.extClose = rc
			m.StartedAt = time.Now()
			limit := FirstPictureLimit(agentPictureWait, m.slow)
			time.AfterFunc(limit, func() { m.checkFirst(gen, limit) })
			go func() {
				m.ReadAgent(gen, rc)
				rc.Close()
				m.Mu.Lock()
				defer m.Mu.Unlock()
				if m.Gen.Load() != gen {
					return
				}
				// desktop berganti (kunci -> UAC -> Default) atau agen berhenti: sambung ulang cepat
				if !m.Live {
					m.Fails++
					m.slow++
				}
				m.StopLocked()
				m.againLocked(agentRetryWait(m.Fails))
			}()
			return
		} else if m.AgentOnly {
			m.Fails++
			common.LogRare("agen tidak bisa dibuka (%v); coba lagi", err)
			time.AfterFunc(time.Second, func() {
				m.Mu.Lock()
				defer m.Mu.Unlock()
				if m.Gen.Load() == gen && m.Users > 0 {
					m.startLocked()
				}
			})
			return
		} else {
			log.Printf("agen tidak bisa dibuka (%v); pakai ffmpeg biasa", err)
			m.Src.Agent = false
		}
	}
	args := m.Args(m.EncoderName, eff, false)
	cmd := exec.Command(m.Ffmpeg, args...)
	winapi.HideWindow(cmd)
	if m.EncoderName != "libx264" {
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
			if m.Gen.Load() == gen {
				m.grab.add(PreciseNow())
			}
		}}
	}
	if err := cmd.Start(); err != nil {
		m.Fails++
		wait := time.Duration(min(m.Fails, 10)) * time.Second
		log.Printf("ffmpeg gagal start: %v (coba lagi %v)", err, wait)
		time.AfterFunc(wait, func() {
			m.Mu.Lock()
			defer m.Mu.Unlock()
			if m.Gen.Load() == gen && m.Users > 0 && m.Cmd == nil {
				m.startLocked()
			}
		})
		return
	}
	winapi.JobAssign(cmd.Process.Pid)
	m.Cmd = cmd
	m.StartedAt = time.Now()
	limit := FirstPictureLimit(firstPictureWait, m.slow)
	time.AfterFunc(min(limit, overlapWait), func() { m.checkFirst(gen, limit) })
	log.Printf("encoder %s jalan: monitor %d, %d fps, %d kbps", m.EncoderName, eff.Monitor, eff.FPS, eff.BitrateKbps)
	go func() {
		m.readFLV(gen, stdout)
		cmd.Wait()
		m.Mu.Lock()
		defer m.Mu.Unlock()
		if m.prev != nil && m.prev.gen == gen { // berhenti sendiri sebelum penggantinya mengirim gambar
			m.prev, m.blind = nil, time.Now()
			return
		}
		if m.Gen.Load() != gen {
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
		if !m.Live || time.Since(m.StartedAt) < 3*time.Second {
			m.Fails++
		} else {
			m.Fails, m.slow = 0, 0
		}
		m.StopLocked()
		m.againLocked(retryWait(m.Fails))
	}()
}

// ReadAgent membaca aliran agen: cara tangkapnya dulu (AgentHead), lalu gambarnya.
func (m *Media) ReadAgent(gen int64, r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	if h, ok := readAgentHead(br); ok {
		m.Mu.Lock()
		if m.Gen.Load() == gen {
			m.Src.Gdi = h.GDI
		}
		m.Mu.Unlock()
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

func init() { network.WireClock = PreciseNow }

// PreciseNow = jam untuk mengukur jarak antar-frame dan waktu kirim paket. time.Now di Windows hanya maju tiap detak sistem
// (sampai 15,6 ms), sekasar antrean dan jarak frame yang diukur.
func PreciseNow() time.Duration {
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
				m.Mu.Lock()
				last := m.lastWrite
				if first {
					log.Printf("frame pertama %v setelah encoder start", now.Sub(m.StartedAt).Round(time.Millisecond))
				}
				m.Mu.Unlock()
				dur = common.FrameGap(last, now)
			}
			first = false
			lastTS = ts
			// cek generasi dan tulis di bawah kunci yang sama: frame dari encoder lama tidak boleh
			// menyelip setelah gambar pertama encoder baru
			m.Mu.Lock()
			if m.Gen.Load() == gen {
				m.dropPrevLocked()
				m.Fails, m.slow, m.Live, m.blind = 0, 0, true, time.Time{}
				if !m.thinned { // semua yang ditangkap juga keluar
					m.grab.add(PreciseNow())
				}
			} else if p := m.prev; p == nil || p.gen != gen {
				m.Mu.Unlock()
				return
			} else if p.moved.IsZero() && len(au) > StillPicture && now.Sub(m.StartedAt) >= overlapWait {
				p.moved = now
			}
			common.WriteFrame(m.Video, au, dur)
			m.lastWrite = now
			if key {
				m.lastKey.Store(now.UnixNano())
			}
			m.Mu.Unlock()
			m.Frames.Add(1)
			m.Bytes.Add(int64(len(au)))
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

// Job object: semua ffmpeg ikut mati kalau fargrip.exe ditutup/crash.

const (
	H264FmtpHigh = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640032"
)
