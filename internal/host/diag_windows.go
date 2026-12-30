package host

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/diag"
	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/wake"
)

func (h *Host) diagOn() bool {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.Cfg.Diag == "on"
}

// reportHub = hub tujuan laporan & data diagnostik. Aturannya sama dengan akun (HTTPS, kecuali loopback / Tailscale)
// karena laporan bisa memuat log.
func (h *Host) reportHub() (string, string) {
	h.Mu.Lock()
	hub := strings.TrimRight(h.Cfg.Hub, "/")
	h.Mu.Unlock()
	if hub == "" {
		hub = common.DefaultHub
	}
	if hub == "" {
		return "", "Server FarGrip belum diatur. Isi alamat hub di Pengaturan › Jaringan."
	}
	u, err := url.Parse(hub)
	if err != nil || u.Host == "" {
		return "", "Alamat hub tidak valid"
	}
	if !common.SecureHub(u) {
		return "", "Laporan hanya bisa dikirim lewat hub HTTPS, supaya isinya tidak terkirim polos"
	}
	return hub, ""
}

// FeedbackSys = info sistem yang ikut laporan (terlihat oleh pengguna sebelum dikirim).
func (h *Host) FeedbackSys(from string, sess map[string]string) map[string]string {
	h.Mu.Lock()
	c := *h.Cfg
	h.Mu.Unlock()
	switch from {
	case "dasbor", "sesi", "terminal":
	default:
		from = "dasbor"
	}
	sys := map[string]string{"versi": common.Version, "windows": diag.WinVersion(), "asal": from, "id": common.FormatID(c.ID)}
	if c.AcctEmail != "" {
		sys["akun"] = c.AcctEmail
	}
	if c.Diag == "on" && c.DiagID != "" {
		sys["instalasi"] = c.DiagID
	}
	if m, _ := h.avail(); m != nil {
		sys["encoder"] = m.Encoder()
	}
	sys["modern standby"] = power.StandbyText(wake.PowerCaps())
	inst, run := config.SvcState()
	switch {
	case !inst:
		sys["layanan"] = "tidak terpasang"
	case !run:
		sys["layanan"] = "terpasang, tidak berjalan"
	case agent.AgentUp():
		sys["layanan"] = "berjalan"
	default:
		sys["layanan"] = "berjalan, agen belum siap"
	}
	for k, v := range sess {
		if name := diag.FeedbackSessKeys[k]; name != "" && v != "" {
			sys[name] = common.TruncUTF8(v, 100)
		}
	}
	return sys
}

