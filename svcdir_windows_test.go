package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fakeProgramData mengarahkan ProgramData dan LocalAppData ke folder sementara. Izin ProgramData-nya seperti yang asli:
// pengguna biasa boleh menambah folder dan berkas di sana.
func fakeProgramData(t *testing.T) string {
	t.Helper()
	if !isElevated() {
		t.Skip("butuh proses Administrator")
	}
	pd := filepath.Join(t.TempDir(), "ProgramData")
	mkdirSD(t, pd, "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICIIO;GA;;;CO)(A;OICI;0x1200a9;;;BU)(A;CI;DCLCRPCR;;;BU)")
	t.Setenv("ProgramData", pd)
	t.Setenv("LocalAppData", t.TempDir())
	pause, prep := svcDirPause, svcPrep
	svcDirPause = 50 * time.Millisecond
	t.Cleanup(func() {
		dropSvcLog()
		svcDirPause, svcPrep = pause, prep
		withBackupRights(func() { // sisa yang menolak Administrators dibuka lagi supaya bisa dihapus
			for _, name := range namesIn(t, pd) {
				setDACL(t, filepath.Join(pd, name), "D:P(A;OICI;FA;;;WD)")
			}
		})
	})
	return pd
}

// dropSvcLog melepas log, berkas crash, dan folder layanan, seperti saat prosesnya berhenti.
func dropSvcLog() {
	debug.SetCrashOutput(nil, debug.CrashOptions{})
	log.SetOutput(os.Stderr)
	if svcLogFile != nil {
		svcLogFile.Close()
	}
	svcData.close()
	svcData, svcLogFile, svcLogErr = nil, nil, nil
}

func sdAttrs(t *testing.T, sddl string) *windows.SecurityAttributes {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
}

// mkdirSD dan writeSD membuat folder / berkas p dengan pemilik dan izin sddl. "O:BA" = milik Administrators dengan izin
// warisan, seperti buatan versi lama.
func mkdirSD(t *testing.T, p, sddl string) {
	t.Helper()
	if err := windows.CreateDirectory(utf16(p), sdAttrs(t, sddl)); err != nil {
		t.Fatal(err)
	}
}

func writeSD(t *testing.T, p, sddl, body string) {
	t.Helper()
	h, err := windows.CreateFile(utf16(p), windows.GENERIC_WRITE, 0, sdAttrs(t, sddl), windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), p)
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

func setDACL(t *testing.T, p, sddl string) {
	t.Helper()
	putDACL(t, p, sdAttrs(t, sddl).SecurityDescriptor)
}

func putDACL(t *testing.T, p string, sd *windows.SECURITY_DESCRIPTOR) {
	t.Helper()
	h, err := openDirHandle(p, windows.WRITE_DAC)
	if err != nil {
		t.Error(err)
		return
	}
	defer windows.CloseHandle(h)
	if err := setHandleDACL(h, sd); err != nil {
		t.Error(err)
	}
}

