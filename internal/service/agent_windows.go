package service

// Agen SYSTEM (dijalankan oleh layanan di sesi layar aktif): menangkap layar pada desktop input yang aktif
// (termasuk layar kunci / UAC / login) dan menyuntikkan input di sana. Aplikasi FarGrip biasa memintanya lewat pipa.
//
// Keamanan: pipa (agentpipe.go) hanya menerima klien lokal (bukan jaringan) dari sesi yang sama dengan agen, dan hanya
// exe yang sama persis dengan agen. Yang dijalankan HANYA ffmpeg.exe dan perekam di samping exe agen (Program Files),
// dengan argumen dan perintah yang disusun agen sendiri dari angka-angka yang dibatasi; klien tidak bisa menyuruh menjalankan hal lain.

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/install"
	"fargrip/internal/media"
	"fargrip/internal/network"
	"fargrip/internal/privacy"
	"fargrip/internal/update"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	procPipeClientSS = agent.AgK32.NewProc("GetNamedPipeClientSessionId")
	procSetThreadDsk = agent.SecUser32.NewProc("SetThreadDesktop")
)

// Cara agen menangkap layar, dari yang paling mulus: perekam sendiri (media.RekamBeside) atau ffmpeg dengan DXGI (ddagrab) di monitor
// utama dengan encoder host, DXGI dengan x264, lalu GDI (gdigrab) seluruh layar. Windows mengizinkan proses SYSTEM memakai DXGI di layar
// aman (kunci / UAC / login); GDI hanya cadangan bila DXGI ditolak di PC itu.
type agentMode struct {
	dda bool
	enc string
	own bool // perekam sendiri
}

// worthAfterHang: cara ini masih patut dicoba sesudah perekam sendiri jalan tanpa mengirim gambar. Yang macet tangkapan DXGI-nya atau
// encoder kartu grafisnya, jadi hanya yang tidak memakai salah satunya.
func (m agentMode) worthAfterHang() bool { return !m.dda || !m.own && m.enc == "libx264" }

func (m agentMode) String() string {
	if m.own {
		return "perekam + " + m.enc
	}
	if m.dda {
		return "DXGI + " + m.enc
	}
	return "GDI + libx264"
}

var (
	// input agen mengikuti cara tangkap yang sedang dipakai: seluruh layar virtual (GDI) atau satu monitor (DXGI)
	agentVirt atomic.Bool
	agentMon  atomic.Int32
	// cara yang terakhir berhasil per desktop ("Winlogon", "Default"), supaya restart (keyframe) tidak mencoba ulang
	// cara yang gagal
	agentOK sync.Map
)

// agentModes = urutan cara tangkap untuk desktop itu: yang terakhir berhasil dulu, lalu dari yang paling mulus. own: perekam sendiri
// terpasang. Host SYSTEM tidak menguji encodernya sendiri (media.AgentSuffix), jadi semua encoder kartu grafis dicoba lewat perekam, yang
// langsung menolak yang bukan milik kartu grafis layarnya.
func agentModes(enc, desk string, own bool) []agentMode {
	all, late := []agentMode{}, []agentMode{}
	_, auto := strings.CutSuffix(enc, media.AgentSuffix)
	for _, e := range media.EncoderOrder {
		if e == "libx264" {
			continue
		}
		if own && (e == enc || auto) {
			all = append(all, agentMode{dda: true, enc: e, own: true})
		}
		if e == enc {
			late = append(late, agentMode{dda: true, enc: e})
		}
	}
	all = append(all, late...)
	if own {
		all = append(all, agentMode{dda: true, enc: "libx264", own: true})
	}
	all = append(all, agentMode{dda: true, enc: "libx264"}, agentMode{})
	if v, ok := agentOK.Load(desk); ok {
		last := v.(agentMode)
		out := []agentMode{last}
		for _, m := range all {
			if m != last {
				out = append(out, m)
			}
		}
		return out
	}
	return all
}

// agentKeep mengingat cara yang berhasil. Kecuali cara cadangan selagi layarnya mati (dark): DXGI tidak memberi gambar karena itu,
// bukan karena ditolak, jadi dicoba lagi pada aliran berikutnya.
func agentKeep(desk string, mode agentMode, dark bool) {
	if mode.dda || !dark {
		agentOK.Store(desk, mode)
	}
}

