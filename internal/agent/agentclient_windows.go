package agent

// Sisi aplikasi: bicara dengan agen SYSTEM lewat pipa (video layar kunci/UAC dan input di sana). Semua peran membuka
// pipanya lewat AgentDial (agentpipe_windows.go), yang memastikan servernya memang agen SYSTEM.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/network"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var ProcWaitPipe = AgK32.NewProc("WaitNamedPipeW")

// AgentUpWait = paling lama menunggu agen yang sedang memeriksa klien lain. Lebih lama dari itu agennya macet, dan layar
// kunci memang tidak bisa dikendalikan lewatnya.
const AgentUpWait = 2 * time.Second

// AgentUp: apakah agen SYSTEM menjawab. Hanya petunjuk, tanpa menyambung: tiap sambungan membuat agen memeriksa exe
// pemanggilnya. Agen yang siap atau tidak ada langsung ketahuan; server lain yang baru saja terlihat dianggap tidak ada.
func AgentUp() bool {
	if AgentGate.Blocked(time.Now()) != nil {
		return false
	}
	r, _, _ := ProcWaitPipe.Call(uintptr(unsafe.Pointer(winapi.Utf16(AgentPipePath))), uintptr(AgentUpWait.Milliseconds()))
	return r != 0
}

// agentServes: agennya, kalau menjawab, menerima video dan input dari aplikasi ini. Agen versi lain, dan agen yang melayani
// sesi Windows lain, menolaknya. Host SYSTEM dan agennya selalu dijalankan layanan yang sama di sesi yang sama.
func agentServes() bool { return config.SystemMode || OnConsole() && !OtherService() }

func AgentUsable() bool { return AgentUp() && agentServes() }

// OnConsole: aplikasi ini jalan di sesi Windows yang tampil di layar PC, satu-satunya yang dilayani agen. Yang dibuka lewat
// Remote Desktop, atau yang penggunanya sedang diganti, tidak.
func OnConsole() bool { return OwnSession() == config.ConsoleSession() }

// OwnSession = sesi Windows proses ini; tidak berubah selama prosesnya jalan.
var OwnSession = sync.OnceValue(func() (id uint32) {
	windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &id)
	return id
})

