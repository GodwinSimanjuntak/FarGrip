package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Laporan bug / saran dan data diagnostik dari aplikasi ke hub (lihat diag.go dan reports.go).

var (
	diagQ          = newDiagQueue(filepath.Join(appDataDir(), "diag-queue.jsonl"))
	feedbackClient = &http.Client{Timeout: 90 * time.Second} // lampiran gambar bisa beberapa MB
)

// diagFromPage = jenis event yang boleh dikirim halaman (dasbor / jendela sesi); crash dan start hanya dari aplikasi.
var diagFromPage = map[string]bool{"jserr": true, "fail": true, "session": true}

func (h *Host) diagOn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Diag == "on"
}

// reportHub = hub tujuan laporan & data diagnostik. Aturannya sama dengan akun (HTTPS, kecuali loopback / Tailscale)
// karena laporan bisa memuat log.
func (h *Host) reportHub() (string, string) {
	h.mu.Lock()
	hub := strings.TrimRight(h.cfg.Hub, "/")
	h.mu.Unlock()
	if hub == "" {
		hub = defaultHub
	}
	if hub == "" {
		return "", "Server FarGrip belum diatur. Isi alamat hub di Pengaturan › Jaringan."
	}
	u, err := url.Parse(hub)
	if err != nil || u.Host == "" {
		return "", "Alamat hub tidak valid"
	}
	if !secureHub(u) {
		return "", "Laporan hanya bisa dikirim lewat hub HTTPS, supaya isinya tidak terkirim polos"
	}
	return hub, ""
}

// winVersion = mis. "Windows 11 23H2 (build 22631)".
func winVersion() string {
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
var feedbackSessKeys = map[string]string{"via": "sesi jalur", "rtt": "sesi rtt", "fps": "sesi fps", "kbps": "sesi bitrate",
	"enc": "sesi encoder PC itu", "ver": "sesi versi PC itu", "res": "sesi resolusi"}

// feedbackSys = info sistem yang ikut laporan (terlihat oleh pengguna sebelum dikirim).
func (h *Host) feedbackSys(from string, sess map[string]string) map[string]string {
	h.mu.Lock()
	c := *h.cfg
	h.mu.Unlock()
	switch from {
	case "dasbor", "sesi", "terminal":
	default:
		from = "dasbor"
	}
	sys := map[string]string{"versi": version, "windows": winVersion(), "asal": from, "id": formatID(c.ID)}
	if c.AcctEmail != "" {
		sys["akun"] = c.AcctEmail
	}
	if c.Diag == "on" && c.DiagID != "" {
		sys["instalasi"] = c.DiagID
	}
	if m, _ := h.avail(); m != nil {
		sys["encoder"] = m.Encoder()
	}
	sys["modern standby"] = standbyText(powerCaps())
	inst, run := svcState()
	switch {
	case !inst:
		sys["layanan"] = "tidak terpasang"
	case !run:
		sys["layanan"] = "terpasang, tidak berjalan"
	case agentUp():
		sys["layanan"] = "berjalan"
	default:
		sys["layanan"] = "berjalan, agen belum siap"
	}
	for k, v := range sess {
		if name := feedbackSessKeys[k]; name != "" && v != "" {
			sys[name] = truncUTF8(v, 100)
		}
	}
	return sys
}

// feedbackLog = ekor log aplikasi dan layanan, disensor (redactLog).
func feedbackLog() string {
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
	add("fargrip.log (aplikasi)", tailText(filepath.Join(appDataDir(), "fargrip.log"), 256<<10))
	d := readSvcDir()
	defer d.close()
	add("agent.log (layar kunci, UAC, jendela Administrator)", d.tail("agent.log", 96<<10))
	add("host.log (PC ini selagi FarGrip tertutup)", d.tail("host.log", 64<<10))
	add("service.log (layanan)", d.tail("service.log", 32<<10))
	add("service.log (pemasangan tanpa hak Administrator)", tailText(filepath.Join(appDataDir(), "service.log"), 8<<10))
	return truncUTF8(redactLog(b.String()), fbMaxLog)
}

func failJSON(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	writeJSON(w, map[string]string{"error": msg})
}

// serveFeedback: GET = pratinjau data yang ikut laporan (info sistem, log, hub tujuan); POST = kirim laporan.
func (h *Host) serveFeedback(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		var sess map[string]string // ringkasan sesi dari jendela sesi (?s=JSON), sama dengan yang ikut saat dikirim
		if q := r.URL.Query().Get("s"); q != "" && len(q) < 4096 {
			json.Unmarshal([]byte(q), &sess)
		}
		hub, msg := h.reportHub()
		writeJSON(w, map[string]any{"sys": h.feedbackSys(r.URL.Query().Get("from"), sess), "log": feedbackLog(), "hub": hub, "hubError": msg})
		return
	}
	if r.Method != http.MethodPost {
		failJSON(w, http.StatusMethodNotAllowed, "Metode tidak didukung")
		return
	}
	var in struct {
		Kind       string            `json:"kind"`
		Text       string            `json:"text"`
		Contact    string            `json:"contact"`
		From       string            `json:"from"`
		IncludeLog bool              `json:"includeLog"`
		Images     []string          `json:"images"`
		Session    map[string]string `json:"session"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, fbMaxBody)).Decode(&in) != nil {
		failJSON(w, http.StatusBadRequest, "Data laporan tidak terbaca")
		return
	}
	hub, msg := h.reportHub()
	if msg != "" {
		failJSON(w, http.StatusBadRequest, msg)
		return
	}
	out := feedbackIn{Kind: in.Kind, Text: in.Text, Contact: in.Contact, Sys: h.feedbackSys(in.From, in.Session), Images: in.Images}
	if in.IncludeLog {
		out.Log = feedbackLog()
	}
	if _, _, e := checkFeedback(&out); e != nil { // aturan yang sama dengan hub: galat langsung terlihat
		failJSON(w, http.StatusBadRequest, e.msg)
		return
	}
	b, _ := json.Marshal(out)
	req, _ := http.NewRequest(http.MethodPost, hub+"/api/feedback", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := feedbackClient.Do(req)
	if err != nil {
		log.Printf("laporan: %v", err)
		failJSON(w, http.StatusBadGateway, "Hub tidak bisa dihubungi. Periksa internet, lalu coba lagi.")
		return
	}
	defer resp.Body.Close()
	var res struct {
		Ref   string `json:"ref"`
		Error string `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&res)
	switch {
	case resp.StatusCode == http.StatusOK && refRe.MatchString(res.Ref):
		log.Printf("laporan %s terkirim ke hub", res.Ref)
		writeJSON(w, map[string]string{"ref": res.Ref})
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		failJSON(w, http.StatusBadGateway, "Hub ini belum bisa menerima laporan. Minta pengelola hub memperbaruinya.")
	default:
		if res.Error == "" {
			res.Error = fmt.Sprintf("Hub menolak laporan (kode %d)", resp.StatusCode)
		}
		failJSON(w, http.StatusBadGateway, res.Error)
	}
}

