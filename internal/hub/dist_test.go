package hub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fargrip/internal/release"
)

// Hub dengan -dist: berkas rilis diunduh dari /dl/, versi terbaru dari latest.txt yang dibaca ulang tanpa restart.
func TestHubDist(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(t.TempDir(), "rilis.key")
	if _, err := release.ReleaseKeygen(key); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "FarGrip-1.2.0.exe")
	os.WriteFile(exe, []byte("exe 1.2.0"), 0o644)
	os.WriteFile(filepath.Join(dir, ".rahasia"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "a.exe"), []byte("x"), 0o644)
	publish := func(ver, file string, at time.Time) {
		t.Helper()
		spec, err := release.ReleaseSign(key, ver, "http://hub.contoh/dl/"+filepath.Base(file), file)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "latest.txt")
		os.WriteFile(p, []byte(spec+"\n"), 0o644)
		os.Chtimes(p, at, at) // waktu ubah berbeda, seperti rilis sungguhan beberapa saat kemudian
	}

	hub := NewHub(nil)
	hub.Dist = &DistStore{Dir: dir}
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	latest := func() *release.ReleaseInfo {
		t.Helper()
		resp, err := http.Get(srv.URL + "/api/version")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v struct{ Latest *release.ReleaseInfo }
		json.NewDecoder(resp.Body).Decode(&v)
		return v.Latest
	}
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if r := latest(); r != nil {
		t.Fatalf("belum ada latest.txt tapi diumumkan: %+v", r)
	}
	t0 := time.Now().Add(-time.Hour)
	publish("1.2.0", exe, t0)
	if r := latest(); r == nil || r.Version != "1.2.0" || r.Sig == "" {
		t.Fatalf("rilis 1.2.0 tidak diumumkan: %+v", r)
	}
	if code, body := get("/dl/FarGrip-1.2.0.exe"); code != 200 || body != "exe 1.2.0" {
		t.Fatalf("unduhan: %d %q", code, body)
	}
	for _, p := range []string{"/dl/", "/dl/.rahasia", "/dl/sub/a.exe", "/dl/../hub.go", "/dl/%2e%2e/hub.go",
		"/dl/..%2fhub.go", "/dl/tidak-ada.exe", "/dl/sub"} {
		if code, _ := get(p); code != 404 {
			t.Errorf("%s: %d, harusnya 404", p, code)
		}
	}

	// APK: jenis berkasnya selalu disebut, kalau tidak HP bisa menyimpannya sebagai zip
	os.WriteFile(filepath.Join(dir, "FarGrip-0.2.0.apk"), []byte("PK\x03\x04"), 0o644)
	if resp, err := http.Get(srv.URL + "/dl/FarGrip-0.2.0.apk"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || ct != "application/vnd.android.package-archive" {
			t.Errorf("APK: %d %q", resp.StatusCode, ct)
		}
	}

	// rilis baru: cukup tulis berkasnya, hub tidak di-restart
	exe2 := filepath.Join(dir, "FarGrip-1.3.0.exe")
	os.WriteFile(exe2, []byte("exe 1.3.0"), 0o644)
	publish("1.3.0", exe2, t0.Add(time.Minute))
	if r := latest(); r == nil || r.Version != "1.3.0" {
		t.Fatalf("rilis 1.3.0 tidak terbaca tanpa restart: %+v", r)
	}
	// latest.txt rusak: tidak diumumkan, hub tetap jalan
	p := filepath.Join(dir, "latest.txt")
	os.WriteFile(p, []byte("sampah"), 0o644)
	os.Chtimes(p, t0.Add(2*time.Minute), t0.Add(2*time.Minute))
	if r := latest(); r != nil {
		t.Fatalf("latest.txt rusak tetap diumumkan: %+v", r)
	}
	os.Remove(p)
	if r := latest(); r != nil {
		t.Fatalf("latest.txt dihapus tetap diumumkan: %+v", r)
	}

	// hub tanpa -dist: /dl/ tidak ada
	plain := httptest.NewServer(NewHub(nil).Handler())
	defer plain.Close()
	resp, err := http.Get(plain.URL + "/dl/FarGrip-1.2.0.exe")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("hub tanpa -dist menyajikan /dl/: %d", resp.StatusCode)
	}
}
