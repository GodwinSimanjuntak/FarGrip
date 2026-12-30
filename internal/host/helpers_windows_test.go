package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/access"
	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/lend"
	"fargrip/internal/network"
	"fargrip/internal/privacy"
	"fargrip/internal/proto"
	"fargrip/internal/service"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/app/acctrevoke_windows_test.go

// revokeWinHost = Host seperti yang dibuat StartHost, sebatas yang dipakai sambungan ke hub, akun, dan sesinya. mode = nama
// yang diberikan ke HostFlags: "app" (aplikasi) atau "host" (tanpa jendela, juga host SYSTEM).
func revokeWinHost(t *testing.T, cfg *config.Config, mode string) *Host {
	t.Helper()
	api, err := NewAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{Cfg: cfg, Api: api, Sessions: map[string]*Session{}, Asking: map[string]bool{}, AcctNow: make(chan struct{}, 1),
		Headless: HostFlags(mode, nil).Headless}
	h.Gate = access.NewAuthGate(func() access.AuthConf {
		h.Mu.Lock()
		defer h.Mu.Unlock()
		return access.AuthConf{ID: h.Cfg.ID, Password: h.Cfg.Password, AcctKey: h.Cfg.AcctKey}
	}, func(ws access.Sender, m proto.Msg, ke []byte) { ws.Send(proto.Msg{T: "done", SID: m.SID}) })
	return h
}

// from internal/service/agentpipe_windows_test.go

// testPipe memberi tes nama pipa acak sendiri, supaya tidak bersinggungan dengan layanan FarGrip di PC ini. Tesnya dianggap
// jalan di sesi yang tampil di layar, juga lewat Remote Desktop, dan exe layanan belum pernah dibandingkan.
func testPipe(t *testing.T, prefix string) {
	t.Helper()
	testkit.SetVar(t, &agent.AgentPipePath, prefix+common.RandHex(8))
	testkit.SetVar(t, &agent.OldAgentPipePath, testkit.PipePrefixForTest+"lama-"+common.RandHex(8))
	session := testkit.MySession(t)
	testkit.SetVar(t, &config.ConsoleSession, func() uint32 { return session })
	install.SvcExe = install.ExeDiff{}
	trustAgain()
	t.Cleanup(trustAgain)
}

// trustAgain melupakan server lain yang baru saja terlihat, dan agen yang tadinya macet.
func trustAgain() {
	agent.AgentGate.Mu.Lock()
	agent.AgentGate.Until = time.Time{}
	agent.AgentGate.Mu.Unlock()
	agent.AgentDeskNext.Store(0)
	agent.AgentIn.Mu.Lock()
	agent.AgentIn.Stuck = false
	agent.AgentIn.Mu.Unlock()
}

// testInstance = instance pertama pipa agen, dibuat seperti agen membuatnya. Tanpa pemilik SYSTEM: itu hanya bisa
// dipasang proses SYSTEM.
func testInstance(t *testing.T) windows.Handle {
	t.Helper()
	p, err := service.AgentPipeMaker(agent.AgentPipePath, agent.AgentPipeDACL, testkit.MySession(t))(true)
	if err != nil {
		t.Fatal(err)
	}
	return p.(service.AgentPipe).H
}

// selfDACL = izin pipa agen, ditambah hak penuh untuk pengguna yang menjalankan tes ini: agen menambah instance di namanya
// sendiri, dan di PC pengembang tesnya jalan tanpa hak Administrator.
func selfDACL(t *testing.T) string {
	t.Helper()
	sid, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	return agent.AgentPipeDACL + "(A;;GA;;;" + sid + ")"
}

// waitAgent menunggu agen uji di AgentPipePath mulai melayani.
func waitAgent(t *testing.T) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if agent.AgentUp() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("agen uji tidak melayani pipanya")
}

// busyAgent = agen yang tidak selesai-selesai memeriksa satu klien: pipanya ada, tapi tidak ada instance yang menunggu.
func busyAgent(t *testing.T) (srv windows.Handle) {
	t.Helper()
	srv = testInstance(t)
	c, err := agent.OpenAgentPipe(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(c); windows.CloseHandle(srv) })
	return srv
}

// from internal/lend/camsetup_windows_test.go

