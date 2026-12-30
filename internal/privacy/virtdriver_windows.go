package privacy

// Driver dan perangkat layar virtual (virtscreen.go). Dikerjakan agen SYSTEM atas permintaan aplikasi, atau langkah "setup layar" sebagai
// Administrator:
//
//	FarGrip.exe setup layar         taruh drivernya di gudang driver Windows
//	FarGrip.exe setup layar -undo   buang lagi
//
// Agen hanya memasang berkas yang dibawa exe-nya sendiri, dan hanya membuat satu perangkat, yang hilang begitu pipa pemintanya tertutup.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	virtMark   = "terpasang.json"                            // di foldernya: versi yang terpasang, dan namanya di gudang driver
	virtRegKey = `SOFTWARE\MikeTheTech\VirtualDisplayDriver` // tempat drivernya mencari foldernya (VDDPATH)
)

type virtMarkFile struct {
	Version string `json:"version"`
	Inf     string `json:"inf"` // mis. oem42.inf
}

func virtDir() string { return filepath.Join(config.ProgramDir(common.AppName), "layar") }

func virtFile(name string) ([]byte, error) { return virtFiles.ReadFile("layarembed/" + name) }

func hasVirtFiles() bool {
	_, err := virtFile(vddFiles[0])
	return err == nil
}

// virtArch: drivernya hanya untuk Windows x64, walau FarGrip juga jalan di Windows ARM.
var virtArch = sync.OnceValue(func() bool {
	var proc, native uint16
	return windows.IsWow64Process2(windows.CurrentProcess(), &proc, &native) == nil && native == 0x8664
})

func readVirtMark() (m virtMarkFile) {
	b, _ := os.ReadFile(filepath.Join(virtDir(), virtMark))
	json.Unmarshal(b, &m)
	return m
}

func infPath(name string) string {
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		root = `C:\Windows`
	}
	return filepath.Join(root, "INF", name)
}

var oemInf = regexp.MustCompile(`(?i)\boem\d+\.inf\b`)

// virtInstalled: drivernya, versi yang dibawa exe ini, ada di gudang driver Windows.
func virtInstalled() bool {
	m := readVirtMark()
	return m.Version == vddVersion && oemInf.MatchString(m.Inf) && common.FileExists(infPath(m.Inf))
}

// ---------- memasang ----------

// pnputil menjalankan pengelola driver Windows; hasilnya nama drivernya di gudang driver, bila disebut.
func pnputil(args ...string) (inf string, err error) {
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, "System32", "pnputil.exe"), args...)
	winapi.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("pnputil: %w: %s", err, strings.Join(strings.Fields(string(out)), " "))
	}
	return oemInf.FindString(string(out)), nil
}

// eachSigner memanggil f untuk sertifikat pembuat yang tertulis di berkas katalog cat, bukan penerbitnya.
func eachSigner(cat []byte, f func(c *windows.CertContext, x *x509.Certificate) error) error {
	data := windows.CryptDataBlob{Size: uint32(len(cat)), Data: &cat[0]}
	var found windows.Handle
	if err := windows.CryptQueryObject(windows.CERT_QUERY_OBJECT_BLOB, unsafe.Pointer(&data), windows.CERT_QUERY_CONTENT_FLAG_PKCS7_SIGNED,
		windows.CERT_QUERY_FORMAT_FLAG_BINARY, 0, nil, nil, nil, &found, nil, nil); err != nil {
		return fmt.Errorf("tanda tangannya tidak terbaca: %w", err)
	}
	defer windows.CertCloseStore(found, 0)
	for c, _ := windows.CertEnumCertificatesInStore(found, nil); c != nil; c, _ = windows.CertEnumCertificatesInStore(found, c) {
		x, err := x509.ParseCertificate(unsafe.Slice(c.EncodedCert, c.Length))
		if err != nil || x.IsCA {
			continue
		}
		if err := f(c, x); err != nil {
			windows.CertFreeCertificateContext(c)
			return err
		}
	}
	return nil
}

