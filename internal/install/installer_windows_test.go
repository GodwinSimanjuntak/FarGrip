package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"fargrip/internal/common"

	"golang.org/x/sys/windows/registry"
)

// Aturan firewall sungguhan (firewall.go): aturan lama untuk exe itu hilang apa pun namanya (yang dibuat jendela izin Windows,
// "Allow" maupun yang memblokir, dan aturan installer tanpa batas alamat), tersisa satu aturan dengan daftar alamatnya, dan
// uninstall menghapus semuanya. Aturan keluar dan aturan program lain dibiarkan. Layanan yang mulai sesudah update memasangnya
// sekali: aturan yang lalu dihapus pemiliknya tidak muncul lagi. Dengan nama aturan, program, dan kunci registry milik tes.
// Hanya di CI: tes ini menulis aturan firewall sungguhan dan butuh izin Administrator.
func TestInstallerFirewallNetsh(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") == "" {
		t.Skip("mengubah aturan firewall mesin ini: hanya dijalankan di CI")
	}
	const name, prompt = "FarGrip (tes installer)", "fargrip.exe (tes jendela izin)"
	// Program di aturan harus bisa dikenali layanan firewall, seperti $INSTDIR sungguhan: nama panjang, filenya ada, dan
	// foldernya terbaca oleh layanan. Folder sementara tes tidak begitu (C:\Users\RUNNER~1\...): di sana netsh menjawab
	// "The application name could not be resolved".
	dir, err := os.MkdirTemp(os.Getenv("ProgramData"), "fargrip-tes-firewall-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	exe, other := filepath.Join(dir, "FarGrip.exe"), filepath.Join(dir, "Lain.exe")
	for _, p := range []string{exe, other} {
		if err := os.WriteFile(p, []byte("MZ"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	show := func(args string) (string, error) {
		c := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "netsh.exe"))
		c.SysProcAttr = &syscall.SysProcAttr{CmdLine: "netsh " + args}
		out, err := c.CombinedOutput()
		return string(out), err
	}
	must := func(args string) {
		t.Helper()
		if out, err := show(args); err != nil {
			t.Fatalf("netsh menolak %s: %v %s", args, err, out)
		}
	}
	has := func(name, dir string) bool {
		_, err := show(`advfirewall firewall show rule name="` + name + `" dir=` + dir)
		return err == nil
	}
	t.Cleanup(func() {
		for _, n := range []string{name, prompt, prompt + " lain"} {
			Netsh(`advfirewall firewall delete rule name="` + n + `"`)
		}
	})
	const add = `advfirewall firewall add rule name="`
	must(regexp.MustCompile(` remoteip=\S+`).ReplaceAllString(fwAdd(name, exe), "")) // aturan installer versi lama
	for _, r := range []string{"dir=in action=allow profile=public", "dir=in action=block", "dir=out action=allow"} {
		must(add + prompt + `" program="` + strings.ToLower(exe) + `" ` + r) // jendela izin Windows bisa menulis path-nya dengan huruf kecil
	}
	must(add + prompt + ` lain" program="` + other + `" dir=in action=allow`)
	key := FwReg{registry.CURRENT_USER, `Software\fargrip-uji-` + common.RandHex(4)}
	t.Cleanup(func() { registry.DeleteKey(key.Root, key.Key) })
	set := func() (bool, error) { return setFirewall(Netsh, name, exe) }
	check := func(what string) {
		t.Helper()
		out, err := show(`advfirewall firewall show rule name="` + name + `"`)
		t.Log(out)
		if err != nil || strings.Count(out, name) != 1 || !strings.Contains(out, "LocalSubnet") || !strings.Contains(out, "100.64.0.0/") {
			t.Errorf("%s: harusnya satu aturan dengan daftar alamat: %v %s", what, err, out)
		}
		if has(prompt, "in") {
			t.Errorf("%s: aturan masuk dari jendela izin Windows masih ada", what)
		}
	}
	if did, others, err := firewallOnce(key, set); !did || !others || err != nil {
		t.Fatalf("layanan sesudah update: %v %v %v", did, others, err)
	}
	check("layanan sesudah update")
	if others, err := firewallNow(key, set); others || err != nil {
		t.Fatalf("dipasang lagi: %v %v", others, err)
	}
	check("dipasang lagi")
	must(`advfirewall firewall delete rule name="` + name + `"`)
	if did, _, err := firewallOnce(key, set); did || err != nil || has(name, "in") {
		t.Errorf("aturan yang dihapus pemiliknya muncul lagi: %v %v", did, err)
	}

	must(fwAdd(name, exe))
	must(add + prompt + `" program="` + exe + `" dir=in action=block`) // dibuat Windows sesudah pemasangan
	byName, byProgram := FwDelete(name, exe)
	Netsh(byName)
	Netsh(byProgram)
	key.Clear()
	if v, err := key.done(); has(name, "in") || has(prompt, "in") || v != "" || err != nil {
		t.Errorf("aturan masuk atau catatannya (%q %v) masih ada sesudah uninstall", v, err)
	}
	if !has(prompt, "out") || !has(prompt+" lain", "in") {
		t.Error("aturan keluar atau aturan program lain ikut terhapus")
	}
}