// testCamSetup melewati tes yang memasang kamera virtual sungguhan di mesin ini, kecuali diminta (CI): butuh build tag kameraembed dan izin
// Administrator, dan hanya di mesin tanpa OBS Studio.
func testCamSetup(t *testing.T) lend.WinCam {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_PASANG_KAMERA") == "" {
		t.Skip("memasang kamera virtual di mesin ini: hanya dengan FARGRIP_UJI_PASANG_KAMERA=1")
	}
	if !lend.HasCamFiles() || !winapi.IsElevated() {
		t.Fatal("butuh -tags kameraembed dan izin Administrator")
	}
	w := lend.NewWinCam()
	for _, d := range lend.CamDLLs {
		if r := w.Reg(d.Bits); r.Path != "" && !w.Ours(r.Path) {
			t.Skipf("kamera virtual program lain terpasang di sini: %s", r.Path)
		}
	}
	t.Cleanup(lend.RemoveCamera)
	return w
}

// from internal/app/configfile_windows_test.go

// cfgHost = Host yang membuka config.json seperti StartHost. mode = "app" atau "host" (tanpa jendela).
func cfgHost(t *testing.T, mode string) *Host {
	t.Helper()
	c := config.LoadConfig()
	if c == nil {
		t.Fatal("config.json tidak terbaca")
	}
	h := revokeWinHost(t, c, mode)
	h.Disk, h.Priv = config.OpenedConfig(c), privacy.NewPrivOwners(privacy.WinScreen{})
	h.RotatePw.Store(c.RotatePw)
	return h
}

// from internal/media/encwatch_windows_test.go

// oneMonitor: satu monitor sebesar ini, berapa pun monitor mesin tesnya.
func oneMonitor(t *testing.T, w, h int32) { // -1: tidak pernah diganti dengan yang sungguhan
	winapi.MonListMu.Lock()
	defer winapi.MonListMu.Unlock()
	was, gen := winapi.MonListVal, winapi.MonListGen
	winapi.MonListVal, winapi.MonListGen = []winapi.Monitor{{W: w, H: h, Primary: true}}, -1
	t.Cleanup(func() {
		winapi.MonListMu.Lock()
		winapi.MonListVal, winapi.MonListGen = was, gen
		winapi.MonListMu.Unlock()
	})
}

// from internal/lend/lendvoice_windows_test.go

// testCable = kabel virtual di PC ini. Hanya bila diminta: tesnya memutar suara sungguhan ke sana.
func testCable(t *testing.T) lend.AudioCable {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_KABEL") == "" {
		t.Skip("memutar suara ke kabel virtual PC ini: hanya dengan FARGRIP_UJI_KABEL=1")
	}
	list, err := lend.ListAudioEnds()
	if err != nil {
		t.Fatal(err)
	}
	found := lend.AudioCables(wineEnds(list))
	if len(found) == 0 {
		t.Fatalf("tidak ada kabel virtual di antara %d perangkat suara", len(list))
	}
	return found[0]
}

// wineEnds merapikan daftar perangkat dari Wine: nama drivernya diisi nama lengkapnya, dan tiap perangkat putar PulseAudio punya
// "Monitor of ..." yang bukan mikrofon. Daftar dari Windows tidak berubah.
func wineEnds(list []lend.AudioEnd) (out []lend.AudioEnd) {
	for _, e := range list {
		if strings.HasPrefix(e.Name, "Monitor of ") {
			continue
		}
		if e.Driver == e.Name {
			e.Driver = ""
		}
		out = append(out, e)
	}
	return out
}