// trustVirt membuat Windows menerima tanda tangan drivernya tanpa bertanya, hanya sampai undo dipanggil. Memeriksa apakah tanda tangannya sah
// tetap tugas Windows.
func trustVirt(cat []byte) (undo func(), err error) {
	const system, machine = 10, 0x20000 // CERT_STORE_PROV_SYSTEM_W, CERT_SYSTEM_STORE_LOCAL_MACHINE
	store, err := windows.CertOpenStore(system, 0, 0, machine, uintptr(unsafe.Pointer(winapi.Utf16("TrustedPublisher"))))
	if err != nil {
		return nil, fmt.Errorf("daftar pembuat tepercaya tidak bisa dibuka: %w", err)
	}
	var added []*windows.CertContext
	undo = func() {
		for _, c := range added {
			if err := windows.CertDeleteCertificateFromStore(c); err != nil {
				log.Printf("layar virtual: pembuatnya masih tercatat tepercaya: %v", err)
			}
		}
		windows.CertCloseStore(store, 0)
	}
	err = eachSigner(cat, func(c *windows.CertContext, _ *x509.Certificate) error {
		var here *windows.CertContext
		switch err := windows.CertAddCertificateContextToStore(store, c, windows.CERT_STORE_ADD_NEW, &here); {
		case err == nil:
			added = append(added, here)
		case errors.Is(err, syscall.Errno(uint32(windows.CRYPT_E_EXISTS))): // memang sudah dipercaya di PC ini: dibiarkan
		default:
			return fmt.Errorf("pembuatnya tidak bisa dicatat tepercaya: %w", err)
		}
		return nil
	})
	if err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

var virtInstall sync.Mutex

func installVirt() error {
	virtInstall.Lock()
	defer virtInstall.Unlock()
	switch {
	case !hasVirtFiles():
		return errors.New("FarGrip ini tidak membawa layar virtualnya")
	case !virtArch():
		return errors.New("PC ini bukan x64")
	case virtInstalled():
		return nil
	}
	dir := virtDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, n := range vddFiles {
		want, err := virtFile(n)
		if err != nil {
			return err
		}
		p := filepath.Join(dir, n)
		if have, err := os.ReadFile(p); err == nil && bytes.Equal(have, want) {
			continue
		}
		if err := os.WriteFile(p, want, 0o644); err != nil {
			return err
		}
	}
	cat, err := virtFile("MttVDD.cat")
	if err != nil {
		return err
	}
	undo, err := trustVirt(cat)
	if err != nil {
		return err
	}
	defer undo()
	old := readVirtMark()
	inf, err := pnputil("/add-driver", filepath.Join(dir, vddFiles[0]))
	if err != nil {
		return err
	}
	if inf == "" {
		return errors.New("Windows tidak menyebut nama drivernya")
	}
	if err := claimVirtPath(dir); err != nil {
		return err
	}
	b, _ := json.Marshal(virtMarkFile{vddVersion, inf})
	if err := os.WriteFile(filepath.Join(dir, virtMark), b, 0o644); err != nil {
		return err
	}
	if old.Inf != "" && !strings.EqualFold(old.Inf, inf) { // versi sebelumnya
		if _, err := pnputil("/delete-driver", old.Inf); err != nil {
			log.Printf("layar virtual: driver lamanya belum terbuang: %v", err)
		}
	}
	log.Printf("layar virtual: driver %s terpasang sebagai %s", vddVersion, inf)
	return nil
}

// claimVirtPath menunjukkan folder setelannya ke drivernya, kecuali orangnya sendiri sudah memakai driver itu dengan folder lain.
func claimVirtPath(dir string) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, virtRegKey, registry.QUERY_VALUE|registry.SET_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return err
	}
	defer k.Close()
	if was, _, err := k.GetStringValue("VDDPATH"); err == nil && !winapi.SamePath(was, dir) && common.FileExists(filepath.Join(was, vddConfig)) {
		log.Printf("layar virtual: setelan drivernya milik program lain (%s), dibiarkan", was)
		return nil
	}
	return k.SetStringValue("VDDPATH", dir)
}

