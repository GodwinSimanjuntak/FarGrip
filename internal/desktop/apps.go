package desktop

// Aplikasi di PC ini untuk dialog Peluncur Cepat di pengontrol: isi "Semua aplikasi" di menu Start (apps_windows.go), dengan ikonnya.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"slices"
	"strings"
)

// App = satu aplikasi. Target dibuka apa adanya oleh launchTarget (host_windows.go).
type App struct {
	Name, Target string
	Icon         []byte // PNG; kosong = tidak terbaca
}

const (
	// AppsFolder = folder maya Windows berisi semua aplikasi menu Start, juga yang dari Store. Yang di dalamnya dibuka dengan alamat ini.
	AppsFolder = `shell:AppsFolder\`

	maxApps     = 500
	maxAppIcons = 768 << 10 // semua ikon bersama; sisanya dikirim tanpa ikon
)

// appLike: name sebuah aplikasi, bukan pencopot, halaman bantuan, atau tautan yang ikut dipasang di menu Start. file = yang ditunjuk
// pintasannya; kosong untuk aplikasi Store.
func appLike(name, target, file string) bool {
	name, file = strings.ToLower(name), strings.ToLower(file)
	base := file[strings.LastIndexAny(file, `\/`)+1:]
	if strings.TrimSpace(name) == "" || len(name) > 200 || len(target) > 900 || strings.Contains(name, "uninstall") || strings.HasPrefix(base, "unins") {
		return false
	}
	if strings.HasPrefix(file, "http:") || strings.HasPrefix(file, "https:") {
		return false
	}
	ext := base[max(strings.LastIndexByte(base, '.'), 0):]
	return !slices.Contains([]string{".chm", ".hlp", ".txt", ".rtf", ".pdf", ".htm", ".html", ".mht", ".url", ".md", ".ini", ".xml", ".doc", ".docx"}, ext)
}

// PackApps menyusun daftar itu untuk dikirim, menurut abjad: panjang kepalanya (4 byte), kepalanya (JSON), lalu semua ikon berurutan.
// Di kepalanya, i = panjang ikon aplikasi itu.
func PackApps(list []App) []byte {
	type row struct {
		N string `json:"n"`
		T string `json:"t"`
		I int    `json:"i,omitempty"`
	}
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b App) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	list = list[:min(len(list), maxApps)]
	rows, icons := make([]row, 0, len(list)), []byte(nil)
	for _, a := range list {
		r := row{N: a.Name, T: a.Target}
		if len(icons)+len(a.Icon) <= maxAppIcons {
			r.I = len(a.Icon)
			icons = append(icons, a.Icon...)
		}
		rows = append(rows, r)
	}
	head, _ := json.Marshal(map[string]any{"apps": rows})
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(head)))
	return append(append(out, head...), icons...)
}

// iconPNG: ikon dari Windows (BGRA, warnanya sudah dikalikan alfanya) sebagai PNG. Ikon kuno datang tanpa alfa sama sekali: dianggap pejal.
func iconPNG(px []byte, w, h int) []byte {
	if w <= 0 || h <= 0 || len(px) != w*h*4 {
		return nil
	}
	clear, empty := true, true
	for i, v := range px {
		if v != 0 {
			empty = false
			if i%4 == 3 {
				clear = false
				break
			}
		}
	}
	if empty {
		return nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(px); i += 4 {
		a := int(px[i+3])
		if clear {
			a = 255
		}
		if a == 0 {
			continue
		}
		for c := range 3 { // BGR -> RGB
			img.Pix[i+c] = byte(min(255, (int(px[i+2-c])*255+a/2)/a))
		}
		img.Pix[i+3] = byte(a)
	}
	var b bytes.Buffer
	if (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&b, img) != nil {
		return nil
	}
	return b.Bytes()
}
