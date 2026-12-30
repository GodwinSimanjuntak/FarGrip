package main

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// Bahasa teks yang ditampilkan Windows sendiri: kotak pesan, judul dialog file dan folder, menu ikon tray. Pilihannya
// ("id" / "en") milik halaman (web/i18n.js); aplikasi mengingatnya di berkas "lang", di sebelah berkas "theme" (sebelum ada:
// bahasa yang dipilih di installer), lalu menyerahkannya ke jendela berikutnya sebagai window.bdLangInit. Teks yang dikirim
// ke halaman tetap Indonesia: halaman sendiri yang mencari versi Inggrisnya (trHost). Host SYSTEM, layanan, dan agen tidak
// membaca berkas ini, jadi selalu berbahasa Indonesia.

var uiEnglish atomic.Bool

// normLang merapikan pilihan bahasa dari halaman / berkas; nilai tak dikenal = Indonesia.
func normLang(s string) string {
	if strings.TrimSpace(s) == "en" {
		return "en"
	}
	return "id"
}

func setUILang(s string) { uiEnglish.Store(normLang(s) == "en") }

func uiLang() string { return lt("id", "en") }

// lt memilih satu dari dua teks yang ditulis berdampingan di tempat pakainya.
func lt(id, en string) string {
	if uiEnglish.Load() {
		return en
	}
	return id
}

// loadLangPref membaca pilihan tersimpan; berkas tidak ada / rusak = Indonesia.
func loadLangPref(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "id"
	}
	return normLang(string(b))
}

// Yang ditulis installer (installer/fargrip.nsi): kunci uninstall di HKLM, dan nilai berisi nomor bahasa yang dipilih.
const (
	installerLangValue = "InstallerLanguage"
	installerEnglish   = "1033"
)

// uninstallKey berubah menurut pemasangan yang dilayani proses ini (pickPlace).
var uninstallKey = uninstallKeyOf(appName)

// startLang = bahasa saat aplikasi dibuka: pilihan yang tersimpan, atau, selama belum ada berkasnya, bahasa yang dipilih di
// installer. Pilihan di aplikasi selalu menang: begitu berbeda dari itu, berkasnya ditulis. Yang tidak ditanya installer (dipasang
// dengan /S, atau tanpa installer) dan baru pertama kali membukanya (!used) mendapat bahasa Inggris, atau Indonesia bila Windows-nya
// berbahasa Indonesia; itu langsung ditulis, supaya tidak berubah saat dibuka lagi. FarGrip yang sudah dipakai sebelum aturan ini ada
// tetap Indonesia.
func startLang(path string, installer func() string, used bool, windows func() string) string {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return loadLangPref(path)
	}
	switch strings.TrimSpace(installer()) {
	case installerEnglish:
		return "en"
	case "":
		if !used {
			pref := langOf(windows())
			os.MkdirAll(filepath.Dir(path), 0o755)
			if err := saveLangPref(path, pref); err != nil {
				log.Printf("bahasa: pilihan tidak tersimpan: %v", err)
			}
			return pref
		}
	}
	return "id"
}

// langOf = bahasa FarGrip untuk bahasa Windows bernama name, mis. "id-ID" atau "de-DE".
func langOf(name string) string {
	if tag, _, _ := strings.Cut(strings.ToLower(name), "-"); tag == "id" {
		return "id"
	}
	return "en"
}

func saveLangPref(path, pref string) error {
	return os.WriteFile(path, []byte(normLang(pref)+"\n"), 0o644)
}
