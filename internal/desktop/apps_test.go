package desktop

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

func TestAppLike(t *testing.T) {
	const chrome = `C:\Program Files\Google\Chrome\Application\chrome.exe`
	for _, c := range []struct {
		name, file string
		want       bool
	}{
		{"Google Chrome", chrome, true},
		{"Kalkulator", "", true}, // aplikasi Store: tanpa pintasan
		{"Task Scheduler", `C:\Windows\System32\taskschd.msc`, true},
		{"Skrip kerja", `D:\kerja\mulai.BAT`, true},
		{"Folder kerja", `D:\kerja.lama`, true},
		{"Uninstall 7-Zip", `C:\Program Files\7-Zip\7zFM.exe`, false},
		{"Copot Aplikasi X", `C:\X\unins000.exe`, false},
		{"7-Zip Help", `C:\Program Files\7-Zip\7-zip.CHM`, false},
		{"Baca dulu", `C:\X\readme.txt`, false},
		{"Situs X", "https://x.contoh.id/apa.exe", false},
		{"  ", chrome, false},
		{strings.Repeat("x", 201), chrome, false},
	} {
		if got := appLike(c.name, AppsFolder+"x", c.file); got != c.want {
			t.Errorf("%s (%s): %v", c.name, c.file, got)
		}
	}
	if appLike("Panjang", AppsFolder+strings.Repeat("x", 900), "") {
		t.Error("alamat yang tidak akan diterima perintah pembukanya tetap ditawarkan")
	}
}

// unpack membaca seperti dasbor (appsOf di shell.js).
func unpack(t *testing.T, b []byte) (out []App) {
	t.Helper()
	n := binary.LittleEndian.Uint32(b)
	var h struct {
		Apps []struct {
			N, T string
			I    int
		}
	}
	if err := json.Unmarshal(b[4:4+n], &h); err != nil {
		t.Fatal(err)
	}
	b = b[4+n:]
	for _, a := range h.Apps {
		out = append(out, App{Name: a.N, Target: a.T, Icon: b[:a.I]})
		b = b[a.I:]
	}
	if len(b) != 0 {
		t.Fatalf("%d byte tanpa pemilik", len(b))
	}
	return out
}

func TestPackApps(t *testing.T) {
	in := []App{{"zoom", "z", []byte("ikon-z")}, {"Access & <Co>", "a", nil}, {"Brave", "b", []byte("b")}}
	got := unpack(t, PackApps(in))
	if fmt.Sprint(got) != fmt.Sprint([]App{{"Access & <Co>", "a", []byte{}}, {"Brave", "b", []byte("b")}, {"zoom", "z", []byte("ikon-z")}}) {
		t.Errorf("isinya berubah: %q", got)
	}
	if in[0].Name != "zoom" {
		t.Error("daftar pemanggil ikut diurutkan")
	}
	if got := unpack(t, PackApps(nil)); len(got) != 0 {
		t.Errorf("daftar kosong: %v", got)
	}
	// PC dengan sangat banyak aplikasi: namanya tetap ada, ikonnya berhenti di batasnya
	in = nil
	for i := range maxApps + 50 {
		in = append(in, App{Name: fmt.Sprintf("a%04d", i), Target: "t", Icon: make([]byte, 4<<10)})
	}
	got, icons := unpack(t, PackApps(in)), 0
	for _, a := range got {
		icons += len(a.Icon)
	}
	if len(got) != maxApps || icons > maxAppIcons || icons < maxAppIcons-4<<10 || got[len(got)-1].Icon == nil {
		t.Errorf("%d aplikasi, %d byte ikon", len(got), icons)
	}
}

func TestIconPNG(t *testing.T) {
	px := []byte{ // BGRA, warnanya sudah dikalikan alfanya
		0, 0, 255, 255, 0, 64, 0, 128,
		0, 0, 0, 0, 10, 20, 30, 255,
	}
	img, err := png.Decode(bytes.NewReader(iconPNG(px, 2, 2)))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"{255 0 0 255}", "{0 128 0 128}", "{0 0 0 0}", "{30 20 10 255}"} {
		if got := fmt.Sprint(img.At(i%2, i/2)); got != want {
			t.Errorf("titik %d: %s, harusnya %s", i, got, want)
		}
	}
	// ikon kuno: alfanya nol semua, warnanya ada
	img, err = png.Decode(bytes.NewReader(iconPNG([]byte{1, 2, 3, 0, 0, 0, 0, 0}, 2, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, _, a := img.At(0, 0).RGBA(); a != 0xffff || r>>8 != 3 {
		t.Errorf("ikon tanpa alfa tidak pejal: %v", img.At(0, 0))
	}
	for what, b := range map[string][]byte{"kosong": make([]byte, 16), "kurang": make([]byte, 12)} {
		if iconPNG(b, 2, 2) != nil {
			t.Errorf("gambar %s tetap menjadi ikon", what)
		}
	}
}
