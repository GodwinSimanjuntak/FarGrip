package transfer

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	utf16s "unicode/utf16"
)

func TestDropFilesData(t *testing.T) {
	paths := []string{`C:\Users\a\AppData\Local\Temp\FarGrip-tempel\b1\foto liburan.jpg`, `C:\tmp\catatan ü 📎.txt`}
	b := dropFilesData(paths)
	le := binary.LittleEndian
	if le.Uint32(b[0:]) != 20 || le.Uint32(b[16:]) != 1 {
		t.Fatalf("header DROPFILES: pFiles=%d fWide=%d", le.Uint32(b[0:]), le.Uint32(b[16:]))
	}
	if (len(b)-20)%2 != 0 {
		t.Fatal("daftar path bukan UTF-16")
	}
	u := make([]uint16, (len(b)-20)/2)
	for i := range u {
		u[i] = le.Uint16(b[20+i*2:])
	}
	if u[len(u)-1] != 0 || u[len(u)-2] != 0 {
		t.Fatal("daftar path tidak ditutup dua nol")
	}
	var got []string
	start := 0
	for i, c := range u[:len(u)-1] {
		if c == 0 {
			got = append(got, string(utf16s.Decode(u[start:i])))
			start = i + 1
		}
	}
	if len(got) != 2 || got[0] != paths[0] || got[1] != paths[1] {
		t.Fatalf("path terbaca %q", got)
	}
}

func TestCleanPasteDirs(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	mk := func(name string, mt time.Time) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(p, "f.txt"), []byte("x"), 0o644)
		os.Chtimes(p, mt, mt)
		return p
	}
	lama, baru, dipakai, lain := mk("blama", old), mk("bbaru", time.Now()), mk("bdipakai", old), mk("Bukan Tempel", old)
	CleanPasteDirs(root, "bdipakai", time.Hour)
	for p, want := range map[string]bool{lama: false, baru: true, dipakai: true, lain: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s: ada=%v, harusnya %v", filepath.Base(p), err == nil, want)
		}
	}
}

// Folder tempel yang ternyata tautan tidak dibersihkan: isinya milik folder lain.
func TestCleanPasteDirsLink(t *testing.T) {
	other := t.TempDir()
	old := filepath.Join(other, "dokumen")
	os.Mkdir(old, 0o755)
	os.WriteFile(filepath.Join(old, "penting.txt"), []byte("x"), 0o644)
	tm := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, tm, tm)
	link := filepath.Join(t.TempDir(), "tempel")
	makeJunction(t, link, other)
	CleanPasteDirs(link, "b1", time.Hour)
	if _, err := os.Stat(filepath.Join(old, "penting.txt")); err != nil {
		t.Fatal("isi folder lain ikut dihapus")
	}
	CleanPasteDirs(other, "b1", time.Hour) // lewat namanya sendiri: memang sudah tua, jadi dihapus
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("folder tempel lama tidak dihapus")
	}
}

// Path folder tempel dialihkan sesudah foldernya diperiksa: yang dibersihkan tetap folder yang diperiksa itu.
func TestCleanPasteDirsHeld(t *testing.T) {
	link, mine, other := redirectable(t)
	tm := time.Now().Add(-2 * time.Hour)
	for _, root := range []string{mine, other} {
		p := filepath.Join(root, "sub", "dokumen")
		os.Mkdir(p, 0o755)
		os.Chtimes(p, tm, tm)
	}
	r, err := os.OpenRoot(filepath.Join(link, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	redirect(t, link, other)
	removeOldDirs(r, "", time.Hour)
	if _, err := os.Stat(filepath.Join(other, "sub", "dokumen")); err != nil {
		t.Error("isi folder lain ikut dihapus")
	}
	if _, err := os.Stat(filepath.Join(mine, "sub", "dokumen")); !os.IsNotExist(err) {
		t.Errorf("folder tempel lama tidak dihapus: %v", err)
	}
}

// Host SYSTEM menolak semua permintaan file, apa pun setelan sesinya; selain itu "lihat saja" dan "Izinkan kiriman file".
func TestFileDenied(t *testing.T) {
	for _, d := range []DenyText{DenyRecv, DenyOpen, DenyPick} {
		if d.System == "" || d.View == "" || d.Off == "" {
			t.Fatalf("kalimat kosong: %+v", d)
		}
		if strings.Contains(d.System+d.View+d.Off, "PC ini") {
			t.Errorf("dibaca di PC pengontrol, jadi PC ini bukan PC yang menolak: %+v", d)
		}
		for _, c := range []struct {
			system, view, off bool
			want              string
		}{
			{false, false, false, ""}, {false, false, true, d.Off}, {false, true, false, d.View}, {false, true, true, d.View},
			{true, false, false, d.System}, {true, false, true, d.System}, {true, true, false, d.System}, {true, true, true, d.System},
		} {
			if got := d.Why(c.system, c.view, c.off); got != c.want {
				t.Errorf("SYSTEM %v, lihat saja %v, dimatikan %v: %q, harusnya %q", c.system, c.view, c.off, got, c.want)
			}
		}
		// host SYSTEM juga jalan saat penggunanya sudah masuk tapi belum membuka FarGrip
		if !strings.Contains(d.System, "belum dibuka") || strings.Contains(d.System, "elum ada yang masuk") {
			t.Errorf("kalimat host SYSTEM: %q", d.System)
		}
	}
}

func TestRealFolder(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	os.WriteFile(file, nil, 0o644)
	for p, want := range map[string]bool{
		dir: true, file: false, "": false, filepath.Join(dir, "tidak-ada"): false,
		"::{20D04FE0-3AEA-1069-A2D8-08002B30309D}": false, // This PC
	} {
		if RealFolder(p) != want {
			t.Errorf("realFolder(%q) = %v", p, !want)
		}
	}
}

func TestBatchID(t *testing.T) {
	for id, want := range map[string]bool{"bk3j9x2abc": true, "v1": true, "": false, "../x": false, `b\1`: false, "B1": false,
		"b12345678901234567890123456789012345678901": false} {
		if BatchRe.MatchString(id) != want {
			t.Errorf("id %q diterima=%v", id, !want)
		}
	}
}
