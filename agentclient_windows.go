package main

// Sisi aplikasi: bicara dengan agen SYSTEM lewat pipa (video layar kunci/UAC dan input di sana). Semua peran membuka
// pipanya lewat agentDial (agentpipe_windows.go), yang memastikan servernya memang agen SYSTEM.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procWaitPipe = agK32.NewProc("WaitNamedPipeW")

// agentUpWait = paling lama menunggu agen yang sedang memeriksa klien lain. Lebih lama dari itu agennya macet, dan layar
// kunci memang tidak bisa dikendalikan lewatnya.
const agentUpWait = 2 * time.Second

// agentUp: apakah agen SYSTEM menjawab. Hanya petunjuk, tanpa menyambung: tiap sambungan membuat agen memeriksa exe
// pemanggilnya. Agen yang siap atau tidak ada langsung ketahuan; server lain yang baru saja terlihat dianggap tidak ada.
func agentUp() bool {
	if agentGate.blocked(time.Now()) != nil {
		return false
	}
	r, _, _ := procWaitPipe.Call(uintptr(unsafe.Pointer(utf16(agentPipePath))), uintptr(agentUpWait.Milliseconds()))
	return r != 0
}

// agentServes: agennya, kalau menjawab, menerima video dan input dari aplikasi ini. Agen versi lain, dan agen yang melayani
// sesi Windows lain, menolaknya. Host SYSTEM dan agennya selalu dijalankan layanan yang sama di sesi yang sama.
func agentServes() bool { return systemMode || onConsole() && !otherService() }

func agentUsable() bool { return agentUp() && agentServes() }

// onConsole: aplikasi ini jalan di sesi Windows yang tampil di layar PC, satu-satunya yang dilayani agen. Yang dibuka lewat
// Remote Desktop, atau yang penggunanya sedang diganti, tidak.
func onConsole() bool { return ownSession() == consoleSession() }

// ownSession = sesi Windows proses ini; tidak berubah selama prosesnya jalan.
var ownSession = sync.OnceValue(func() (id uint32) {
	windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &id)
	return id
})