// AgentOpen membuka pipa agen untuk peran hello; agen yang sibuk ditunggu paling lama wait.
func AgentOpen(hello AgentHello, wait time.Duration) (*os.File, error) {
	f, err := AgentDial(wait)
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

// AgentVideoSource: aliran FLV dari layar yang sedang aktif (dipakai Media saat layar kunci / UAC). enc = encoder
// yang jalan di host ini, supaya agen memakai encoder GPU yang sama; fails = berturut-turut gagal, supaya agen menunggu lebih lama.
func AgentVideoSource(s network.VideoSettings, enc string, fails int) (io.ReadCloser, error) {
	return AgentOpen(AgentHello{Role: "video", FPS: s.FPS, Bitrate: s.BitrateKbps, MaxW: s.MaxWidth, Monitor: s.Monitor,
		Enc: enc, Cursor: s.DrawCursor, Smooth: s.Mode == network.ModeSmooth, Head: true, Fails: fails}, install.AgentBusyWait)
}

// AgentVersion = versi agen yang menerima aplikasi ini. Galat bila agen tidak ada, atau menolak karena exe-nya beda.
func AgentVersion() (string, error) { return agentAsk(AgentHello{Role: "version"}) }

// AgentBoost meminta agen mendahulukan perekam layar pid di kartu grafis, supaya game yang memenuhinya tidak membuat tangkapannya antre.
// Windows tidak mengizinkannya untuk pengguna biasa.
func AgentBoost(pid int) error {
	switch line, err := agentAsk(AgentHello{Role: "gpu", Pid: pid}); {
	case err != nil:
		return err
	case line != "ok":
		return errors.New(line)
	}
	return nil
}

// agentAsk = jawaban satu baris agen atas hello.
func agentAsk(hello AgentHello) (string, error) {
	f, err := AgentOpen(hello, install.AgentBusyWait)
	if err != nil {
		return "", err
	}
	defer f.Close()
	f.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(f).ReadString('\n')
	return strings.TrimSpace(line), err
}

// AgentIn = pipa input yang sedang terbuka (nil = belum), dipakai bersama semua sesi.
var AgentIn struct {
	Mu    sync.Mutex
	F     *os.File
	Stuck bool // agennya tetap sibuk sesudah ditunggu; sampai pipanya terbuka tidak ada yang menunggunya lagi
}

// AgentSendInput meneruskan satu pesan input ke agen. Agen yang sibuk ditunggu paling lama wait (lalu ERROR_PIPE_BUSY), tapi
// hanya oleh satu pesan: kalau tiap pesan menunggu, gerakan dan ketikan mengantre, lalu disuntikkan sesudah layarnya sudah
// lain.
func AgentSendInput(data []byte, wait time.Duration) error {
	AgentIn.Mu.Lock()
	defer AgentIn.Mu.Unlock()
	if AgentIn.F == nil {
		if AgentIn.Stuck {
			wait = 0
		}
		f, err := AgentOpen(AgentHello{Role: "input"}, wait)
		if err != nil {
			AgentIn.Stuck = AgentIn.Stuck || wait > 0 && err == windows.ERROR_PIPE_BUSY
			return err
		}
		AgentIn.F, AgentIn.Stuck = f, false
	}
	return agentInWrite(append(bytes.ReplaceAll(data, []byte("\n"), []byte(" ")), '\n'))
}

// agentInWrite menulis satu pesan ke pipa input yang terbuka (AgentIn.mu dipegang). Agen yang sedetik tidak mengambilnya
// macet: tanpa batas ini penulisnya memegang kunci selamanya, dan sesi tidak pernah selesai ditutup. Pipa yang ditutup
// membuat agen melepas semua tombol yang ditekan lewatnya.
func agentInWrite(line []byte) error {
	AgentIn.F.SetWriteDeadline(time.Now().Add(time.Second))
	_, err := AgentIn.F.Write(line)
	if err != nil {
		AgentIn.F.Close()
		AgentIn.F = nil
	}
	return err
}

// agentDeskRetry: setelah input desktop biasa gagal lewat agen (layanan tidak dipasang / tidak jalan, atau salinan
// layanan beda versi sehingga agen menolak pipanya), input disuntikkan proses ini dulu dan agen dicoba lagi setelah
// jeda ini: tiap gerakan mouse tidak membuka pipa yang pasti gagal.
const agentDeskRetry = 3 * time.Second

var AgentDeskNext atomic.Int64 // unix nano: sebelum ini agen tidak dicoba untuk input desktop biasa

// AgentInputDesktop meneruskan input desktop biasa ke agen SYSTEM. Agen berjalan sebagai SYSTEM di sesi pengguna ini,
// jadi kliknya juga sampai ke jendela Administrator (Task Manager, regedit, installer). Dari proses biasa, Windows
// (UIPI) menolak input ke jendela itu, dan selama jendela itu di depan tidak ada input yang lewat sama sekali.
// false = tidak terkirim; pemanggil menyuntikkan sendiri.
func AgentInputDesktop(data []byte) bool {
	now := time.Now().UnixNano()
	// agen yang pasti menolak tidak dicoba: yang ditulis sebelum ia memutus pipanya hilang, padahal dianggap sampai
	if now < AgentDeskNext.Load() || !agentServes() {
		return false
	}
	// Tanpa menunggu: agen yang sibuk tidak boleh membuat mouse tersendat. Yang sibuk dicoba lagi pada pesan berikutnya, karena
	// gagalnya seketika; kegagalan lain sesudah jeda.
	err := AgentSendInput(data, 0)
	if err != nil && err != windows.ERROR_PIPE_BUSY {
		AgentDeskNext.Store(now + int64(agentDeskRetry))
	}
	return err == nil
}

// AgentDeskReady: input desktop biasa saat ini bisa lewat agen (dicek dengan pesan kosong yang diabaikan agen). Agen yang
// sedang memeriksa klien lain ditunggu dulu, tanpa menahan input yang sedang dikirim.
func AgentDeskReady() bool {
	nop := []byte(`["nop"]`)
	return AgentInputDesktop(nop) || AgentUp() && AgentInputDesktop(nop)
}

// AgentRelease mengirim pelepasan msgs (heldInput.release) sekaligus, saat sesi selesai. Hanya bila pipa input sudah terbuka: yang
// ditekan lewat pipa yang sudah putus sudah dilepas agennya.
func AgentRelease(msgs [][]byte) {
	if len(msgs) == 0 {
		return
	}
	AgentIn.Mu.Lock()
	defer AgentIn.Mu.Unlock()
	if AgentIn.F != nil {
		agentInWrite(append(bytes.Join(msgs, []byte("\n")), '\n'))
	}
}

var (
	AgK32 = windows.NewLazySystemDLL("kernel32.dll")
)

// AgentDial membuka pipa agen untuk semua peran, dan memastikan servernya agen SYSTEM. Server lain: pipa ditutup tanpa
// satu byte pun dikirim.
func AgentDial(wait time.Duration) (*os.File, error) {
	if err := AgentGate.Blocked(time.Now()); err != nil {
		return nil, err
	}
	h, err := OpenAgentPipe(wait)
	if err != nil {
		return nil, err
	}
	if err := AgentGate.Check(PipeServerOf(h), time.Now()); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), "agentpipe"), nil
}

// OpenAgentPipe membuka pipa agen; yang sibuk ditunggu paling lama wait, lalu ERROR_PIPE_BUSY. Server mana pun hanya boleh
// melihat siapa pemanggilnya, bukan bertindak sebagai dia (SECURITY_IDENTIFICATION). OVERLAPPED: tanpa itu tenggat baca dan
// tulis tidak berlaku, dan Close menunggu baca yang tertahan.
func OpenAgentPipe(wait time.Duration) (windows.Handle, error) {
	name, until := winapi.Utf16(AgentPipePath), time.Now().Add(wait)
	for {
		h, err := windows.CreateFile(name, agentPipeRights, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		left := time.Until(until).Milliseconds()
		if err != windows.ERROR_PIPE_BUSY || left <= 0 {
			return h, err
		}
		ProcWaitPipe.Call(uintptr(unsafe.Pointer(name)), uintptr(left))
	}
}

// PipeServerOf membaca siapa yang melayani pipa h.
func PipeServerOf(h windows.Handle) (s PipeServer) {
	if sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION); err == nil {
		if o, _, err := sd.Owner(); err == nil && o != nil {
			s.Owner = o.String()
		}
	}
	var pid uint32
	if windows.GetNamedPipeServerProcessId(h, &pid) == nil {
		s.Proc, _ = winapi.ProcessSID(pid)
	}
	return s
}
