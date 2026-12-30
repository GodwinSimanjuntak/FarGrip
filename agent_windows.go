package main

// Agen SYSTEM (dijalankan oleh layanan di sesi layar aktif): menangkap layar pada desktop input yang aktif
// (termasuk layar kunci / UAC / login) dan menyuntikkan input di sana. Aplikasi FarGrip biasa memintanya lewat pipa.
//
// Keamanan: pipa (agentpipe.go) hanya menerima klien lokal (bukan jaringan) dari sesi yang sama dengan agen, dan hanya
// exe yang sama persis dengan agen. ffmpeg yang dijalankan HANYA ffmpeg.exe di samping exe agen (Program Files),
// dengan argumen yang disusun agen sendiri dari angka-angka yang dibatasi; klien tidak bisa menyuruh menjalankan hal lain.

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

	"golang.org/x/sys/windows"
)

var (
	agK32            = windows.NewLazySystemDLL("kernel32.dll")
	procPipeClientSS = agK32.NewProc("GetNamedPipeClientSessionId")
	procSetThreadDsk = secUser32.NewProc("SetThreadDesktop")
	procSendSAS      = windows.NewLazySystemDLL("sas.dll").NewProc("SendSAS")
)

type agentHello struct {
	Role    string       `json:"role"` // "video" | "input" | "sync" | "update" | "version" | "layar"
	FPS     int          `json:"fps"`
	Bitrate int          `json:"bitrate"`
	MaxW    int          `json:"maxWidth"`
	Monitor int          `json:"monitor"`
	Enc     string       `json:"enc,omitempty"`     // encoder yang jalan di host (dipakai bila ada di daftar encoderOrder)
	Cursor  bool         `json:"cursor,omitempty"`  // gambar kursor ke video (pengaturan "gambar kursor" penonton)
	Smooth  bool         `json:"smooth,omitempty"`  // encoder host sedang di perlakuan Mulus: bitrate kecil, VBV jangan ikut mengecil
	Head    bool         `json:"head,omitempty"`    // kirim baris agentHead sebelum FLV
	Fails   int          `json:"fails,omitempty"`   // berturut-turut tanpa gambar: tiap cara tangkap ditunggu lebih lama
	Release *releaseInfo `json:"release,omitempty"` // role "update" (update_windows.go)
	Act     string       `json:"act,omitempty"`     // role "layar" (virtscreen.go): virtSetup, atau virtOpen dengan ukuran W x H, FPS, dan kartu GPU
	W       int          `json:"w,omitempty"`
	H       int          `json:"h,omitempty"`
	GPU     string       `json:"gpu,omitempty"`
}

// Cara agen menangkap layar, dari yang paling mulus: DXGI (ddagrab) di monitor utama dengan encoder host, DXGI
// dengan x264, lalu GDI (gdigrab) seluruh layar. Windows mengizinkan proses SYSTEM memakai DXGI di layar aman
// (kunci / UAC / login); GDI hanya cadangan bila DXGI ditolak di PC itu.
type agentMode struct {
	dda bool
	enc string
}