func namesIn(t *testing.T, p string) []string {
	t.Helper()
	ents, err := os.ReadDir(p)
	if err != nil {
		t.Error(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// writeAs menulis berkas sebagai pengguna biasa.
func writeAs(t *testing.T, p, body string) {
	t.Helper()
	asPlainUser(t, func() {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	})
}

// wantSecured memastikan p folder sungguhan milik SYSTEM / Administrators yang bagi pihak lain hanya bisa dibaca.
func wantSecured(t *testing.T, p string) {
	t.Helper()
	h, err := openDirHandle(p, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if f, err := factsOf(h); err != nil || !f.trustedDir() {
		t.Errorf("%s: %+v %v", p, f, err)
	}
	if s := rawDACL(t, p); !strings.HasPrefix(s, "D:P") || !strings.HasSuffix(s, "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)") || strings.Count(s, "(") != 3 {
		t.Errorf("izin %s: %s", p, s)
	}
}

// Folder baru: pengguna biasa bisa membaca log dan hasil pemasangan, tapi tidak bisa mengubah apa pun. Izinnya benar sejak
// dibuat: kalau baru diperbaiki sesudahnya, di sela itu pengguna sempat boleh menambah isinya.
func TestSvcDirFresh(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	instTok = "penanda"
	defer func() { instTok = "" }()
	if err := openSvcLog("service.log"); err != nil {
		t.Fatal(err)
	}
	log.Print("halo dari layanan")
	installProgress("separuh jalan, dengan kabar yang lebih panjang dari hasilnya")
	wantSecured(t, dir)
	asPlainUser(t, func() {
		if s := readText(t, filepath.Join(dir, "service.log")); !strings.Contains(s, "halo dari layanan") || strings.Contains(s, "diperbaiki") {
			t.Errorf("log: %q", s)
		}
		if s := readInstallFile("install-progress.txt", "penanda"); !strings.HasPrefix(s, "separuh jalan") {
			t.Errorf("kabar pemasangan: %q", s)
		}
		if s := feedbackLog(); !strings.Contains(s, "halo dari layanan") {
			t.Errorf("log untuk laporan bug: %q", s)
		}
	})
	r, err := os.Open(filepath.Join(dir, "install-progress.txt")) // aplikasi yang sedang membacanya tidak menghalangi kabar berikutnya
	if err != nil {
		t.Fatal(err)
	}
	installProgress("hampir selesai")
	r.Close()
	if s := readInstallFile("install-progress.txt", "penanda"); s != "hampir selesai" {
		t.Errorf("kabar berikutnya: %q", s)
	}
	writeInstallResult(errors.New("sebab yang panjang"))
	writeInstallResult(nil)
	dropSvcLog()
	asPlainUser(t, func() {
		if s := readInstallFile("install-result.txt", "penanda"); s != "ok" {
			t.Errorf("hasil pemasangan: %q", s)
		}
		if s := readInstallFile("install-result.txt", "lain"); s != "" {
			t.Errorf("hasil permintaan lain ikut terbaca: %q", s)
		}
		p := filepath.Join(dir, "install-result.txt")
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			f.Close()
		}
		for what, err := range map[string]error{
			"menulis berkas":        err,
			"menghapus berkas":      os.Remove(p),
			"mengganti namanya":     os.Rename(p, p+".x"),
			"menambah berkas":       os.WriteFile(filepath.Join(dir, "baru.txt"), nil, 0o644),
			"menambah folder":       os.Mkdir(filepath.Join(dir, "baru"), 0o755),
			"memindahkan foldernya": os.Rename(dir, dir+".x"),
		} {
			if err == nil {
				t.Errorf("pengguna biasa bisa %s", what)
			}
		}
	})
	if s := namesIn(t, dir); strings.Join(s, " ") != "install-result.txt service.log" {
		t.Errorf("isi folder: %v", s)
	}
}

// Sebelum layanan dipasang, nama folder itu sudah dipakai pengguna biasa (atau foldernya terlalu longgar).
func TestSvcDirPlanted(t *testing.T) {
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, dir, victim string)
		link  bool // hanya tautannya yang dihapus; yang lain disimpan dengan nama lain
	}{
		{name: "folder", plant: func(t *testing.T, dir, _ string) {
			asPlainUser(t, func() { os.Mkdir(dir, 0o755) })
			writeAs(t, filepath.Join(dir, "service.log"), "punya pengguna")
		}},
		{name: "folder yang menolak SYSTEM dan Administrators", plant: func(t *testing.T, dir, _ string) {
			asPlainUser(t, func() {
				os.Mkdir(dir, 0o755)
				setDACL(t, dir, "D:P(D;OICI;FA;;;SY)(D;OICI;FA;;;BA)(A;OICI;FA;;;WD)")
			})
		}},
		{name: "folder milik Administrators yang boleh diubah siapa pun", plant: func(t *testing.T, dir, _ string) {
			mkdirSD(t, dir, "O:BAD:P(A;OICI;FA;;;WD)")
			writeSD(t, filepath.Join(dir, "service.log"), "O:BAD:P(A;;FA;;;BA)", "catatan lama")
		}},
		{name: "folder tanpa DACL", plant: func(t *testing.T, dir, _ string) {
			mkdirSD(t, dir, "O:BA")
			sd, err := windows.NewSecurityDescriptor()
			if err == nil {
				err = sd.SetDACL(nil, true, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			putDACL(t, dir, sd)
		}},
		{name: "junction", link: true, plant: func(t *testing.T, dir, victim string) {
			asPlainUser(t, func() { makeJunction(t, dir, victim) })
		}},
		{name: "berkas", plant: func(t *testing.T, dir, _ string) { writeAs(t, dir, "bukan folder") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			pd := fakeProgramData(t)
			dir, victim := filepath.Join(pd, "FarGrip"), filepath.Join(pd, "korban")
			mkdirSD(t, victim, "O:BA")
			writeSD(t, filepath.Join(victim, "service.log"), "O:BA", "jangan berubah")
			c.plant(t, dir, victim)
			if err := openSvcLog("service.log"); err != nil {
				t.Fatal(err)
			}
			installProgress("kabar")
			writeInstallResult(nil)
			<-setupCrashOutput(svcData, "service")
			wantSecured(t, dir)
			if s := readText(t, filepath.Join(dir, "service.log")); !strings.Contains(s, "dibuat baru") || strings.Contains(s, "punya pengguna") {
				t.Errorf("log: %q", s)
			}
			if s := namesIn(t, victim); len(s) != 1 || readText(t, filepath.Join(victim, "service.log")) != "jangan berubah" {
				t.Errorf("sasaran junction berubah: %v", s)
			}
			old, _ := filepath.Glob(dir + ".usang-*")
			if (len(old) == 0) != c.link || len(old) > 1 {
				t.Errorf("yang disingkirkan: %v", old)
			}
		})
	}
}

// Folder peninggalan versi lama dipakai terus, isinya tetap, dan pengguna biasa tidak bisa lagi menambah apa pun: tidak
// juga lewat handle yang ia buka sebelumnya.
func TestSvcDirTighten(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	mkdirSD(t, dir, "O:BA")
	writeSD(t, filepath.Join(dir, "agent.log"), "O:BA", "catatan lama\r\n")
	writeAs(t, filepath.Join(dir, "titipan.txt"), "punya pengguna")
	var h windows.Handle
	asPlainUser(t, func() {
		var err error
		if h, err = openDirHandle(dir, windows.FILE_WRITE_DATA|windows.FILE_WRITE_ATTRIBUTES); err != nil { // menambah berkas
			t.Fatal(err)
		}
	})
	defer windows.CloseHandle(h)
	if err := openSvcLog("agent.log"); err != nil {
		t.Fatal(err)
	}
	log.Print("catatan baru")
	wantSecured(t, dir)
	if s := readText(t, filepath.Join(dir, "agent.log")); !strings.HasPrefix(s, "catatan lama\r\n") || !strings.Contains(s, "izinnya diperbaiki") || !strings.HasSuffix(s, "catatan baru\n") {
		t.Errorf("log: %q", s)
	}
	asPlainUser(t, func() {
		if f, err := openAt(h, "susulan.txt", windows.FILE_WRITE_DATA, shareAll, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, nil); err == nil {
			windows.CloseHandle(f)
			t.Error("pengguna biasa masih bisa menambah berkas lewat handle lama")
		}
	})
	if s := namesIn(t, dir); strings.Join(s, " ") != "agent.log titipan.txt" || readText(t, filepath.Join(dir, "titipan.txt")) != "punya pengguna" {
		t.Errorf("isi folder: %v", s)
	}
}

// Folder milik Administrators yang izinnya kurang diperbaiki di tempat, bukan dipakai apa adanya: pengguna biasa bisa
// memindahkan folder yang menolak layanan ke nama ini, lalu log dan kabar pemasangan hilang untuk seterusnya.
func TestSvcDirRefusing(t *testing.T) {
	for name, sddl := range map[string]string{
		"larangan":                    "O:BAD:P(D;OICI;FA;;;SY)(D;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)",
		"hanya Users yang disebut":    "O:BAD:P(A;OICI;0x1200a9;;;BU)",
		"tanpa izin sama sekali":      "O:BAD:P",
		"aplikasi tidak bisa membaca": "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)",
	} {
		t.Run(name, func(t *testing.T) {
			pd := fakeProgramData(t)
			dir := filepath.Join(pd, "FarGrip")
			mkdirSD(t, dir, sddl)
			if err := openSvcLog("service.log"); err != nil {
				t.Fatal(err)
			}
			log.Print("halo dari layanan")
			wantSecured(t, dir)
			if s := namesIn(t, pd); len(s) != 1 {
				t.Errorf("isi ProgramData: %v", s)
			}
			asPlainUser(t, func() {
				if s := feedbackLog(); !strings.Contains(s, "halo dari layanan") {
					t.Errorf("log yang dibaca aplikasi: %q", s)
				}
			})
		})
	}
}

// Folder lama tanpa berkas milik layanan langsung diisi begitu izinnya diganti. Yang kosong masih bisa dijadikan junction lewat
// handle yang dibuka pengguna sebelumnya, dan berkas titipannya sendiri bisa ia hapus kapan saja.
func TestSvcDirOldEmpty(t *testing.T) {
	for _, c := range []struct {
		name string
		fill func(t *testing.T, dir string)
	}{
		{"kosong", func(*testing.T, string) {}},
		{"hanya berkas pengguna", func(t *testing.T, dir string) { writeAs(t, filepath.Join(dir, "titipan.txt"), "punya pengguna") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			pd := fakeProgramData(t)
			dir, victim := filepath.Join(pd, "FarGrip"), filepath.Join(pd, "korban")
			mkdirSD(t, victim, "O:BA")
			mkdirSD(t, dir, "O:BA")
			c.fill(t, dir)
			var h windows.Handle
			asPlainUser(t, func() {
				var err error
				if h, err = openDirHandle(dir, windows.FILE_WRITE_DATA|windows.FILE_WRITE_ATTRIBUTES); err != nil {
					t.Fatal(err)
				}
			})
			defer windows.CloseHandle(h)
			d, _, err := openSvcDir("service.log", testSAS(t))
			if err != nil {
				t.Fatal(err)
			}
			defer d.close()
			wantSecured(t, dir)
			if !sameFile(h, d.h) {
				t.Error("foldernya diganti, padahal cukup diisi")
			}
			if _, err := d.size("service.log"); err != nil {
				t.Errorf("berkas layanan di dalamnya: %v", err)
			}
			asPlainUser(t, func() {
				os.Remove(filepath.Join(dir, "titipan.txt"))
				if err := setJunction(h, victim); err == nil {
					t.Error("pengguna masih bisa menjadikannya junction")
				}
			})
			if s := namesIn(t, dir); strings.Join(s, " ") != "service.log" {
				t.Errorf("isi folder: %v", s)
			}
		})
	}
}

// Dalam satu proses, log dibuka dua kali saat memasang: log pertama yang masih terbuka tidak boleh menahan foldernya sendiri.
func TestSvcDirReopen(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	if err := openSvcLog("service.log"); err != nil {
		t.Fatal(err)
	}
	log.Print("catatan pertama")
	setDACL(t, dir, "D:P(A;OICI;FA;;;WD)") // sekarang foldernya harus diganti
	if err := openSvcLog("service.log"); err != nil {
		t.Fatal(err)
	}
	wantSecured(t, dir)
	if s := readText(t, filepath.Join(dir, "service.log")); !strings.Contains(s, "dibuat baru") || strings.Contains(s, "catatan pertama") {
		t.Errorf("log: %q", s)
	}
}

// Log yang sama ditulis beberapa proses sekaligus, mis. "service install" selagi layanan jalan.
func TestSvcDirSharedLog(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	if err := openSvcLog("service.log"); err != nil {
		t.Fatal(err)
	}
	log.Print("dari layanan")
	d, _, err := openSvcDir("service.log", testSAS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	h, err := d.openLog("service.log")
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), "service.log")
	defer f.Close()
	f.WriteString("dari pemasang\n")
	log.Print("dari layanan lagi")
	if s := readText(t, filepath.Join(dir, "service.log")); strings.Count(s, "\n") != 3 || !strings.HasSuffix(s, " dari layanan lagi\n") || !strings.Contains(s, "\ndari pemasang\n") {
		t.Errorf("log: %q", s)
	}
}

// Yang disingkirkan folder yang tadi dilihat. Bila namanya sudah dipakai folder lain, mis. yang baru dibuat proses layanan
// lain, folder itu dibiarkan.
func TestSvcDirRemoveReplaced(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	parent, err := openDataParent()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(parent)
	o := &svcDirWin{parent: parent, name: "FarGrip"}
	defer func() { o.dir.close() }()
	mkdirSD(t, dir, "O:BA")
	if _, err := o.look(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+".pindah"); err != nil {
		t.Fatal(err)
	}
	mkdirSD(t, dir, svcDirSDDL)
	if err := o.remove(); err != nil {
		t.Error(err)
	}
	if old, _ := filepath.Glob(dir + ".usang-*"); len(old) != 0 || !exists(dir) {
		t.Errorf("folder yang baru dibuat ikut disingkirkan: %v", old)
	}
}

// Selama pengguna menahan foldernya, folder itu tidak dipakai dan tidak ada yang ditulis ke sana; sesudah dilepas,
// diperbaiki.
func TestSvcDirHeld(t *testing.T) {
	for _, c := range []struct {
		name string
		hold func(dir string) (windows.Handle, error)
	}{
		{"foldernya", func(dir string) (windows.Handle, error) {
			return windows.CreateFile(utf16(dir), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		}},
		{"berkas di dalamnya", func(dir string) (windows.Handle, error) {
			return windows.CreateFile(utf16(filepath.Join(dir, "service.log")), windows.GENERIC_READ, shareAll, nil, windows.OPEN_EXISTING, 0, 0)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(fakeProgramData(t), "FarGrip")
			asPlainUser(t, func() { os.Mkdir(dir, 0o755) })
			writeAs(t, filepath.Join(dir, "service.log"), "punya pengguna")
			var h windows.Handle
			var err error
			asPlainUser(t, func() { h, err = c.hold(dir) })
			if err != nil {
				t.Fatal(err)
			}
			err = openSvcLog("service.log")
			if !errors.Is(err, errHeld) || svcData != nil || svcLogFile != nil {
				t.Errorf("folder yang ditahan pengguna tetap dipakai: %v", err)
			}
			if os.Getenv("CI") != "" { // hanya di CI: catatannya tinggal di Event Log PC ini
				if s := printed(t, func() { svcLog("service.log") }); !strings.Contains(s, dir) || !strings.Contains(s, "mulai ulang PC ini") {
					t.Errorf("yang ditampilkan: %q", s)
				}
				wantEvent(t, dir)
			}
			installProgress("kabar")
			writeInstallResult(nil)
			<-setupCrashOutput(svcData, "service")
			if out := svcData.childLog("agent-ffmpeg.log"); out != 0 {
				windows.CloseHandle(out)
				t.Error("log ffmpeg tetap dibuka")
			}
			windows.CloseHandle(h)
			if s := namesIn(t, dir); len(s) != 1 || readText(t, filepath.Join(dir, "service.log")) != "punya pengguna" {
				t.Errorf("ada yang ditulis ke folder pengguna: %v", s)
			}
			if err := openSvcLog("service.log"); err != nil {
				t.Fatalf("sesudah dilepas: %v", err)
			}
			wantSecured(t, dir)
		})
	}
}

// Folder induknya (ProgramData) yang sedang dibuka pengguna tanpa berbagi tidak menghalangi layanan.
func TestSvcDirParentHeld(t *testing.T) {
	pd := fakeProgramData(t)
	var h windows.Handle
	var err error
	asPlainUser(t, func() {
		h, err = windows.CreateFile(utf16(pd), windows.FILE_LIST_DIRECTORY, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = openSvcLog("service.log")
	windows.CloseHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	wantSecured(t, filepath.Join(pd, "FarGrip"))
}

// printed = yang ditulis fn ke stdout.
func printed(t *testing.T, fn func()) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stdout.txt")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old; f.Close() }()
	fn()
	return readText(t, p)
}

// installAsPlain = installService yang diminta aplikasi (penandanya "penanda"), dari proses tanpa hak Administrator. Dengan hak itu ia
// sungguh memasang layanan di PC ini, jadi tesnya dilewati bila hak itu ternyata masih ada.
func installAsPlain(t *testing.T) error {
	t.Helper()
	if isElevated() {
		t.Skip("proses ini tidak bisa melepas hak Administrator")
	}
	setVar(t, &instTok, "") // diisi argumennya
	return installService([]string{"-token", "penanda"})
}

// Bila pemasangan berhenti sebelum sempat membuka log lagi, sebab log pertama gagal tetap dilaporkan.
func TestSvcDirInstallReports(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("menulis ke Event Log PC ini")
	}
	bad := filepath.Join(t.TempDir(), "berkas")
	if err := os.WriteFile(bad, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramData", t.TempDir())
	t.Setenv("LocalAppData", bad) // folder data pengguna tidak bisa dibuat
	defer dropSvcLog()
	const why = "foldernya tidak bisa dipakai"
	asPlainUser(t, func() {
		s := printed(t, func() { installAsPlain(t) })
		if strings.Count(s, why) != 1 || strings.Contains(s, "mulai ulang PC") || !strings.Contains(s, "Gagal: perlu hak Administrator") {
			t.Errorf("yang ditampilkan: %q", s)
		}
	})
}

// wantEvent menunggu peringatan layanan yang memuat text di Event Log Windows.
func wantEvent(t *testing.T, text string) {
	t.Helper()
	var out []byte
	for range 50 {
		out, _ = exec.Command("wevtutil", "qe", "Application", "/q:*[System[Provider[@Name='"+svcName+"']]]", "/c:1", "/rd:true").CombinedOutput()
		if strings.Contains(string(out), text) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("Event Log: %s", out)
}

// Berkas yang sudah ditaruh di folder lama dengan nama milik layanan: sasaran tautannya tidak tersentuh, isinya tidak
// dipakai, dan layanan menulis ke berkasnya sendiri.
func TestSvcDirPlantedFile(t *testing.T) {
	const name = "uji.txt"
	write := map[string]func(d *safeDir) error{
		"log": func(d *safeDir) error {
			h, err := d.openLog(name)
			if err != nil {
				return err
			}
			f := os.NewFile(uintptr(h), name)
			defer f.Close()
			_, err = f.WriteString("dari layanan")
			return err
		},
		"ditimpa": func(d *safeDir) error { return d.overwrite(name, "dari layanan") },
	}
	plant := map[string]func(t *testing.T, p, victim string){
		"symlink": func(t *testing.T, p, victim string) {
			if err := os.Symlink(victim, p); err != nil {
				t.Fatal(err)
			}
		},
		"hardlink": func(t *testing.T, p, victim string) {
			if err := os.Link(victim, p); err != nil {
				t.Fatal(err)
			}
		},
		"milik pengguna": func(t *testing.T, p, _ string) { writeAs(t, p, "palsu, dan lebih panjang dari isinya nanti") },
		"milik pengguna, menolak Administrators": func(t *testing.T, p, _ string) {
			writeAs(t, p, "palsu")
			asPlainUser(t, func() { setDACL(t, p, "D:P(D;;FA;;;SY)(D;;FA;;;BA)(A;;FA;;;WD)") })
		},
		"bisa diubah pengguna": func(t *testing.T, p, _ string) { writeSD(t, p, "O:BAD:P(A;;FA;;;WD)", "palsu") },
		"milik Administrators, menolak layanan": func(t *testing.T, p, _ string) {
			writeSD(t, p, "O:BAD:P(D;;FA;;;SY)(D;;FA;;;BA)(A;;0x1200a9;;;BU)", "palsu")
		},
		"milik Administrators, hanya Users yang disebut": func(t *testing.T, p, _ string) { writeSD(t, p, "O:BAD:P(A;;0x1200a9;;;BU)", "palsu") },
		"milik Administrators, hanya-baca": func(t *testing.T, p, _ string) {
			writeSD(t, p, "O:BA", "palsu")
			if err := windows.SetFileAttributes(utf16(p), windows.FILE_ATTRIBUTE_READONLY); err != nil {
				t.Fatal(err)
			}
		},
		"folder berisi": func(t *testing.T, p, _ string) {
			mkdirSD(t, p, "O:BA")
			writeSD(t, filepath.Join(p, "isi.txt"), "O:BA", "isi")
		},
	}
	for how, write := range write {
		for what, plant := range plant {
			t.Run(how+"/"+what, func(t *testing.T) {
				pd := fakeProgramData(t)
				dir, victim := filepath.Join(pd, "FarGrip"), filepath.Join(pd, "korban.txt")
				mkdirSD(t, dir, "O:BA")
				writeSD(t, victim, "O:BA", "jangan berubah")
				plant(t, filepath.Join(dir, name), victim)
				d, _, err := openSvcDir("service.log", testSAS(t))
				if err != nil {
					t.Fatal(err)
				}
				defer d.close()
				if err := write(d); err != nil {
					t.Fatal(err)
				}
				if s := readText(t, filepath.Join(dir, name)); s != "dari layanan" {
					t.Errorf("isi: %q", s)
				}
				if s := readText(t, victim); s != "jangan berubah" {
					t.Errorf("sasaran tautan berubah: %q", s)
				}
				if _, err := d.size(name); err != nil {
					t.Errorf("berkas barunya tidak dipercaya: %v", err)
				}
			})
		}
	}
}

// Berkas titipan yang sedang dibuka pemiliknya tidak bisa disingkirkan. Hanya log itu yang tidak ditulis, sebabnya disebut
// lengkap, dan sesudah dilepas diperbaiki.
func TestSvcDirPlantedHeld(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	mkdirSD(t, dir, "O:BA")
	p := filepath.Join(dir, "service.log")
	writeAs(t, p, "punya pengguna")
	var h windows.Handle
	var err error
	asPlainUser(t, func() {
		h, err = windows.CreateFile(utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = openSvcLog("service.log")
	if !errors.Is(err, errHeld) || !strings.Contains(err.Error(), "bukan SYSTEM atau Administrators") || svcData == nil {
		t.Errorf("%v, folder terpakai %v", err, svcData != nil)
	}
	if err := svcData.overwrite("install-result.txt", "penanda\nok"); err != nil {
		t.Errorf("berkas lain di folder itu: %v", err)
	}
	windows.CloseHandle(h)
	if s := readText(t, p); s != "punya pengguna" {
		t.Errorf("berkas pengguna ikut ditulisi: %q", s)
	}
	if err := openSvcLog("service.log"); err != nil {
		t.Fatalf("sesudah dilepas: %v", err)
	}
	if s := readText(t, p); strings.Contains(s, "punya pengguna") {
		t.Errorf("log: %q", s)
	}
}

// Berkas sehat yang sedang ditahan program lain tidak dianggap titipan: isinya tetap, dan sebabnya disebut.
func TestSvcDirHealthyHeld(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	d, _, err := openSvcDir("service.log", testSAS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	p := filepath.Join(dir, "uji.txt")
	writeSD(t, p, "O:BA", "catatan layanan")
	h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.overwrite("uji.txt", "x"); !errors.Is(err, errHeld) {
		t.Errorf("ditimpa selagi ditahan: %v", err)
	}
	old := svcPrep
	svcPrep = 50 * time.Millisecond
	defer func() { svcPrep = old }()
	ready, start := prepare(), time.Now()
	if err := d.overwrite("uji.txt", "x"); !errors.Is(err, errHeld) || time.Since(start) > svcHold/2 {
		t.Errorf("selagi bersiap: %v sesudah %v", err, time.Since(start))
	}
	ready()
	windows.CloseHandle(h)
	if s := readText(t, p); s != "catatan layanan" {
		t.Errorf("isi: %q", s)
	}
	if free, _ := d.discard("tidak-ada.txt", false); !free { // proses layanan lain bisa mendahului menyingkirkannya
		t.Error("nama yang tidak dipakai siapa pun dianggap masih terpakai")
	}
}

// Berkas yang keadaannya tidak terbaca belum tentu salah: ditolak, tapi bukan karena tidak dipercaya, jadi tidak disingkirkan.
func TestSvcDirUnreadable(t *testing.T) {
	dir, h := testDir(t)
	if err := os.WriteFile(filepath.Join(dir, "uji.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := openAt(h, "uji.txt", windows.FILE_READ_DATA, shareAll, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil) // tanpa READ_CONTROL
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(f)
	for _, d := range []*safeDir{{h: h, svc: true}, {h: h, owner: "S-1-5-21-1-2-3-1001"}} {
		if _, why, err := d.check(f); err == nil || why != nil {
			t.Errorf("svc=%v: tidak dipercaya karena %v, galat %v", d.svc, why, err)
		}
	}
}

// asOwner menjalankan fn dengan pemilik bawaan berkas baru akun proses ini sendiri, bukan Administrators: kebijakan Windows bisa
// menyetelnya begitu. Untuk seluruh proses, karena host.json ditulis di thread lain.
func asOwner(t *testing.T, fn func()) {
	t.Helper()
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &tok); err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	me, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	old := new([16]uint64) // TOKEN_OWNER beserta SID-nya, menunjuk ke dirinya sendiri
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(old)), uint32(unsafe.Sizeof(*old)), &n); err != nil {
		t.Fatal(err)
	}
	owner := struct{ sid *windows.SID }{me.User.Sid}
	if err := windows.SetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner))); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(me)
	defer windows.SetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(old)), uint32(unsafe.Sizeof(owner)))
	fn()
}

// Berkas baru tetap milik Administrators: pemilik lain membuat log layanan tidak dipercaya layanan sendiri.
func TestSvcDirFileOwner(t *testing.T) {
	fakeProgramData(t)
	d, _, err := openSvcDir("service.log", testSAS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	asOwner(t, func() {
		h, err := d.openLog("baru.log")
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		if f, err := factsOf(h); err != nil || f.Owner != sidAdmins {
			t.Errorf("pemilik %s, %v", f.Owner, err)
		}
	})
}

// Hak cadangkan dan pulihkan hanya berlaku selama fungsinya jalan, juga bila dipanggil dari dalam pemanggilan lain.
func TestSvcDirBackupRights(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	on := func() bool {
		var tok windows.Token
		if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &tok) != nil {
			return false
		}
		tok.Close()
		return true
	}
	withBackupRights(func() {
		withBackupRights(func() {
			if !on() {
				t.Error("di dalam: tidak menyala")
			}
		})
		if !on() {
			t.Error("hak pemanggil luar ikut dicabut")
		}
	})
	if on() {
		t.Error("masih menyala sesudahnya")
	}
}

// Semua isi folder didaftar: kalau hanya sebagian, pengguna yang membanjiri folder lama dengan nama lain mematikan pengumpulan
// crash untuk seterusnya. Handle dari dup tetap berlaku sesudah yang asli ditutup.
func TestSvcDirNames(t *testing.T) {
	dir, h := testDir(t)
	for i := range 50 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	own, err := dupHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	d := &safeDir{h: own}
	c := d.dup()
	d.close()
	defer c.close()
	if n := len(c.names()); n != 50 {
		t.Errorf("%d nama", n)
	}
}

// oplockHold = permintaan oplock yang belum dijawab. Kernel menulis ke sini belakangan, jadi tidak pernah dibuang.
type oplockHold struct {
	ov windows.Overlapped
	in struct { // REQUEST_OPLOCK_INPUT_BUFFER
		Version, Length uint16
		Level, Flags    uint32
	}
	out [6]uint32 // REQUEST_OPLOCK_OUTPUT_BUFFER, 24 byte
	n   uint32
}

var oplockHolds []*oplockHold

// askOplock membuka p seperti pengguna biasa yang hanya boleh membaca, meminta oplock, lalu diam saat diminta melepasnya.
// shared = jenis yang tidak terganggu pembuka lain, hanya oleh yang menghapus atau mengganti nama. release menutupnya; asked =
// jawaban Windows, ERROR_IO_PENDING bila diberikan.
func askOplock(t *testing.T, p string, shared bool) (release func(), asked error) {
	t.Helper()
	k := new(oplockHold)
	oplockHolds = append(oplockHolds, k)
	k.in.Version, k.in.Length, k.in.Level, k.in.Flags = 1, uint16(unsafe.Sizeof(k.in)), 0x1|0x2, 1 // CACHE_READ | CACHE_HANDLE, diminta
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	k.ov.HEvent = ev
	var h windows.Handle
	asPlainUser(t, func() {
		h, err = windows.CreateFile(utf16(p), windows.GENERIC_READ, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			return
		}
		if shared { // FSCTL_REQUEST_OPLOCK
			asked = windows.DeviceIoControl(h, 0x90240, (*byte)(unsafe.Pointer(&k.in)), uint32(unsafe.Sizeof(k.in)), (*byte)(unsafe.Pointer(&k.out)), uint32(unsafe.Sizeof(k.out)), &k.n, &k.ov)
		} else { // FSCTL_REQUEST_BATCH_OPLOCK
			asked = windows.DeviceIoControl(h, 0x90008, nil, 0, nil, 0, &k.n, &k.ov)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { windows.CloseHandle(h) })
	t.Cleanup(release)
	return release, asked
}

// holdOplock = askOplock yang harus diberikan.
func holdOplock(t *testing.T, p string, shared bool) (release func()) {
	t.Helper()
	release, asked := askOplock(t, p, shared)
	if !errors.Is(asked, windows.ERROR_IO_PENDING) {
		t.Skipf("oplock tidak bisa dipasang di disk ini: %v", asked)
	}
	return release
}

// whileHeld menjalankan fn selagi oplock dipegang. Kalau fn menunggu pemegangnya, tesnya gagal dan oplocknya dilepas supaya fn
// tetap selesai. Batasnya di atas svcWork, tapi di bawah 10 detik: Windows Server 2025 mencabut sendiri oplock yang tidak
// dijawab selama itu, jadi dengan batas yang lebih longgar fn yang menunggu terlihat selesai sendiri.
func whileHeld(t *testing.T, release func(), fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		stacks := make([]byte, 1<<20) // di mana ia menunggu
		t.Errorf("menunggu program yang menahan berkasnya\n%s", stacks[:runtime.Stack(stacks, true)])
		release()
		<-done
	}
}

// letGo melepas oplock yang terakhir dipasang (release) late sesudah Windows memintanya.
func letGo(release func(), late time.Duration) {
	asked := oplockHolds[len(oplockHolds)-1].ov.HEvent
	go func() {
		windows.WaitForSingleObject(asked, windows.INFINITE)
		time.Sleep(late)
		release()
	}()
}

// drip memegang oplock pada p, melepasnya late sesudah diminta, lalu memasangnya lagi, sampai stop dipanggil.
func drip(t *testing.T, p string, late time.Duration) (stop func()) {
	t.Helper()
	release := holdOplock(t, p, true)
	quit, gone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(gone)
		for {
			for asked := oplockHolds[len(oplockHolds)-1].ov.HEvent; ; {
				if ev, _ := windows.WaitForSingleObject(asked, 50); ev == windows.WAIT_OBJECT_0 {
					break
				}
				select {
				case <-quit:
					release()
					return
				default:
				}
			}
			time.Sleep(late)
			release()
			time.Sleep(svcHold / 10) // yang menunggunya berjalan dulu
			release, _ = askOplock(t, p, true)
		}
	}()
	return sync.OnceFunc(func() { close(quit); <-gone })
}

// eventually menunggu ok: yang tadi tertahan selesai sendiri sesudah dilepas.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error(what)
}

// Yang tidak selesai tepat waktu ditinggal, dan tetap mengenai folder yang benar walau pemanggilnya sudah menutup handle-nya.
func TestSvcDirFinishLate(t *testing.T) {
	dir, _ := testDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("isi"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := openDirHandle(dir, windows.FILE_LIST_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	err = finish(mustAt(t, d, "a.txt", windows.FILE_OPEN), d, func(h, dir windows.Handle) error {
		<-gate
		return renameHandle(h, dir, "b.txt", false)
	})
	windows.CloseHandle(d)
	close(gate)
	if !errors.Is(err, errStuck) {
		t.Errorf("selagi tertahan: %v", err)
	}
	eventually(t, "berkasnya tidak jadi berganti nama", func() bool { return exists(filepath.Join(dir, "b.txt")) })
}

// Pengguna yang hanya boleh membaca bisa memasang oplock lalu diam, dan Windows menunggu jawabannya. Layanan, agen, dan host
// SYSTEM membuka folder ini sebelum melayani apa pun, jadi selama mereka ikut menunggu akses layar kunci mati.
func TestSvcDirOplock(t *testing.T) {
	ready := func(t *testing.T) string { // folder sehat, belum ada proses yang memakainya
		dir := filepath.Join(fakeProgramData(t), "FarGrip")
		if err := openSvcLog("service.log"); err != nil {
			t.Fatal(err)
		}
		dropSvcLog()
		return dir
	}
	t.Run("log", func(t *testing.T) {
		p := filepath.Join(ready(t), "service.log")
		release := holdOplock(t, p, false)
		var err error
		whileHeld(t, release, func() { err = openSvcLog("service.log") })
		if !errors.Is(err, errStuck) || svcData == nil || svcLogFile != nil {
			t.Errorf("log yang ditahan: %v, folder terpakai %v", err, svcData != nil)
		}
		if err := svcData.overwrite("install-result.txt", "penanda\nok"); err != nil {
			t.Errorf("berkas lain di folder itu: %v", err)
		}
		release()
		// percobaan membukanya tadi tidak meninggalkan handle
		if h, err := windows.CreateFile(utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0); err != nil {
			t.Errorf("sesudah dilepas: %v", err)
		} else {
			windows.CloseHandle(h)
		}
		if err := openSvcLog("service.log"); err != nil {
			t.Errorf("sesudah dilepas: %v", err)
		}
	})
	t.Run("log, tanpa mengganggu pembuka", func(t *testing.T) {
		dir := ready(t)
		release := holdOplock(t, filepath.Join(dir, "service.log"), true)
		var err error
		whileHeld(t, release, func() {
			err = openSvcLog("service.log")
			log.Print("tetap tercatat")
		})
		if s := readText(t, filepath.Join(dir, "service.log")); err != nil || !strings.Contains(s, "tetap tercatat") {
			t.Errorf("%v, log: %q", err, s)
		}
	})
	t.Run("log titipan", func(t *testing.T) {
		dir := filepath.Join(fakeProgramData(t), "FarGrip")
		mkdirSD(t, dir, "O:BA")
		p := filepath.Join(dir, "agent.log")
		writeAs(t, p, "punya pengguna")
		if err := openSvcLog("service.log"); err != nil { // izin foldernya diperbaiki, berkas titipannya tetap ada
			t.Fatal(err)
		}
		release := holdOplock(t, p, true)
		var err error
		whileHeld(t, release, func() { err = openSvcLog("agent.log") })
		if !errors.Is(err, errStuck) || svcData == nil || svcLogFile != nil {
			t.Errorf("log yang ditahan: %v, folder terpakai %v", err, svcData != nil)
		}
		release()
		eventually(t, "sesudah dilepas lognya tidak bisa dibuka", func() bool { return openSvcLog("agent.log") == nil })
		if s := readText(t, p); strings.Contains(s, "punya pengguna") {
			t.Errorf("log: %q", s)
		}
	})
	t.Run("berkas titipan yang harus disingkirkan", func(t *testing.T) {
		dir := filepath.Join(fakeProgramData(t), "FarGrip")
		mkdirSD(t, dir, "O:BA")
		writeAs(t, filepath.Join(dir, "agent.log"), "punya pengguna")
		if err := openSvcLog("service.log"); err != nil {
			t.Fatal(err)
		}
		release := holdOplock(t, filepath.Join(dir, "agent.log"), false)
		whileHeld(t, release, func() {
			if free, err := svcData.discard("agent.log", false); free || !errors.Is(err, errStuck) {
				t.Errorf("tersingkir %v, %v", free, err)
			}
		})
	})
	t.Run("hasil pemasangan", func(t *testing.T) {
		dir := ready(t)
		if err := openSvcLog("service.log"); err != nil {
			t.Fatal(err)
		}
		installProgress("kabar")
		release := holdOplock(t, filepath.Join(dir, "install-progress.txt"), true)
		whileHeld(t, release, func() { writeInstallResult(nil) })
		if s := readText(t, filepath.Join(dir, "install-result.txt")); s != "\nok" {
			t.Errorf("hasil: %q", s)
		}
	})
	own := fmt.Sprintf("crash-agent-%d.txt", os.Getpid())
	for _, body := range []string{"", "panic: x"} {
		t.Run("berkas crash "+map[bool]string{true: "kosong", false: "berisi"}[body == ""], func(t *testing.T) {
			dir := ready(t)
			if err := openSvcLog("agent.log"); err != nil {
				t.Fatal(err)
			}
			p, next := filepath.Join(dir, "crash-agent-4242.txt"), filepath.Join(dir, "crash-agent-4343.txt")
			writeSD(t, p, "O:BA", body)
			writeSD(t, next, "O:BA", "panic: y")
			release := holdOplock(t, p, true)
			start := time.Now()
			collected := setupCrashOutput(svcData, "agent")
			if d := time.Since(start); d > svcHold || !exists(filepath.Join(dir, own)) {
				t.Errorf("menunggu %v, berkas crash proses ini ada: %v", d, exists(filepath.Join(dir, own)))
			}
			whileHeld(t, release, func() { <-collected })
			if exists(next) {
				t.Error("yang ditahan menghalangi crash berikutnya")
			}
			release()
			eventually(t, "sesudah dilepas berkasnya tidak diambil", func() bool { return !exists(p) })
		})
	}
	t.Run("berkas crash titipan", func(t *testing.T) {
		dir := filepath.Join(fakeProgramData(t), "FarGrip")
		mkdirSD(t, dir, "O:BA")
		for i := range 3 { // namanya di depan yang asli
			p := filepath.Join(dir, fmt.Sprintf("crash-agent-%d.txt", 1000+i))
			writeAs(t, p, "titipan")
			holdOplock(t, p, false)
		}
		writeSD(t, filepath.Join(dir, "crash-agent-4242.txt"), "O:BA", "panic: asli")
		if err := openSvcLog("agent.log"); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		<-setupCrashOutput(svcData, "agent")
		if d := time.Since(start); d > 2*svcHold {
			t.Errorf("ditahan titipannya %v", d)
		}
		if pend, _ := filepath.Glob(filepath.Join(dir, "crash-pending-*-agent-4242.txt")); len(pend) != 1 {
			t.Errorf("crash yang asli tidak diambil: %v", namesIn(t, dir))
		}
	})
	t.Run("log dan berkas crash", func(t *testing.T) {
		if os.Getenv("CI") == "" {
			t.Skip("menulis ke Event Log PC ini")
		}
		dir := ready(t)
		for _, name := range []string{"agent.log", own} {
			writeSD(t, filepath.Join(dir, name), "O:BA", "")
			holdOplock(t, filepath.Join(dir, name), false)
		}
		svcPrep = svcHold / 2 // satu batas untuk keduanya
		start := time.Now()
		collected := svcStart("agent")
		if d := time.Since(start); d > svcHold || svcData == nil || svcLogFile != nil {
			t.Errorf("agen baru melayani sesudah %v, folder terpakai %v", d, svcData != nil)
		}
		<-collected
	})
	t.Run("dilepas sesaat sebelum batasnya, berkali-kali", func(t *testing.T) {
		dir := filepath.Join(fakeProgramData(t), "FarGrip")
		svcDirPause, svcPrep = 300*time.Millisecond, svcHold // jedanya cukup bagi pemegangnya untuk memasangnya lagi
		asPlainUser(t, func() { os.Mkdir(dir, 0o755) })
		p := filepath.Join(dir, "x.txt")
		writeAs(t, p, "punya pengguna")
		var keep windows.Handle // selama berkas ini terbuka, foldernya tidak bisa diganti namanya
		var err error
		asPlainUser(t, func() {
			keep, err = windows.CreateFile(utf16(p), windows.GENERIC_READ, shareAll, nil, windows.OPEN_EXISTING, 0, 0)
		})
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(keep)
		stop := drip(t, p, svcWork-200*time.Millisecond)
		defer stop()
		start := time.Now()
		whileHeld(t, stop, func() { err = openSvcLog("service.log") })
		if d := time.Since(start); d > 2*svcPrep || !errors.Is(err, errHeld) || svcData != nil {
			t.Errorf("sesudah %v: %v, folder terpakai %v", d, err, svcData != nil)
		}
	})
	for what, share := range map[string]uint32{"": shareAll, ", pembukanya tidak berbagi": 0} {
		t.Run("dilepas begitu diminta"+what, func(t *testing.T) {
			dir := ready(t)
			d := readSvcDir()
			defer d.close()
			letGo(holdOplock(t, filepath.Join(dir, "service.log"), false), 200*time.Millisecond)
			h, err := d.openWrite("service.log", windows.FILE_APPEND_DATA, share)
			if err != nil {
				t.Fatal(err)
			}
			windows.CloseHandle(h)
		})
	}
	for name, shared := range map[string]bool{"berkas di folder yang harus diganti": false, "folder yang harus diganti": true} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(fakeProgramData(t), "FarGrip")
			asPlainUser(t, func() { os.Mkdir(dir, 0o755) })
			writeAs(t, filepath.Join(dir, "service.log"), "punya pengguna")
			p := dir
			if !shared {
				p = filepath.Join(dir, "service.log")
			}
			release := holdOplock(t, p, shared)
			var err error
			whileHeld(t, release, func() { err = openSvcLog("service.log") })
			if !errors.Is(err, errHeld) || svcData != nil {
				t.Errorf("folder yang ditahan: %v, terpakai %v", err, svcData != nil)
			}
			release()
			eventually(t, "sesudah dilepas foldernya tidak bisa diperbaiki", func() bool { return openSvcLog("service.log") == nil })
			wantSecured(t, dir)
			if s := readText(t, filepath.Join(dir, "service.log")); strings.Contains(s, "punya pengguna") {
				t.Errorf("log: %q", s)
			}
		})
	}
}

// Exe lama yang ditahan pengguna tidak menunda penghapusan unduhan yang terputus.
func TestSvcDirOldExes(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "Program")
	mkdirSD(t, dir, svcDirSDDL)
	old, tmp := filepath.Join(dir, "FarGrip.old.exe"), filepath.Join(dir, "FarGrip.update.tmp")
	writeSD(t, old, "O:BA", "MZ")
	writeSD(t, tmp, "O:BA", "MZ")
	release := holdOplock(t, old, true)
	done := make(chan struct{})
	go func() { defer close(done); removeOldExes(dir) }()
	eventually(t, "unduhan yang terputus tidak dihapus", func() bool { return !exists(tmp) })
	release()
	<-done
	if exists(old) {
		t.Error("exe lama tidak dihapus")
	}
}

// encrypt menyetel p terenkripsi (EFS).
func encrypt(t *testing.T, p string) {
	t.Helper()
	if r, _, err := windows.NewLazySystemDLL("advapi32.dll").NewProc("EncryptFileW").Call(uintptr(unsafe.Pointer(utf16(p)))); r == 0 {
		t.Skipf("EFS tidak bisa dipakai di sini: %v", err)
	}
}

func encrypted(t *testing.T, p string) bool {
	t.Helper()
	a, err := windows.GetFileAttributes(utf16(p))
	if err != nil {
		t.Error(err)
	}
	return a&windows.FILE_ATTRIBUTE_ENCRYPTED != 0
}

// Pengguna biasa bisa menyetel folder peninggalan versi lama terenkripsi, dan itu tidak hilang bersama izinnya: log dan kabar
// pemasangan yang dibuat layanan di sana hanya terbaca SYSTEM.
func TestSvcDirEncrypted(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("membuat sertifikat EFS untuk akun ini")
	}
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, pd, dir string)
		moved int // folder lama yang disingkirkan
		still bool
	}{
		{"folder", func(t *testing.T, _, dir string) {
			mkdirSD(t, dir, "O:BA")
			asPlainUser(t, func() { encrypt(t, dir) })
		}, 1, false},
		{"folder yang izinnya sudah diganti", func(t *testing.T, _, dir string) {
			mkdirSD(t, dir, "O:BA")
			asPlainUser(t, func() { encrypt(t, dir) })
			setDACL(t, dir, svcDirSDDL)
		}, 1, false},
		{"lognya saja", func(t *testing.T, _, dir string) {
			mkdirSD(t, dir, "O:BA")
			writeSD(t, filepath.Join(dir, "service.log"), "O:BA", "catatan lama")
			encrypt(t, filepath.Join(dir, "service.log"))
		}, 0, false},
		// menggantinya tidak menolong: yang baru pun terenkripsi
		{"ProgramData", func(t *testing.T, pd, _ string) { asPlainUser(t, func() { encrypt(t, pd) }) }, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pd := fakeProgramData(t)
			dir := filepath.Join(pd, "FarGrip")
			c.plant(t, pd, dir)
			for range 2 { // dua kali layanan mulai
				if err := openSvcLog("service.log"); err != nil {
					t.Fatal(err)
				}
			}
			wantSecured(t, dir)
			if a, b := encrypted(t, dir), encrypted(t, filepath.Join(dir, "service.log")); a != c.still || b != c.still {
				t.Errorf("terenkripsi: folder %v, log %v", a, b)
			}
			if old, _ := filepath.Glob(dir + ".usang-*"); len(old) != c.moved {
				t.Errorf("yang disingkirkan: %v", old)
			}
		})
	}
}

