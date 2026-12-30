package install

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// Aturannya hanya untuk profil Private dan Domain (No. 6 di rencana/KEPUTUSAN.md) dan hanya untuk alamat lokal dan VPN.
func TestFirewallRule(t *testing.T) {
	const exe = `C:\Program Files\FarGrip\FarGrip.exe`
	add := fwAdd(FwRule, exe)
	for _, want := range []string{`name="FarGrip (jaringan lokal)"`, "dir=in", "action=allow", `program="` + exe + `"`, "profile=private,domain "} {
		if !strings.Contains(add, want) {
			t.Errorf("aturan firewall tidak memuat %q: %s", want, add)
		}
	}
	// persis daftar ini: jaringan yang sama (IPv4 dan IPv6), alamat privat, Tailscale, link-local. Tanpa daftar, atau dengan
	// alamat publik, host di internet bisa mencapai port lokal lewat IPv6
	from := slices.Sorted(strings.SplitSeq(fwFrom, ","))
	want := []string{"10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "fe80::/10", "localsubnet"}
	if !slices.Equal(from, want) || !strings.Contains(add, " remoteip="+fwFrom+" ") {
		t.Errorf("alamat yang diizinkan firewall %q, harusnya %q", from, want)
	}

	// aturan lama dihapus dulu, menurut nama dan menurut berkasnya (No. 39): yang memblokir mengalahkan aturan ini
	var ran []string
	run := func(fail string) func(string) error {
		ran = nil
		return func(args string) error {
			ran = append(ran, args)
			if fail != "" && strings.Contains(args, fail) {
				return errors.New("ditolak")
			}
			return nil
		}
	}
	others, err := setFirewall(run(""), FwRule, exe)
	byName, byProgram := FwDelete(FwRule, exe)
	if err != nil || !others || !slices.Equal(ran, []string{byName, byProgram, add}) || !strings.Contains(byProgram, "name=all dir=in program=") {
		t.Errorf("urutannya %q, %v %v", ran, others, err)
	}
	if others, err := setFirewall(run("delete"), FwRule, exe); err != nil || others {
		t.Errorf("tanpa aturan lama: %v %v", others, err)
	}
	if _, err := setFirewall(run("add rule"), FwRule, exe); err == nil {
		t.Error("aturan yang tidak bisa ditambahkan tidak dilaporkan")
	}
}

type memFw struct{ v string }

func (m *memFw) done() (string, error)  { return m.v, nil }
func (m *memFw) setDone(v string) error { m.v = v; return nil }

// Layanan memasangnya sekali di PC yang belum pernah: tidak lagi sesudah dimulai ulang, dan yang gagal dicoba lagi.
func TestFirewallOnce(t *testing.T) {
	s, n, fail := &memFw{}, 0, errors.New("layanan firewall belum siap")
	set := func() (bool, error) { n++; return n == 2, fail }
	if did, _, err := firewallOnce(s, set); did || err == nil || s.v != "" {
		t.Fatalf("yang gagal tercatat: %v %v %q", did, err, s.v)
	}
	fail = nil
	if did, others, err := firewallOnce(s, set); !did || !others || err != nil || n != 2 {
		t.Fatalf("dicoba lagi: %v %v %v", did, others, err)
	}
	if did, _, err := firewallOnce(s, set); did || err != nil || n != 2 {
		t.Fatalf("dipasang lagi sesudah dimulai ulang: %v %v, %d kali", did, err, n)
	}
	// memasang layanan atau menjalankan installer lagi selalu memasangnya
	if _, err := firewallNow(s, set); err != nil || n != 3 {
		t.Fatalf("pasang ulang: %v, %d kali", err, n)
	}
}

// Installer memanggil FarGrip.exe untuk aturannya, dan uninstaller menghapus aturan yang sama sebelum exe-nya hilang.
func TestInstallerFirewall(t *testing.T) {
	b, err := testkit.ReadRepo("installer/fargrip.nsi")
	if err != nil {
		t.Fatal(err)
	}
	inst, un, ok := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), `Section "Uninstall"`)
	if !ok {
		t.Fatal("bagian Uninstall tidak ditemukan")
	}
	call := "nsExec::Exec '\"$INSTDIR\\FarGrip.exe\" setup firewall'\n  Pop $0\n  ${If} $0 == 3\n    DetailPrint \"$(TxFirewallOld)\""
	if i := strings.Index(inst, call); fwExitOthers != 3 || i < 0 || i < strings.Index(inst, `File "/oname=FarGrip.exe"`) || i > strings.Index(inst, "service install") {
		t.Error("installer tidak memasang aturan firewall sesudah exe-nya ada")
	}
	if strings.Contains(inst, "firewall add rule") {
		t.Error("aturannya ditulis di dua tempat")
	}
	if !strings.Contains(inst, `!define FWRULE "`+FwRule+`"`) {
		t.Error("nama aturan di installer lain")
	}
	byName, byProgram := FwDelete("${FWRULE}", `$INSTDIR\FarGrip.exe`)
	for _, del := range []string{byName, byProgram} {
		if i := strings.Index(un, del+"'"); i < 0 || i > strings.Index(un, "service uninstall'") {
			t.Errorf("uninstall meninggalkan aturan firewall, atau menghapusnya sesudah layanannya: %s", del)
		}
	}
	if !strings.Contains(un, `DetailPrint "$(TxFirewallOld)"`) {
		t.Error("aturan lama yang dihapus tidak ditulis di rincian")
	}
}
