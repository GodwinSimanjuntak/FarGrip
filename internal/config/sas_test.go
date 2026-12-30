package config

import (
	"errors"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// fakeSAS = sasStore tiruan. fail = nama tindakan yang gagal.
type fakeSAS struct {
	v    int64 // -1 = nilainya tidak ada
	rec  string
	fail string
	acts string
}

func (f *fakeSAS) do(act string) error {
	f.acts += act + " "
	if f.fail == act {
		return errors.New("Access is denied.")
	}
	return nil
}

func (f *fakeSAS) Policy() (uint64, bool, error) {
	if f.fail == "baca" {
		return 0, false, errors.New("Access is denied.")
	}
	return uint64(max(f.v, 0)), f.v >= 0, nil
}

func (f *fakeSAS) Orig() (string, error) {
	if f.fail == "baca catatan" {
		return "", errors.New("Access is denied.")
	}
	return f.rec, nil
}

func (f *fakeSAS) setPolicy(v uint32) error {
	err := f.do("ubah")
	if err == nil {
		f.v = int64(v)
	}
	return err
}

func (f *fakeSAS) clearPolicy() error {
	err := f.do("hapus")
	if err == nil {
		f.v = -1
	}
	return err
}

func (f *fakeSAS) SetOrig(s string) error {
	err := f.do("catat")
	if err == nil {
		f.rec = s
	}
	return err
}

func (f *fakeSAS) ClearOrig() error {
	err := f.do("hapus catatan")
	if err == nil {
		f.rec = ""
	}
	return err
}

func TestParseSASOrig(t *testing.T) {
	for in, want := range map[string]string{
		"none": "none", "0": "0", "1": "1", "2": "2", "3": "3", " 1\n": "1", "none\r\n": "none",
		"": "", "4": "", "-1": "", "+1": "", "01": "", "1.0": "", "None": "", "1 2": "", "sampah": "", "4294967297": "", "0x1": "", "１": "",
	} {
		if got := parseSASOrig(in); got != want {
			t.Errorf("%q: %q, harusnya %q", in, got, want)
		}
	}
}

func TestAllowSAS(t *testing.T) {
	for _, c := range []struct {
		name string
		s    fakeSAS
		v    int64
		rec  string
		acts string
		err  bool
	}{
		{"belum ada", fakeSAS{v: -1}, 1, "none", "catat ubah ", false},
		{"dimatikan", fakeSAS{v: 0}, 1, "0", "catat ubah ", false},
		{"hanya Ease of Access", fakeSAS{v: 2}, 3, "2", "catat ubah ", false},
		{"sudah boleh", fakeSAS{v: 1}, 1, "", "", false},
		{"sudah boleh keduanya", fakeSAS{v: 3}, 3, "", "", false},
		{"nilai tidak dikenal", fakeSAS{v: 7}, 1, "none", "catat ubah ", false},
		{"catatan pertama dipertahankan", fakeSAS{v: 0, rec: "2"}, 1, "2", "ubah ", false},
		{"catatan rusak diganti", fakeSAS{v: 0, rec: "sampah"}, 1, "0", "catat ubah ", false},
		{"tidak bisa dicatat", fakeSAS{v: 0, fail: "catat"}, 0, "", "catat ", true},
		{"catatan tidak terbaca", fakeSAS{v: 0, fail: "baca catatan"}, 0, "", "", true},
		{"kebijakan tidak terbaca", fakeSAS{v: 0, fail: "baca"}, 0, "", "", true},
		{"tidak bisa diubah", fakeSAS{v: 0, fail: "ubah"}, 0, "0", "catat ubah ", true},
	} {
		change, err := AllowSAS(&c.s)
		if c.s.v != c.v || c.s.rec != c.rec || c.s.acts != c.acts || (err != nil) != c.err || (change != "") != (err == nil && c.acts != "") {
			t.Errorf("%s: %+v, perubahan %q, %v", c.name, c.s, change, err)
		}
	}
}

func TestRestoreSAS(t *testing.T) {
	for _, c := range []struct {
		name string
		s    fakeSAS
		v    int64
		rec  string
		err  bool
	}{
		{"tadinya tidak ada", fakeSAS{v: 1, rec: "none"}, -1, "", false},
		{"tadinya mati", fakeSAS{v: 1, rec: "0"}, 0, "", false},
		{"tadinya hanya Ease of Access", fakeSAS{v: 3, rec: "2"}, 2, "", false},
		{"tanpa catatan", fakeSAS{v: 1}, 1, "", false},
		{"catatan rusak dibuang", fakeSAS{v: 1, rec: "7"}, 1, "", false},
		{"gagal: catatan disimpan", fakeSAS{v: 1, rec: "none", fail: "hapus"}, 1, "none", true},
		{"gagal mengubah: catatan disimpan", fakeSAS{v: 1, rec: "0", fail: "ubah"}, 1, "0", true},
	} {
		if err := restoreSAS(&c.s); c.s.v != c.v || c.s.rec != c.rec || (err != nil) != c.err {
			t.Errorf("%s: %+v %v", c.name, c.s, err)
		}
	}
}

func TestMigrateSAS(t *testing.T) {
	for _, c := range []struct {
		body, rec, want, fail string
		ok                    bool // berkas lama tidak diperlukan lagi
	}{
		{body: "none", want: "none", ok: true},
		{body: "0\n", want: "0", ok: true},
		{body: "3", rec: "none", want: "none", ok: true}, // catatan di registry yang menang
		{body: "3", rec: "sampah", want: "3", ok: true},
		{body: "4"},
		{body: "-1"},
		{body: ""},
		{body: "sampah", rec: "0", want: "0"},
		{body: "0", fail: "catat"},
		{body: "0", fail: "baca catatan"},
	} {
		s := fakeSAS{v: 1, rec: c.rec, fail: c.fail}
		if err := migrateSAS(&s, c.body); (err == nil) != c.ok || s.rec != c.want || s.v != 1 {
			t.Errorf("%q (catatan %q): %+v %v", c.body, c.rec, s, err)
		}
	}
}

// Menghapus layanan membuka folder layanan dulu (di situ catatan versi lama dipindahkan), lalu mengembalikan kebijakannya sesudah
// layanannya sungguh terhapus.
func TestRestoreSASOnUninstall(t *testing.T) {
	src, err := testkit.ReadRepo("svc_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	for from, want := range map[string]string{
		"\tcase \"uninstall\":\n":                         "\t\tsvcLog(\"service.log\")\n",
		"s.Delete(); err != nil {\n\t\treturn err\n\t}\n": "\tconfig.RestoreSASPolicy()\n",
	} {
		if _, rest, _ := strings.Cut(text, from); !strings.HasPrefix(rest, want) {
			t.Errorf("sesudah %q: %.60q", from, rest)
		}
	}
}
