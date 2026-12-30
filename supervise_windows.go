package main

// Lapisan Win32 pengawas proses layanan; aturannya di supervise.go.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// scmUnit = layanan di Service Control Manager, untuk restartService.
type scmUnit struct{ s *mgr.Service }

func (u scmUnit) query() (uint32, uint32, error) {
	st, err := u.s.Query()
	return uint32(st.State), st.ProcessId, err
}

func (u scmUnit) stop() error {
	_, err := u.s.Control(svc.Stop)
	return err
}

func (u scmUnit) start() error { return u.s.Start() }

// endProcess menghentikan proses milik layanan dan menunggunya sungguh berakhir: selama belum, nama pipa agen masih
// dipegangnya dan agen berikutnya tidak bisa mulai. Handle-nya ikut ditutup.
func endProcess(h windows.Handle, what string) {
	windows.TerminateProcess(h, 0)
	if ev, _ := windows.WaitForSingleObject(h, 5000); ev != windows.WAIT_OBJECT_0 {
		log.Printf("%s belum juga berakhir 5 detik sesudah dihentikan", what)
	}
	windows.CloseHandle(h)
}

// endLeftovers (layanan, sebelum menjalankan agen pertamanya) menghentikan agen dan host SYSTEM yang ditinggalkan layanan
// sebelumnya di folder yang sama (leftover), dan menunggunya berakhir paling lama 5 detik.
func endLeftovers() { endLeftoversIn("") }

// endLeftoversIn = endLeftovers untuk layanan di folder dir; "" = layanan ini sendiri.
func endLeftoversIn(dir string) {
	svc, err := readProc(windows.CurrentProcess(), "")
	if dir != "" {
		svc.dir, svc.sid = dir, sidSystem
	}
	var snap windows.Handle
	if err == nil {
		snap, err = windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	}
	if err != nil {
		log.Printf("proses yang ditinggalkan layanan sebelumnya tidak bisa dicari: %v", err)
		return
	}
	defer windows.CloseHandle(snap)
	var ending sync.WaitGroup
	defer ending.Wait()
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID)
		if err != nil { // dilindungi Windows, atau baru saja berakhir
			continue
		}
		p, err := readProc(h, svc.dir)
		if err != nil {
			log.Printf("proses %d di folder layanan tidak bisa diperiksa, jadi dibiarkan: %v", e.ProcessID, err)
		}
		if p.leftover(svc) {
			what := fmt.Sprintf("proses %d (%s) yang ditinggalkan layanan sebelumnya", e.ProcessID, strings.Join(p.args, " "))
			// selama h terbuka, nomor itu tidak dipakai ulang proses lain
			if end, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, e.ProcessID); err != nil {
				log.Printf("%s tidak bisa dihentikan: %v", what, err)
			} else {
				log.Printf("%s dihentikan", what)
				ending.Go(func() { endProcess(end, what) })
			}
		}
		windows.CloseHandle(h)
	}
}

// readProc membaca keadaan proses h. Bila exe-nya bukan dari folder dir, sisanya tidak dibaca.
func readProc(h windows.Handle, dir string) (p procFacts, err error) {
	if p.dir = processFolder(h); p.dir == "" || dir != "" && !samePath(p.dir, dir) {
		return p, nil
	}
	var t windows.Token
	if err = windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t); err != nil {
		return p, err
	}
	defer t.Close()
	if p.sid, err = tokenSID(t); err != nil {
		return p, err
	}
	p.args, err = processArgs(h)
	return p, err
}

// processArgs = argumen proses h, tanpa nama exe.
func processArgs(h windows.Handle) ([]string, error) {
	buf := make([]uint64, 8200) // UNICODE_STRING dan isinya; satu baris perintah paling besar 64 KB
	if err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)*8), nil); err != nil {
		return nil, ntErr(err)
	}
	args, err := windows.DecomposeCommandLine((*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String())
	runtime.KeepAlive(buf)
	if err == nil && len(args) == 0 {
		err = errors.New("baris perintahnya kosong")
	}
	if err != nil {
		return nil, err
	}
	return args[1:], nil
}

// onServiceGone = pekerjaan terakhir proses ini saat layanannya berakhir (host SYSTEM); nil = tidak ada.
var onServiceGone atomic.Pointer[func()]