// Tanpa hak Administrator, memasang layanan tidak menyentuh folder layanan: yang dibuat di sana akan jadi milik pengguna itu.
// Log, hasil, dan berkas crash-nya ada di folder data penggunanya, jadi aplikasi yang memintanya tetap menampilkan sebabnya.
func TestSvcDirNotElevated(t *testing.T) {
	pd := t.TempDir()
	t.Setenv("ProgramData", pd)
	t.Setenv("LocalAppData", t.TempDir())
	defer dropSvcLog()
	run := func() {
		if err := installAsPlain(t); err == nil {
			t.Error("pemasangan tanpa hak Administrator berhasil")
		}
		installProgress("kabar")
		<-setupCrashOutput(svcData, "service")
		if s := readInstallFile("install-result.txt", "penanda"); s != "gagal: perlu hak Administrator" {
			t.Errorf("hasil yang dibaca aplikasi: %q", s)
		}
		if s := readInstallFile("install-progress.txt", "penanda"); s != "kabar" {
			t.Errorf("kabar yang dibaca aplikasi: %q", s)
		}
		if s := readInstallFile("install-result.txt", "lain") + readInstallFile("install-result.txt", ""); s != "" {
			t.Errorf("hasil permintaan lain ikut terbaca: %q", s)
		}
		if s := feedbackLog(); !strings.Contains(s, "gagal: perlu hak Administrator") {
			t.Errorf("log untuk laporan bug: %q", s)
		}
	}
	if isElevated() {
		asPlainUser(t, run)
	} else {
		run()
	}
	if s := namesIn(t, pd); len(s) != 0 {
		t.Errorf("isi ProgramData: %v", s)
	}
	want := []string{fmt.Sprintf("crash-service-%d.txt", os.Getpid()), "install-progress.txt", "install-result.txt", "service.log"}
	if s := namesIn(t, appDataDir()); !slices.Equal(s, want) {
		t.Errorf("isi folder data pengguna: %v", s)
	}
}