// agentOpen membuka pipa agen untuk peran hello; agen yang sibuk ditunggu paling lama wait.
func agentOpen(hello agentHello, wait time.Duration) (*os.File, error) {
	f, err := agentDial(wait)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(hello)
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// agentVideoSource: aliran FLV dari layar yang sedang aktif (dipakai Media saat layar kunci / UAC). enc = encoder
// yang jalan di host ini, supaya agen memakai encoder GPU yang sama; fails = berturut-turut gagal, supaya agen menunggu lebih lama.
func agentVideoSource(s VideoSettings, enc string, fails int) (io.ReadCloser, error) {
	return agentOpen(agentHello{Role: "video", FPS: s.FPS, Bitrate: s.BitrateKbps, MaxW: s.MaxWidth, Monitor: s.Monitor,
		Enc: enc, Cursor: s.DrawCursor, Smooth: s.Mode == modeSmooth, Head: true, Fails: fails}, agentBusyWait)
}

// agentVersion = versi agen yang menerima aplikasi ini. Galat bila agen tidak ada, atau menolak karena exe-nya beda.
func agentVersion() (string, error) {
	f, err := agentOpen(agentHello{Role: "version"}, agentBusyWait)
	if err != nil {
		return "", err
	}
	defer f.Close()
	f.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(f).ReadString('\n')
	return strings.TrimSpace(line), err
}

// agentIn = pipa input yang sedang terbuka (nil = belum), dipakai bersama semua sesi.
var agentIn struct {
	mu    sync.Mutex
	f     *os.File
	stuck bool // agennya tetap sibuk sesudah ditunggu; sampai pipanya terbuka tidak ada yang menunggunya lagi
}

// agentSendInput meneruskan satu pesan input ke agen. Agen yang sibuk ditunggu paling lama wait (lalu ERROR_PIPE_BUSY), tapi
// hanya oleh satu pesan: kalau tiap pesan menunggu, gerakan dan ketikan mengantre, lalu disuntikkan sesudah layarnya sudah
// lain.
func agentSendInput(data []byte, wait time.Duration) error {
	agentIn.mu.Lock()
	defer agentIn.mu.Unlock()
	if agentIn.f == nil {
		if agentIn.stuck {
			wait = 0
		}
		f, err := agentOpen(agentHello{Role: "input"}, wait)
		if err != nil {
			agentIn.stuck = agentIn.stuck || wait > 0 && err == windows.ERROR_PIPE_BUSY
			return err
		}
		agentIn.f, agentIn.stuck = f, false
	}
	return agentInWrite(append(bytes.ReplaceAll(data, []byte("\n"), []byte(" ")), '\n'))
}

// agentInWrite menulis satu pesan ke pipa input yang terbuka (agentIn.mu dipegang). Agen yang sedetik tidak mengambilnya
// macet: tanpa batas ini penulisnya memegang kunci selamanya, dan sesi tidak pernah selesai ditutup. Pipa yang ditutup
// membuat agen melepas semua tombol yang ditekan lewatnya.
func agentInWrite(line []byte) error {
	agentIn.f.SetWriteDeadline(time.Now().Add(time.Second))
	_, err := agentIn.f.Write(line)
	if err != nil {
		agentIn.f.Close()
		agentIn.f = nil
	}
	return err
}

// agentDeskRetry: setelah input desktop biasa gagal lewat agen (layanan tidak dipasang / tidak jalan, atau salinan
// layanan beda versi sehingga agen menolak pipanya), input disuntikkan proses ini dulu dan agen dicoba lagi setelah
// jeda ini: tiap gerakan mouse tidak membuka pipa yang pasti gagal.
const agentDeskRetry = 3 * time.Second

var agentDeskNext atomic.Int64 // unix nano: sebelum ini agen tidak dicoba untuk input desktop biasa

// agentInputDesktop meneruskan input desktop biasa ke agen SYSTEM. Agen berjalan sebagai SYSTEM di sesi pengguna ini,
// jadi kliknya juga sampai ke jendela Administrator (Task Manager, regedit, installer). Dari proses biasa, Windows
// (UIPI) menolak input ke jendela itu, dan selama jendela itu di depan tidak ada input yang lewat sama sekali.
// false = tidak terkirim; pemanggil menyuntikkan sendiri.
func agentInputDesktop(data []byte) bool {
	now := time.Now().UnixNano()
	// agen yang pasti menolak tidak dicoba: yang ditulis sebelum ia memutus pipanya hilang, padahal dianggap sampai
	if now < agentDeskNext.Load() || !agentServes() {
		return false
	}
	// Tanpa menunggu: agen yang sibuk tidak boleh membuat mouse tersendat. Yang sibuk dicoba lagi pada pesan berikutnya, karena
	// gagalnya seketika; kegagalan lain sesudah jeda.
	err := agentSendInput(data, 0)
	if err != nil && err != windows.ERROR_PIPE_BUSY {
		agentDeskNext.Store(now + int64(agentDeskRetry))
	}
	return err == nil
}

// agentDeskReady: input desktop biasa saat ini bisa lewat agen (dicek dengan pesan kosong yang diabaikan agen). Agen yang
// sedang memeriksa klien lain ditunggu dulu, tanpa menahan input yang sedang dikirim.
func agentDeskReady() bool {
	nop := []byte(`["nop"]`)
	return agentInputDesktop(nop) || agentUp() && agentInputDesktop(nop)
}

// agentRelease mengirim pelepasan msgs (heldInput.release) sekaligus, saat sesi selesai. Hanya bila pipa input sudah terbuka: yang
// ditekan lewat pipa yang sudah putus sudah dilepas agennya.
func agentRelease(msgs [][]byte) {
	if len(msgs) == 0 {
		return
	}
	agentIn.mu.Lock()
	defer agentIn.mu.Unlock()
	if agentIn.f != nil {
		agentInWrite(append(bytes.Join(msgs, []byte("\n")), '\n'))
	}
}
