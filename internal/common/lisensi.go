package common

import (
	"net/http"
	"os/exec"
)

// FarGrip berlisensi GPL-3.0 (LICENSE). Teks lisensinya dan semua yang dibawanya ada di web/lisensi.txt (tools/licences).

// SourceURL = kode sumber yang terbuka untuk umum. Dibaca juga oleh tools/licences dan rilis.sh.
const SourceURL = "https://github.com/GodwinSimanjuntak/FarGrip"

// DiscordURL = undangan ke server Discord FarGrip, yang tidak kedaluwarsa.
const DiscordURL = "https://discord.gg/6pvrU53XKa"

// ServeSource dan ServeDiscord mengantar ke sana: halaman dan aplikasi menautkan /source dan /discord, jadi alamatnya hanya ditulis di sini.
func ServeSource(w http.ResponseWriter, r *http.Request)  { outside(w, r, SourceURL) }
func ServeDiscord(w http.ResponseWriter, r *http.Request) { outside(w, r, DiscordURL) }

func outside(w http.ResponseWriter, r *http.Request, to string) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, to, http.StatusFound)
}

// OpenSource membukanya di browser PC ini: jendela aplikasinya sendiri bukan browser.
func OpenSource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST", 405)
		return
	}
	exec.Command("explorer.exe", SourceURL).Start()
	WriteJSON(w, map[string]bool{"ok": true})
}
