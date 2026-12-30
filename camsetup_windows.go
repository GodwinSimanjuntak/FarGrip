package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	camStepFile = "kamera-hasil.txt" // hasil "setup kamera -token", dibaca aplikasi yang memintanya
	camStepWait = time.Minute
)

func hasCamFiles() bool {
	_, err := camFiles.ReadFile("kameraembed/" + camDLLs[0].name)
	return err == nil
}

// winCam = camSys. Foldernya selalu di Program Files\FarGrip, juga selama program ini masih di folder dengan nama lama: folder itu
// dihapus saat pindah (pindah.go), sedangkan kameranya bisa sedang dipakai program rapat.
type winCam struct{ dir string }

func newWinCam() winCam { return winCam{filepath.Join(programDir(appName), "kamera")} }

func (w winCam) reg(bits int) camReg {
	view := uint32(registry.WOW64_64KEY)
	if bits == 32 {
		view = registry.WOW64_32KEY
	}
	k, err := registry.OpenKey(registry.CLASSES_ROOT, `CLSID\`+camCLSID+`\InprocServer32`, registry.QUERY_VALUE|view)
	if err != nil {
		return camReg{}
	}
	defer k.Close()
	dll, _, err := k.GetStringValue("")
	if err != nil || dll == "" {
		return camReg{}
	}
	_, err = os.Stat(dll)
	return camReg{dll, err == nil}
}

func (w winCam) ours(path string) bool { return samePath(filepath.Dir(path), w.dir) }

func (w winCam) fresh(name string) bool {
	want, err := camFiles.ReadFile("kameraembed/" + name)
	if err != nil { // exe ini tidak membawanya: tidak ada yang lebih baru
		return true
	}
	got, err := os.ReadFile(filepath.Join(w.dir, name))
	return err == nil && bytes.Equal(got, want)
}

// put menulis berkas sementara lalu mengganti namanya. DLL yang sedang dimuat Zoom atau Chrome tidak bisa ditimpa, hanya diganti
// namanya: programnya tetap memakai yang lama sampai ditutup.
func (w winCam) put(name string) error {
	b, err := camFiles.ReadFile("kameraembed/" + name)
	if err != nil {
		return errors.New("program ini tidak membawa kamera virtualnya")
	}
	dst := filepath.Join(w.dir, name)
	if w.fresh(name) {
		return nil
	}
	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		return err
	}
	tmp := dst + ".baru"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if os.Rename(tmp, dst) == nil {
		return nil
	}
	if err := setAside(dst); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// setAside menyingkirkan berkas p yang sedang dipakai program lain; Windows menghapusnya saat dimulai ulang.
func setAside(p string) error {
	old := fmt.Sprintf("%s.lama-%d", p, time.Now().UnixNano())
	if err := os.Rename(p, old); err != nil {
		return err
	}
	if os.Remove(old) != nil {
		windows.MoveFileEx(utf16(old), nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
	return nil
}

// run memakai regsvr32 yang sejenis dengan DLL-nya, dengan pilihan yang sama dengan skrip pemasang OBS Studio.
func (w winCam) run(d camDLL, undo bool) error {
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return err
	}
	exe := filepath.Join(root, "System32", "regsvr32.exe")
	if d.bits == 32 {
		exe = filepath.Join(root, "SysWOW64", "regsvr32.exe")
	}
	what := []string{"/i", "/s"}
	if undo {
		what = []string{"/u", "/s"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append(what, filepath.Join(w.dir, d.name))...)
	hideWindow(cmd)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("regsvr32: %w", err)
	}
	return nil
}

func (w winCam) drop() error {
	list, _ := os.ReadDir(w.dir)
	var errs []error
	busy := false
	for _, e := range list {
		p := filepath.Join(w.dir, e.Name())
		if os.Remove(p) == nil {
			continue
		}
		busy = true
		if strings.Contains(e.Name(), ".lama-") { // sudah menunggu Windows dimulai ulang
			continue
		}
		errs = append(errs, setAside(p))
	}
	if busy { // sesudah isinya
		windows.MoveFileEx(utf16(w.dir), nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		windows.MoveFileEx(utf16(filepath.Dir(w.dir)), nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT) // hanya terhapus bila kosong
		return errors.Join(errs...)
	}
	os.Remove(w.dir)
	os.Remove(filepath.Dir(w.dir)) // hanya bila kosong: FarGrip-nya tidak terpasang di sini
	return errors.Join(errs...)
}

// setupCamera = "setup kamera". Hasilnya kode keluar: 0 berhasil atau sudah ada, 1 gagal, 2 salah tulis, 3 exe ini tidak membawanya.
func setupCamera(args []string) int {
	fs := flag.NewFlagSet("setup kamera", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	undo := fs.Bool("undo", false, "lepas lagi")
	tok := fs.String("token", "", "penanda permintaan dari aplikasi")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Println("pakai: FarGrip.exe setup kamera [-undo]")
		return 2
	}
	code, say := 0, ""
	switch {
	case !isElevated():
		code, say = 1, "perlu hak Administrator"
	case *undo:
		removeCamera()
	case !hasCamFiles():
		code, say = 3, "FarGrip ini tidak membawa kamera virtualnya"
	default:
		have, err := setupCam(newWinCam())
		if err != nil {
			log.Printf("kamera virtual: %v", err)
			say = err.Error()
		}
		if len(have) == 0 {
			code = 1
			break
		}
		say = ""
		log.Printf("kamera virtual tersedia untuk program %v-bit", have)
		fmt.Println("Kamera virtual OBS terpasang.")
	}
	if say != "" {
		log.Printf("setup kamera: %s", say)
		fmt.Println("Kamera virtual OBS:", say)
	}
	if *tok != "" {
		if say == "" {
			say = "ok"
		}
		if err := svcData.overwrite(camStepFile, *tok+"\n"+say); err != nil {
			log.Printf("setup kamera: hasilnya tidak tertulis: %v", err)
		}
	}
	return code
}

// removeCamera melepas kamera virtual yang dipasang dari sini, juga saat FarGrip dihapus.
func removeCamera() {
	if err := undoCam(newWinCam()); err != nil {
		log.Printf("kamera virtual belum terlepas seluruhnya: %v", err)
	}
}

// addCamera (aplikasi) menjalankan "setup kamera" sebagai Administrator dan menunggu hasilnya. Pertanyaan izinnya tampil di layar PC
// ini; lewat layanan FarGrip pengontrolnya juga melihat dan menjawabnya.
func addCamera() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	tok := randHex(8)
	inFront(func(hwnd uintptr) {
		err = windows.ShellExecute(windows.Handle(hwnd), utf16("runas"), utf16(exe), utf16("setup kamera -token "+tok), nil, 0)
	})
	if err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return errAddDenied
		}
		return err
	}
	for end := time.Now().Add(camStepWait); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		switch res := readInstallFile(camStepFile, tok); res {
		case "": // hasilnya tidak selalu bisa ditulis
			if b64, b32 := camInstalled(); b64 && b32 {
				return nil
			}
		case "ok":
			return nil
		default:
			return errors.New(res)
		}
	}
	return errors.New("pemasangnya tidak menjawab")
}

// inFront memanggil f selagi sebuah jendela 1x1 milik program ini berada di depan. Pertanyaan izin Administrator dari program yang ada di
// belakang, mis. FarGrip di tray, hanya berkedip di taskbar sampai diklik, dan Windows menilainya dari jendela yang disebut peminta.
// hwnd 0 = jendelanya tidak bisa dibuat.
func inFront(f func(hwnd uintptr)) {
	ready, done := make(chan uintptr, 1), make(chan struct{})
	was, _, _ := procGetForeground.Call()
	go func() { // utas sendiri: jendelanya tetap menjawab Windows selama f menunggu orangnya
		defer close(done)
		lockThread()
		const popup, tool = 0x80000000 | 0x10000000, 0x00000080 | 0x00000008 // WS_POPUP|WS_VISIBLE, WS_EX_TOOLWINDOW|WS_EX_TOPMOST
		h, _, _ := procCreateWindowEx.Call(tool, uintptr(unsafe.Pointer(utf16("STATIC"))), uintptr(unsafe.Pointer(utf16(appName))), popup, 0, 0, 1, 1, 0, 0, 0, 0)
		if h != 0 {
			sendMouse(0, 0, 0, 0) // tidak menggerakkan apa pun: hanya yang terakhir mengirim input yang boleh memajukan jendelanya
			procSetForeground.Call(h)
		}
		ready <- h
		for m := (winMsg{}); h != 0; {
			if r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 || m.Message == 0x0010 { // WM_CLOSE
				if now, _, _ := procGetForeground.Call(); now == h && was != 0 {
					procSetForeground.Call(was)
				}
				procDestroyWindow.Call(h)
				return
			}
			procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	h := <-ready
	defer func() {
		if h != 0 {
			procPostMessage.Call(h, 0x0010, 0, 0)
		}
		<-done
	}()
	f(h)
}
