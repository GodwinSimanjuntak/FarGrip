package main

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

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// netsh menjalankan netsh.exe dengan args apa adanya: tanda kutipnya harus tepat seperti yang dibaca netsh.
func netsh(args string) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, filepath.Join(dir, "netsh.exe"))
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: "netsh " + args, HideWindow: true, CreationFlags: 0x08000000 /* CREATE_NO_WINDOW */}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("netsh: %w: %s", err, logText(strings.TrimSpace(string(out))))
	}
	return nil
}

func installedExe() string { return exeIn(installDir()) }

func setInstalledFirewall() (others bool, err error) {
	return setFirewall(netsh, fwRule, installedExe())
}

// fwReg = fwStore di registry, di kunci milik layanan (sasHKLM).
type fwReg struct {
	root registry.Key
	key  string
}

const fwVal = "FirewallRule"

var fwHKLM = fwReg{registry.LOCAL_MACHINE, sasHKLM.origKey}

func (r fwReg) done() (string, error) {
	k, err := registry.OpenKey(r.root, r.key, registry.QUERY_VALUE)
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

func (r fwReg) setDone(v string) error {
	k, _, err := registry.CreateKey(r.root, r.key, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(fwVal, v)
}

func (r fwReg) clear() {
	if k, err := registry.OpenKey(r.root, r.key, registry.SET_VALUE); err == nil {
		k.DeleteValue(fwVal)
		k.Close()
	}
	dropEmptyKeys(r.root, r.key)
}

const fwOthersText = "Aturan firewall masuk lain untuk FarGrip.exe di Program Files dihapus, termasuk yang memblokir."

// installFirewall = langkah "service install". Gagalnya tidak menggagalkan pemasangan.
func installFirewall() {
	others, err := firewallNow(fwHKLM, setInstalledFirewall)
	if others {
		log.Print(fwOthersText)
		fmt.Println(fwOthersText)
	}
	if err != nil {
		log.Printf("aturan firewall: %v", err)
		fmt.Println("Aturan firewall tidak bisa ditambahkan. FarGrip tetap jalan; Windows mungkin menanyakan izinnya nanti.")
	}
}

// setupFirewall = "setup firewall", langkah installer. Hasilnya kode keluar: installer yang menulis kabarnya, dalam bahasanya.
func setupFirewall() (code int) {
	if !isElevated() {
		return 1
	}
	others, err := firewallNow(fwHKLM, setInstalledFirewall)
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

// serviceFirewall dijalankan layanan begitu mulai, di latar (firewallOnce). Layanan firewall Windows bisa belum siap saat PC baru
// menyala, jadi yang gagal dicoba lagi beberapa kali.
func serviceFirewall() {
	defer guard("aturan firewall")
	if exe, err := os.Executable(); err != nil || !samePath(exe, installedExe()) {
		return
	}
	for _, wait := range []time.Duration{0, 30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
		time.Sleep(wait)
		did, others, err := firewallOnce(fwHKLM, setInstalledFirewall)
		if others {
			log.Print(fwOthersText)
		}
		if err == nil {
			if did {
				log.Printf("aturan firewall %q dipasang untuk %s", fwRule, installedExe())
			}
			return
		}
		log.Printf("aturan firewall belum bisa dipasang: %v", err)
	}
}

// removeFirewall = bagian "service uninstall".
func removeFirewall() {
	byName, byProgram := fwDelete(fwRule, installedExe())
	netsh(byName)
	if netsh(byProgram) == nil {
		log.Print(fwOthersText)
		fmt.Println(fwOthersText)
	}
	fwHKLM.clear()
}
