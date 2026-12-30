package install

// Aturan firewall (firewall.go) di Windows: netsh, dan catatannya di registry. Hanya dari proses yang sudah Administrator / SYSTEM.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Netsh menjalankan netsh.exe dengan args apa adanya: tanda kutipnya harus tepat seperti yang dibaca netsh.
func Netsh(args string) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, filepath.Join(dir, "netsh.exe"))
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: "netsh " + args, HideWindow: true, CreationFlags: 0x08000000 /* CREATE_NO_WINDOW */}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("netsh: %w: %s", err, common.LogText(strings.TrimSpace(string(out))))
	}
	return nil
}

func setInstalledFirewall() (others bool, err error) {
	return setFirewall(Netsh, FwRule, config.InstalledExe())
}

// FwReg = fwStore di registry, di kunci milik layanan (SasHKLM).
type FwReg struct {
	Root registry.Key
	Key  string
}

const fwVal = "FirewallRule"

var FwHKLM = FwReg{registry.LOCAL_MACHINE, config.SasHKLM.OrigKey}

func (r FwReg) done() (string, error) {
	k, err := registry.OpenKey(r.Root, r.Key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer k.Close()
	s, _, err := k.GetStringValue(fwVal)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return s, err
}

func (r FwReg) setDone(v string) error {
	k, _, err := registry.CreateKey(r.Root, r.Key, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(fwVal, v)
}

func (r FwReg) Clear() {
	if k, err := registry.OpenKey(r.Root, r.Key, registry.SET_VALUE); err == nil {
		k.DeleteValue(fwVal)
		k.Close()
	}
	config.DropEmptyKeys(r.Root, r.Key)
}

const fwOthersText = "Aturan firewall masuk lain untuk FarGrip.exe di Program Files dihapus, termasuk yang memblokir."

// InstallFirewall = langkah "service install". Gagalnya tidak menggagalkan pemasangan.
func InstallFirewall() {
	others, err := firewallNow(FwHKLM, setInstalledFirewall)
	if others {
		log.Print(fwOthersText)
		fmt.Println(fwOthersText)
	}
	if err != nil {
		log.Printf("aturan firewall: %v", err)
		fmt.Println("Aturan firewall tidak bisa ditambahkan. FarGrip tetap jalan; Windows mungkin menanyakan izinnya nanti.")
	}
}

// SetupFirewall = "setup firewall", langkah installer. Hasilnya kode keluar: installer yang menulis kabarnya, dalam bahasanya.
func SetupFirewall() (code int) {
	if !winapi.IsElevated() {
		return 1
	}
	others, err := firewallNow(FwHKLM, setInstalledFirewall)
	switch {
	case err != nil:
		log.Printf("aturan firewall: %v", err)
		return 1
	case others:
		log.Print(fwOthersText)
		return fwExitOthers
	}
	return 0
}

// ServiceFirewall dijalankan layanan begitu mulai, di latar (firewallOnce). Layanan firewall Windows bisa belum siap saat PC baru
// menyala, jadi yang gagal dicoba lagi beberapa kali.
func ServiceFirewall() {
	defer common.Guard("aturan firewall")
	if exe, err := os.Executable(); err != nil || !winapi.SamePath(exe, config.InstalledExe()) {
		return
	}
	for _, wait := range []time.Duration{0, 30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
		time.Sleep(wait)
		did, others, err := firewallOnce(FwHKLM, setInstalledFirewall)
		if others {
			log.Print(fwOthersText)
		}
		if err == nil {
			if did {
				log.Printf("aturan firewall %q dipasang untuk %s", FwRule, config.InstalledExe())
			}
			return
		}
		log.Printf("aturan firewall belum bisa dipasang: %v", err)
	}
}

// RemoveFirewall = bagian "service uninstall".
func RemoveFirewall() {
	byName, byProgram := FwDelete(FwRule, config.InstalledExe())
	Netsh(byName)
	if Netsh(byProgram) == nil {
		log.Print(fwOthersText)
		fmt.Println(fwOthersText)
	}
	FwHKLM.Clear()
}