func (m agentMode) String() string {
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

// agentModes = urutan cara tangkap untuk desktop itu: yang terakhir berhasil dulu, lalu dari yang paling mulus.
func agentModes(enc, desk string) []agentMode {
	all := []agentMode{}
	for _, e := range encoderOrder {
		if e == enc && e != "libx264" {
			all = append(all, agentMode{dda: true, enc: e})
		}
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
	for i, m := range listMonitors() {
		if m.Primary {
			return i
		}
	}
	return 0
}

// agentFFLog = agent-ffmpeg.log untuk semua ffmpeg agen; 0 = tidak bisa dibuka. Dibuka sekali, sebelum agen melayani: pengguna
// biasa bisa membuat pembukaannya menunggu, dan gambar layar kunci tidak boleh ikut menunggu tiap kali ffmpeg dimulai.
var agentFFLog windows.Handle

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	session := fs.Uint("session", 0, "id sesi Windows")
	fs.Parse(args)
	done := prepare()
	svcStart("agent")
	agentFFLog = svcData.childLog("agent-ffmpeg.log")
	done()
	log.Printf("==== agen mulai (sesi %d)", *session)
	setDPIAware()
	agentVirt.Store(true) // sebelum video pertama: koordinat untuk seluruh layar (seperti GDI)
	watchScreenLit()
	exitWithService()
	err := serveAgent(uint32(*session))
	log.Fatalf("agen berhenti: %v", err) // layanan menjalankan yang baru
}

var procPipeClientPID = agK32.NewProc("GetNamedPipeClientProcessId")

// pipeClientTrusted: hanya FarGrip.exe dengan isi yang PERSIS sama dengan agen ini (build yang sama) yang boleh
// memakai pipa. Program lain milik pengguna (mis. malware tanpa hak admin) tidak bisa lagi menyuruh agen SYSTEM
// mengetik / mengeklik di layar UAC. Mengembalikan alasan penolakan, atau "" bila diterima.
func pipeClientTrusted(h windows.Handle) string {
	var pid uint32
	if r, _, _ := procPipeClientPID.Call(uintptr(h), uintptr(unsafe.Pointer(&pid))); r == 0 {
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
	own, err := ownExe()
	if err != nil {
		return fmt.Sprintf("exe agen sendiri tidak terbaca: %v", err)
	}
	switch got, err := exeOf(img, own.size); {
	case err != nil:
		return fmt.Sprintf("%s tidak bisa diperiksa: %v", img, err)
	case got != own:
		return fmt.Sprintf("%s bukan FarGrip versi yang sama dengan layanan (mulai ulang FarGrip, atau perbarui layanannya)", img)
	}
	return ""
}

// pipeClientSID = SID pengguna Windows pemilik proses klien pipa ("" bila tidak terbaca). Dipakai untuk sinkron
// identitas: host SYSTEM hanya menerima identitas dari pengguna Windows pemiliknya (unattended_windows.go).
func pipeClientSID(h windows.Handle) string {
	var pid uint32
	if r, _, _ := procPipeClientPID.Call(uintptr(h), uintptr(unsafe.Pointer(&pid))); r == 0 {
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

func agentServe(f *os.File, sid string) {
	defer guard("agen")
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<16)
	line, err := br.ReadString('\n')
	if err != nil || len(line) > 4096 {
		return
	}
	var hello agentHello
	if json.Unmarshal([]byte(line), &hello) != nil {
		return
	}
	switch hello.Role {
	case "video":
		agentVideo(f, hello)
	case "input":
		agentInput(br, hello)
	case "sync": // aplikasi mengirim identitas & pengaturan untuk host SYSTEM (akses tanpa pengawasan)
		agentSync(br, f, sid)
	case "update": // aplikasi terpasang meminta update (update_windows.go)
		agentUpdate(f, hello)
	case "layar": // layar virtual untuk "Matikan layar" (virtdriver_windows.go)
		agentScreen(br, f, hello)
	case "version": // aplikasi memeriksa apakah agen sudah ikut diperbarui
		io.WriteString(f, version+"\n")
	}
}

// inputDeskName = nama desktop input saat ini ("Default", "Winlogon", ...); "" bila tidak terbaca.
func inputDeskName() string {
	h, _, _ := procOpenInDesk.Call(0, 0, 0x0001)
	if h == 0 {
		return ""
	}
	defer procCloseDesk.Call(h)
	var name [64]uint16
	var need uint32
	if r, _, _ := procGetUObjInf.Call(h, 2, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&need))); r == 0 {
		return ""
	}
	return windows.UTF16ToString(name[:])
}

// agentFFArgs: argumen ffmpeg agen untuk cara tangkap mode; semua angka dibatasi (agentPicks), encoder hanya dari daftar.
// DXGI memakai pipeline yang sama dengan host (Media.args) di monitor mon. GDI (cadangan) dibuat ringan supaya tetap
// responsif: lebar maks 1280, maks 30 fps, x264 "zerolatency" dengan sliced threads (tidak menahan frame).
// Kursor hanya digambar ke video bila penonton memintanya; biasanya kursor penonton sendiri yang tampil, jadi tidak
// ada kursor kedua yang tertinggal di gambar.
func agentFFArgs(h agentHello, mode agentMode, mon int) []string {
	draw := "0"
	if h.Cursor {
		draw = "1"
	}
	s := agentPicks(VideoSettings{BitrateKbps: h.Bitrate, FPS: h.FPS, DrawCursor: h.Cursor, MaxWidth: h.MaxW}, !mode.dda)
	if mode.dda {
		s.Monitor = mon
		a := (&Media{}).args(mode.enc, s, false)
		if i := slices.Index(a, "-bufsize"); h.Smooth && i >= 0 { // sebesar di 30 fps, supaya teks tidak buram di FPS yang lebih tinggi
			a[i+1] = fmt.Sprintf("%dk", vbvKbit(s.BitrateKbps, min(s.FPS, smoothFPS), false))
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
func agentVideo(out io.Writer, h agentHello) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	ff := filepath.Join(filepath.Dir(exe), "ffmpeg.exe")
	desk := inputDeskName()
	if desk == "" {
		log.Printf("desktop input tidak terbaca")
		return
	}
	mon := primaryMonitor()
	var proc windows.Handle
	var stdout *os.File
	var first []byte
	var head agentHead
	for _, mode := range agentModes(h.Enc, desk) {
		p, so, err := startOnDesktop(ff, agentFFArgs(h, mode, mon), desk)
		if err != nil {
			log.Printf("ffmpeg di desktop %s gagal: %v", desk, err)
			return
		}
		// cara yang ditolak di desktop ini (mis. DXGI) membuat ffmpeg langsung berhenti tanpa data
		if b, err := readFirst(so, firstPictureLimit(agentTryMax, h.Fails)); err == nil {
			proc, stdout, first, head = p, so, b, agentHead{GDI: !mode.dda}
			off, _ := screenLit.get()
			agentKeep(desk, mode, off)
			agentVirt.Store(!mode.dda)
			agentMon.Store(int32(mon))
			log.Printf("tangkap layar pada desktop %s: %s", desk, mode)
			break
		} else {
			log.Printf("tangkap layar %s pada desktop %s tidak jalan (%v), coba cara berikutnya", mode, desk, err)
		}
		windows.TerminateProcess(p, 0)
		windows.CloseHandle(p)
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

// readFirst menunggu data pertama dari ffmpeg (paling lama d); error bila ffmpeg berhenti atau tidak mengirim apa pun.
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
		return nil, errors.New("tidak ada gambar")
	}
}

// startOnDesktop menjalankan exe pada desktop "winsta0\<desk>" dengan stdout ditangkap; stderr ke agentFFLog.
func startOnDesktop(exe string, args []string, desk string) (windows.Handle, *os.File, error) {
	if _, err := os.Stat(exe); err != nil {
		return 0, nil, errors.New("ffmpeg.exe tidak ada di samping agen: " + exe)
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var rd, wr windows.Handle
	if err := windows.CreatePipe(&rd, &wr, &sa, 1<<20); err != nil {
		return 0, nil, err
	}
	windows.SetHandleInformation(rd, windows.HANDLE_FLAG_INHERIT, 0)
	nul, _ := windows.CreateFile(utf16("NUL"), windows.GENERIC_READ, windows.FILE_SHARE_READ, &sa, windows.OPEN_EXISTING, 0, 0)
	si := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{})), Desktop: utf16(`winsta0\` + desk),
		Flags: windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW, ShowWindow: 0, StdInput: nul, StdOutput: wr, StdErr: agentFFLog}
	var pi windows.ProcessInformation
	cmd := windows.ComposeCommandLine(append([]string{exe}, args...))
	err := windows.CreateProcess(nil, utf16(cmd), nil, nil, true, 0x08000000 /* CREATE_NO_WINDOW */, nil, nil, &si, &pi)
	windows.CloseHandle(wr)
	if nul != 0 {
		windows.CloseHandle(nul)
	}
	if err != nil {
		windows.CloseHandle(rd)
		return 0, nil, err
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, os.NewFile(uintptr(rd), "ffout"), nil
}

// agentInput membaca pesan input (JSON, satu per baris, format sama dengan DataChannel "input") dan
// menyuntikkannya di desktop input aktif (thread khusus dari serveInput: SetThreadDesktop berlaku per thread).
func agentInput(br *bufio.Reader, h agentHello) {
	in := NewInput(&Media{settings: VideoSettings{Monitor: h.Monitor}}, nil)
	in.virt = true
	var cur uintptr
	curName := ""
	serveInput(br, func(data []byte) {
		if n := inputDeskName(); n != "" && n != curName {
			if d, _, _ := procOpenInDesk.Call(0, 0, 0x10000000 /* GENERIC_ALL */); d != 0 {
				if r, _, _ := procSetThreadDsk.Call(d); r != 0 {
					if cur != 0 {
						procCloseDesk.Call(cur)
					}
					cur, curName = d, n
				} else {
					procCloseDesk.Call(d)
				}
			}
		}
		if strings.TrimSpace(string(data)) == `["sas"]` { // Ctrl+Alt+Delete: dikirim layanan (sas_windows.go)
			requestSAS()
			return
		}
		// koordinat mengikuti gambar agen: seluruh layar virtual (GDI) atau monitor yang ditangkap (DXGI)
		in.virt = agentVirt.Load()
		in.media.mu.Lock()
		in.media.settings.Monitor = int(agentMon.Load())
		in.media.mu.Unlock()
		in.Handle(data)
	}, in.ReleaseAll)
}