// recordEnd merekam ujung rekam id selama d, 24 kHz mono, seperti program rapat.
func recordEnd(id string, d time.Duration) (out []int16, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	defer ole.CoUninitialize()
	dev, err := lend.AudioEndByID(wca.ECapture, id)
	if err != nil {
		return nil, err
	}
	defer dev.Release()
	var ac *wca.IAudioClient
	if err := dev.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return nil, lend.WcaErr("Activate", err)
	}
	defer ac.Release()
	mono := wca.WAVEFORMATEX{WFormatTag: 1, NChannels: 1, NSamplesPerSec: lend.VoiceRate, NAvgBytesPerSec: 2 * lend.VoiceRate, NBlockAlign: 2, WBitsPerSample: 16}
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM|wca.AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY,
		wca.REFERENCE_TIME(500*10000), 0, &mono, nil); err != nil {
		return nil, lend.WcaErr("Initialize", err)
	}
	var in *wca.IAudioCaptureClient
	if err := ac.GetService(wca.IID_IAudioCaptureClient, &in); err != nil {
		return nil, lend.WcaErr("GetService", err)
	}
	defer in.Release()
	if err := ac.Start(); err != nil {
		return nil, lend.WcaErr("Start", err)
	}
	defer ac.Stop()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		var n uint32
		for in.GetNextPacketSize(&n) == nil && n > 0 {
			var p *byte
			var frames, flags uint32
			var pos, qpc uint64
			if err := in.GetBuffer(&p, &frames, &flags, &pos, &qpc); err != nil {
				return out, lend.WcaErr("GetBuffer", err)
			}
			if flags&wca.AUDCLNT_BUFFERFLAGS_SILENT != 0 || p == nil {
				out = append(out, make([]int16, frames)...)
			} else {
				out = append(out, unsafe.Slice((*int16)(unsafe.Pointer(p)), frames)...)
			}
			in.ReleaseBuffer(frames)
		}
	}
	return out, nil
}

// Biner uji ini juga menjadi pemutar tersendirinya (PlayVoiceApart), dan encoder tiruan yang menyimpan suara yang dikirim sesi (Audio).
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch dir := os.Getenv("FARGRIP_UJI_PCM"); {
	case os.Args[1] == "suara":
		lend.RunVoice(os.Args[2:])
		os.Exit(0)
	case dir != "" && os.Args[1] == "-hide_banner": // nama berkasnya memuat formatnya: -f, -ar, -ac milik masukannya
		after := func(flag string) string { return os.Args[slices.Index(os.Args, flag)+1] }
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("%d %s %s %s", time.Now().UnixNano(), after("-f"), after("-ar"), after("-ac"))))
		if err == nil {
			io.Copy(f, os.Stdin)
		}
		os.Exit(0)
	}
}

// brokenParts = banyaknya potongan 100 ms yang bukan nada 440 Hz utuh. Mesin uji virtual sesekali memutus 10 ms di mesin suara Windows-nya
// sendiri, siapa pun yang memutar dan walau kartunya tidak pernah kehabisan isi: sampai 3 dari 20 dibiarkan.
func brokenParts(out []int16) (n int) {
	for part := range slices.Chunk(out, lend.VoiceRate/10) {
		if math.Abs(pitch(part)-440) > 5 {
			n++
		}
	}
	return n
}

// from internal/media/media_windows_test.go

var (
	viaLAN    = &network.PathState{Cls: network.PathLAN, OnLink: true, Judge: network.PathJudge{Near: true}}
	viaDirect = &network.PathState{Cls: network.PathP2P}
	viaRelay  = &network.PathState{Cls: network.PathRelay}
)

// from internal/privacy/overlay_windows_test.go

// needGDI memanggil p dan menghentikan tes dengan nama panggilannya bila gagal: mesin yang kehabisan objek tidak boleh
// terlihat seperti tata letak yang salah. Tanpa penanda di bawah, variabel yang alamatnya dikirim tetap di stack goroutine,
// yang bisa dipindahkan sebelum Windows memakainya.
//
//go:uintptrescapes
func needGDI(t *testing.T, p *windows.LazyProc, a ...uintptr) uintptr {
	t.Helper()
	r, _, err := p.Call(a...)
	if r == 0 {
		t.Fatalf("%s gagal: %v (%s)", p.Name, err, guiCount())
	}
	return r
}