// Aplikasi tidak memercayai folder layanan buatan pengguna lain.
func TestSvcDirReadUntrusted(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	asPlainUser(t, func() { os.Mkdir(dir, 0o755) })
	writeSD(t, filepath.Join(dir, "service.log"), "O:BA", "log di folder pengguna")
	writeSD(t, filepath.Join(dir, "install-result.txt"), "O:BA", "penanda\nok")
	if s := readInstallFile("install-result.txt", "penanda"); s != "" {
		t.Errorf("hasil pemasangan: %q", s)
	}
	if s := feedbackLog(); strings.Contains(s, "log di folder pengguna") {
		t.Errorf("log untuk laporan bug: %q", s)
	}
}

// ffmpeg milik agen menulis ke agent-ffmpeg.log lewat handle yang diwariskan; handle folder dan log lain tidak diwariskan.
func TestSvcDirChildLog(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	if err := openSvcLog("agent.log"); err != nil {
		t.Fatal(err)
	}
	agentFFLog = svcData.childLog("agent-ffmpeg.log") // seperti runAgent
	defer func() { windows.CloseHandle(agentFFLog); agentFFLog = 0 }()
	p, out, err := startOnDesktop(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), []string{"/c", "echo", "keluaran-ffmpeg", "1>&2"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer windows.CloseHandle(p)
	if ev, err := windows.WaitForSingleObject(p, 20000); ev != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(p, 1)
		t.Fatalf("cmd.exe belum selesai: %v", err)
	}
	if s := readText(t, filepath.Join(dir, "agent-ffmpeg.log")); !strings.Contains(s, "keluaran-ffmpeg") {
		t.Errorf("agent-ffmpeg.log: %q", s)
	}
	for what, h := range map[string]windows.Handle{"folder": svcData.h, "agent.log": windows.Handle(svcLogFile.Fd())} {
		var flags uint32
		r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation").Call(uintptr(h), uintptr(unsafe.Pointer(&flags)))
		if r == 0 || flags&windows.HANDLE_FLAG_INHERIT != 0 {
			t.Errorf("handle %s: %d %#x %v", what, r, flags, err)
		}
	}
}