// serveFeedback: GET = pratinjau data yang ikut laporan (info sistem, log, hub tujuan); POST = kirim laporan.
func (h *Host) serveFeedback(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		var sess map[string]string // ringkasan sesi dari jendela sesi (?s=JSON), sama dengan yang ikut saat dikirim
		if q := r.URL.Query().Get("s"); q != "" && len(q) < 4096 {
			json.Unmarshal([]byte(q), &sess)
		}
		hub, msg := h.reportHub()
		common.WriteJSON(w, map[string]any{"sys": h.FeedbackSys(r.URL.Query().Get("from"), sess), "log": diag.FeedbackLog(), "hub": hub, "hubError": msg})
		return
	}
	if r.Method != http.MethodPost {
		diag.FailJSON(w, http.StatusMethodNotAllowed, "Metode tidak didukung")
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
	if json.NewDecoder(io.LimitReader(r.Body, proto.FbMaxBody)).Decode(&in) != nil {
		diag.FailJSON(w, http.StatusBadRequest, "Data laporan tidak terbaca")
		return
	}
	hub, msg := h.reportHub()
	if msg != "" {
		diag.FailJSON(w, http.StatusBadRequest, msg)
		return
	}
	out := proto.FeedbackIn{Kind: in.Kind, Text: in.Text, Contact: in.Contact, Sys: h.FeedbackSys(in.From, in.Session), Images: in.Images}
	if in.IncludeLog {
		out.Log = diag.FeedbackLog()
	}
	if _, _, e := proto.CheckFeedback(&out); e != nil { // aturan yang sama dengan hub: galat langsung terlihat
		diag.FailJSON(w, http.StatusBadRequest, e.Msg)
		return
	}
	b, _ := json.Marshal(out)
	req, _ := http.NewRequest(http.MethodPost, hub+"/api/feedback", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := diag.FeedbackClient.Do(req)
	if err != nil {
		log.Printf("laporan: %v", err)
		diag.FailJSON(w, http.StatusBadGateway, "Hub tidak bisa dihubungi. Periksa internet, lalu coba lagi.")
		return
	}
	defer resp.Body.Close()
	var res struct {
		Ref   string `json:"ref"`
		Error string `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&res)
	switch {
	case resp.StatusCode == http.StatusOK && proto.RefRe.MatchString(res.Ref):
		log.Printf("laporan %s terkirim ke hub", res.Ref)
		common.WriteJSON(w, map[string]string{"ref": res.Ref})
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		diag.FailJSON(w, http.StatusBadGateway, "Hub ini belum bisa menerima laporan. Minta pengelola hub memperbaruinya.")
	default:
		if res.Error == "" {
			res.Error = fmt.Sprintf("Hub menolak laporan (kode %d)", resp.StatusCode)
		}
		diag.FailJSON(w, http.StatusBadGateway, res.Error)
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
			diag.FailJSON(w, http.StatusBadRequest, "Data tidak terbaca")
			return
		}
		n := 0
		if h.diagOn() {
			var keep []map[string]any
			for _, ev := range in.Events {
				if t, _ := ev["t"].(string); diag.DiagFromPage[t] && len(keep) < 20 {
					keep = append(keep, ev)
				}
			}
			n = diag.DiagQ.Add(keep...)
		}
		common.WriteJSON(w, map[string]int{"queued": n})
		return
	}
	hub, _ := h.reportHub()
	common.WriteJSON(w, map[string]any{"on": h.diagOn(), "events": diag.DiagQ.List(), "hub": hub})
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
	h.Mu.Lock()
	state := h.Cfg.Diag
	h.Mu.Unlock()
	switch state {
	case "off":
		diag.DiagOff()
		return
	case "on":
	default:
		return // belum ditanya: crash tetap disimpan (maks crashPendingMax) sampai pengguna memutuskan
	}
	if today := time.Now().Format("2006-01-02"); *lastStart != today {
		diag.DiagQ.Add(map[string]any{"t": "start"}) // menghitung PC aktif per hari di halaman admin
		*lastStart = today
	}
	diag.QueueCrashes()
	h.diagSend()
}

// diagSend mengirim antrean ke hub, paling banyak 5 kiriman per putaran.
func (h *Host) diagSend() {
	hub, msg := h.reportHub()
	h.Mu.Lock()
	id := h.Cfg.DiagID
	h.Mu.Unlock()
	if msg != "" || id == "" {
		return
	}
	osName := diag.WinVersion()
	for i := 0; i < 5; i++ {
		evs := diag.DiagQ.List()
		if len(evs) == 0 {
			return
		}
		batch := diag.DiagBatch(evs)
		body, _ := json.Marshal(proto.DiagIn{Install: id, Version: common.Version, OS: osName, Events: batch})
		resp, err := proto.AcctClient.Post(hub+"/api/diag", "application/json", bytes.NewReader(body))
		if err != nil {
			return
		}
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			diag.DiagQ.Drop(len(batch))
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			log.Printf("diagnostik: %d event ditolak hub (%d), dibuang", len(batch), resp.StatusCode)
			diag.DiagQ.Drop(len(batch))
		default:
			return // hub lama (404), terlalu sering (429), atau hub bermasalah: coba lagi nanti
		}
	}
}