// RemoveVirt membuang driver yang dipasang dari sini, juga saat FarGrip dihapus. Driver yang sama dari program lain dibiarkan.
func RemoveVirt() {
	dir, m := virtDir(), readVirtMark()
	if oemInf.MatchString(m.Inf) {
		if _, err := pnputil("/delete-driver", m.Inf, "/uninstall", "/force"); err != nil {
			log.Printf("layar virtual: drivernya belum terbuang: %v", err)
		}
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, virtRegKey, registry.QUERY_VALUE|registry.SET_VALUE|registry.WOW64_64KEY); err == nil {
		if was, _, err := k.GetStringValue("VDDPATH"); err == nil && winapi.SamePath(was, dir) {
			k.DeleteValue("VDDPATH")
		}
		k.Close()
		dropEmptyKey(virtRegKey)
		dropEmptyKey(virtRegKey[:strings.LastIndexByte(virtRegKey, '\\')])
	}
	for _, n := range append([]string{vddConfig, virtMark}, vddFiles...) {
		os.Remove(filepath.Join(dir, n))
	}
	os.Remove(dir)
}

// dropEmptyKey menghapus kunci registry yang tidak lagi berisi apa pun: setelan orang yang memakai driver itu sendiri tetap ada.
func dropEmptyKey(path string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS|registry.WOW64_64KEY)
	if err != nil {
		return
	}
	st, err := k.Stat()
	k.Close()
	if err == nil && st.SubKeyCount == 0 && st.ValueCount == 0 {
		registry.DeleteKey(registry.LOCAL_MACHINE, path)
	}
}

// SetupVirt = "setup layar". Hasilnya kode keluar: 0 berhasil, 1 gagal, 2 salah tulis.
func SetupVirt(args []string) int {
	switch {
	case len(args) > 1 || len(args) == 1 && args[0] != "-undo":
		fmt.Println("pakai: FarGrip.exe setup layar [-undo]")
		return 2
	case !winapi.IsElevated():
		fmt.Println("Perlu hak Administrator.")
		return 1
	case len(args) == 1:
		RemoveVirt()
		return 0
	}
	if err := installVirt(); err != nil {
		log.Printf("setup layar: %v", err)
		fmt.Println("Layar virtual:", err)
		return 1
	}
	fmt.Println("Layar virtual terpasang.")
	return 0
}

// ---------- perangkatnya ----------

var (
	cfgmgr         = windows.NewLazySystemDLL("cfgmgr32.dll")
	procSwCreate   = cfgmgr.NewProc("SwDeviceCreate")
	procSwClose    = cfgmgr.NewProc("SwDeviceClose")
	swWaiting      sync.Map // nomor permintaan -> chan error
	swNumber       atomic.Uintptr
	swMade         = sync.OnceValue(func() uintptr { return syscall.NewCallback(swCreated) })
	virtInUse      sync.Mutex
	errVirtBusy    = errors.New("layar virtualnya sedang dipakai")
	swAlreadyThere = uintptr(0x800700B7) // HRESULT_FROM_WIN32(ERROR_ALREADY_EXISTS)
)

type swDevice struct { // SW_DEVICE_CREATE_INFO
	Size                  uint32
	Instance              *uint16
	Hardware, Compatible  *uint16
	Container             *windows.GUID
	Capabilities          uint32
	Description, Location *uint16
	Security              uintptr
}

var _ [72]byte = [unsafe.Sizeof(swDevice{})]byte{}

func swCreated(_, result, number, _ uintptr) uintptr {
	if c, ok := swWaiting.Load(number); ok {
		var err error
		if int32(result) < 0 {
			err = syscall.Errno(result & 0xFFFFFFFF)
		}
		select {
		case c.(chan error) <- err:
		default:
		}
	}
	return 0
}

