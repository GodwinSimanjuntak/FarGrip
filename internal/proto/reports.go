package proto

import (
	"bytes"
	"encoding/base64"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"fargrip/internal/common"
)

var (
	diagKeyRe = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,15}$`)
)

// jenis event diagnostik yang diterima; jenis lain dibuang
var diagTypes = map[string]bool{"start": true, "crash": true, "jserr": true, "fail": true, "session": true}

// CleanDiagEvent menyaring satu event dari aplikasi: hanya jenis yang dikenal, kunci pendek, nilai teks / angka /
// benar-salah dengan panjang terbatas.
func CleanDiagEvent(ev map[string]any) (map[string]any, bool) {
	t, _ := ev["t"].(string)
	if !diagTypes[t] || len(ev) > 24 {
		return nil, false
	}
	out := map[string]any{"t": t}
	for k, v := range ev {
		if !diagKeyRe.MatchString(k) {
			continue
		}
		switch x := v.(type) {
		case string:
			limit := 2000
			if k == "stack" {
				limit = 32 << 10
			}
			out[k] = common.TruncUTF8(strings.ToValidUTF8(x, "�"), limit)
		case float64:
			if !math.IsNaN(x) && !math.IsInf(x, 0) {
				out[k] = x
			}
		case bool:
			out[k] = x
		}
	}
	return out, true
}

const (
	DgMaxEvent = 100        // event per kiriman
	FbMaxText  = 20000      // karakter teks laporan
	FbMaxLog   = 512 << 10  // byte log yang disertakan
	FbMaxImg   = 1536 << 10 // byte per gambar
	FbMaxImgs  = 3
	FbMaxBody  = 8 << 20
)

// Feedback = laporan yang disimpan (tanpa log; log di berkas tersendiri).
type Feedback struct {
	Ref     string            `json:"ref"`
	At      int64             `json:"at"`
	Kind    string            `json:"kind"` // "bug" | "saran"
	Text    string            `json:"text"`
	Contact string            `json:"contact,omitempty"`
	Sys     map[string]string `json:"sys,omitempty"`
	HasLog  bool              `json:"hasLog,omitempty"`
	Images  int               `json:"images,omitempty"`
	Done    bool              `json:"done,omitempty"`
}

type FeedbackIn struct {
	Kind    string            `json:"kind"`
	Text    string            `json:"text"`
	Contact string            `json:"contact"`
	Sys     map[string]string `json:"sys"`
	Log     string            `json:"log"`
	Images  []string          `json:"images"` // JPEG base64
}

type DiagIn struct {
	Install string           `json:"install"`
	Version string           `json:"version"`
	OS      string           `json:"os"`
	Events  []map[string]any `json:"events"`
}

// CheckFeedback memeriksa laporan dari aplikasi; hasilnya laporan siap simpan dan gambar JPEG-nya.
func CheckFeedback(in *FeedbackIn) (*Feedback, [][]byte, *AcctErr) {
	if in.Kind != "bug" && in.Kind != "saran" {
		return nil, nil, &AcctErr{400, "Jenis laporan tidak dikenal"}
	}
	text := strings.TrimSpace(strings.ToValidUTF8(in.Text, "�"))
	if text == "" {
		return nil, nil, &AcctErr{400, "Isi laporan kosong"}
	}
	if utf8.RuneCountInString(text) > FbMaxText {
		return nil, nil, &AcctErr{400, "Isi laporan terlalu panjang (maksimal 20.000 karakter)"}
	}
	contact := strings.TrimSpace(strings.ToValidUTF8(in.Contact, "�"))
	if len(contact) > 200 {
		return nil, nil, &AcctErr{400, "Kontak terlalu panjang"}
	}
	if len(in.Log) > FbMaxLog {
		return nil, nil, &AcctErr{400, "Log terlalu besar"}
	}
	if len(in.Sys) > 40 {
		return nil, nil, &AcctErr{400, "Info sistem terlalu banyak"}
	}
	sys := map[string]string{}
	for k, v := range in.Sys {
		if k == "" || len(k) > 40 || len(v) > 500 {
			return nil, nil, &AcctErr{400, "Info sistem tidak valid"}
		}
		sys[strings.ToValidUTF8(k, "�")] = strings.ToValidUTF8(v, "�")
	}
	if len(in.Images) > FbMaxImgs {
		return nil, nil, &AcctErr{400, "Maksimal 3 gambar"}
	}
	var imgs [][]byte
	for _, s := range in.Images {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || !bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}) {
			return nil, nil, &AcctErr{400, "Lampiran harus gambar JPEG"}
		}
		if len(b) > FbMaxImg {
			return nil, nil, &AcctErr{400, "Gambar terlalu besar (maksimal 1,5 MB)"}
		}
		imgs = append(imgs, b)
	}
	return &Feedback{Kind: in.Kind, Text: text, Contact: contact, Sys: sys, HasLog: in.Log != "", Images: len(imgs)}, imgs, nil
}

var (
	RefRe = regexp.MustCompile(`^BD-[0-9]{8}-[2-9A-HJ-NP-Z]{6}$`)
)
