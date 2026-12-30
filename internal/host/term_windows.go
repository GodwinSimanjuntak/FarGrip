package host

// Terminal remote: PowerShell PC ini dibuka dari PC lain tanpa layar. Sesi terminal = sesi
// WebRTC tanpa video / audio, dengan kanal "ctrl" (ukuran, kabar selesai) dan "term" (byte terminal dua arah: ketikan
// masuk, keluaran VT UTF-8 keluar). PowerShell jalan di pseudo console Windows (ConPTY, sama dengan Windows Terminal)
// sebagai pengguna yang login di PC ini. Permintaannya lewat jalur sambung yang sama dengan sesi (verifikasi PAKE dengan
// action "term" ikut terkunci, persetujuan di PC ini bila diwajibkan), jadi hub tidak bisa membuatnya dari sesi biasa.
//
// Di host SYSTEM (aplikasi pemiliknya tidak jalan) terminal hanya dibuka sebagai pemiliknya, dan hanya bila PC-nya tidak
// terkunci. Selama terkunci, layar dari jauh pun hanya menampilkan layar kunci yang meminta password Windows: terminal tidak
// boleh menjadi jalan memutar melewatinya. Yang sudah terbuka sebelum PC dikunci dibiarkan, seperti program lain di sana.

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/proto"
	"fargrip/internal/winapi"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

const (
	termMaxBuffered = 1 << 20 // keluaran yang menunggu terkirim; di atas ini pembacaan terminal ditahan
	termStartWait   = 3 * time.Second
)

// termProc = satu PowerShell di pseudo console.
type termProc struct {
	hpc  windows.Handle
	in   *os.File // ketikan ke terminal
	out  *os.File // keluaran terminal
	proc windows.Handle
	// satu goroutine menunggu proses selesai dan mencatat kode keluarnya; handle proses baru ditutup setelah itu
	// (handle yang sudah ditutup bisa dipakai ulang Windows untuk objek lain)
	done chan struct{}
	code uint32

	closeOnce sync.Once
}

// termShell = baris perintah shell: Windows PowerShell (selalu ada), atau cmd bila tidak ditemukan.
func termShell() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	if ps := filepath.Join(root, `System32\WindowsPowerShell\v1.0\powershell.exe`); common.FileExists(ps) {
		return `"` + ps + `" -NoLogo`
	}
	return `"` + filepath.Join(root, `System32\cmd.exe`) + `"`
}

// startTerm menjalankan cmdline (biasanya termShell) di pseudo console berukuran cols x rows. token: pengguna yang
// login (host SYSTEM); 0 = pengguna proses ini.
func startTerm(cmdline string, cols, rows int, token windows.Token) (*termProc, error) {
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	var hpc windows.Handle
	err := windows.CreatePseudoConsole(termCoord(cols, rows), inR, outW, 0, &hpc)
	// ujung pipa milik pseudo console: sudah diduplikasi olehnya
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	t := &termProc{hpc: hpc, in: os.NewFile(uintptr(inW), "term-in"), out: os.NewFile(uintptr(outR), "term-out"),
		done: make(chan struct{})}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.close()
		return nil, err
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, unsafe.Pointer(hpc), unsafe.Sizeof(hpc)); err != nil {
		t.close()
		return nil, err
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Handle standar kosong (NULL) dengan STARTF_USESTDHANDLES: shell memakai handle pseudo console. Tanpa ini Windows
	// menyalin stdout/stderr FarGrip sendiri ke shell bila keduanya dialihkan (berkas log layanan, pipa tes), lalu
	// keluaran shell masuk ke sana dan jendela terminal kosong.
	si.Flags = windows.STARTF_USESTDHANDLES
	cmd, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		t.close()
		return nil, err
	}
	// ditahan dulu sampai masuk job object: shell (dan program yang ia jalankan) ikut mati bila FarGrip mati
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	var pi windows.ProcessInformation
	if token == 0 {
		home, _ := os.UserHomeDir()
		dir, _ := windows.UTF16PtrFromString(home)
		if home == "" {
			dir = nil
		}
		err = windows.CreateProcess(nil, cmd, nil, nil, false, flags, nil, dir, &si.StartupInfo, &pi)
	} else {
		var env *uint16
		if e := windows.CreateEnvironmentBlock(&env, token, false); e == nil {
			defer windows.DestroyEnvironmentBlock(env)
		}
		var dir *uint16
		if p, e := token.GetUserProfileDirectory(); e == nil {
			dir, _ = windows.UTF16PtrFromString(p)
		}
		err = windows.CreateProcessAsUser(token, nil, cmd, nil, nil, false, flags, env, dir, &si.StartupInfo, &pi)
	}
	if err != nil {
		t.close()
		return nil, err
	}
	winapi.JobAssign(int(pi.ProcessId))
	windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)
	t.proc = pi.Process
	go func() {
		windows.WaitForSingleObject(t.proc, windows.INFINITE)
		windows.GetExitCodeProcess(t.proc, &t.code)
		close(t.done)
	}()
	return t, nil
}

