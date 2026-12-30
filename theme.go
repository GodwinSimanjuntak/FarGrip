package main

import (
	"os"
	"strings"
)

// Tema dasbor (lihat web/theme.js). Pilihannya ("system" / "light" / "dark") milik halaman dan disimpan di
// penyimpanan WebView2. Aplikasi Windows hanya mengingat pilihan terakhir di berkas kecil, supaya jendela dasbor
// berikutnya langsung dibuat dengan warna latar yang benar: tanpa itu jendela gelap tampil putih dulu sampai
// halamannya selesai dimuat.

// Warna latar halaman sebagai 0xRRGGBB, dipakai aplikasi Windows untuk latar jendela sebelum halaman digambar.
// Harus sama dengan --bg di web/shell.css (dasbor terang / gelap) dan web/style.css (sesi); theme_test.go menjaganya.
const (
	bgDashLight = 0xFFFFFF
	bgDashDark  = 0x15171A
	bgSession   = 0x15171A
)

// bgrOf mengubah 0xRRGGBB menjadi COLORREF Windows (0x00BBGGRR).
func bgrOf(rgb uint32) uint32 { return rgb&0xFF<<16 | rgb&0xFF00 | rgb>>16&0xFF }

// normThemePref merapikan pilihan tema dari halaman / berkas; nilai tak dikenal = ikuti sistem.
func normThemePref(s string) string {
	switch s = strings.TrimSpace(s); s {
	case "light", "dark":
		return s
	}
	return "system"
}

// themeIsDark = tema yang dipakai untuk pilihan itu; sysDark = tema aplikasi di sistem sedang gelap.
func themeIsDark(pref string, sysDark bool) bool {
	switch normThemePref(pref) {
	case "dark":
		return true
	case "light":
		return false
	}
	return sysDark
}

// loadThemePref membaca pilihan tersimpan; berkas tidak ada / rusak = ikuti sistem.
func loadThemePref(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "system"
	}
	return normThemePref(string(b))
}

func saveThemePref(path, pref string) error {
	return os.WriteFile(path, []byte(normThemePref(pref)+"\n"), 0o644)
}
