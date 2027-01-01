package common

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
// ke halaman tetap Indonesia: halaman sendiri yang mencari versi Inggrisnya (trHost). Host SYSTEM menerima pilihannya lewat
// host.json (Config.English); layanan dan agen selalu berbahasa Indonesia.

var uiEnglish atomic.Bool

// NormLang merapikan pilihan bahasa dari halaman / berkas; nilai tak dikenal = Indonesia.
func NormLang(s string) string {
	if strings.TrimSpace(s) == "en" {
		return "en"
	}
	return "id"
}

func SetUILang(s string) { uiEnglish.Store(NormLang(s) == "en") }

func UiLang() string { return Lt("id", "en") }

// Lt memilih satu dari dua teks yang ditulis berdampingan di tempat pakainya.
func Lt(id, en string) string {
	if uiEnglish.Load() {
		return en
	}
	return id
}

// LoadLangPref membaca pilihan tersimpan; berkas tidak ada / rusak = Indonesia.
func LoadLangPref(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "id"
	}
	return NormLang(string(b))
}

// Yang ditulis installer (installer/fargrip.nsi): kunci uninstall di HKLM, dan nilai berisi nomor bahasa yang dipilih.
const (
	InstallerLangValue = "InstallerLanguage"
	installerEnglish   = "1033"
)

// UninstallKey berubah menurut pemasangan yang dilayani proses ini (PickPlace).
var UninstallKey = UninstallKeyOf(AppName)

// StartLang = bahasa saat aplikasi dibuka: pilihan yang tersimpan, atau, selama belum ada berkasnya, bahasa yang dipilih di
// installer. Pilihan di aplikasi selalu menang: begitu berbeda dari itu, berkasnya ditulis. Yang tidak ditanya installer (dipasang
// dengan /S, atau tanpa installer) dan baru pertama kali membukanya (!used) mendapat bahasa Inggris, atau Indonesia bila Windows-nya
// berbahasa Indonesia; itu langsung ditulis, supaya tidak berubah saat dibuka lagi. FarGrip yang sudah dipakai sebelum aturan ini ada
// tetap Indonesia.
func StartLang(path string, installer func() string, used bool, windows func() string) string {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return LoadLangPref(path)
	}
	switch strings.TrimSpace(installer()) {
	case installerEnglish:
		return "en"
	case "":
		if !used {
			pref := LangOf(windows())
			os.MkdirAll(filepath.Dir(path), 0o755)
			if err := SaveLangPref(path, pref); err != nil {
				log.Printf("bahasa: pilihan tidak tersimpan: %v", err)
			}
			return pref
		}
	}
	return "id"
}

// LangOf = bahasa FarGrip untuk bahasa Windows bernama name, mis. "id-ID" atau "de-DE".
func LangOf(name string) string {
	if tag, _, _ := strings.Cut(strings.ToLower(name), "-"); tag == "id" {
		return "id"
	}
	return "en"
}

func SaveLangPref(path, pref string) error {
	return os.WriteFile(path, []byte(NormLang(pref)+"\n"), 0o644)
}
