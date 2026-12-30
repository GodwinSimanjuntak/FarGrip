package service

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/media"
	"fargrip/internal/network"
	"fargrip/internal/release"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/media/encwatch_windows_test.go

// ffmpeg tiruan: berkas tes ini sendiri, dijalankan Media dengan argumen ffmpeg sungguhan. "diam" jalan tanpa mengirim apa pun;
// "sekali" mengirim satu gambar lalu diam; "lambat" sama, tetapi baru sesudah 3 detik; "gdi" sama, tetapi langsung berhenti bila
// diminta memakai ddagrab. "terus" mengirim gambar layar yang bergerak tanpa henti, mulai 0,4 detik sesudah dimulai seperti yang sungguhan;
// angka terakhir tiap gambarnya = start keberapa. "tenang" sama, tetapi layarnya diam, dan "nanti" baru mulai sesudah 2 detik, seperti
// perekam yang gambar pertamanya terlambat. "rencana:a,b,…" = start pertama a, kedua b, dan yang terakhir untuk seterusnya; "satu" = "terus",
// tetapi gagal selagi ada yang lain jalan, seperti kartu grafis yang hanya sanggup satu encoder. Tiap start dicatat satu baris di
// BD_TES_FFMPEG_LOG.
func init() {
	mode := os.Getenv("BD_TES_FFMPEG")
	if mode == "" {
		return
	}
	order := 1
	if b, err := os.ReadFile(os.Getenv("BD_TES_FFMPEG_LOG")); err == nil {
		order += strings.Count(string(b), "\n")
	}
	if plan, ok := strings.CutPrefix(mode, "rencana:"); ok {
		steps := strings.Split(plan, ",")
		mode = steps[min(order, len(steps))-1]
	}
	if f, err := os.OpenFile(os.Getenv("BD_TES_FFMPEG_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, mode)
		f.Close()
	}
	if mode == "gdi" && strings.Contains(strings.Join(os.Args, " "), "ddagrab") {
		os.Exit(1)
	}
	if p := os.Getenv("BD_TES_FFMPEG_RESET"); p != "" && common.FileExists(p) {
		fmt.Fprintln(os.Stderr, "[vost#0:0/h264_nvenc @ 0] "+network.OpenFailed+" - maybe incorrect parameters such as bit_rate, rate, width or height.")
		os.Exit(1)
	}
	if args := strings.Join(os.Args, " "); mode == "tolak" && (strings.Contains(args, "-b:v 500000k") || strings.Contains(args, "-b:v 300000k")) {
		fmt.Fprintln(os.Stderr, "[enc:h264_nvenc @ 0] Error while opening encoder - maybe incorrect parameters such as bit_rate, rate, width or height.")
		os.Exit(1)
	}
	if mode == "satu" {
		own, err := windows.UTF16PtrFromString(os.Getenv("BD_TES_FFMPEG_LOG") + ".satu")
		if err != nil {
			os.Exit(1)
		}
		for i := 0; ; i++ { // yang baru saja dihentikan bisa masih memegangnya sebentar
			if _, err := windows.CreateFile(own, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, 0, 0); err == nil {
				break
			}
			if i == 15 {
				fmt.Fprintln(os.Stderr, "[h264_nvenc @ 0] OpenEncodeSessionEx failed: out of memory (10)")
				os.Exit(1)
			}
			time.Sleep(20 * time.Millisecond)
		}
		mode = "terus"
	}
	if mode == "terus" || mode == "tenang" || mode == "nanti" {
		wait, size := 400*time.Millisecond, media.StillPicture+1
		if mode == "nanti" {
			wait = 2 * time.Second
		} else if mode == "tenang" {
			size = 100
		}
		time.Sleep(wait)
		os.Stdout.Write(testkit.Pictures(true, 0, size, byte(order)))
		for ms := 16; ; ms += 16 {
			time.Sleep(16 * time.Millisecond)
			if _, err := os.Stdout.Write(testkit.Pictures(false, ms, size, byte(order))); err != nil {
				os.Exit(0)
			}
		}
	}
	if mode == "lambat" {
		time.Sleep(3 * time.Second)
	}
	if mode != "diam" {
		os.Stdout.Write(testkit.OnePicture())
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

func fakeMedia(t *testing.T, mode string) (m *media.Media, starts func() int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(t.TempDir(), "start.txt")
	t.Setenv("BD_TES_FFMPEG", mode)
	t.Setenv("BD_TES_FFMPEG_LOG", note)
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "uji")
	if err != nil {
		t.Fatal(err)
	}
	m = &media.Media{Ffmpeg: exe, EncoderName: "libx264", Video: track, Chosen: media.StartVideo()}
	t.Cleanup(m.RemoveUser)
	return m, func() int { b, _ := os.ReadFile(note); return strings.Count(string(b), "\n") }
}

// from internal/host/owner_windows_test.go

// runAsSystem menjalankan tes name dari salinan exe tes ini sebagai SYSTEM lewat Penjadwal Tugas. Hasilnya folder exe itu.
func runAsSystem(t *testing.T, name string, args ...string) (dir string) {
	t.Helper()
	if !winapi.IsElevated() {
		t.Skip("perlu hak Administrator untuk menjalankan proses SYSTEM")
	}
	dir, exe := testkit.CopyForTest(t, "system.exe")
	task := "FarGrip uji " + common.RandHex(4)
	tasks := func(args ...string) error {
		if out, err := exec.Command("schtasks", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks %s: %v %s", args[0], err, out)
		}
		return nil
	}
	t.Cleanup(func() {
		tasks("/end", "/tn", task)
		tasks("/delete", "/f", "/tn", task)
	})
	cmd := fmt.Sprintf(`"%s" -test.run=^%s$ %s`, exe, name, strings.Join(args, " ")) // paling panjang 261 huruf
	if err := tasks("/create", "/f", "/tn", task, "/sc", "once", "/st", "00:00", "/ru", "SYSTEM", "/tr", cmd); err != nil {
		t.Skipf("tugas SYSTEM tidak bisa dibuat: %v", err)
	}
	if err := tasks("/run", "/tn", task); err != nil {
		t.Skipf("tugas SYSTEM tidak bisa dijalankan: %v", err)
	}
	return dir
}

// from internal/config/sas_windows_test.go

// testSAS = kebijakan dan catatan nilai asal di kunci sementara milik pengguna ini.
func testSAS(t *testing.T) config.SasReg {
	t.Helper()
	base := `Software\FarGrip-uji-` + common.RandHex(6)
	r := config.SasReg{Root: registry.CURRENT_USER, PolicyKey: base + `\Policies`, OrigKey: base + `\FarGrip\FarGripHelper`}
	t.Cleanup(func() {
		for _, key := range []string{r.PolicyKey, r.OrigKey, filepath.Dir(r.OrigKey), base} {
			registry.DeleteKey(r.Root, key)
		}
	})
	return r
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

// from internal/host/svcdir_windows_test.go

// askOplock membuka p seperti pengguna biasa yang hanya boleh membaca, meminta oplock, lalu diam saat diminta melepasnya.
// shared = jenis yang tidak terganggu pembuka lain, hanya oleh yang menghapus atau mengganti nama. release menutupnya; asked =
// jawaban Windows, ERROR_IO_PENDING bila diberikan.
func askOplock(t *testing.T, p string, shared bool) (release func(), asked error) {
	t.Helper()
	k := new(testkit.OplockHold)
	testkit.OplockHolds = append(testkit.OplockHolds, k)
	k.In.Version, k.In.Length, k.In.Level, k.In.Flags = 1, uint16(unsafe.Sizeof(k.In)), 0x1|0x2, 1 // CACHE_READ | CACHE_HANDLE, diminta
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	k.Ov.HEvent = ev
	var h windows.Handle
	testkit.AsPlainUser(t, func() {
		h, err = windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, winapi.ShareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			return
		}
		if shared { // FSCTL_REQUEST_OPLOCK
			asked = windows.DeviceIoControl(h, 0x90240, (*byte)(unsafe.Pointer(&k.In)), uint32(unsafe.Sizeof(k.In)), (*byte)(unsafe.Pointer(&k.Out)), uint32(unsafe.Sizeof(k.Out)), &k.N, &k.Ov)
		} else { // FSCTL_REQUEST_BATCH_OPLOCK
			asked = windows.DeviceIoControl(h, 0x90008, nil, 0, nil, 0, &k.N, &k.Ov)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { windows.CloseHandle(h) })
	t.Cleanup(release)
	return release, asked
}

// holdOplock = askOplock yang harus diberikan.
func holdOplock(t *testing.T, p string, shared bool) (release func()) {
	t.Helper()
	release, asked := askOplock(t, p, shared)
	if !errors.Is(asked, windows.ERROR_IO_PENDING) {
		t.Skipf("oplock tidak bisa dipasang di disk ini: %v", asked)
	}
	return release
}

// from internal/config/unattended_windows_test.go

// oldHostPath = tempat versi lama menaruh host.json.
func oldHostPath() string { return filepath.Join(config.InstallDir(), config.HostJSON) }

// from internal/host/update_windows_test.go

// signedRelease = rilis yang tanda tangannya sah: selama tes ini kunci rilis build ini diganti kunci uji.
func signedRelease(t *testing.T, v, sha, url string) *release.ReleaseInfo {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	old := release.ReleasePubKey
	release.ReleasePubKey = hex.EncodeToString(pub)
	t.Cleanup(func() { release.ReleasePubKey = old })
	return &release.ReleaseInfo{Version: v, URL: url, SHA256: sha, Sig: hex.EncodeToString(ed25519.Sign(priv, release.ReleaseMsg(v, sha)))}
}

// from internal/wake/wakeprep_windows_test.go

// testWake = setelan kartu dan Fast Startup di kunci sementara milik pengguna ini, dengan satu kartu yang drivernya mengenal
// paket ajaib dan satu yang tidak.
func testWake(t *testing.T) wake.WinWake {
	t.Helper()
	base := `Software\FarGrip-uji-` + common.RandHex(6)
	w := wake.WinWake{Root: registry.CURRENT_USER, ClassKey: base + `\Class`, FastKey: base + `\Power`}
	keys := []string{w.FastKey, w.ClassKey + `\0000\Ndi\Params\` + wake.MagicVal, w.ClassKey + `\0000\Ndi\Params`, w.ClassKey + `\0000\Ndi`,
		w.ClassKey + `\0000`, w.ClassKey + `\0001`, w.ClassKey, base}
	t.Cleanup(func() {
		for _, key := range keys {
			registry.DeleteKey(w.Root, key)
		}
	})
	set := func(key string, f func(k registry.Key) error) {
		k, _, err := registry.CreateKey(w.Root, key, registry.SET_VALUE)
		if err == nil {
			err = f(k)
			k.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	set(w.FastKey, func(k registry.Key) error { return k.SetDWordValue(wake.FastVal, 1) })
	set(w.ClassKey+`\0000`, func(k registry.Key) error { return k.SetStringValue("NetCfgInstanceId", testkit.CardA) })
	set(keys[1], func(k registry.Key) error { return k.SetStringValue("default", "1") })
	set(w.ClassKey+`\0001`, func(k registry.Key) error { return k.SetStringValue("NetCfgInstanceId", testkit.CardB) })
	return w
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

// rawDACL = DACL berkas / folder p persis seperti yang tersimpan. GetNamedSecurityInfo menghitung ulang tanda warisannya
// dari folder induk, jadi hasilnya bisa berubah walau berkasnya sendiri tidak disentuh.
func rawDACL(t *testing.T, p string) string {
	t.Helper()
	h, err := winapi.OpenDirHandle(p, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	buf := make([]uint64, 512)
	var n uint32
	if r, _, e := windows.NewLazySystemDLL("advapi32.dll").NewProc("GetKernelObjectSecurity").Call(uintptr(h), windows.DACL_SECURITY_INFORMATION,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*8), uintptr(unsafe.Pointer(&n))); r == 0 {
		t.Fatal(e)
	}
	return (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&buf[0])).String()
}