func termCoord(cols, rows int) windows.Coord {
	c, r := termSize(cols, rows)
	return windows.Coord{X: int16(c), Y: int16(r)}
}

func (t *termProc) resize(cols, rows int) {
	windows.ResizePseudoConsole(t.hpc, termCoord(cols, rows))
}

// exitCode menunggu shell selesai lalu mengembalikan kode keluarnya.
func (t *termProc) exitCode() uint32 {
	if t.done == nil { // shell tidak pernah jalan
		return 1
	}
	<-t.done
	return t.code
}

// close menghentikan shell (bila masih jalan) dan menutup pseudo console. Pembaca keluaran lalu selesai (EOF).
func (t *termProc) close() {
	t.closeOnce.Do(func() {
		if t.proc != 0 {
			windows.TerminateProcess(t.proc, 1)
		}
		t.in.Close()
		// ClosePseudoConsole menunggu sisa keluaran terbaca: jangan menahan pemanggil (pembaca berjalan sendiri)
		go func() {
			windows.ClosePseudoConsole(t.hpc)
			t.out.Close()
			if t.proc != 0 {
				<-t.done
				windows.CloseHandle(t.proc)
			}
		}()
	})
}

// TermSess = bagian terminal dari Session.
type TermSess struct {
	S   *Session
	dc  *webrtc.DataChannel
	low chan struct{}

	mu      sync.Mutex
	proc    *termProc
	started bool
	closed  bool
}

// shellUser = token pengguna untuk shell, ditutup pemanggil; 0 di mode pengguna (shell memakai pengguna proses ini).
// why = alasan shell tidak boleh jalan. Host SYSTEM hanya membukanya sebagai pemiliknya, tidak pernah sebagai SYSTEM.
func (h *Host) shellUser() (user windows.Token, why string) {
	if !config.SystemMode {
		return 0, ""
	}
	c, user := config.ConsoleState(config.ConsoleSession())
	if c.Err != nil {
		log.Printf("yang sedang masuk ke Windows tidak terbaca: %v", c.Err)
	}
	why = c.DenyTerm(h.owner)
	if why == "" && user == 0 { // tanpa token, shell jalan sebagai pengguna proses ini: SYSTEM
		why = config.DenyUnread
	}
	if why != "" && user != 0 {
		user.Close()
		user = 0
	}
	return user, why
}

// newTermSession: sesi terminal untuk permintaan yang sudah diverifikasi (dan disetujui bila perlu).
func (h *Host) newTermSession(sig *proto.WsConn, sid, from string, ke []byte, relay []proto.ICEServer, cred proto.SessCred) error {
	user, why := h.shellUser()
	if why != "" {
		log.Printf("terminal %s ditolak: %s", sid[:6], why)
		access.Reject(sig, sid, why)
		return nil
	}
	if user != 0 {
		user.Close() // shell-nya jalan belakangan, dan siapa yang masuk dibaca lagi saat itu (start)
	}
	pc, gate, err := h.sessionPC(relay)
	if err != nil {
		return err
	}
	s := &Session{H: h, Sig: sig, Sid: sid, from: from, Pc: pc, gate: gate, Ke: ke, Cred: cred, since: time.Now(), Input: input.NewInput(nil, nil)}
	s.Input.ViewOnly.Store(true) // tidak ada mouse / keyboard layar di sesi terminal
	t := &TermSess{S: s, low: make(chan struct{}, 1)}
	s.Term = t
	ordered := true
	ctrl, err := pc.CreateDataChannel("ctrl", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	s.Ctrl = ctrl
	ctrl.OnOpen(func() {
		name, _ := os.Hostname()
		s.send(map[string]any{"t": "info", "host": name, "term": true, "hid": h.selfID()})
		go s.termPathLoop() // label jalur di jendela terminal
	})
	ctrl.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer common.Guard("terminal ctrl")
		if !s.gone.Load() {
			t.onCtrl(msg.Data)
		}
	})
	dc, err := pc.CreateDataChannel("term", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		pc.Close()
		return err
	}
	t.dc = dc
	dc.SetBufferedAmountLowThreshold(termMaxBuffered / 2)
	dc.OnBufferedAmountLow(func() {
		select {
		case t.low <- struct{}{}:
		default:
		}
	})
	dc.OnOpen(func() {
		// ukuran jendela biasanya datang lewat ctrl tepat setelah ini; bila tidak, pakai ukuran umum
		time.AfterFunc(termStartWait, func() { t.start(120, 30) })
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		defer common.Guard("terminal")
		if !s.gone.Load() {
			t.write(msg.Data)
		}
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("terminal %s: %s", sid[:6], st)
		if st == webrtc.PeerConnectionStateConnected {
			s.Up.Once.Store(true)
			h.Ends().Connected(sid)
		}
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			s.Close("koneksi "+st.String(), true)
		}
	})
	h.Priv.Opened(sid) // tidak bisa meminta mode privasi, tapi terhitung sesi yang terbuka saat pintasan daruratnya ditekan
	if !h.AddSession(s) {
		return nil
	}
	trackAwake(s)
	return s.sendOffer()
}