// primaryMonitor = nomor output DXGI monitor utama (tempat kotak password / UAC tampil).
func primaryMonitor() int {
	for i, m := range winapi.ListMonitors() {
		if m.Primary {
			return i
		}
	}
	return 0
}

// monitorName = nama Windows monitor nomor i; "" = yang pertama.
func monitorName(i int) string {
	if l := winapi.ListMonitors(); i >= 0 && i < len(l) {
		return l[i].Name
	}
	return ""
}

// agentFFLog = agent-ffmpeg.log untuk semua ffmpeg agen; 0 = tidak bisa dibuka. Dibuka sekali, sebelum agen melayani: pengguna
// biasa bisa membuat pembukaannya menunggu, dan gambar layar kunci tidak boleh ikut menunggu tiap kali ffmpeg dimulai.
var agentFFLog windows.Handle

func RunAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	session := fs.Uint("session", 0, "id sesi Windows")
	fs.Parse(args)
	done := config.Prepare()
	SvcStart("agent")
	agentFFLog = config.SvcData.ChildLog("agent-ffmpeg.log")
	done()
	log.Printf("==== agen mulai (sesi %d)", *session)
	winapi.SetDPIAware()
	agentVirt.Store(true) // sebelum video pertama: koordinat untuk seluruh layar (seperti GDI)
	media.WatchScreenLit()
	install.ExitWithService()
	err := ServeAgent(uint32(*session))
	log.Fatalf("agen berhenti: %v", err) // layanan menjalankan yang baru
}

var (
	procPipeClientPID = agent.AgK32.NewProc("GetNamedPipeClientProcessId")
	procPeekPipe      = agent.AgK32.NewProc("PeekNamedPipe")
	procGPUClass      = windows.NewLazySystemDLL("gdi32.dll").NewProc("D3DKMTSetProcessSchedulingPriorityClass")
	errNotRekam       = errors.New("bukan perekam layar FarGrip")
)

// pipeClientTrusted: hanya FarGrip.exe dengan isi yang PERSIS sama dengan agen ini (build yang sama) yang boleh
// memakai pipa. Program lain milik pengguna (mis. malware tanpa hak admin) tidak bisa lagi menyuruh agen SYSTEM
// mengetik / mengeklik di layar UAC. Mengembalikan alasan penolakan, atau "" bila diterima.
func pipeClientTrusted(h windows.Handle) string {
	pid := pipeClientPID(h)
	if pid == 0 {
		return "PID klien tidak terbaca"
	}
	if pid == uint32(os.Getpid()) {
		return ""
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Sprintf("proses %d tidak bisa dibuka: %v", pid, err)
	}
	defer windows.CloseHandle(p)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(p, 0, &buf[0], &n); err != nil {
		return fmt.Sprintf("path proses %d tidak terbaca", pid)
	}
	return clientExeRefused(windows.UTF16ToString(buf[:n]))
}

// clientExeRefused = kenapa klien dengan exe img ditolak; "" bila isinya persis sama dengan exe agen ini. Klien diperiksa satu
// per satu, dan selama itu agen tidak menjawab siapa pun: exe yang besar tidak dibaca, dan yang sedang ditahan tidak ditunggu.
func clientExeRefused(img string) string {
	own, err := install.OwnExe()
	if err != nil {
		return fmt.Sprintf("exe agen sendiri tidak terbaca: %v", err)
	}
	switch got, err := install.ExeOf(img, own.Size); {
	case err != nil:
		return fmt.Sprintf("%s tidak bisa diperiksa: %v", img, err)
	case got != own:
		return fmt.Sprintf("%s bukan FarGrip versi yang sama dengan layanan (mulai ulang FarGrip, atau perbarui layanannya)", img)
	}
	return ""
}

// pipeClientPID = proses klien pipa; 0 bila tidak terbaca.
func pipeClientPID(h windows.Handle) (pid uint32) {
	if r, _, _ := procPipeClientPID.Call(uintptr(h), uintptr(unsafe.Pointer(&pid))); r == 0 {
		return 0
	}
	return pid
}

