package diag

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Laporan bug / saran dan data diagnostik dari aplikasi ke hub (lihat diag.go dan reports.go).

var (
	DiagQ          = NewDiagQueue(filepath.Join(config.AppDataDir(), "diag-queue.jsonl"))
	FeedbackClient = &http.Client{Timeout: 90 * time.Second} // lampiran gambar bisa beberapa MB
)

// DiagFromPage = jenis event yang boleh dikirim halaman (dasbor / jendela sesi); crash dan start hanya dari aplikasi.
var DiagFromPage = map[string]bool{"jserr": true, "fail": true, "session": true}

// WinVersion = mis. "Windows 11 23H2 (build 22631)".
func WinVersion() string {
	v := windows.RtlGetVersion()
	name := fmt.Sprintf("Windows %d.%d", v.MajorVersion, v.MinorVersion)
	if v.MajorVersion == 10 {
		name = "Windows 10"
		if v.BuildNumber >= 22000 {
			name = "Windows 11"
		}
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE); err == nil {
		if dv, _, err := k.GetStringValue("DisplayVersion"); err == nil && dv != "" {
			name += " " + dv
		}
		k.Close()
	}
	return fmt.Sprintf("%s (build %d)", name, v.BuildNumber)
}

// sesi yang sedang dilaporkan dari jendela sesi: hanya angka kualitas, bukan ID / nama PC itu
var FeedbackSessKeys = map[string]string{"via": "sesi jalur", "rtt": "sesi rtt", "fps": "sesi fps", "kbps": "sesi bitrate",
	"enc": "sesi encoder PC itu", "ver": "sesi versi PC itu", "res": "sesi resolusi"}

// FeedbackLog = ekor log aplikasi dan layanan, disensor (redactLog).
func FeedbackLog() string {
	var b strings.Builder
	add := func(title, t string) {
		if t == "" {
			return
		}
		b.WriteString("===== " + title + " =====\n" + t)
		if !strings.HasSuffix(t, "\n") {
			b.WriteByte('\n')
		}
	}
	add("fargrip.log (aplikasi)", tailText(filepath.Join(config.AppDataDir(), "fargrip.log"), 256<<10))
	d := config.ReadSvcDir()
	defer d.Close()
	add("agent.log (layar kunci, UAC, jendela Administrator)", d.Tail("agent.log", 96<<10))
	add("host.log (PC ini selagi FarGrip tertutup)", d.Tail("host.log", 64<<10))
	add("service.log (layanan)", d.Tail("service.log", 32<<10))
	add("service.log (pemasangan tanpa hak Administrator)", tailText(filepath.Join(config.AppDataDir(), "service.log"), 8<<10))
	return common.TruncUTF8(redactLog(b.String()), proto.FbMaxLog)
}

func FailJSON(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	common.WriteJSON(w, map[string]string{"error": msg})
}

// DiagOff dipanggil saat izin dicabut: antrean dan crash yang belum terkirim dibuang.
func DiagOff() {
	DiagQ.clear()
	d := config.OpenUserDir()
	defer d.Close()
	for _, name := range pendingCrashFiles(d) {
		d.Remove(name)
	}
}

// QueueCrashes memasukkan crash tertunda ke antrean: milik aplikasi (dihapus setelah masuk antrean) dan milik layanan /
// agen di ProgramData (tidak bisa dihapus pengguna biasa, jadi namanya diingat di diag-seen.txt).
func QueueCrashes() {
	seenPath := filepath.Join(config.AppDataDir(), "diag-seen.txt")
	b, _ := os.ReadFile(seenPath)
	seen := strings.Fields(string(b))
	isSeen := map[string]bool{}
	for _, n := range seen {
		isSeen[n] = true
	}
	changed := false
	for _, d := range []*config.SafeDir{config.OpenUserDir(), config.ReadSvcDir()} {
		for _, name := range takeCrashes(d, isSeen, func(ev map[string]any) { DiagQ.Add(ev) }) {
			seen = append(seen, name)
			changed = true
		}
		d.Close()
	}
	if changed {
		if len(seen) > 200 {
			seen = seen[len(seen)-200:]
		}
		os.WriteFile(seenPath, []byte(strings.Join(seen, "\n")+"\n"), 0o644)
	}
}
