package common

import (
	"path/filepath"
	"runtime"
	"strings"
)

// Nama folder data pengguna ini: %APPDATA% (RoamDir) dan %LOCALAPPDATA% (LocalDir). Berisi nama lama hanya bila foldernya belum
// bisa dipindah; ditentukan sekali, sebelum yang lain jalan (MoveUserData di pindah_windows.go).
var RoamDir, LocalDir = DirName(runtime.GOOS), DirName(runtime.GOOS)

// DirName = nama folder data di sistem goos: di Linux huruf kecil, seperti kebiasaannya di sana. Di Windows dan macOS
// (Application Support) sama dengan nama aplikasinya.
func DirName(goos string) string {
	if goos == "linux" {
		return strings.ToLower(AppName)
	}
	return AppName
}

// OldFile = berkas atau folder name di dir, atau old bila hanya itu yang ada: hub lama tetap memakai datanya.
func OldFile(dir, name, old string) string {
	if p := filepath.Join(dir, old); PathExists(p) && !PathExists(filepath.Join(dir, name)) {
		return p
	}
	return filepath.Join(dir, name)
}

// OldDir = berkas name di folder data aplikasi di bawah dir, atau di folder lamanya bila hanya di sana berkas itu ada.
func OldDir(dir, name string) string {
	return OldFile(dir, filepath.Join(DirName(runtime.GOOS), name), filepath.Join(OldAppName, name))
}

const OldAppName = "BebasDesk"

func UninstallKeyOf(name string) string {
	return `Software\Microsoft\Windows\CurrentVersion\Uninstall\` + name
}

func FwRuleOf(name string) string { return name + " (jaringan lokal)" }

// ExeIn = exe aplikasi di folder pemasangan dir: namanya sama dengan folder itu.
func ExeIn(dir string) string { return dir + `\` + dir[strings.LastIndexAny(dir, `\/`)+1:] + ".exe" }

// PlaceName menentukan pemasangan mana yang dilayani proses ini: nama folder di Program Files dan ProgramData, awalan nama
// layanannya, dan kunci registry-nya. self = folder exe ini, dir = folder Program Files untuk sebuah nama, has = layanannya
// terpasang. Selama hanya layanan lama yang ada, itulah yang dipakai: layanan kedua tidak pernah dipasang di sampingnya. remove =
// perintahnya "service uninstall": program di folder lama lalu hanya menghapus pemasangan lama, juga bila FarGrip sudah terpasang.
func PlaceName(self string, dir func(name string) string, has func(svc string) bool, remove bool) string {
	in := func(name string) bool { return strings.EqualFold(filepath.Clean(self), filepath.Clean(dir(name))) }
	switch {
	case remove && in(OldAppName):
		return OldAppName
	case in(AppName) || has(SvcOf(AppName)):
		return AppName
	case in(OldAppName) || has(SvcOf(OldAppName)):
		return OldAppName
	}
	return AppName
}

func SvcOf(name string) string { return name + "Helper" }

// SvcDispOf = nama layanan yang tampil di services.msc. Windows menolak dua layanan dengan nama tampilan yang sama.
func SvcDispOf(name string) string { return name + " (layar kunci & UAC)" }