// pipeClientSID = SID pengguna Windows pemilik proses klien pipa ("" bila tidak terbaca). Dipakai untuk sinkron
// identitas: host SYSTEM hanya menerima identitas dari pengguna Windows pemiliknya (unattended_windows.go).
func pipeClientSID(h windows.Handle) string {
	pid := pipeClientPID(h)
	if pid == 0 {
		return ""
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	var tok windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &tok); err != nil {
		return ""
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return ""
	}
	return u.User.Sid.String()
}

func agentServe(f *os.File, sid string, pid uint32) {
	defer common.Guard("agen")
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<16)
	line, err := br.ReadString('\n')
	if err != nil || len(line) > 4096 {
		return
	}
	var hello agent.AgentHello
	if json.Unmarshal([]byte(line), &hello) != nil {
		return
	}
	switch hello.Role {
	case "video":
		left, _ := br.Peek(br.Buffered())
		agentVideo(bufio.NewReader(&orderPipe{f: f, left: slices.Clone(left)}), f, hello)
	case "input":
		AgentInput(br, hello)
	case "sync": // aplikasi mengirim identitas & pengaturan untuk host SYSTEM (akses tanpa pengawasan)
		config.AgentSync(br, f, sid)
	case "update": // aplikasi terpasang meminta update (update_windows.go)
		update.AgentUpdate(f, hello)
	case "layar": // layar virtual untuk "Matikan layar" (virtdriver_windows.go)
		privacy.AgentScreen(br, f, hello)
	case "version": // aplikasi memeriksa apakah agen sudah ikut diperbarui
		io.WriteString(f, common.Version+"\n")
	case "hold": // aplikasi mendengarkan apakah keyboard dan mouse PC ini masih ditahan (AgentInput); diulang supaya ia tahu agennya hidup
		for {
			st, next := holdNews.Get()
			b, _ := json.Marshal(st)
			if _, err := f.Write(append(b, '\n')); err != nil {
				return
			}
			select {
			case <-next:
			case <-time.After(input.HoldBeat):
			}
		}
	case "cover": // lapisan di atas menu Start selama layar privasi tampil
		privacy.AgentCover(br, f, hello, pid)
	case "gpu":
		reply := "ok"
		if err := boostRekam(hello.Pid); err != nil {
			reply = err.Error()
		}
		io.WriteString(f, reply+"\n")
	}
}

// boostRekam mendahulukan proses pid di kartu grafis, hanya bila itu perekam layar di samping exe agen ini. Paling tinggi HIGH, sama dengan
// yang diminta perekamnya sendiri (utamakan di perekam.c).
func boostRekam(pid int) error {
	own := media.RekamBeside()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_SET_INFORMATION, false, uint32(max(pid, 0)))
	if err != nil {
		return fmt.Errorf("proses %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return fmt.Errorf("proses %d: %w", pid, err)
	}
	if own == "" || !strings.EqualFold(windows.UTF16ToString(buf[:n]), own) {
		return errNotRekam
	}
	if err := procGPUClass.Find(); err != nil {
		return err
	}
	const high = 4 // D3DKMT_SCHEDULINGPRIORITYCLASS_HIGH
	if st, _, _ := procGPUClass.Call(uintptr(h), high); uint32(st) != 0 {
		return fmt.Errorf("ditolak Windows (%08x)", uint32(st))
	}
	return nil
}

// inputDeskName = nama desktop input saat ini ("Default", "Winlogon", ...); "" bila tidak terbaca.
func inputDeskName() string {
	h, _, _ := agent.ProcOpenInDesk.Call(0, 0, 0x0001)
	if h == 0 {
		return ""
	}
	defer agent.ProcCloseDesk.Call(h)
	var name [64]uint16
	var need uint32
	if r, _, _ := agent.ProcGetUObjInf.Call(h, 2, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&need))); r == 0 {
		return ""
	}
	return windows.UTF16ToString(name[:])
}

