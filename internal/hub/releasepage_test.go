package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fargrip/internal/common"
	"fargrip/internal/release"
)

// rilis.json: satu berkas untuk halaman unduhan di situs lain. Isinya versi terbaru, berkasnya, dan catatannya.
func TestReleasePage(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	notes := put("catatan.json", `[
	  {"version":"1.6.0","date":"2027-01-02","id":["belum terbit"],"en":["not out yet"]},
	  {"version":"1.5.0","date":"2026-12-24","id":["Kirim <file> lebih cepat"],"en":["Faster <file> sending"]},
	  {"version":"1.4.0","date":"2026-12-01","id":["lama"],"en":["old"]}
	]`)
	exe := put("Program-Setup-1.5.0.exe", "abc")
	p, err := release.BuildReleasePage("v1.5.0", "https://hub.contoh/dl/", notes, []string{"windows-installer=" + exe})
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "1.5.0" || p.Date != "2026-12-24" || p.Name != common.AppName {
		t.Fatalf("kepala halaman: %+v", p)
	}
	if len(p.Notes) != 2 || p.Notes[0].Version != "1.5.0" || p.Notes[1].Version != "1.4.0" {
		t.Fatalf("catatan versi yang belum terbit ikut, atau urutannya salah: %+v", p.Notes)
	}
	want := release.ReleaseFile{Kind: "windows-installer", File: "Program-Setup-1.5.0.exe", URL: "https://hub.contoh/dl/Program-Setup-1.5.0.exe",
		Size: 3, SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}
	if len(p.Files) != 1 || p.Files[0] != want {
		t.Fatalf("berkas: %+v", p.Files)
	}

	// tanpa catatan untuk versi ini, halaman tetap terbit; daftar kosong ditulis [], bukan null
	p, err = release.BuildReleasePage("1.5.1", "https://hub.contoh/dl", filepath.Join(dir, "tidak-ada.json"), nil)
	if err != nil || p.Date != "" {
		t.Fatalf("tanpa catatan: %+v, %v", p, err)
	}
	if b, _ := json.Marshal(p); strings.Contains(string(b), "null") {
		t.Fatalf("daftar kosong ditulis null: %s", b)
	}

	for name, body := range map[string]string{
		"rusak":           `[{"version":`,
		"versi bukan":     `[{"version":"baru"}]`,
		"urutan terbalik": `[{"version":"1.4.0"},{"version":"1.5.0"}]`,
		"versi ganda":     `[{"version":"1.5.0"},{"version":"1.5.0"}]`,
	} {
		if _, err := release.BuildReleasePage("1.5.0", "https://hub.contoh/dl", put("salah.json", body), nil); err == nil {
			t.Errorf("catatan %s diterima", name)
		}
	}
	if _, err := release.BuildReleasePage("1.5.0", "https://hub.contoh/dl", notes, []string{"windows-installer=" + filepath.Join(dir, "tidak-ada.exe")}); err == nil {
		t.Error("berkas yang tidak ada ikut diumumkan")
	}
	if notes, err := release.ReadReleaseNotes("catatan-rilis.json"); err != nil {
		t.Errorf("catatan-rilis.json di repo: %v", err)
	} else {
		for _, n := range notes {
			if len(n.ID) == 0 || len(n.EN) == 0 || n.Date == "" {
				t.Errorf("catatan-rilis.json %s: tanggal, id, dan en harus terisi", n.Version)
			}
		}
	}

	// hub: hanya rilis.json yang boleh dibaca situs lain
	put(release.DistPage, "{}")
	hub := NewHub(nil)
	hub.Dist = &DistStore{Dir: dir}
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	for path, want := range map[string]string{"/dl/" + release.DistPage: "*", "/dl/Program-Setup-1.5.0.exe": ""} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Access-Control-Allow-Origin"); resp.StatusCode != 200 || got != want {
			t.Errorf("%s: %d, Access-Control-Allow-Origin %q, harusnya %q", path, resp.StatusCode, got, want)
		}
		if ct := resp.Header.Get("Content-Type"); path == "/dl/"+release.DistPage && !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s: Content-Type %q", path, ct)
		}
	}
}