// createVirt membuat perangkat layar virtualnya. Ia hilang begitu done dipanggil, atau proses ini berakhir dengan cara apa pun.
func createVirt(m virtMode) (done func(), err error) {
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, virtRegKey, registry.QUERY_VALUE|registry.WOW64_64KEY); err == nil {
		if dir, _, err := k.GetStringValue("VDDPATH"); err == nil && winapi.SamePath(dir, virtDir()) {
			if err := os.WriteFile(filepath.Join(dir, vddConfig), m.settings(), 0o644); err != nil {
				log.Printf("layar virtual: setelannya tidak tertulis: %v", err)
			}
		}
		k.Close()
	}
	if err := procSwCreate.Find(); err != nil {
		return nil, err
	}
	ids, _ := windows.UTF16FromString(vddDevice)
	ids = append(ids, 0) // daftar: ditutup satu nol lagi
	const removable, silent, needsDriver = 1, 2, 8
	info := swDevice{Instance: winapi.Utf16("Layar"), Hardware: &ids[0], Compatible: &ids[0], Capabilities: removable | silent | needsDriver,
		Description: winapi.Utf16("FarGrip virtual display")}
	info.Size = uint32(unsafe.Sizeof(info))
	answer, n := make(chan error, 1), swNumber.Add(1)
	swWaiting.Store(n, answer)
	defer swWaiting.Delete(n)
	var h uintptr
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		r, _, _ := procSwCreate.Call(uintptr(unsafe.Pointer(winapi.Utf16(common.AppName))), uintptr(unsafe.Pointer(winapi.Utf16(`HTREE\ROOT\0`))),
			uintptr(unsafe.Pointer(&info)), 0, 0, swMade(), n, uintptr(unsafe.Pointer(&h)))
		if int32(r) >= 0 {
			break
		}
		if r&0xFFFFFFFF != swAlreadyThere || time.Now().After(end) { // yang tadi baru saja ditutup dan belum hilang
			return nil, fmt.Errorf("perangkatnya ditolak Windows: %w", syscall.Errno(r&0xFFFFFFFF))
		}
	}
	done = func() { procSwClose.Call(h) }
	select {
	case err = <-answer:
	case <-time.After(20 * time.Second):
		err = errors.New("Windows tidak menjawab")
	}
	if err != nil {
		done()
		return nil, fmt.Errorf("perangkatnya tidak jadi dibuat: %w", err)
	}
	return done, nil
}

// AgentScreen = peran "layar" di agen.
func AgentScreen(br *bufio.Reader, f io.Writer, h agent.AgentHello) {
	say := func(err error) {
		r := virtReply{}
		if err != nil {
			log.Printf("layar virtual (%s): %v", h.Act, err)
			r.Err = err.Error()
		}
		b, _ := json.Marshal(r)
		f.Write(append(b, '\n'))
	}
	switch h.Act {
	case VirtSetup:
		say(installVirt())
	case virtOpen:
		for end := time.Now().Add(10 * time.Second); !virtInUse.TryLock(); time.Sleep(100 * time.Millisecond) { // pemakai sebelumnya baru selesai
			if time.Now().After(end) {
				say(errVirtBusy)
				return
			}
		}
		defer virtInUse.Unlock()
		if !virtInstalled() {
			say(errors.New("drivernya belum terpasang"))
			return
		}
		m := virtMode{W: h.W, H: h.H, Hz: h.FPS, GPU: h.GPU}.fit()
		done, err := createVirt(m)
		say(err)
		if err != nil {
			return
		}
		log.Printf("layar virtual: dibuat, %dx%d %d Hz di %q", m.W, m.H, m.Hz, m.GPU)
		br.ReadByte() // sampai pemintanya selesai, atau berhenti dengan cara apa pun
		done()
		log.Printf("layar virtual: dihapus")
	}
}