// agentFFArgs: argumen ffmpeg agen untuk cara tangkap mode; semua angka dibatasi (AgentPicks), encoder hanya dari daftar.
// DXGI memakai pipeline yang sama dengan host (Media.args) di monitor mon. GDI (cadangan) dibuat ringan supaya tetap
// responsif: lebar maks 1280, maks 30 fps, x264 "zerolatency" dengan sliced threads (tidak menahan frame).
// Kursor hanya digambar ke video bila penonton memintanya; biasanya kursor penonton sendiri yang tampil, jadi tidak
// ada kursor kedua yang tertinggal di gambar.
func agentFFArgs(h agent.AgentHello, mode agentMode, mon int) []string {
	draw := "0"
	if h.Cursor {
		draw = "1"
	}
	asked := network.VideoSettings{BitrateKbps: h.Bitrate, FPS: h.FPS, DrawCursor: h.Cursor, MaxWidth: h.MaxW}
	if mode.own {
		if h.Smooth {
			asked.Mode = network.ModeSmooth
		}
		return media.RekamArgs(mode.enc, media.OwnPicks(asked), monitorName(mon))
	}
	s := media.AgentPicks(asked, !mode.dda)
	if mode.dda {
		s.Monitor = mon
		a := (&media.Media{}).Args(mode.enc, s, false)
		if i := slices.Index(a, "-bufsize"); h.Smooth && i >= 0 { // sebesar di 30 fps, supaya teks tidak buram di FPS yang lebih tinggi
			a[i+1] = fmt.Sprintf("%dk", network.VbvKbit(s.BitrateKbps, min(s.FPS, network.SmoothFPS), false))
		}
		return a
	}
	fps, br, w := s.FPS, s.BitrateKbps, s.MaxWidth
	vf := fmt.Sprintf("scale='min(%d,iw)':-2,format=yuv420p", w)
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin",
		"-probesize", "32", "-fflags", "nobuffer",
		"-f", "gdigrab", "-framerate", strconv.Itoa(fps), "-draw_mouse", draw, "-i", "desktop",
		"-vf", vf, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-flags", "low_delay",
		"-x264-params", "rc-lookahead=0:sync-lookahead=0", "-bf", "0", "-g", strconv.Itoa(fps * 300),
		// sama seperti encoder utama: keyframe hanya saat diminta, dan tiap frame (termasuk keyframe) dibatasi
		// ~2 frame data supaya tidak ada lonjakan yang membuat gambar tersendat di jalur internet
		"-b:v", fmt.Sprintf("%dk", br), "-maxrate", fmt.Sprintf("%dk", br), "-bufsize", fmt.Sprintf("%dk", br*2/fps), "-an",
		"-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1"}
}

// agentVideo menjalankan ffmpeg pada desktop input aktif dan mengalirkan FLV ke klien.
// Bila desktop input berganti (kunci -> UAC -> Default), alirannya diakhiri; klien menyambung ulang dan ffmpeg baru
// dijalankan pada desktop yang baru.
//
// in = yang ditulis klien di pipanya: perintah untuk perekam (media.RekamOrder).
func agentVideo(in *bufio.Reader, out io.Writer, h agent.AgentHello) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	ff, own := filepath.Join(filepath.Dir(exe), "ffmpeg.exe"), media.RekamBeside()
	desk := inputDeskName()
	if desk == "" {
		log.Printf("desktop input tidak terbaca")
		return
	}
	mon := primaryMonitor()
	var proc windows.Handle
	var stdout *os.File
	var first []byte
	var head media.AgentHead
	hung := false // perekam jalan tanpa mengirim gambar
	for _, mode := range agentModes(h.Enc, desk, own != "") {
		if hung && !mode.worthAfterHang() {
			continue
		}
		bin, limit := ff, media.AgentTryMax
		if mode.own {
			bin, limit = own, media.AgentRekamMax
		}
		p, si, so, err := startOnDesktop(bin, agentFFArgs(h, mode, mon), desk)
		if err != nil && mode.own { // mis. ditahan antivirus
			log.Printf("perekam di desktop %s gagal: %v", desk, err)
			continue
		}
		if err != nil {
			log.Printf("ffmpeg di desktop %s gagal: %v", desk, err)
			return
		}
		// cara yang ditolak di desktop ini (mis. DXGI) membuat ffmpeg langsung berhenti tanpa data
		if b, err := readFirst(so, media.FirstPictureLimit(limit, h.Fails)); err == nil {
			proc, stdout, first, head = p, so, b, media.AgentHead{GDI: !mode.dda, Own: mode.own, Enc: mode.enc}
			if mode.own {
				go agentOrders(in, si)
			} else {
				si.Close()
			}
			off, _ := media.ScreenLit.Get()
			agentKeep(desk, mode, off)
			agentVirt.Store(!mode.dda)
			agentMon.Store(int32(mon))
			log.Printf("tangkap layar pada desktop %s: %s", desk, mode)
			break
		} else {
			log.Printf("tangkap layar %s pada desktop %s tidak jalan (%v), coba cara berikutnya", mode, desk, err)
			hung = hung || mode.own && err == errNoPicture
		}
		windows.TerminateProcess(p, 0)
		windows.CloseHandle(p)
		si.Close()
		so.Close()
		agentOK.Delete(desk)
	}
	if stdout == nil {
		return
	}
	if h.Head {
		line, _ := json.Marshal(head)
		first = append(append(line, '\n'), first...)
	}
	if _, err := out.Write(first); err != nil {
		windows.TerminateProcess(proc, 0)
		windows.CloseHandle(proc)
		stdout.Close()
		return
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(400 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if n := inputDeskName(); n != "" && n != desk {
					windows.TerminateProcess(proc, 0) // desktop berganti: akhiri, klien akan menyambung ulang
					return
				}
			}
		}
	}()
	io.Copy(out, stdout)
	close(done)
	windows.TerminateProcess(proc, 0)
	windows.CloseHandle(proc)
	stdout.Close()
}

