//go:build windows

package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Berkas crash yang masih dibuka prosesnya (tanpa FILE_SHARE_DELETE) tidak boleh dipindah / dihapus: proses itu masih
// bisa crash dan menulis ke sana.
func TestCollectCrashFilesSkipsOpen(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	d := openUserDir()
	if d == nil {
		t.Fatal("folder data aplikasi tidak terbuka")
	}
	defer d.close()
	for _, name := range []string{"crash-agent-4242.txt", "crash-agent-4343.txt"} {
		if err := os.WriteFile(filepath.Join(appDataDir(), name), []byte("panic: masih jalan\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(appDataDir(), "crash-agent-4444.txt"), nil, 0o644)
	// seperti proses versi lama (os.OpenFile), dan seperti versi ini (openCrash)
	f, err := os.OpenFile(filepath.Join(appDataDir(), "crash-agent-4242.txt"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	h, err := d.openWrite("crash-agent-4343.txt", windows.FILE_WRITE_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		t.Fatal(err)
	}
	collectCrashFiles(d, "agent", time.Now())
	if s := strings.Join(d.names(), " "); s != "crash-agent-4242.txt crash-agent-4343.txt" {
		t.Errorf("selagi prosesnya jalan: %s", s)
	}
	f.Close()
	windows.CloseHandle(h)
	collectCrashFiles(d, "agent", time.Now())
	pend := pendingCrashFiles(d)
	if len(pend) != 2 || len(d.names()) != 2 {
		t.Fatalf("sesudah prosesnya berhenti: %v", d.names())
	}
	if b, err := d.read(pend[0], 5); err != nil || string(b) != "panic" {
		t.Errorf("isi crash: %q %v", b, err)
	}
}

// Berkas crash proses ini: sisa proses lain dengan nomor yang sama dikosongkan dulu, dan selama terbuka tidak bisa
// dipindah / dihapus.
func TestOpenCrash(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	d := openUserDir()
	if d == nil {
		t.Fatal("folder data aplikasi tidak terbuka")
	}
	defer d.close()
	name := fmt.Sprintf("crash-app-%d.txt", os.Getpid())
	p := filepath.Join(appDataDir(), name)
	if err := os.WriteFile(p, []byte("sisa yang panjang"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := d.openCrash("app")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("panic")
	if d.remove(name) == nil || d.rename(name, "lain.txt") == nil {
		t.Error("berkas crash proses yang masih jalan bisa dipindah / dihapus")
	}
	f.Close()
	if s := readText(t, p); s != "panic" {
		t.Errorf("isi: %q", s)
	}
}

// Di folder data pengguna, crash buatan akun lain tidak dikirim: yang diterima hanya milik pengguna ini, SYSTEM, dan
// Administrators.
func TestCrashForeignOwner(t *testing.T) {
	if !isElevated() {
		t.Skip("memberi berkas pemilik lain butuh proses Administrator")
	}
	t.Setenv("LocalAppData", t.TempDir())
	d := openUserDir()
	if d == nil {
		t.Fatal("folder data aplikasi tidak terbuka")
	}
	defer d.close()
	withBackupRights(func() { // pemilik selain diri sendiri hanya bisa dipasang dengan hak pulihkan
		writeSD(t, filepath.Join(appDataDir(), "crash-pending-1-app-10.txt"), "O:BUD:(A;;FA;;;WD)", "panic: palsu")
	})
	asPlainUser(t, func() {
		if err := os.WriteFile(filepath.Join(appDataDir(), "crash-pending-2-app-20.txt"), []byte("panic: asli"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	var got []string
	takeCrashes(d, nil, func(ev map[string]any) { got = append(got, fmt.Sprint(ev["stack"])) })
	if s := strings.Join(got, ", "); s != "panic: asli" {
		t.Errorf("crash yang diambil: %s", s)
	}
}

// Saat izin diagnostik dicabut, crash dan data yang belum terkirim dibuang; berkas lain di folder itu tetap.
func TestCrashDiagOff(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	if err := os.MkdirAll(appDataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	old := diagQ
	diagQ = newDiagQueue(filepath.Join(appDataDir(), "diag-queue.jsonl"))
	defer func() { diagQ = old }()
	diagQ.add(map[string]any{"t": "start"})
	for _, name := range []string{"fargrip.log", "crash-app-10.txt", "crash-pending-1-app-10.txt", "crash-pending-2-app-20.txt"} {
		if err := os.WriteFile(filepath.Join(appDataDir(), name), []byte("isi"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	diagOff()
	if s := strings.Join(namesIn(t, appDataDir()), " "); s != "crash-app-10.txt fargrip.log" {
		t.Errorf("tersisa: %s", s)
	}
}

func TestWinVersion(t *testing.T) {
	if v := winVersion(); !regexp.MustCompile(`^Windows .+ \(build [0-9]+\)$`).MatchString(v) {
		t.Fatalf("winVersion: %q", v)
	}
}

func TestReportHubNeedsHTTPS(t *testing.T) {
	for hub, ok := range map[string]bool{
		"https://hub.contoh.id": true, "http://127.0.0.1:8780": true, "http://100.100.1.2:8780": true,
		"http://hub.contoh.id": false, "http://203.0.113.5": false,
	} {
		h := &Host{cfg: &Config{Hub: hub}}
		_, msg := h.reportHub()
		if (msg == "") != ok {
			t.Errorf("%s: %q", hub, msg)
		}
		u, _ := url.Parse(hub)
		if secureHub(u) != ok {
			t.Errorf("secureHub(%s)", hub)
		}
	}
}
