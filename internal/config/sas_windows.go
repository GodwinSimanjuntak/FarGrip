package config

// Ctrl+Alt+Del dari jauh (No. 21). Windows hanya menerima SendSAS dari proses layanan yang berjalan sebagai
// LocalSystem, dan hanya bila kebijakan "Disable or enable software Secure Attention Sequence"
// (SoftwareSASGeneration) mengizinkan layanan. Tanpa itu SendSAS diam saja, dan di PC yang mewajibkan
// Ctrl+Alt+Del sebelum login, sesi remote mentok di layar kunci.
//
// Jadi agen (SYSTEM di sesi pengguna) tidak memanggil SendSAS sendiri: ia memberi tanda lewat event bernama
// yang hanya bisa disentuh SYSTEM, dan layanan yang memanggil SendSAS setelah memastikan kebijakannya.
// Kapan kebijakan itu diubah dan dikembalikan: sas.go.

import (
	"errors"
	"log"
	"path/filepath"
	"unsafe"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	sasEventName = `Global\FarGripSAS`
	sasPolicyKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
	sasPolicyVal = "SoftwareSASGeneration" // 0 = tidak ada, 1 = layanan, 2 = aplikasi Ease of Access, 3 = keduanya
)

// SasReg = sasStore di registry: kebijakan Windows di PolicyKey, catatan nilai asalnya di OrigKey (tes memakai kunci
// sementara di HKCU).
type SasReg struct {
	Root               registry.Key
	PolicyKey, OrigKey string
}

// SasHKLM: catatannya di kunci milik layanan, yang hanya bisa ditulis SYSTEM / Administrators. Bukan di bawah kunci
// Services, supaya tidak ikut hilang kalau layanannya dihapus tanpa "service uninstall".
var SasHKLM = SasReg{registry.LOCAL_MACHINE, sasPolicyKey, `SOFTWARE\FarGrip\` + SvcName}

func (r SasReg) Policy() (uint64, bool, error) {
	k, err := registry.OpenKey(r.Root, r.PolicyKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(sasPolicyVal)
	if errors.Is(err, registry.ErrNotExist) || errors.Is(err, registry.ErrUnexpectedType) {
		return 0, false, nil
	}
	return v, err == nil, err
}

func (r SasReg) setPolicy(v uint32) error {
	k, _, err := registry.CreateKey(r.Root, r.PolicyKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetDWordValue(sasPolicyVal, v)
}

func (r SasReg) clearPolicy() error { return clearValue(r.Root, r.PolicyKey) }

func (r SasReg) Orig() (string, error) {
	k, err := registry.OpenKey(r.Root, r.OrigKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer k.Close()
	s, _, err := k.GetStringValue(sasPolicyVal)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return s, err
}

func (r SasReg) SetOrig(s string) error {
	k, _, err := registry.CreateKey(r.Root, r.OrigKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(sasPolicyVal, s)
}

// ClearOrig menghapus catatan, lalu kunci layanan dan induknya bila tidak ada isinya lagi.
func (r SasReg) ClearOrig() error {
	if err := clearValue(r.Root, r.OrigKey); err != nil {
		return err
	}
	DropEmptyKeys(r.Root, r.OrigKey)
	return nil
}

// DropEmptyKeys menghapus kunci key, lalu induknya, selama tidak ada isinya.
func DropEmptyKeys(root registry.Key, key string) {
	for _, key := range []string{key, filepath.Dir(key)} {
		k, err := registry.OpenKey(root, key, registry.QUERY_VALUE)
		if err != nil {
			break
		}
		st, err := k.Stat()
		k.Close()
		if err != nil || st.SubKeyCount+st.ValueCount > 0 || registry.DeleteKey(root, key) != nil {
			break
		}
	}
}

// clearValue menghapus nilai SoftwareSASGeneration di key; yang memang tidak ada bukan galat.
func clearValue(root registry.Key, key string) error {
	k, err := registry.OpenKey(root, key, registry.SET_VALUE)
	if err == nil {
		err = k.DeleteValue(sasPolicyVal)
		k.Close()
	}
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

// AllowSoftwareSAS memastikan kebijakan SoftwareSASGeneration mengizinkan layanan (layanan, SYSTEM).
func AllowSoftwareSAS() {
	if change, err := AllowSAS(SasHKLM); err != nil {
		log.Printf("kebijakan %s: %v", sasPolicyVal, err)
	} else if change != "" {
		log.Printf("kebijakan %s: %s (layanan boleh mengirim Ctrl+Alt+Del)", sasPolicyVal, change)
	}
}

// RestoreSASPolicy mengembalikan kebijakan seperti sebelum layanan memasangnya (dipakai saat layanan dihapus).
func RestoreSASPolicy() {
	if err := restoreSAS(SasHKLM); err != nil {
		log.Printf("kebijakan %s tidak bisa dikembalikan: %v", sasPolicyVal, err)
	}
}

// MigrateSASFile memindahkan catatan nilai asal dari sas-policy-asal.txt (versi lama) di d ke s, lalu menghapus
// berkasnya. Yang tidak dipercaya atau tidak sah dibiarkan.
func MigrateSASFile(d *SafeDir, s sasStore) {
	const name, most = "sas-policy-asal.txt", 16
	if b, err := d.Read(name, most+1); err == nil && len(b) <= most && migrateSAS(s, string(b)) == nil {
		d.Remove(name)
	}
}

// SasLoop (layanan): tunggu permintaan Ctrl+Alt+Del dari agen, lalu kirim lewat SendSAS.
func SasLoop(stop <-chan struct{}) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)") // hanya SYSTEM
	if err != nil {
		log.Printf("event Ctrl+Alt+Del: %v", err)
		return
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	ev, err := windows.CreateEvent(sa, 0, 0, winapi.Utf16(sasEventName))
	if ev == 0 {
		log.Printf("event Ctrl+Alt+Del tidak bisa dibuat: %v", err)
		return
	}
	defer windows.CloseHandle(ev)
	for {
		r, _ := windows.WaitForSingleObject(ev, 1000)
		select {
		case <-stop:
			return
		default:
		}
		if r == windows.WAIT_OBJECT_0 {
			AllowSoftwareSAS()
			procSendSAS.Call(0)
			log.Printf("Ctrl+Alt+Del dikirim (diminta agen)")
		}
	}
}

// RequestSAS (agen): minta layanan mengirim Ctrl+Alt+Del. Layanan versi lama (tanpa event): coba langsung.
func RequestSAS() {
	ev, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, winapi.Utf16(sasEventName))
	if err != nil {
		log.Printf("event Ctrl+Alt+Del tidak ada (%v); SendSAS dari agen", err)
		procSendSAS.Call(0)
		return
	}
	defer windows.CloseHandle(ev)
	if err := windows.SetEvent(ev); err != nil {
		log.Printf("minta Ctrl+Alt+Del: %v", err)
	}
}

var (
	procSendSAS = windows.NewLazySystemDLL("sas.dll").NewProc("SendSAS")
)
