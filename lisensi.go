package main

import (
	"net/http"
	"os/exec"
)

// FarGrip berlisensi GPL-3.0 (LICENSE). Teks lisensinya dan semua yang dibawanya ada di web/lisensi.txt (buatlisensi.go).

// sourceURL = kode sumber yang terbuka untuk umum. Dibaca juga oleh buatlisensi.go dan rilis.sh.
const sourceURL = "https://github.com/GodwinSimanjuntak/FarGrip"

// serveSource mengantar ke kode sumbernya: halaman dan aplikasi menautkan /source, jadi alamatnya hanya ditulis di sini.
func serveSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, sourceURL, http.StatusFound)
}

// openSource membukanya di browser PC ini: jendela aplikasinya sendiri bukan browser.
func openSource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST", 405)
		return
	}
	exec.Command("explorer.exe", sourceURL).Start()
	writeJSON(w, map[string]bool{"ok": true})
}