// drawingDC = DC dengan DIB 32 bit W x H milik tes ini; pix = memorinya (0x00RRGGBB, baris teratas lebih dulu), jadi
// kedalaman warna layar dan jendela lain tidak ikut menentukan. Goroutine-nya tetap di satu thread sampai tes selesai:
// GDI menunda perintah gambar dalam antrean per thread, dan GdiFlush, yang wajib dipanggil sebelum pix dibaca, hanya
// menjalankan antrean thread pemanggilnya.
func drawingDC(t *testing.T, W, H int) (dc uintptr, pix []uint32) {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	probe, _, err := winapi.ProcCreateWindowEx.Call(0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
	if probe == 0 && guiObjects(1) < 1000 { // bukan karena objek USER proses ini habis
		t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
	}
	winapi.ProcDestroyWindow.Call(probe)
	info := struct {
		Size                     uint32
		W, H                     int32
		Planes, Bits             uint16
		Compression, SizeImage   uint32
		XPerMeter, YPerMeter     int32
		ColorsUsed, ColorsNeeded uint32
	}{Size: 40, W: int32(W), H: -int32(H), Planes: 1, Bits: 32} // H negatif: baris teratas lebih dulu
	dc = needGDI(t, privacy.OvGdi32.NewProc("CreateCompatibleDC"), 0)
	t.Cleanup(func() { privacy.OvGdi32.NewProc("DeleteDC").Call(dc) })
	var bits unsafe.Pointer
	bmp := needGDI(t, privacy.OvGdi32.NewProc("CreateDIBSection"), dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bits == nil {
		t.Fatalf("CreateDIBSection berhasil menurut Windows, tapi tidak memberi alamat memorinya (%s)", guiCount())
	}
	was := needGDI(t, privacy.OvSelect, dc, bmp)
	t.Cleanup(func() { privacy.OvSelect.Call(dc, was); privacy.OvDelete.Call(bmp) })
	return dc, unsafe.Slice((*uint32)(bits), W*H)
}

// guiObjects = jumlah objek GDI (0) atau USER (1) milik proses ini.
func guiObjects(kind uintptr) int {
	r, _, _ := winapi.OvUser32.NewProc("GetGuiResources").Call(uintptr(windows.CurrentProcess()), kind)
	return int(r)
}

func guiCount() string {
	return fmt.Sprintf("objek GDI proses ini %d, USER %d", guiObjects(0), guiObjects(1))
}

// from internal/app/sessafter_windows_test.go

// afterHost = host dengan "password baru setiap sesi selesai" menyala, tersambung ke hub uji. Kunci PC hanya dicatat di kanal.
func afterHost(t *testing.T) (*Host, *proto.WsConn, chan bool) {
	t.Helper()
	testkit.StayDir(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: testkit.PwOnce, Key: strings.Repeat("k", 32), RotatePw: true})
	h := cfgHost(t, "app")
	srv, _, _ := revokeHub(t)
	hub := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client"))
	h.HubWS.Store(hub)
	locks := make(chan bool, 4)
	h.Ends().Lock = func(asked bool) bool { locks <- asked; return true }
	return h, hub, locks
}

// afterOpen membuka sesi layar yang pernah tersambung lewat pintu masuk yang sebenarnya (AddSession).
func afterOpen(t *testing.T, h *Host, sid, back string) *Session {
	t.Helper()
	cred := proto.NewSessCred("pw", "")
	cred.Back = back
	s := endSess(t, h, endMedia(1), sid, cred)
	h.Mu.Lock()
	delete(h.Sessions, sid)
	h.Mu.Unlock()
	s.Ke = []byte("ke-" + sid)
	s.Up.Once.Store(true)
	if !h.AddSession(s) {
		t.Fatal("sesinya ditolak")
	}
	return s
}

func wantAfter(t *testing.T, h *Host, locks chan bool, when, was string, ends int) {
	t.Helper()
	if n, pw := len(locks), h.AuthConf().Password; n != ends || (pw != was) != (ends > 0) {
		t.Fatalf("%s: dikerjakan %d kali, password %q (tadinya %q)", when, n, pw, was)
	}
}

// from internal/config/supervise_windows_test.go

// holdAlone membuka p tanpa berbagi, seperti program lain yang ingin menahannya.
func holdAlone(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}

// from internal/config/svcdir_windows_test.go

// mkdirSD dan writeSD membuat folder / berkas p dengan pemilik dan izin sddl. "O:BA" = milik Administrators dengan izin
// warisan, seperti buatan versi lama.
func mkdirSD(t *testing.T, p, sddl string) {
	t.Helper()
	if err := windows.CreateDirectory(winapi.Utf16(p), testkit.SdAttrs(t, sddl)); err != nil {
		t.Fatal(err)
	}
}

func writeSD(t *testing.T, p, sddl, body string) {
	t.Helper()
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_WRITE, 0, testkit.SdAttrs(t, sddl), windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), p)
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

// from internal/config/unattended_windows_test.go