// orderPipe membaca yang ditulis klien di pipa f tanpa menahan gambarnya. Pipa agen sinkron: selama satu baca menunggu di sana, Windows
// menahan semua tulisan ke pipa yang sama. Karena itu yang dibaca hanya yang sudah pasti datang.
type orderPipe struct {
	f    *os.File
	left []byte // sudah terbaca bersama AgentHello
}

const orderPoll = 10 * time.Millisecond

func (p *orderPipe) Read(b []byte) (int, error) {
	if len(p.left) > 0 {
		n := copy(b, p.left)
		p.left = p.left[n:]
		return n, nil
	}
	for {
		n, err := pipeWaiting(p.f)
		if err != nil {
			return 0, io.EOF
		}
		if n > 0 {
			return p.f.Read(b[:min(len(b), n)])
		}
		time.Sleep(orderPoll)
	}
}

// pipeWaiting = byte yang sudah menunggu di pipa f.
func pipeWaiting(f *os.File) (int, error) {
	c, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var n uint32
	var gone error
	err = c.Control(func(h uintptr) {
		if r, _, e := procPeekPipe.Call(h, 0, 0, 0, uintptr(unsafe.Pointer(&n)), 0); r == 0 {
			gone = e
		}
	})
	return int(n), errors.Join(err, gone)
}

// agentOrders meneruskan perintah klien ke perekam sampai salah satunya pergi. Tiap perintah disusun ulang dari angka-angkanya.
func agentOrders(in *bufio.Reader, w io.WriteCloser) {
	defer common.Guard("perintah perekam")
	defer w.Close()
	for {
		line, err := in.ReadSlice('\n')
		if err != nil {
			return
		}
		if o := media.RekamOrder(string(line)); o != "" {
			if _, err := io.WriteString(w, o+"\n"); err != nil {
				return
			}
		}
	}
}

var errNoPicture = errors.New("tidak ada gambar")

// readFirst menunggu data pertama dari ffmpeg atau perekam (paling lama d). errNoPicture = ia jalan tanpa mengirim apa pun; error lain = ia
// berhenti.
func readFirst(f *os.File, d time.Duration) ([]byte, error) {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		buf := make([]byte, 64<<10)
		n, err := f.Read(buf)
		ch <- result{buf[:n], err}
	}()
	select {
	case r := <-ch:
		if len(r.b) == 0 {
			if r.err == nil {
				r.err = io.ErrUnexpectedEOF
			}
			return nil, r.err
		}
		return r.b, nil
	case <-time.After(d):
		return nil, errNoPicture
	}
}

