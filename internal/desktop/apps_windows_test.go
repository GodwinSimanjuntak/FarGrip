package desktop

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Aplikasi sungguhan di Windows ini. Dijalankan di sesi pengguna: di sesi layanan menu Start-nya kosong.
// BD_APPS_DIR = folder untuk melihat ikonnya.
func TestAppsReal(t *testing.T) {
	at := time.Now()
	list, err := Apps()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d aplikasi, %s, %d byte", len(list), time.Since(at).Round(time.Millisecond), len(PackApps(list)))
	if len(list) == 0 {
		t.Skip("menu Start kosong (sesi layanan?)")
	}
	dir, icons, seen := os.Getenv("BD_APPS_DIR"), 0, map[string]bool{}
	for i, a := range list {
		if a.Name == "" || !strings.HasPrefix(a.Target, AppsFolder) || len(a.Target) == len(AppsFolder) || seen[a.Target] {
			t.Errorf("isian yang tidak wajar: %q %q", a.Name, a.Target)
		}
		seen[a.Target] = true
		if len(a.Icon) == 0 {
			t.Logf("tanpa ikon: %s", a.Name)
			continue
		}
		icons++
		if img, err := png.Decode(bytes.NewReader(a.Icon)); err != nil || img.Bounds().Dx() > appIconSide || img.Bounds().Dy() > appIconSide {
			t.Errorf("ikon %s: %v", a.Name, err)
		}
		if dir != "" {
			os.WriteFile(filepath.Join(dir, strings.Map(func(r rune) rune {
				if strings.ContainsRune(`\/:*?"<>|`, r) {
					return '_'
				}
				return r
			}, string(rune('a'+i%26))+"-"+a.Name)+".png"), a.Icon, 0o644)
		}
		t.Logf("%-40s %5d  %s", a.Name, len(a.Icon), a.Target)
	}
	if icons < len(list)*8/10 {
		t.Errorf("hanya %d dari %d yang ikonnya terbaca", icons, len(list))
	}
}

// BD_APPS_OPEN = nama aplikasi yang dibuka sungguhan, dipisah koma; prosesnya dilihat sendiri sesudahnya.
func TestOpenAppReal(t *testing.T) {
	want := os.Getenv("BD_APPS_OPEN")
	if want == "" {
		t.Skip("BD_APPS_OPEN kosong")
	}
	list, err := Apps()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Split(want, ",") {
		i := slices.IndexFunc(list, func(a App) bool { return a.Name == name })
		if i < 0 {
			t.Errorf("%s tidak ada di daftar", name)
			continue
		}
		if err := OpenApp(list[i].Target); err != nil {
			t.Errorf("%s: %v", list[i].Target, err)
		}
	}
	if err := OpenApp(AppsFolder + "tidak.ada.ini"); err == nil {
		t.Error("yang tidak ada dianggap terbuka")
	}
}