// syncAs = satu sinkron identitas lewat agen, seolah dari aplikasi milik pengguna Windows sid; hasil = jawaban agen.
func syncAs(sid string, c config.SyncedConfig) string {
	b, _ := json.Marshal(c)
	var out bytes.Buffer
	config.AgentSync(bufio.NewReader(bytes.NewReader(append(b, '\n'))), &out, sid)
	return strings.TrimSpace(out.String())
}

// hostFolder memberi tes folder Program Files sendiri. Izin folder aplikasinya seperti yang asli: siapa pun boleh mendaftar isinya,
// tapi yang boleh memakai host.json hanya SYSTEM dan Administrators.
func hostFolder(t *testing.T) {
	t.Helper()
	if !winapi.IsElevated() {
		t.Skip("host.json hanya bisa dibuka SYSTEM dan Administrators")
	}
	t.Setenv("ProgramFiles", t.TempDir())
	mkdirSD(t, config.InstallDir(), "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)")
}

// oldHostPath = tempat versi lama menaruh host.json.
func oldHostPath() string { return filepath.Join(config.InstallDir(), config.HostJSON) }

// writeOldHost menaruh host.json seperti agen versi lama: izin berkasnya sama, tapi di folder yang isinya boleh didaftar siapa pun.
func writeOldHost(t *testing.T, body string) {
	t.Helper()
	writeSD(t, oldHostPath(), "D:P(A;;FA;;;SY)(A;;FA;;;BA)", body)
}

// owned = identity milik pengguna Windows sid.
func owned(sid, pw string) config.SyncedConfig {
	s := identity(pw)
	s.Owner = sid
	return s
}

// identity = identitas aplikasi yang sah; pw membedakannya.
func identity(pw string) config.SyncedConfig {
	return config.SyncedConfig{ID: "111222333", Password: pw, Key: strings.Repeat("k", 32), Unattended: true, AcctKey: "kunci-akun"}
}

// logOf menjalankan fn dan mengembalikan yang ditulis ke log selama itu; baris yang jarang ditulis (LogRare) dihitung dari awal.
func logOf(fn func()) string {
	common.RareLog.Mu.Lock()
	clear(common.RareLog.At)
	common.RareLog.Mu.Unlock()
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr) // juga bila fn menghentikan tesnya
	fn()
	log.SetOutput(os.Stderr)
	return out.String()
}

// writeHostJSON menulis identitas host SYSTEM beserta pemiliknya, seperti sesudah aplikasinya sinkron.
func writeHostJSON(s config.SyncedConfig) error {
	return config.HostOp(time.After(config.HostWait), func(dir windows.Handle) error { return config.WriteHost(dir, s) })
}

// hostFile = isi host.json; "" bila tidak ada.
func hostFile(t *testing.T) string {
	t.Helper()
	if !testkit.Exists(config.HostJSONPath()) {
		return ""
	}
	return testkit.ReadText(t, config.HostJSONPath())
}