// serveDiag: POST {events} dari halaman (galat tampilan, sambungan gagal, ringkasan sesi) masuk antrean, hanya bila
// diizinkan; GET = isi antrean yang belum terkirim (Pengaturan › Lihat data yang dikirim).
func (h *Host) serveDiag(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct {
			Events []map[string]any `json:"events"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in) != nil {
			failJSON(w, http.StatusBadRequest, "Data tidak terbaca")
			return
		}
		n := 0
		if h.diagOn() {
			var keep []map[string]any
			for _, ev := range in.Events {
				if t, _ := ev["t"].(string); diagFromPage[t] && len(keep) < 20 {
					keep = append(keep, ev)
				}
			}
			n = diagQ.add(keep...)
		}
		writeJSON(w, map[string]int{"queued": n})
		return
	}
	hub, _ := h.reportHub()
	writeJSON(w, map[string]any{"on": h.diagOn(), "events": diagQ.list(), "hub": hub})
}

// diagOff dipanggil saat izin dicabut: antrean dan crash yang belum terkirim dibuang.
func diagOff() {
	diagQ.clear()
	d := openUserDir()
	defer d.close()
	for _, name := range pendingCrashFiles(d) {
		d.remove(name)
	}
}

// diagLoop (aplikasi): kirim data diagnostik ke hub tiap 15 menit, hanya bila diizinkan.
func (h *Host) diagLoop() {
	time.Sleep(90 * time.Second)
	lastStart := ""
	for {
		h.diagTick(&lastStart)
		time.Sleep(15 * time.Minute)
	}
}

func (h *Host) diagTick(lastStart *string) {
	h.mu.Lock()
	state := h.cfg.Diag
	h.mu.Unlock()
	switch state {
	case "off":
		diagOff()
		return
	case "on":
	default:
		return // belum ditanya: crash tetap disimpan (maks crashPendingMax) sampai pengguna memutuskan
	}
	if today := time.Now().Format("2006-01-02"); *lastStart != today {
		diagQ.add(map[string]any{"t": "start"}) // menghitung PC aktif per hari di halaman admin
		*lastStart = today
	}
	queueCrashes()
	h.diagSend()
}

// queueCrashes memasukkan crash tertunda ke antrean: milik aplikasi (dihapus setelah masuk antrean) dan milik layanan /
// agen di ProgramData (tidak bisa dihapus pengguna biasa, jadi namanya diingat di diag-seen.txt).
func queueCrashes() {
	seenPath := filepath.Join(appDataDir(), "diag-seen.txt")
	b, _ := os.ReadFile(seenPath)
	seen := strings.Fields(string(b))
	isSeen := map[string]bool{}
	for _, n := range seen {
		isSeen[n] = true
	}
	changed := false
	for _, d := range []*safeDir{openUserDir(), readSvcDir()} {
		for _, name := range takeCrashes(d, isSeen, func(ev map[string]any) { diagQ.add(ev) }) {
			seen = append(seen, name)
			changed = true
		}
		d.close()
	}
	if changed {
		if len(seen) > 200 {
			seen = seen[len(seen)-200:]
		}
		os.WriteFile(seenPath, []byte(strings.Join(seen, "\n")+"\n"), 0o644)
	}
}

// diagSend mengirim antrean ke hub, paling banyak 5 kiriman per putaran.
func (h *Host) diagSend() {
	hub, msg := h.reportHub()
	h.mu.Lock()
	id := h.cfg.DiagID
	h.mu.Unlock()
	if msg != "" || id == "" {
		return
	}
	osName := winVersion()
	for i := 0; i < 5; i++ {
		evs := diagQ.list()
		if len(evs) == 0 {
			return
		}
		batch := diagBatch(evs)
		body, _ := json.Marshal(diagIn{Install: id, Version: version, OS: osName, Events: batch})
		resp, err := acctClient.Post(hub+"/api/diag", "application/json", bytes.NewReader(body))
		if err != nil {
			return
		}
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			diagQ.drop(len(batch))
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			log.Printf("diagnostik: %d event ditolak hub (%d), dibuang", len(batch), resp.StatusCode)
			diagQ.drop(len(batch))
		default:
			return // hub lama (404), terlalu sering (429), atau hub bermasalah: coba lagi nanti
		}
	}
}