// Aplikasi mengirim crash layanan yang asli saja, sekali saja, dan membacanya terbatas.
func TestSvcDirCrashReports(t *testing.T) {
	dir := filepath.Join(fakeProgramData(t), "FarGrip")
	mkdirSD(t, dir, "O:BA")
	writeSD(t, filepath.Join(dir, "crash-pending-1-agent-10.txt"), "O:BA", "panic: asli "+strings.Repeat("s", 3*crashStackMax))
	writeAs(t, filepath.Join(dir, "crash-pending-2-agent-20.txt"), "panic: palsu")
	writeSD(t, filepath.Join(dir, "crash-pending-3-agent-30.txt"), "O:BAD:P(A;;FA;;;WD)", "panic: titipan")
	oldQ := diagQ
	defer func() { diagQ = oldQ }()
	asPlainUser(t, func() {
		os.MkdirAll(appDataDir(), 0o755)
		os.WriteFile(filepath.Join(appDataDir(), "crash-pending-4-app-40.txt"), []byte("panic: aplikasi"), 0o644)
		diagQ = newDiagQueue(filepath.Join(appDataDir(), "diag-queue.jsonl"))
		queueCrashes()
		queueCrashes()
		var got []string
		for _, ev := range diagQ.list() {
			got = append(got, fmt.Sprintf("%v %.12s", ev["role"], ev["stack"]))
		}
		if s := strings.Join(got, ", "); s != "app panic: aplik, agent panic: asli " {
			t.Errorf("crash yang diantrekan: %s", s)
		}
		if exists(filepath.Join(appDataDir(), "crash-pending-4-app-40.txt")) {
			t.Error("crash aplikasi yang sudah diantrekan belum dihapus")
		}
	})
}