// attrOpen membuka p hanya untuk melihat atributnya. Siapa pun yang boleh mendaftar isi foldernya boleh begitu, apa pun izin p sendiri.
func attrOpen(p string) (h windows.Handle, err error) {
	name, err := windows.NewNTUnicodeString(`\??\` + p)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	// bukan CreateFile: ia juga meminta SYNCHRONIZE, yang tidak diberikan izin host.json
	err = windows.NtCreateFile(&h, windows.FILE_READ_ATTRIBUTES, &oa, new(windows.IO_STATUS_BLOCK), nil, 0, winapi.ShareAll, windows.FILE_OPEN, 0, 0, 0)
	return h, winapi.NtErr(err)
}

// attrOplock memasang oplock batch pada p lewat attrOpen; asked = lihat AskAt.
func attrOplock(p string) (h, asked windows.Handle, err error) {
	if h, err = attrOpen(p); err != nil {
		return 0, 0, err
	}
	if asked, err = testkit.AskAt(h, false); err != nil {
		windows.CloseHandle(h)
		return 0, 0, err
	}
	return h, asked, nil
}

// holdQuiet menahan p sampai release dipanggil: dengan oplock yang tidak pernah dijawab, atau di disk tanpa oplock (Wine) dengan
// membukanya tanpa berbagi.
func holdQuiet(t *testing.T, p string) (release func()) {
	t.Helper()
	var h windows.Handle
	var err error
	testkit.AsPlainUser(t, func() { h, _, err = attrOplock(p) })
	release = func() { windows.CloseHandle(h) }
	if err != nil {
		t.Logf("%v; ditiru dengan membukanya tanpa berbagi", err)
		release = testkit.MustHold(t, p, holdAlone)
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	return release
}

// pester menahan p terus-menerus, seperti pengguna Windows lain yang ingin mengganggu: begitu diminta melepas oplocknya ia diam selama
// quiet, lalu langsung memasangnya lagi. Di disk tanpa oplock (Wine) p dibuka tanpa berbagi, dengan jeda sebentar-sebentar.
func pester(t *testing.T, p string, quiet time.Duration) (release func()) {
	t.Helper()
	take, gap := func() (h, asked windows.Handle, err error) { return attrOplock(p) }, time.Duration(0)
	var h, asked windows.Handle
	var err error
	testkit.AsPlainUser(t, func() { h, asked, err = take() })
	if err != nil {
		t.Logf("%v; ditiru dengan membukanya tanpa berbagi", err)
		quiet, gap = min(quiet, 600*time.Millisecond), 200*time.Millisecond
		take = func() (h, asked windows.Handle, err error) {
			h, err = windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
			return h, 0, err
		}
		if h, asked, err = take(); err != nil {
			t.Fatal(err)
		}
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	pause := func(d time.Duration) bool {
		select {
		case <-stop:
			return false
		case <-time.After(d):
			return true
		}
	}
	go func() {
		defer close(stopped)
		for {
			for asked != 0 && pause(0) { // sampai ada yang menunggu berkasnya
				if ev, _ := windows.WaitForSingleObject(asked, 20); ev == windows.WAIT_OBJECT_0 {
					break
				}
			}
			pause(quiet)
			windows.CloseHandle(h)
			for wait := gap; ; wait = time.Millisecond { // gagal selama yang mendapat gilirannya masih memakai berkasnya
				if !pause(wait) {
					return
				}
				if h, asked, err = take(); err == nil {
					break
				}
			}
		}
	}()
	release = sync.OnceFunc(func() { close(stop); <-stopped })
	t.Cleanup(release)
	return release
}

// from internal/update/update_windows_test.go

// holdKeep membuka p untuk dibaca tanpa mengizinkan hapus: selama terbuka, berkas itu tidak bisa dihapus atau diganti namanya.
func holdKeep(p string) (release func(), err error) {
	h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	return func() { windows.CloseHandle(h) }, err
}

// from internal/lend/virtcam_windows_test.go

// dshowFrames membaca n gambar dari kamera virtual lewat DirectShow, seperti program rapat, dan mengembalikan yang terakhir (NV12).
func dshowFrames(t *testing.T, ffmpeg string, n int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-f", "dshow", "-i", "video="+lend.CamName,
		"-frames:v", fmt.Sprint(n), "-pix_fmt", "nv12", "-f", "rawvideo", "pipe:1")
	var note bytes.Buffer
	cmd.Stderr = &note
	out, err := cmd.Output()
	size := lend.Nv12Size(lend.CamW, lend.CamH)
	if err != nil || len(out) != n*size {
		t.Fatalf("kamera virtual tidak terbaca: %v, %d byte, %s", err, len(out), note.String())
	}
	return out[len(out)-size:]
}

// testOBSCam menyiapkan kamera virtual OBS yang asli di PC ini, dan memasangnya dulu bila belum ada.
func testOBSCam(t *testing.T) {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_KAMERA_OBS") == "" {
		t.Skip("mengisi kamera virtual PC ini: hanya dengan FARGRIP_UJI_KAMERA_OBS=1")
	}
	if b64, _ := lend.CamInstalled(); !b64 {
		if have, err := lend.SetupCam(testCamSetup(t)); err != nil {
			t.Fatalf("kamera virtual tidak terpasang: %v %v", have, err)
		}
	}
	if err := lend.CamPrepare(); err != nil {
		t.Fatal(err)
	}
}

// from internal/winapi/winfile_windows_test.go

// makeJunction membuat junction link -> target (tidak perlu hak khusus, sama seperti yang bisa dibuat pengguna biasa).
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(winapi.Utf16(link), windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := testkit.SetJunction(h, target); err != nil {
		t.Fatal(err)
	}
}