// startOnDesktop menjalankan exe pada desktop "winsta0\<desk>" dengan stdin dan stdout ditangkap; stderr ke agentFFLog.
func startOnDesktop(exe string, args []string, desk string) (proc windows.Handle, in, out *os.File, err error) {
	if _, err := os.Stat(exe); err != nil {
		return 0, nil, nil, errors.New("tidak ada di samping agen: " + exe)
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var inRd, inWr, outRd, outWr windows.Handle
	if err := windows.CreatePipe(&inRd, &inWr, &sa, 0); err != nil {
		return 0, nil, nil, err
	}
	defer windows.CloseHandle(inRd)
	if err := windows.CreatePipe(&outRd, &outWr, &sa, 1<<20); err != nil {
		windows.CloseHandle(inWr)
		return 0, nil, nil, err
	}
	defer windows.CloseHandle(outWr)
	windows.SetHandleInformation(inWr, windows.HANDLE_FLAG_INHERIT, 0)
	windows.SetHandleInformation(outRd, windows.HANDLE_FLAG_INHERIT, 0)
	si := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{})), Desktop: winapi.Utf16(`winsta0\` + desk),
		Flags: windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW, ShowWindow: 0, StdInput: inRd, StdOutput: outWr, StdErr: agentFFLog}
	var pi windows.ProcessInformation
	cmd := windows.ComposeCommandLine(append([]string{exe}, args...))
	if err := windows.CreateProcess(nil, winapi.Utf16(cmd), nil, nil, true, 0x08000000 /* CREATE_NO_WINDOW */, nil, nil, &si, &pi); err != nil {
		windows.CloseHandle(inWr)
		windows.CloseHandle(outRd)
		return 0, nil, nil, err
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, os.NewFile(uintptr(inWr), "ffin"), os.NewFile(uintptr(outRd), "ffout"), nil
}

// AgentInput membaca pesan input (JSON, satu per baris, format sama dengan DataChannel "input") dan
// menyuntikkannya di desktop input aktif (thread khusus dari ServeInput: SetThreadDesktop berlaku per thread).
func AgentInput(br *bufio.Reader, h agent.AgentHello) {
	in := input.NewInput(&media.Media{Chosen: network.VideoSettings{Monitor: h.Monitor}}, nil)
	in.Virt = true
	var cur uintptr
	curName := ""
	follow := func() { // desktop yang sedang tampil: input hanya sampai ke sana
		if n := inputDeskName(); n != "" && n != curName {
			if d, _, _ := agent.ProcOpenInDesk.Call(0, 0, 0x10000000 /* GENERIC_ALL */); d != 0 {
				if r, _, _ := procSetThreadDsk.Call(d); r != 0 {
					if cur != 0 {
						agent.ProcCloseDesk.Call(cur)
					}
					cur, curName = d, n
				} else {
					agent.ProcCloseDesk.Call(d)
				}
			}
		}
	}
	hold := &input.Holder{Block: input.BlockPhysical, Free: in.FreePhysical, Tell: func(s input.HoldState) {
		log.Printf("keyboard dan mouse PC ini ditahan: %s %s", common.YaTidak(s.On), s.Why)
		holdNews.Set(s)
	}, Now: time.Now, Locked: func() bool { return config.SessionLocked(agent.OwnSession()) },
		Normal: func() bool { follow(); return inputDeskName() == "Default" && curName == "Default" }}
	input.ServeInput(br, func(data []byte) {
		follow()
		if strings.TrimSpace(string(data)) == `["sas"]` { // Ctrl+Alt+Delete: dikirim layanan (sas_windows.go)
			hold.SAS()
			config.RequestSAS()
			return
		}
		if on, ok := input.HoldOrder(data); ok {
			hold.Order(on)
			return
		}
		// koordinat mengikuti gambar agen: seluruh layar virtual (GDI) atau monitor yang ditangkap (DXGI)
		in.Virt = agentVirt.Load()
		in.Media.Mu.Lock()
		in.Media.Chosen.Monitor = int(agentMon.Load())
		in.Media.Mu.Unlock()
		in.Handle(data)
	}, in.ReleaseAll, hold)
}

// holdNews = keadaan terakhir tahanan input, untuk peran "hold".
var holdNews input.HoldNews