// sysHostStopEvent = permintaan layanan supaya host SYSTEM berhenti sendiri; dengan akhiran "Off" bila Windows sedang berakhir. Var karena
// tes memakai nama sendiri.
var sysHostStopEvent = `Global\FarGripSysHostStop`

// sysHostStopWait = lama layanan menunggunya sebelum menghentikannya paksa.
const sysHostStopWait = 1500 * time.Millisecond

// onSysHostStop (host SYSTEM) memanggil f saat layanan memintanya berhenti; ending = Windows sedang berakhir.
func onSysHostStop(f func(ending bool)) {
	ev, err := windows.CreateEvent(nil, 0, 0, utf16(sysHostStopEvent))
	if ev == 0 {
		log.Printf("permintaan berhenti dari layanan tidak bisa ditunggu: %v", err)
		return
	}
	off, _ := windows.CreateEvent(nil, 0, 0, utf16(sysHostStopEvent+"Off"))
	go func() {
		r, _ := windows.WaitForSingleObject(ev, windows.INFINITE)
		o, _ := windows.WaitForSingleObject(off, 0)
		windows.CloseHandle(ev)
		windows.CloseHandle(off)
		if r == windows.WAIT_OBJECT_0 {
			f(off != 0 && o == windows.WAIT_OBJECT_0)
		}
	}()
}

// askSysHostStop (layanan) meminta host SYSTEM h berhenti dan menunggunya sebentar: kunci PC yang masih menunggu pengontrol yang
// putus dikerjakan dulu (sessafter.go), dan bila Windows dimatikan (ending) pengontrolnya dikabari.
func askSysHostStop(h windows.Handle, ending bool) {
	ev, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, utf16(sysHostStopEvent))
	if err != nil {
		return // host SYSTEM-nya belum selesai mulai, atau sudah berakhir
	}
	defer windows.CloseHandle(ev)
	if ending {
		if off, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, utf16(sysHostStopEvent+"Off")); err == nil {
			windows.SetEvent(off)
			windows.CloseHandle(off)
		}
	}
	if windows.SetEvent(ev) == nil {
		windows.WaitForSingleObject(h, uint32(sysHostStopWait.Milliseconds()))
	}
}

// exitWithService mengakhiri proses ini begitu layanan yang menjalankannya berakhir, juga bila layanan itu mati
// mendadak. Tanpa ini agen yatim terus memegang nama pipa, dan agen dari layanan yang baru tidak pernah bisa mulai.
// (Job object tidak bisa dipakai: semua proses di dalamnya harus satu sesi, sedangkan layanan ada di sesi 0.)
func exitWithService() {
	pid := os.Getppid()
	if pid <= 0 {
		log.Printf("proses layanan tidak bisa diawasi: nomornya tidak terbaca")
		return
	}
	err := watchParent(uint32(pid), windows.CurrentProcess(), func() {
		log.Printf("layanan yang menjalankan proses ini sudah berhenti; ikut berhenti")
		if f := onServiceGone.Load(); f != nil {
			(*f)()
		}
		os.Exit(0)
	})
	if err != nil {
		log.Printf("proses layanan tidak bisa diawasi: %v", err)
	}
}

// watchParent memanggil gone saat proses pid, induk dari child, berakhir. Nomor itu bisa sudah dipakai ulang program lain;
// induk yang asli selalu dari folder yang sama. Waktu mulainya tidak dibandingkan: jam PC bisa dimundurkan (disetel
// ulang dari internet sesudah menyala), dan induk yang asli lalu tampak lebih muda dari anaknya.
func watchParent(pid uint32, child windows.Handle, gone func()) error {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err == windows.ERROR_INVALID_PARAMETER { // tidak ada proses dengan nomor itu
		gone()
		return nil
	}
	if err != nil {
		return err
	}
	if p, c := processFolder(h), processFolder(child); p != "" && c != "" && !samePath(p, c) {
		windows.CloseHandle(h)
		gone()
		return nil
	}
	go func() {
		defer windows.CloseHandle(h)
		if ev, err := windows.WaitForSingleObject(h, windows.INFINITE); ev != windows.WAIT_OBJECT_0 {
			log.Printf("menunggu proses %d: %v", pid, err)
			return
		}
		gone()
	}()
	return nil
}

// processFolder = folder exe proses h; "" bila tidak terbaca (mis. prosesnya baru saja berakhir).
func processFolder(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return filepath.Dir(windows.UTF16ToString(buf[:n]))
}