// termMsg = pesan ctrl dari jendela terminal pengontrol.
type termMsg struct {
	T    string `json:"t"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	// bye: jendelanya kehilangan jaringan, bukan ditutup orangnya
	Again bool `json:"again"`
}

func (t *TermSess) onCtrl(data []byte) {
	var m termMsg
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.T {
	case "tsize":
		if !t.start(m.Cols, m.Rows) {
			t.mu.Lock()
			p := t.proc
			t.mu.Unlock()
			if p != nil {
				p.resize(m.Cols, m.Rows)
			}
		}
	case "bye":
		reason := "client keluar"
		if m.Again {
			reason = proto.ByeAgain
		}
		t.S.Close(reason, false)
	}
}

// start menjalankan shell sekali; false bila sudah jalan.
func (t *TermSess) start(cols, rows int) bool {
	t.mu.Lock()
	if t.started || t.closed {
		t.mu.Unlock()
		return false
	}
	t.started = true
	t.mu.Unlock()
	user, why := t.S.H.shellUser() // sejak sesi ini dibuat, PC-nya bisa sudah dikunci atau dipakai orang lain
	if why != "" {
		log.Printf("terminal %s: shell tidak dijalankan: %s", t.S.Sid[:6], why)
		t.fail(config.TermDenied[why])
		return true
	}
	p, err := startTerm(termShell(), cols, rows, user)
	if user != 0 {
		user.Close()
	}
	if err != nil {
		log.Printf("terminal %s: shell gagal: %v", t.S.Sid[:6], err)
		t.fail("PowerShell tidak bisa dijalankan di PC itu: " + err.Error())
		return true
	}
	t.mu.Lock()
	if t.closed { // sesi ditutup saat shell sedang dijalankan
		t.mu.Unlock()
		p.close()
		return true
	}
	t.proc = p
	t.mu.Unlock()
	c, r := termSize(cols, rows)
	log.Printf("terminal %s: %s jalan (%dx%d)", t.S.Sid[:6], termShell(), c, r)
	go t.pump(p)
	return true
}

// fail menampilkan text di jendela terminal pengontrol lalu menutup sesinya.
func (t *TermSess) fail(text string) {
	t.S.send(map[string]any{"t": "texit", "err": text})
	time.AfterFunc(300*time.Millisecond, func() { t.S.Close("shell gagal", true) })
}

// pump mengirim keluaran terminal ke pengontrol sampai shell selesai, lalu mengabarkan kode keluarnya.
func (t *TermSess) pump(p *termProc) {
	defer common.Guard("terminal keluaran")
	go func() { // shell selesai: tutup pseudo console supaya keluaran berakhir (EOF)
		<-p.done
		p.close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := p.out.Read(buf)
		if n > 0 && !t.send(buf[:n]) {
			break
		}
		if err != nil {
			break
		}
	}
	if t.S.gone.Load() {
		return
	}
	code := p.exitCode()
	log.Printf("terminal %s: shell selesai (kode %d)", t.S.Sid[:6], code)
	t.S.send(map[string]any{"t": "texit", "code": code})
	time.AfterFunc(300*time.Millisecond, func() { t.S.Close("terminal selesai", true) })
}

// send mengirim satu potong keluaran; ditahan bila pengontrol belum sempat menerima (keluaran besar, jaringan lambat).
func (t *TermSess) send(b []byte) bool {
	for t.dc.BufferedAmount() > termMaxBuffered {
		if t.S.gone.Load() {
			return false
		}
		select {
		case <-t.low:
		case <-time.After(time.Second):
		}
	}
	return t.dc.Send(append([]byte(nil), b...)) == nil
}

func (t *TermSess) write(b []byte) {
	t.mu.Lock()
	p := t.proc
	t.mu.Unlock()
	if p == nil || len(b) == 0 {
		return
	}
	if _, err := p.in.Write(b); err != nil && !errors.Is(err, os.ErrClosed) {
		log.Printf("terminal %s: tulis: %v", t.S.Sid[:6], err)
	}
}

// close: sesi selesai; shell dihentikan.
func (t *TermSess) close() {
	t.mu.Lock()
	t.closed = true
	p := t.proc
	t.mu.Unlock()
	if p != nil {
		p.close()
	}
}
