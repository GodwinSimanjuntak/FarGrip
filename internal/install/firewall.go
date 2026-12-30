package install

import (
	"fargrip/internal/common"
	"fargrip/internal/proto"
)

// Aturan firewall Windows untuk FarGrip.exe di Program Files. Tanpa aturan ini pencarian PC di jaringan, mDNS, dan jalur
// langsung bisa dibuang firewall. Dipasang installer ("setup firewall"), pemasangan layanan ("service install", juga dari tombol
// Pasang di dasbor), dan sekali oleh layanan yang mulai sesudah update dari dalam aplikasi, yang hanya menukar exe-nya.
//
// Jaringan Public tetap tertutup. Yang diizinkan hanya jaringan yang sama (LocalSubnet: IPv4 dan IPv6, termasuk awalan IPv6
// global router itu), alamat privat (VLAN lain, ZeroTier, WireGuard), 100.64.0.0/10 dan fc00::/7 (Tailscale), serta
// link-local. Host lain, termasuk dari internet lewat IPv6, tetap tertutup; sesi lewat hub tidak membutuhkannya karena PC ini
// ikut mengirim lebih dulu.

const (
	fwFrom = "localsubnet,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10,169.254.0.0/16,fc00::/7,fe80::/10"

	fwExitOthers = 3 // "setup firewall": terpasang, dan aturan masuk lain untuk exe itu dihapus. Dibaca installer
)

// FwRule: nama aturannya. Bukan teks: uninstaller, juga dari versi lain, mencarinya dengan nama ini, jadi tidak diterjemahkan.
// Berubah menurut pemasangan yang dilayani proses ini (PickPlace).
var FwRule = common.FwRuleOf(common.AppName)

// FwDelete = argumen netsh yang menghapus aturan name, lalu semua aturan masuk untuk exe, apa pun namanya: yang dibuat jendela
// izin Windows memblokir ("Cancel", selalu mengalahkan aturan izin) atau tidak dibatasi alamatnya ("Allow").
func FwDelete(name, exe string) (byName, byProgram string) {
	return `advfirewall firewall delete rule name="` + name + `"`, `advfirewall firewall delete rule name=all dir=in program="` + exe + `"`
}

// fwAdd = argumen netsh yang menambah aturannya.
func fwAdd(name, exe string) string {
	return `advfirewall firewall add rule name="` + name + `" dir=in action=allow program="` + exe + `" remoteip=` + fwFrom + ` profile=private,domain enable=yes`
}

// setFirewall menyisakan satu aturan masuk untuk exe. others = ada aturan lain untuk exe itu yang dihapus.
func setFirewall(netsh func(args string) error, name, exe string) (others bool, err error) {
	byName, byProgram := FwDelete(name, exe)
	netsh(byName) // gagal bila aturannya memang belum ada
	others = netsh(byProgram) == nil
	return others, netsh(fwAdd(name, exe))
}

// fwStore mencatat aturan versi mana yang sudah pernah dipasang di PC ini.
type fwStore interface {
	done() (string, error)
	setDone(string) error
}

// fwRev = versi aturannya: berubah hanya bila isinya berubah.
func fwRev() string { return proto.TokenKey(fwAdd("", ""))[:16] }

// firewallNow memasang aturannya dan mencatatnya.
func firewallNow(s fwStore, set func() (others bool, err error)) (others bool, err error) {
	if others, err = set(); err != nil {
		return others, err
	}
	return others, s.setDone(fwRev())
}

// firewallOnce (layanan yang baru mulai) memasang aturannya bila belum pernah dipasang di PC ini. Sesudah itu tidak pernah lagi:
// aturan yang sengaja dihapus pemiliknya tidak muncul lagi.
func firewallOnce(s fwStore, set func() (others bool, err error)) (did, others bool, err error) {
	if v, err := s.done(); err != nil || v == fwRev() {
		return false, false, err
	}
	others, err = firewallNow(s, set)
	return err == nil, others, err
}
