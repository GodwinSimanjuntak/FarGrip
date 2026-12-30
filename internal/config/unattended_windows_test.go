//go:build windows

package config

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// syncAs = satu sinkron identitas lewat agen, seolah dari aplikasi milik pengguna Windows sid; hasil = jawaban agen.
func syncAs(sid string, c SyncedConfig) string {
	b, _ := json.Marshal(c)
	var out bytes.Buffer
	AgentSync(bufio.NewReader(bytes.NewReader(append(b, '\n'))), &out, sid)
	return strings.TrimSpace(out.String())
}

// hostFolder memberi tes folder Program Files sendiri. Izin folder aplikasinya seperti yang asli: siapa pun boleh mendaftar isinya,
// tapi yang boleh memakai host.json hanya SYSTEM dan Administrators.
func hostFolder(t *testing.T) {
	t.Helper()
	if !winapi.IsElevated() {
		t.Skip("host.json hanya bisa dibuka SYSTEM dan Administrators")
	}
	t.Setenv("ProgramFiles", t.TempDir())
	mkdirSD(t, InstallDir(), "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)")
}

// oldHostPath = tempat versi lama menaruh host.json.
func oldHostPath() string { return filepath.Join(InstallDir(), HostJSON) }

// writeOldHost menaruh host.json seperti agen versi lama: izin berkasnya sama, tapi di folder yang isinya boleh didaftar siapa pun.
func writeOldHost(t *testing.T, body string) {
	t.Helper()
	writeSD(t, oldHostPath(), "D:P(A;;FA;;;SY)(A;;FA;;;BA)", body)
}

// oldHostGone menunggu berkas versi lama, sisa penulisannya, dan berkas gilirannya terhapus. Itu dikerjakan di latar, dan dicoba lagi
// tiap kali host.json dipakai.
func oldHostGone(t *testing.T) {
	t.Helper()
	testkit.Eventually(t, "berkas versi lama tertinggal", func() bool {
		recordedOwner()
		return !testkit.Exists(oldHostPath()) && !testkit.Exists(oldHostPath()+".tmp") && !testkit.Exists(oldHostPath()+".lock")
	})
}

// owned = identity milik pengguna Windows sid.
func owned(sid, pw string) SyncedConfig {
	s := identity(pw)
	s.Owner = sid
	return s
}

// identity = identitas aplikasi yang sah; pw membedakannya.
func identity(pw string) SyncedConfig {
	return SyncedConfig{ID: "111222333", Password: pw, Key: strings.Repeat("k", 32), Unattended: true, AcctKey: "kunci-akun"}
}

// logOf menjalankan fn dan mengembalikan yang ditulis ke log selama itu; baris yang jarang ditulis (LogRare) dihitung dari awal.
func logOf(fn func()) string {
	common.RareLog.Mu.Lock()
	clear(common.RareLog.At)
	common.RareLog.Mu.Unlock()
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr) // juga bila fn menghentikan tesnya
	fn()
	log.SetOutput(os.Stderr)
	return out.String()
}

// openHandles = jumlah handle yang sedang terbuka di proses ini.
func openHandles(t *testing.T) (n uint32) {
	t.Helper()
	if r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount").Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&n))); r == 0 {
		t.Fatal(err)
	}
	return n
}

// writeHostJSON menulis identitas host SYSTEM beserta pemiliknya, seperti sesudah aplikasinya sinkron.
func writeHostJSON(s SyncedConfig) error {
	return HostOp(time.After(HostWait), func(dir windows.Handle) error { return WriteHost(dir, s) })
}

// blockWrites membuat host.json tidak bisa ditulis, sampai free dipanggil.
func blockWrites(t *testing.T) (free func()) {
	t.Helper()
	tmp := HostJSONPath() + ".tmp"
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(tmp); err != nil {
			t.Fatal(err)
		}
	}
}

// hostFile = isi host.json; "" bila tidak ada.
func hostFile(t *testing.T) string {
	t.Helper()
	if !testkit.Exists(HostJSONPath()) {
		return ""
	}
	return testkit.ReadText(t, HostJSONPath())
}

// impatient menjalankan fn selagi berkasnya ditahan, dengan batas menunggu yang pendek, lalu melepasnya (release). Yang tetap menunggu
// ketahuan, dan sesudah 10 detik diberi gilirannya supaya tesnya selesai.
func impatient(t *testing.T, release func(), fn func()) {
	t.Helper()
	old := HostWait
	HostWait = 300 * time.Millisecond
	defer func() { HostWait = old }()
	release = sync.OnceFunc(release)
	defer release()
	defer time.AfterFunc(10*time.Second, release).Stop()
	start := time.Now()
	fn()
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("menunggu %v, padahal batasnya %v", d, HostWait)
	}
}

// attrOpen membuka p hanya untuk melihat atributnya. Siapa pun yang boleh mendaftar isi foldernya boleh begitu, apa pun izin p sendiri.
func attrOpen(p string) (h windows.Handle, err error) {
	name, err := windows.NewNTUnicodeString(`\??\` + p)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	// bukan CreateFile: ia juga meminta SYNCHRONIZE, yang tidak diberikan izin host.json
	err = windows.NtCreateFile(&h, windows.FILE_READ_ATTRIBUTES, &oa, new(windows.IO_STATUS_BLOCK), nil, 0, winapi.ShareAll, windows.FILE_OPEN, 0, 0, 0)
	return h, winapi.NtErr(err)
}

// attrOplock memasang oplock batch pada p lewat attrOpen; asked = lihat AskAt.
func attrOplock(p string) (h, asked windows.Handle, err error) {
	if h, err = attrOpen(p); err != nil {
		return 0, 0, err
	}
	if asked, err = testkit.AskAt(h, false); err != nil {
		windows.CloseHandle(h)
		return 0, 0, err
	}
	return h, asked, nil
}

// clingTo memasang oplock Read-Handle pada folder yang terbuka di h, dan memasangnya lagi begitu Windows mencabutnya, sampai tesnya
// selesai. Galat = tidak diberikan sama sekali.
func clingTo(t *testing.T, h windows.Handle) error {
	asked, err := testkit.AskAt(h, true)
	if err != nil {
		return err
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stop); <-stopped })
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if asked == 0 {
				time.Sleep(5 * time.Millisecond)
			} else if ev, _ := windows.WaitForSingleObject(asked, 20); ev != windows.WAIT_OBJECT_0 {
				continue
			}
			asked, _ = testkit.AskAt(h, true) // tidak menjawab yang tadi, hanya memasang yang baru
		}
	}()
	return nil
}

// holdQuiet menahan p sampai release dipanggil: dengan oplock yang tidak pernah dijawab, atau di disk tanpa oplock (Wine) dengan
// membukanya tanpa berbagi.
func holdQuiet(t *testing.T, p string) (release func()) {
	t.Helper()
	var h windows.Handle
	var err error
	testkit.AsPlainUser(t, func() { h, _, err = attrOplock(p) })
	release = func() { windows.CloseHandle(h) }
	if err != nil {
		t.Logf("%v; ditiru dengan membukanya tanpa berbagi", err)
		release = testkit.MustHold(t, p, holdAlone)
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	return release
}

// pester menahan p terus-menerus, seperti pengguna Windows lain yang ingin mengganggu: begitu diminta melepas oplocknya ia diam selama
// quiet, lalu langsung memasangnya lagi. Di disk tanpa oplock (Wine) p dibuka tanpa berbagi, dengan jeda sebentar-sebentar.
func pester(t *testing.T, p string, quiet time.Duration) (release func()) {
	t.Helper()
	take, gap := func() (h, asked windows.Handle, err error) { return attrOplock(p) }, time.Duration(0)
	var h, asked windows.Handle
	var err error
	testkit.AsPlainUser(t, func() { h, asked, err = take() })
	if err != nil {
		t.Logf("%v; ditiru dengan membukanya tanpa berbagi", err)
		quiet, gap = min(quiet, 600*time.Millisecond), 200*time.Millisecond
		take = func() (h, asked windows.Handle, err error) {
			h, err = windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
			return h, 0, err
		}
		if h, asked, err = take(); err != nil {
			t.Fatal(err)
		}
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	pause := func(d time.Duration) bool {
		select {
		case <-stop:
			return false
		case <-time.After(d):
			return true
		}
	}
	go func() {
		defer close(stopped)
		for {
			for asked != 0 && pause(0) { // sampai ada yang menunggu berkasnya
				if ev, _ := windows.WaitForSingleObject(asked, 20); ev == windows.WAIT_OBJECT_0 {
					break
				}
			}
			pause(quiet)
			windows.CloseHandle(h)
			for wait := gap; ; wait = time.Millisecond { // gagal selama yang mendapat gilirannya masih memakai berkasnya
				if !pause(wait) {
					return
				}
				if h, asked, err = take(); err == nil {
					break
				}
			}
		}
	}()
	release = sync.OnceFunc(func() { close(stop); <-stopped })
	t.Cleanup(release)
	return release
}

// Identitas host SYSTEM hanya bisa diisi dan diganti pengguna Windows yang dicatat sebagai pemilik. Tanpa pemilik tidak ada yang
// bisa: tamu bisa mendahului pemilik yang sebenarnya.
func TestAgentSyncOwner(t *testing.T) {
	hostFolder(t)
	guest := identity("pw-tamu")
	refused := func(what, sid string, c SyncedConfig, why error) {
		t.Helper()
		before := hostFile(t)
		if r := syncAs(sid, c); !strings.HasPrefix(r, "galat: ") || !strings.Contains(r, why.Error()) {
			t.Errorf("%s: %q, harusnya ditolak karena %q", what, r, why)
		}
		if after := hostFile(t); after != before {
			t.Errorf("%s: host.json berubah dari %q menjadi %q", what, before, after)
		}
	}
	refused("belum ada host.json", testkit.SidB, guest, ErrSyncNoOwner)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	refused("tamu mendahului pemilik", testkit.SidB, guest, ErrSyncNotOwner)
	guest.Owner = testkit.SidA
	refused("tamu yang mengaku pemilik", testkit.SidB, guest, ErrSyncNotOwner)

	own := identity("pw-pemilik")
	own.Owner = testkit.SidB // isian owner dari aplikasi diabaikan
	for _, pw := range []string{"pw-pemilik", "pw-baru"} {
		own.Password = pw
		if r := syncAs(testkit.SidA, own); r != "ok" {
			t.Fatalf("pemilik: %q", r)
		}
		want := own
		want.Owner = testkit.SidA
		if s, err := ReadHostJSON(); err != nil || *s != want {
			t.Errorf("identitas tersimpan %+v, %v; harusnya %+v", s, err, want)
		}
	}
	refused("tamu", testkit.SidB, guest, ErrSyncNotOwner)
	refused("pengirim tanpa SID", "", own, errors.New("tidak dikenal"))
	broken := own
	broken.ID = "bukan ID"
	refused("identitas pemilik yang tidak sah", testkit.SidA, broken, errors.New("ID tidak valid"))
	broken = own
	broken.WakeKeys = strings.Repeat("k", proto.WakeKeyMax*65+1)
	refused("kunci bangun lebih banyak dari yang mungkin", testkit.SidA, broken, errors.New("terlalu panjang"))

	if err := writeHostJSON(identity("pw-lama")); err != nil { // dari versi yang belum mengenal pemilik
		t.Fatal(err)
	}
	refused("host.json tanpa pemilik", testkit.SidA, own, ErrSyncNoOwner)
	if err := os.WriteFile(HostJSONPath(), []byte(`{"owner": "`+testkit.SidA+`", "id": "1112`), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("host.json rusak", testkit.SidA, own, ErrSyncDamaged)

	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	var r string
	impatient(t, testkit.MustHold(t, HostJSONPath(), holdAlone), func() { r = syncAs(testkit.SidA, own) })
	if !strings.Contains(r, ErrHostStuck.Error()) || strings.Contains(hostFile(t), "111222333") {
		t.Errorf("host.json tidak kunjung dilepas: %q, isinya %q", r, hostFile(t))
	}
	if r := syncAs(testkit.SidA, own); r != "ok" {
		t.Errorf("sesudah dilepas: %q", r)
	}

	own.Password = "pw-ketiga"
	free := blockWrites(t) // dijawab "ok" padahal tidak tersimpan: aplikasi tidak akan mengirimnya lagi
	refused("tidak bisa ditulis", testkit.SidA, own, errors.New("tidak bisa ditulis"))
	free()

	if err := os.Remove(HostJSONPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(HostJSONPath(), 0o755); err != nil { // bukan berkas
		t.Fatal(err)
	}
	if r := syncAs(testkit.SidA, own); !strings.Contains(r, ErrHostUnread.Error()) {
		t.Errorf("host.json tidak bisa dibaca: %q", r)
	}
}

// host.json yang bisa dibuka tapi isinya tidak terbaca: pemiliknya tidak diketahui, jadi sinkron siapa pun ditolak, juga pemiliknya.
// Jawabannya bukan "belum punya pemilik", dan berkasnya tidak ditimpa.
func TestAgentSyncUnread(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	before := hostFile(t)
	free := testkit.MustHold(t, HostJSONPath(), lockContent)
	defer func() { free() }()
	if _, err := os.ReadFile(HostJSONPath()); err == nil {
		t.Skip("kunci isi berkas tidak berlaku di disk ini")
	}
	answers := map[string]string{}
	for _, sid := range []string{testkit.SidB, testkit.SidA} {
		answers[sid] = syncAs(sid, identity("pw"))
	}
	free()
	free = func() {}
	for sid, r := range answers {
		if !strings.Contains(r, ErrHostUnread.Error()) || RefusalIn(r) != nil {
			t.Errorf("%s: %q", sid, r)
		}
	}
	if got := hostFile(t); got != before {
		t.Errorf("host.json: %s", got)
	}
}

// Yang menahan sinkron pemeriksaan pemiliknya, bukan penulisannya: host.json yang boleh diganti tapi tidak boleh dibaca tetap tidak
// ditimpa, oleh siapa pun. Begitu terbaca lagi, hanya pemiliknya yang diterima.
func TestAgentSyncUnreadable(t *testing.T) {
	hostFolder(t)
	if err := writeHostJSON(owned(testkit.SidA, "pw-lama")); err != nil {
		t.Fatal(err)
	}
	before := hostFile(t)
	for _, sid := range []string{testkit.SidB, testkit.SidA} {
		release := testkit.MustHold(t, HostJSONPath(), func(p string) (func(), error) {
			h, err := windows.CreateFile(winapi.Utf16(p), windows.GENERIC_READ, windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
			return func() { windows.CloseHandle(h) }, err
		})
		impatient(t, release, func() {
			if r := syncAs(sid, identity("pw-baru")); !strings.Contains(r, ErrHostStuck.Error()) || RefusalIn(r) != nil {
				t.Errorf("tidak terbaca, sinkron dari %s: %q", sid, r)
			}
			if testkit.Exists(HostJSONPath() + ".tmp") {
				t.Errorf("tidak terbaca, tapi sinkron dari %s sudah menulis", sid)
			}
		})
		if sid == testkit.SidB {
			if r := syncAs(sid, identity("pw-baru")); RefusalIn(r) != ErrSyncNotOwner || hostFile(t) != before {
				t.Errorf("sesudah terbaca lagi, sinkron dari %s: %q, host.json: %s", sid, r, hostFile(t))
			}
		} else if r := syncAs(sid, identity("pw-baru")); r != "ok" {
			t.Errorf("sesudah terbaca lagi, sinkron dari %s: %q", sid, r)
		}
	}
	if s, err := ReadHostJSON(); err != nil || s.Owner != testkit.SidA || s.Password != "pw-baru" {
		t.Errorf("host.json: %+v, %v", s, err)
	}
}

// host.json yang rusak, mis. karena listrik mati saat versi lama menulisnya: pemiliknya tidak diketahui, jadi sinkron siapa pun ditolak
// dengan jawaban yang dikenali aplikasi, dan isinya tidak dipakai host SYSTEM. "Pasang ulang" mencatat pemiliknya lagi.
func TestAgentSyncDamaged(t *testing.T) {
	testkit.SetVar(t, &WhoInstalls, func() InstallFacts { return InstallFacts{Someone: true, Session: Account{`PC\budi`, testkit.SidA}} })
	for _, body := range []string{"{", "", "\x00\x00\x00\x00", testkit.AsJSON(t, owned(testkit.SidA, "pw"))[:60]} {
		hostFolder(t)
		writeOldHost(t, body)
		for _, sid := range []string{testkit.SidB, testkit.SidA} {
			if r := syncAs(sid, identity("pw-baru")); RefusalIn(r) != ErrSyncDamaged || hostFile(t) != body {
				t.Errorf("%q: sinkron dari %s: %q, host.json: %q", body, sid, r, hostFile(t))
			}
		}
		if owner, err := HostIdentity(); owner != "" || err == nil {
			t.Errorf("%q: dipakai host SYSTEM: pemilik %q, %v", body, owner, err)
		}
		testkit.Printed(t, func() {
			if err := RecordOwner(""); err != nil {
				t.Errorf("%q: pasang ulang: %v", body, err)
			}
		})
		if r := syncAs(testkit.SidB, identity("pw-tamu")); RefusalIn(r) != ErrSyncNotOwner {
			t.Errorf("%q: sesudah dipasang ulang, tamu: %q", body, r)
		}
		if r := syncAs(testkit.SidA, identity("pw-baru")); r != "ok" {
			t.Errorf("%q: sesudah dipasang ulang, pemilik: %q", body, r)
		}
	}
}

// Dua aplikasi yang sinkron bersamaan tidak saling merusak: semua kiriman pemiliknya diterima, tidak satu pun kiriman orang lain
// masuk, dan host.json selalu berisi satu identitas yang utuh.
func TestAgentSyncTogether(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 80 {
		sid, want := testkit.SidA, "ok"
		if i%4 == 0 {
			sid, want = testkit.SidB, "galat: "+ErrSyncNotOwner.Error()
		}
		wg.Go(func() {
			if r := syncAs(sid, identity(fmt.Sprintf("%s-%d", sid, i))); r != want {
				t.Errorf("kiriman %d dari %s: %q", i, sid, r)
			}
		})
	}
	wg.Wait()
	if s, err := ReadHostJSON(); err != nil || s.Owner != testkit.SidA || !strings.HasPrefix(s.Password, testkit.SidA) {
		t.Errorf("host.json: %+v, %v", s, err)
	}
	if testkit.Exists(HostJSONPath() + ".tmp") {
		t.Error("berkas sementaranya tertinggal")
	}
}

// Berkas sementara memuat password dan kunci PC ini: tidak tertinggal bila penggantiannya gagal, dan sisa proses yang berhenti
// di tengah jalan ditimpa seluruhnya.
func TestHostJSONLeftover(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(winapi.Utf16(HostJSONPath()), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0) // tidak bisa diganti selama ini terbuka
	if err != nil {
		t.Fatal(err)
	}
	err = writeHostJSON(identity("pw"))
	windows.CloseHandle(h)
	if err == nil {
		t.Error("penulisan yang gagal tidak dilaporkan")
	}
	if testkit.Exists(HostJSONPath() + ".tmp") {
		t.Error("berkas sementaranya tertinggal")
	}
	if got := hostFile(t); got != testkit.AsJSON(t, map[string]string{"owner": testkit.SidA}) {
		t.Errorf("isi yang lama berubah: %s", got)
	}
	if err := os.WriteFile(HostJSONPath()+".tmp", []byte(strings.Repeat("sisa", 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostOwner(testkit.SidB); err != nil {
		t.Errorf("sesudah ada sisa penulisan: %v", err)
	}
	if testkit.Exists(HostJSONPath() + ".tmp") {
		t.Error("sisa penulisannya tertinggal")
	}
	if got, want := hostFile(t), testkit.AsJSON(t, map[string]string{"owner": testkit.SidB}); got != want {
		t.Errorf("isinya %.200q, harusnya %q", got, want)
	}
}

// Aplikasi yang ditolak mencoba terus; log agen menyebutnya sekali saja, sampai yang ditolak orang lain atau sebabnya berganti.
func TestAgentSyncLogsOnce(t *testing.T) {
	hostFolder(t)
	refusedLine = ""
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	for range 5 {
		syncAs(testkit.SidB, identity("pw"))
	}
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		syncAs(testkit.SidB, identity("pw"))
	}
	if n := strings.Count(out.String(), testkit.SidB); n != 2 {
		t.Errorf("disebut %d kali, harusnya 2:\n%s", n, &out)
	}
}

// closedFor memastikan p milik Administrators dan izinnya persis acl.
func closedFor(t *testing.T, what, p, acl string) {
	t.Helper()
	h, err := winapi.OpenDirHandle(p, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	f, err := winapi.FactsOf(h)
	windows.CloseHandle(h)
	if err != nil || f.Owner != winapi.SidAdmins {
		t.Errorf("%s: pemilik %s %s, %v", what, filepath.Base(p), f.Owner, err)
	}
	if s := rawDACL(t, p); !strings.HasPrefix(s, "D:P") || !strings.HasSuffix(s, acl) || strings.Count(s, "(") != strings.Count(acl, "(") {
		t.Errorf("%s: izin %s %s", what, filepath.Base(p), s)
	}
}

const (
	hostFileACL = "(A;;FA;;;SY)(A;;FA;;;BA)"
	hostDirACL  = "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
)

// host.json memuat password dan kunci PC ini, dan penulisannya lewat berkas sementara di sebelahnya. Pengguna biasa tidak bisa membuka
// keduanya, juga tidak untuk melihat atributnya saja: itu sudah cukup untuk menahannya dengan oplock. Siapa pun yang menulisnya.
func TestHostJSONPrivate(t *testing.T) {
	for what, write := range map[string]func() error{
		"pemilik saja":            func() error { return WriteHostOwner(testkit.SidA) },
		"identitas":               func() error { return writeHostJSON(identity("pw")) },
		"dipindah dari yang lama": func() error { _, err := recordedOwner(); return err },
	} {
		hostFolder(t)
		if strings.HasPrefix(what, "dipindah") {
			writeOldHost(t, testkit.AsJSON(t, owned(testkit.SidA, "pw")))
			testkit.AsPlainUser(t, func() { // pembandingnya: di tempat lama bisa
				h, err := attrOpen(oldHostPath())
				if err != nil {
					t.Errorf("berkas versi lama: %v", err)
				}
				windows.CloseHandle(h)
			})
		}
		if s := logOf(func() {
			testkit.AsOwner(t, func() {
				if err := write(); err != nil {
					t.Fatal(err)
				}
			})
		}); strings.Contains(s, "diperbaiki") {
			t.Errorf("%s: folder yang baru dibuat sempat terbuka: %s", what, s)
		}
		closedFor(t, what, HostJSONPath(), hostFileACL)
		closedFor(t, what, filepath.Dir(HostJSONPath()), hostDirACL)
		if err := os.WriteFile(HostJSONPath()+".tmp", nil, 0o644); err != nil { // selagi ditulis
			t.Fatal(err)
		}
		testkit.AsPlainUser(t, func() {
			for _, p := range []string{HostJSONPath(), HostJSONPath() + ".tmp"} {
				if h, err := attrOpen(p); !testkit.Denied(err) {
					windows.CloseHandle(h)
					t.Errorf("%s: pengguna biasa membuka %s untuk melihat atributnya: %v", what, filepath.Base(p), err)
				}
				if b, err := os.ReadFile(p); !testkit.Denied(err) {
					t.Errorf("%s: pengguna biasa membaca %s: %q, %v", what, filepath.Base(p), b, err)
				}
			}
			if names, err := os.ReadDir(filepath.Dir(HostJSONPath())); !testkit.Denied(err) {
				t.Errorf("%s: pengguna biasa mendaftar isi foldernya: %v, %v", what, names, err)
			}
		})
	}
}

// Folder host.json dan berkas di dalamnya yang izin atau pemiliknya berubah diperbaiki pada pemakaian berikutnya, dan isinya tetap. Yang
// berupa tautan, atau bukan folder, tidak dipakai dan tidak disentuh: hanya Administrator yang bisa membuatnya begitu.
func TestHostJSONFolder(t *testing.T) {
	me, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	const body, left = `{"owner": "` + testkit.SidA + `"}`, "sisa penulisan"
	fileFor := "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;" + me + ")" // program biasa di akun ini boleh membacanya
	for what, c := range map[string]struct {
		dir, file string // izin foldernya, dan izin kedua berkas di dalamnya; "O:BA" = warisan
	}{
		"dibuka satu akun lewat File Explorer": {"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;" + me + ")", "O:BA"},
		"ikut izin folder aplikasi":            {"O:BA", "O:BA"},
		"milik seorang Administrator":          {"O:" + me + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", "O:" + me + "D:P(A;;FA;;;SY)(A;;FA;;;BA)"},
		"hanya berkasnya":                      {hostDirSDDL, fileFor},
	} {
		t.Run(what, func(t *testing.T) {
			hostFolder(t)
			dir, tmp := filepath.Dir(HostJSONPath()), HostJSONPath()+".tmp"
			mkdirSD(t, dir, c.dir)
			writeSD(t, HostJSONPath(), c.file, body)
			writeSD(t, tmp, c.file, left)
			use := func() string {
				return logOf(func() {
					if owner, err := recordedOwner(); owner != testkit.SidA || err != nil {
						t.Errorf("pemilik %q, %v", owner, err)
					}
				})
			}
			s := use()
			for p, loose := range map[string]bool{dir: c.dir != hostDirSDDL, HostJSONPath(): true, tmp: true} {
				if strings.Contains(s, p+": izinnya diperbaiki") != loose {
					t.Errorf("%s: tercatat diperbaiki = %v, harusnya %v: %q", filepath.Base(p), !loose, loose, s)
				}
			}
			closedFor(t, what, dir, hostDirACL)
			closedFor(t, what, HostJSONPath(), hostFileACL)
			closedFor(t, what, tmp, hostFileACL)
			if s := use(); strings.Contains(s, dir) {
				t.Errorf("sesudah diperbaiki masih dianggap salah: %q", s)
			}
			if got, rest := hostFile(t), testkit.ReadText(t, tmp); got != body || rest != left {
				t.Errorf("isinya menjadi %q dan %q", got, rest)
			}
		})
	}
	t.Run("sisa penulisannya ditahan", func(t *testing.T) { // hanya izin sisa itu yang tertunda, bukan pembacaannya
		hostFolder(t)
		tmp := HostJSONPath() + ".tmp"
		mkdirSD(t, filepath.Dir(tmp), hostDirSDDL)
		writeSD(t, HostJSONPath(), hostFileSDDL, body)
		writeSD(t, tmp, fileFor, left)
		release := holdQuiet(t, tmp)
		s := logOf(func() {
			testkit.WhileHeld(t, release, func() {
				if owner, err := recordedOwner(); owner != testkit.SidA || err != nil {
					t.Errorf("pemilik %q, %v", owner, err)
				}
			})
		})
		if !strings.Contains(s, tmp+": izinnya belum bisa dipastikan") {
			t.Errorf("izin yang masih longgar tidak dicatat: %q", s)
		}
		release()
		recordedOwner()
		closedFor(t, "sesudah dilepas", tmp, hostFileACL)
	})
	for what, sd := range map[string]string{"boleh dibaca program biasa": fileFor, "buatan program biasa": "O:" + me + "D:(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + me + ")"} {
		t.Run("ditulis selagi sisa penulisannya ditahan, "+what, func(t *testing.T) { // host.json yang baru tidak membawa izin sisa itu
			hostFolder(t)
			tmp := HostJSONPath() + ".tmp"
			mkdirSD(t, filepath.Dir(tmp), hostDirSDDL)
			writeSD(t, HostJSONPath(), hostFileSDDL, body)
			writeSD(t, tmp, sd, left)
			release := holdQuiet(t, tmp)
			logOf(func() {}) // LogRare dihitung dari awal
			lines, done := make(logLines, 100), make(chan string, 1)
			log.SetOutput(lines)
			defer log.SetOutput(os.Stderr)
			go func() { done <- syncAs(testkit.SidA, identity("pw-baru")) }()
			for end, seen := time.After(20*time.Second), false; !seen; { // pemeriksaan izinnya sudah menyerah; penulisannya masih menunggu
				select {
				case line := <-lines:
					seen = strings.Contains(line, "izinnya belum bisa dipastikan")
				case <-end:
					t.Fatal("pemeriksaan izinnya tidak pernah menyerah")
				}
			}
			release()
			if r := <-done; r != "ok" || !strings.Contains(hostFile(t), "pw-baru") {
				t.Errorf("sinkron: %s, host.json: %s", r, hostFile(t))
			}
			closedFor(t, "yang baru ditulis", HostJSONPath(), hostFileACL)
		})
	}
	t.Run("hanya sisa penulisannya yang ada", func(t *testing.T) {
		hostFolder(t)
		tmp := HostJSONPath() + ".tmp"
		mkdirSD(t, filepath.Dir(tmp), hostDirSDDL)
		writeSD(t, tmp, fileFor, left)
		if owner, err := recordedOwner(); owner != "" || err != nil {
			t.Errorf("pemilik %q, %v", owner, err)
		}
		closedFor(t, "tanpa host.json", tmp, hostFileACL)
	})
	refused := func(t *testing.T) {
		t.Helper()
		if owner, err := recordedOwner(); !errors.Is(err, ErrHostUnread) {
			t.Errorf("dibaca: pemilik %q, %v", owner, err)
		}
		if err := WriteHostOwner(testkit.SidA); err == nil {
			t.Error("ditulisi")
		}
	}
	t.Run("bukan folder", func(t *testing.T) {
		hostFolder(t)
		if err := os.WriteFile(filepath.Dir(HostJSONPath()), []byte("berkas"), 0o600); err != nil {
			t.Fatal(err)
		}
		refused(t)
		if s := testkit.ReadText(t, filepath.Dir(HostJSONPath())); s != "berkas" {
			t.Errorf("isinya menjadi %q", s)
		}
		if _, err := recordedOwner(); !strings.Contains(err.Error(), filepath.Dir(HostJSONPath())) {
			t.Errorf("foldernya tidak disebut: %v", err)
		}
	})
	t.Run("host.json di dalamnya berupa folder", func(t *testing.T) { // berkas versi lama tidak dihapus karenanya
		hostFolder(t)
		body := testkit.AsJSON(t, owned(testkit.SidA, "pw-lama"))
		writeOldHost(t, body)
		if err := os.MkdirAll(HostJSONPath(), 0o755); err != nil {
			t.Fatal(err)
		}
		refused(t)
		if err := os.Remove(HostJSONPath()); err != nil {
			t.Fatal(err)
		}
		if owner, err := HostIdentity(); owner != testkit.SidA || err != nil || hostFile(t) != body {
			t.Errorf("sesudah dibuang: pemilik %q, %v, host.json: %s", owner, err, hostFile(t))
		}
	})
	t.Run("tautan", func(t *testing.T) {
		hostFolder(t)
		target, body := t.TempDir(), `{"owner": "`+testkit.SidB+`"}`
		if err := os.WriteFile(filepath.Join(target, HostJSON), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		before := rawDACL(t, target)
		makeJunction(t, filepath.Dir(HostJSONPath()), target)
		refused(t)
		if names := testkit.NamesIn(t, target); !slices.Equal(names, []string{HostJSON}) || testkit.ReadText(t, filepath.Join(target, HostJSON)) != body || rawDACL(t, target) != before {
			t.Errorf("sasaran tautannya tersentuh: %q, %s", names, rawDACL(t, target))
		}
		handles := openHandles(t)
		for range 100 { // layanan mencobanya terus
			recordedOwner()
		}
		if n := openHandles(t); n > handles+50 {
			t.Errorf("%d handle terbuka, tadinya %d", n, handles)
		}
	})
}

// Naik dari versi lama: yang pertama memakai host.json memindahkannya. Isinya tetap persis, dan di tempat lama tidak ada yang
// tertinggal, juga sisa penulisan dan berkas gilirannya. Bila di tempat barunya sudah ada, yang itu yang berlaku.
func TestHostJSONMoved(t *testing.T) {
	off := owned(testkit.SidA, "pw-lama")
	off.Unattended = false
	full, sidOnly := testkit.AsJSON(t, owned(testkit.SidA, "pw-lama")), testkit.AsJSON(t, map[string]string{"owner": testkit.SidA})
	for _, c := range []struct {
		what     string
		old, now string // isi di tempat lama dan di tempat barunya; "" = tidak ada
		want     string
		owner    string
		ready    bool // identitasnya bisa dipakai host SYSTEM
	}{
		{"pemilik dan identitas", full, "", full, testkit.SidA, true},
		{"pemilik saja", sidOnly, "", sidOnly, testkit.SidA, false},
		{"identitas tanpa pemilik", testkit.AsJSON(t, identity("pw-lama")), "", testkit.AsJSON(t, identity("pw-lama")), "", true},
		{"masih punya sakelarnya, dimatikan", testkit.AsJSON(t, off), "", testkit.AsJSON(t, off), testkit.SidA, false},
		{"rusak", full[:40], "", full[:40], "", false},
		{"dua-duanya ada", full, testkit.AsJSON(t, owned(testkit.SidB, "pw-baru")), testkit.AsJSON(t, owned(testkit.SidB, "pw-baru")), testkit.SidB, true},
		{"sudah dipindah, sisa penulisannya tertinggal", "", full, full, testkit.SidA, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			hostFolder(t)
			if c.now != "" {
				if err := InHostDir(InstallDir(), func(dir windows.Handle) error { return PutHost(dir, []byte(c.now), true) }); err != nil {
					t.Fatal(err)
				}
			}
			if c.old != "" {
				writeOldHost(t, c.old)
			}
			for name, left := range map[string]string{".tmp": "sisa", ".lock": ""} {
				if err := os.WriteFile(oldHostPath()+name, []byte(left), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := logOf(func() {
				if owner, err := HostIdentity(); owner != c.owner || (err == nil) != c.ready {
					t.Errorf("pemilik %q, %v; harusnya %q, siap dipakai = %v", owner, err, c.owner, c.ready)
				}
			})
			if got := strings.Contains(s, "host.json versi lama dipindahkan"); got != (c.now == "") {
				t.Errorf("log: %q", s)
			}
			if got := hostFile(t); got != c.want {
				t.Errorf("isinya %q, harusnya %q", got, c.want)
			}
			oldHostGone(t)
			if got, names := hostFile(t), testkit.NamesIn(t, filepath.Dir(HostJSONPath())); got != c.want || !slices.Equal(names, []string{HostJSON}) {
				t.Errorf("sesudah yang lama terhapus: isinya %q, isi foldernya %q", got, names)
			}
		})
	}
}

// Layanan, agen, host SYSTEM, dan pemasang adalah proses sendiri-sendiri, jadi hostTurn tidak mengurutkan mereka. Siapa pun yang lebih dulu
// memindahkannya, tidak satu pun melihat host.json hilang atau terpotong.
func TestHostJSONMovedTogether(t *testing.T) {
	hostFolder(t)
	for round := range 10 {
		if err := os.RemoveAll(filepath.Dir(HostJSONPath())); err != nil {
			t.Fatal(err)
		}
		body := testkit.AsJSON(t, owned(testkit.SidA, fmt.Sprint("pw-", round)))
		writeOldHost(t, body)
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if err := InHostDir(InstallDir(), func(dir windows.Handle) error {
					b, err := ReadHost(dir)
					if err == nil && string(b) != body {
						err = fmt.Errorf("isinya %q", b)
					}
					return err
				}); err != nil {
					t.Errorf("putaran %d: %v", round, err)
				}
			})
		}
		wg.Wait()
		oldHostGone(t)
		if testkit.Exists(HostJSONPath() + ".tmp") {
			t.Errorf("putaran %d: berkas sementaranya tertinggal", round)
		}
	}
}

// Salinan yang terlambat, sesudah proses lain memindahkannya dan aplikasinya sudah mengirim yang baru, tidak menimpa apa pun.
func TestHostJSONMovedLate(t *testing.T) {
	hostFolder(t)
	if err := writeHostJSON(owned(testkit.SidA, "pw-baru")); err != nil {
		t.Fatal(err)
	}
	before := hostFile(t)
	if err := InHostDir(InstallDir(), func(dir windows.Handle) error { return hostDirs{dir: dir}.create([]byte("lama")) }); !errors.Is(err, fs.ErrExist) {
		t.Errorf("menyalin yang lama: %v", err)
	}
	if got := hostFile(t); got != before || testkit.Exists(HostJSONPath()+".tmp") {
		t.Errorf("isinya menjadi %q, sisa penulisan = %v", got, testkit.Exists(HostJSONPath()+".tmp"))
	}
}

// Pengguna biasa yang membuka host.json sebelum naik versi tetap memegang berkas itu selama prosesnya hidup. Karena itu yang dipakai
// sesudahnya berkas lain: kalau berkasnya sendiri yang dipindah, ia masih bisa menahannya di folder yang tertutup.
func TestHostJSONMovedCopy(t *testing.T) {
	hostFolder(t)
	writeOldHost(t, testkit.AsJSON(t, owned(testkit.SidA, "pw")))
	id := func(h windows.Handle) [3]uint32 {
		t.Helper()
		var fi windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
			t.Fatal(err)
		}
		return [3]uint32{fi.VolumeSerialNumber, fi.FileIndexHigh, fi.FileIndexLow}
	}
	var early windows.Handle
	var err error
	testkit.AsPlainUser(t, func() { early, err = attrOpen(oldHostPath()) })
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(early)
	was := id(early)
	if owner, err := recordedOwner(); owner != testkit.SidA || err != nil {
		t.Fatalf("pemilik %q, %v", owner, err)
	}
	now, err := winapi.OpenDirHandle(HostJSONPath(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(now)
	if id(now) == was {
		t.Error("host.json yang sekarang masih dipegang pengguna itu")
	}
}

// Selama pengguna lain menahan host.json versi lama, pemiliknya tidak diketahui: tidak ada yang ditimpa, dan yang menunggunya mendapat
// jalan keluarnya. Begitu dilepas, pemilik dan identitasnya pindah utuh.
func TestHostJSONMoveHeld(t *testing.T) {
	hostFolder(t)
	body := testkit.AsJSON(t, owned(testkit.SidA, "pw-lama"))
	writeOldHost(t, body)
	impatient(t, holdQuiet(t, oldHostPath()), func() {
		for asked, why := range map[string]string{"": "pemilik yang tercatat", testkit.SidB: "pemilik lain"} {
			if err := RecordOwner(asked); !errors.Is(err, ErrHostUnread) || !strings.Contains(err.Error(), "mulai ulang PC") {
				t.Errorf("mencatat %s: %v", why, err)
			}
		}
		if r := syncAs(testkit.SidA, identity("pw-baru")); !strings.Contains(r, ErrHostStuck.Error()) {
			t.Errorf("sinkron: %q", r)
		}
		if testkit.Exists(HostJSONPath()) {
			t.Errorf("sudah ada yang ditulis: %s", hostFile(t))
		}
	})
	if owner, err := HostIdentity(); owner != testkit.SidA || err != nil {
		t.Errorf("sesudah dilepas: pemilik %q, %v", owner, err)
	}
	if got := hostFile(t); got != body {
		t.Errorf("sesudah dilepas: isinya %q", got)
	}
	oldHostGone(t)
}

// Begitu isinya dipindahkan, berkas lama yang ditahan hanya menunda penghapusannya. Yang memakai host.json tidak ikut menunggu, dan
// penghapusan yang tertahan tidak menumpuk selama layanannya jalan.
func TestHostJSONDropHeld(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	writeOldHost(t, testkit.AsJSON(t, owned(testkit.SidB, "pw-lama")))
	var h windows.Handle
	var err error
	testkit.AsPlainUser(t, func() {
		if h, err = attrOpen(oldHostPath()); err == nil {
			_, err = testkit.AskAt(h, true) // jenis yang baru terganggu saat berkasnya dihapus
		}
	})
	release := func() { windows.CloseHandle(h) }
	if err != nil {
		release()
		t.Logf("%v; ditiru dengan membukanya tanpa berbagi", err)
		release = testkit.MustHold(t, oldHostPath(), holdAlone)
	}
	release = sync.OnceFunc(release)
	defer release()
	before, start := runtime.NumGoroutine(), time.Now()
	for range 20 {
		if owner, err := recordedOwner(); owner != testkit.SidA || err != nil {
			t.Fatalf("pemilik %q, %v", owner, err)
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("menunggu berkas versi lama: %v", d)
	}
	if n := runtime.NumGoroutine(); n > before+3 {
		t.Errorf("%d goroutine menunggu berkas itu", n-before)
	}
	if !testkit.Exists(oldHostPath()) {
		t.Error("berkasnya tidak tertahan, jadi tes ini tidak menguji apa-apa")
	}
	release()
	oldHostGone(t)
}

// Pengguna biasa menahan semua yang boleh ia buka di folder aplikasi, lalu diam: foldernya dibuka tanpa berbagi, folder host.json untuk
// melihat atributnya, dan keduanya dengan oplock yang langsung dipasang lagi. Pemiliknya tetap bisa dicatat, aplikasinya tetap bisa
// sinkron, dan host SYSTEM tetap bisa mulai. Batasnya di bawah 10 detik: Windows Server 2025 mencabut oplock yang tidak dijawab
// sesudah selama itu, jadi yang menunggunya pun akhirnya terlihat selesai sendiri. Windows Server 2022 tidak pernah mencabutnya.
func TestHostJSONHostile(t *testing.T) {
	hostFolder(t)
	if err := writeHostJSON(owned(testkit.SidA, "pw-lama")); err != nil {
		t.Fatal(err)
	}
	var app, dir windows.Handle
	var appErr, dirErr error
	testkit.AsPlainUser(t, func() {
		app, appErr = windows.CreateFile(winapi.Utf16(InstallDir()), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
		dir, dirErr = attrOpen(filepath.Dir(HostJSONPath()))
	})
	for what, c := range map[string]struct {
		h   windows.Handle
		err error
	}{"folder aplikasi": {app, appErr}, "folder host.json": {dir, dirErr}} {
		if c.err != nil {
			t.Fatalf("%s: %v", what, c.err)
		}
		t.Cleanup(func() { windows.CloseHandle(c.h) })
		if err := clingTo(t, c.h); err != nil {
			t.Logf("%s: %v", what, err)
		}
	}
	for range 3 {
		for _, c := range []struct {
			what string
			do   func() error
			want string // potongan isi host.json sesudahnya
		}{
			{"host SYSTEM mulai", func() error { _, _, err := WaitHostJSON(); return err }, `"pw-lama"`},
			{"service install", func() (err error) { testkit.Printed(t, func() { err = RecordOwner("") }); return err }, `"pw-lama"`},
			{"sinkron", func() error {
				if r := syncAs(testkit.SidA, identity("pw-baru")); r != "ok" {
					return errors.New(r)
				}
				return nil
			}, `"pw-baru"`},
			{"service install -owner", func() (err error) { testkit.Printed(t, func() { err = RecordOwner(testkit.SidB) }); return err }, `"owner": "` + testkit.SidB + `"`},
			{"dikembalikan", func() error { return writeHostJSON(owned(testkit.SidA, "pw-lama")) }, `"pw-lama"`},
		} {
			start := time.Now()
			err := c.do()
			if d := time.Since(start); err != nil || d > 5*time.Second || !strings.Contains(hostFile(t), c.want) {
				t.Fatalf("%s: %v sesudah %v, host.json: %s", c.what, err, d, hostFile(t))
			}
		}
	}
}

// host.json tetap bisa diganti selagi program lain sedang membukanya, mis. editor seorang Administrator.
func TestHostJSONReplacedWhileOpen(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	h, err := winapi.OpenDirHandle(HostJSONPath(), windows.FILE_READ_DATA)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := WriteHostOwner(testkit.SidB); err != nil {
		t.Errorf("tidak bisa diganti: %v", err)
	}
	if owner, err := recordedOwner(); owner != testkit.SidB {
		t.Errorf("pemilik %q, %v", owner, err)
	}
}

// Program yang sebentar membuka host.json tanpa mengizinkannya diganti (mis. antivirus) ditunggu.
func TestHostJSONBusy(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(winapi.Utf16(HostJSONPath()), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { windows.CloseHandle(h) })
	if err := WriteHostOwner(testkit.SidB); err != nil {
		t.Errorf("tidak bisa diganti: %v", err)
	}
	if owner, err := recordedOwner(); owner != testkit.SidB {
		t.Errorf("pemilik %q, %v", owner, err)
	}
}

// Berkas sementaranya hanya ditulis satu proses sekaligus. Yang lain menunggu, bukan menulisi yang sebentar lagi menjadi host.json.
func TestHostJSONOneWriter(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(winapi.Utf16(HostJSONPath()+".tmp"), windows.GENERIC_READ|windows.GENERIC_WRITE, winapi.ShareAll, nil, windows.CREATE_NEW, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	other := os.NewFile(uintptr(h), "")
	defer other.Close()
	if _, err := other.WriteString("proses lain"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- WriteHostOwner(testkit.SidB) }()
	select {
	case err := <-done:
		t.Fatalf("tidak menunggu: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	b := make([]byte, 100)
	if n, _ := other.ReadAt(b, 0); string(b[:n]) != "proses lain" {
		t.Errorf("isinya menjadi %q", b[:n])
	}
	other.Close()
	if err := <-done; err != nil {
		t.Errorf("sesudah proses itu selesai: %v", err)
	}
	if owner, err := recordedOwner(); owner != testkit.SidB {
		t.Errorf("pemilik %q, %v", owner, err)
	}
}

// Program yang membuka host.json dan berkas sementaranya hanya untuk melihat atributnya tidak menahan giliran siapa pun, juga bila
// pegangannya tetap terbuka sesudah berkas itu dihapus atau diganti. Pengguna biasa tidak bisa membukanya sama sekali
// (TestHostJSONPrivate).
func TestHostJSONAttrOpen(t *testing.T) {
	hostFolder(t)
	if err := writeHostJSON(withAcct("pw", "tok-lama")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(HostJSONPath()+".tmp", nil, 0o600); err != nil { // sisa penulisan
		t.Fatal(err)
	}
	for _, p := range []string{HostJSONPath(), HostJSONPath() + ".tmp"} {
		h, err := attrOpen(p)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
	}
	if err := DropHostJSONAcct("tok-lain"); err != nil || testkit.Exists(HostJSONPath()+".tmp") { // tidak ada yang dihapus dari host.json
		t.Errorf("akun lain: %v, berkas sementaranya tertinggal = %v", err, testkit.Exists(HostJSONPath()+".tmp"))
	}
	if err := DropHostJSONAcct("tok-lama"); err != nil {
		t.Errorf("menghapus akun: %v", err)
	}
	for i := range 2 {
		if r := syncAs(testkit.SidA, identity(fmt.Sprint("pw-", i))); r != "ok" {
			t.Errorf("sinkron ke-%d: %q", i+1, r)
		}
	}
	if s, err := ReadHostJSON(); err != nil || s.Password != "pw-1" {
		t.Errorf("host.json: %+v, %v", s, err)
	}
}

// withAcct = identitas milik SidA yang masuk akun dengan token tok, di hub bawaan. Isian lainnya terisi semua, supaya yang hilang saat
// ditulis balik ketahuan.
func withAcct(pw, tok string) (s SyncedConfig) {
	filled(reflect.ValueOf(&s).Elem())
	s.ID, s.Key, s.Verify, s.Password, s.AcctToken, s.Owner = "111222333", strings.Repeat("k", 32), "pw+ask", pw, tok, testkit.SidA
	s.Hub, s.StayHub, s.AcctHub = "", false, common.BuiltinHub
	return s
}

// withoutAcct = s sesudah akunnya dicabut; stay = host SYSTEM tetap di hub bawaan.
func withoutAcct(s SyncedConfig, stay bool) SyncedConfig {
	s.AcctEmail, s.AcctToken, s.AcctKey, s.WakeKeys, s.AcctHub, s.StayHub = "", "", "", "", "", stay
	return s
}

// Akun yang aksesnya dicabut dihapus host SYSTEM dari host.json beserta kunci bangunnya. Pemilik dan selebihnya tetap, dan yang bukan
// miliknya dibiarkan. Alamat hub yang diisi pengguna tidak berubah.
func TestHostJSONAcct(t *testing.T) {
	hostFolder(t)
	if err := DropHostJSONAcct("tok-lama"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("tanpa host.json: %v", err)
	}
	mine := withAcct("pw", "tok-lama")
	own := mine
	own.Hub = "https://hub-sendiri.contoh.id"
	other := testkit.AsJSON(t, withAcct("pw", "tok-baru"))
	for _, c := range []struct{ what, before, after string }{
		{"akun yang dicabut", testkit.AsJSON(t, mine), testkit.AsJSON(t, withoutAcct(mine, true))},
		{"hub sendiri", testkit.AsJSON(t, own), testkit.AsJSON(t, withoutAcct(own, false))},
		{"akun yang baru disinkronkan", other, other},
		{"baru berisi pemilik", `{"owner": "` + testkit.SidA + `"}`, `{"owner": "` + testkit.SidA + `"}`},
		{"rusak", `{"id": "1112`, `{"id": "1112`},
	} {
		if err := os.WriteFile(HostJSONPath(), []byte(c.before), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := DropHostJSONAcct("tok-lama"); err != nil {
			t.Errorf("%s: %v", c.what, err)
		}
		if got := hostFile(t); got != c.after {
			t.Errorf("%s: %s", c.what, got)
		}
		if testkit.Exists(HostJSONPath() + ".tmp") {
			t.Errorf("%s: berkas sementaranya tertinggal", c.what)
		}
	}
}

// logLines = tiap baris log lewat kanal, supaya bisa ditunggu selagi yang menulisnya masih jalan.
type logLines chan string

func (l logLines) Write(b []byte) (int, error) { l <- string(b); return len(b), nil }

// Selama program lain memegang host.json, yang menunggu hanya penghapusannya: pemanggilnya masih harus memutus sesi akun itu. Yang gagal
// dicoba lagi sampai akunnya sungguh hilang, dan berhenti bila host.json-nya sudah tidak ada.
func TestHostJSONAcctHeld(t *testing.T) {
	hostFolder(t)
	mine := withAcct("pw", "tok-lama")
	if err := writeHostJSON(mine); err != nil {
		t.Fatal(err)
	}
	lines := make(logLines, 100)
	log.SetOutput(lines)
	defer log.SetOutput(os.Stderr)
	next := func(what string) string { // baris berikutnya tentang akun itu
		t.Helper()
		for end := time.After(20 * time.Second); ; {
			select {
			case line := <-lines:
				if strings.Contains(line, "akun yang dicabut") {
					return line
				}
			case <-end:
				t.Fatalf("%s: tidak ada kabar lagi tentang akunnya", what)
			}
		}
	}
	for what, c := range map[string]struct {
		hold  func(string) (func(), error)
		fails bool // percobaan pertamanya gagal, bukan menunggu
	}{"tanpa berbagi": {holdAlone, false}, "tanpa mengizinkan diganti": {holdKeep, true}} {
		release := sync.OnceFunc(testkit.MustHold(t, HostJSONPath(), c.hold))
		back := make(chan bool)
		go func() { ForgetHostJSONAcct("tok-lama"); close(back) }()
		select {
		case <-back:
		case <-time.After(500 * time.Millisecond):
			t.Errorf("%s: pemanggilnya ikut menunggu", what)
		}
		if !c.fails {
			time.Sleep(100 * time.Millisecond)
		} else if line := next(what); !strings.Contains(line, "belum terhapus, dicoba lagi") {
			t.Errorf("%s: sesudah percobaan pertama: %s", what, line)
		}
		release()
		<-back
		for !strings.Contains(next(what), "sudah terhapus") { // yang gagal lagi (mis. karena antivirus) dicoba lagi
		}
		want := testkit.AsJSON(t, withoutAcct(mine, true))
		testkit.Eventually(t, what+": akunnya tertinggal", func() bool { // yang baru menulisnya bisa masih memegangnya sesaat: ReadHostFile menunggu
			b, err := ReadHostFile(time.After(HostWait))
			return err == nil && string(b) == want
		})
		if err := writeHostJSON(mine); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(HostJSONPath()); err != nil { // layanannya dihapus
		t.Fatal(err)
	}
	ForgetHostJSONAcct("tok-lama")
	if line := next("tanpa host.json"); !strings.Contains(line, "sudah terhapus") {
		t.Errorf("tanpa host.json: %s", line)
	}
}

// Yang ditulis proses lain (agen, pemasang) selagi host SYSTEM menghapus akun lama tidak tertimpa isi sebelumnya: host SYSTEM menunggu
// gilirannya, lalu memutuskan menurut isi yang baru.
func TestHostJSONAcctTogether(t *testing.T) {
	still, changed := withAcct("pw-baru", "tok-lama"), withAcct("pw-baru", "tok-baru")
	for what, c := range map[string]struct{ fresh, want SyncedConfig }{
		"password baru, akunnya masih yang dicabut": {still, withoutAcct(still, true)},
		"password dan akun baru":                    {changed, changed},
	} {
		hostFolder(t)
		if err := writeHostJSON(withAcct("pw-lama", "tok-lama")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(HostJSONPath()+".tmp", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(testkit.MustHold(t, HostJSONPath()+".tmp", holdAlone)) // proses lain sedang menulis
		done := make(chan error, 1)
		go func() { done <- DropHostJSONAcct("tok-lama") }()
		select {
		case err := <-done:
			t.Fatalf("%s: tidak menunggu: %v", what, err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := os.WriteFile(HostJSONPath(), []byte(testkit.AsJSON(t, c.fresh)), 0o600); err != nil {
			t.Fatal(err)
		}
		release()
		if err := <-done; err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if got := hostFile(t); got != testkit.AsJSON(t, c.want) {
			t.Errorf("%s: %s", what, got)
		}
	}
}

// Urutan sebaliknya: aplikasi mengirim password baru selagi host SYSTEM, proses lain, sudah membaca host.json dan belum menulisnya. Agen
// menunggu gilirannya, dan yang tersimpan password yang baru.
func TestAgentSyncWaitsForTurn(t *testing.T) {
	hostFolder(t)
	old, now := withAcct("pw-lama", "tok-lama"), withAcct("pw-baru", "tok-lama")
	if err := writeHostJSON(old); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	if err := InHostDir(InstallDir(), func(dir windows.Handle) error {
		h, err := openHostTmp(dir)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(h)
		go func() { done <- syncAs(testkit.SidA, now) }()
		select {
		case r := <-done:
			t.Errorf("agen tidak menunggu gilirannya: %q", r)
			done <- r
		case <-time.After(300 * time.Millisecond):
		}
		return fillHost(h, dir, []byte(testkit.AsJSON(t, withoutAcct(old, true))), true)
	}); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r != "ok" {
		t.Errorf("sinkron sesudah menunggu: %q", r)
	}
	if got := hostFile(t); got != testkit.AsJSON(t, now) {
		t.Errorf("host.json: %s", got)
	}
}

// Pengguna Windows lain yang menahan host.json versi lama lalu melepasnya hanya menunda pemindahannya, walau ia langsung menahannya
// lagi: pemasangan dan sinkron mengantre, dan berhasil begitu mendapat gilirannya. Sisa penulisan versi lama tidak ditunggu sama sekali.
func TestHostJSONHeld(t *testing.T) {
	for _, c := range []struct {
		what, held string
		do         func(t *testing.T) error
		want       string // potongan isi host.json sesudahnya
	}{
		{"pasang ulang", HostJSON, func(t *testing.T) (err error) {
			testkit.Printed(t, func() { err = RecordOwner("") })
			return err
		}, `"pw-lama"`},
		{"sinkron", HostJSON, func(t *testing.T) error {
			if r := syncAs(testkit.SidA, identity("pw-baru")); r != "ok" {
				return errors.New(r)
			}
			return nil
		}, `"pw-baru"`},
		{"sisa penulisan yang terputus", hostTmp, func(t *testing.T) error { return WriteHostOwner(testkit.SidB) }, `"owner": "` + testkit.SidB + `"`},
	} {
		t.Run(c.what, func(t *testing.T) {
			hostFolder(t)
			writeOldHost(t, testkit.AsJSON(t, owned(testkit.SidA, "pw-lama")))
			if err := os.WriteFile(filepath.Join(InstallDir(), hostTmp), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			release := pester(t, filepath.Join(InstallDir(), c.held), 4*time.Second)
			start := time.Now()
			err := c.do(t)
			waited := time.Since(start)
			t.Logf("menunggu %v", waited)
			release()
			if got := hostFile(t); err != nil || !strings.Contains(got, c.want) || !strings.Contains(got, `"owner": `) {
				t.Errorf("%v, host.json: %s", err, got)
			}
			if c.held == hostTmp && waited > 3*time.Second {
				t.Error("menunggu berkas yang hanya akan dihapus")
			}
			oldHostGone(t)
		})
	}
}

// Yang memasang oplock pada host.json versi lama lalu tidak pernah menjawab. Sampai kapan Windows membiarkannya berbeda-beda, dan
// log tes ini menyebutnya. Selama itu tidak ada yang ditimpa, dan sesudahnya pemilik dan identitasnya pindah utuh.
func TestHostJSONOplock(t *testing.T) {
	hostFolder(t)
	body := testkit.AsJSON(t, owned(testkit.SidA, "pw-lama"))
	writeOldHost(t, body)
	var h windows.Handle
	var err error
	testkit.AsPlainUser(t, func() { h, _, err = attrOplock(oldHostPath()) })
	if err != nil {
		t.Skipf("oplock tidak bisa dipasang di disk ini: %v", err)
	}
	release := sync.OnceFunc(func() { windows.CloseHandle(h) })
	defer release()
	start := time.Now()
	_, err = ReadHostFile(time.After(15 * time.Second))
	v := windows.RtlGetVersion()
	if waited := time.Since(start).Round(100 * time.Millisecond); errors.Is(err, ErrStuck) {
		t.Logf("Windows build %d tidak mencabut oplock yang tidak dijawab dalam %v", v.BuildNumber, waited)
		if testkit.Exists(HostJSONPath()) {
			t.Errorf("sudah ada yang ditulis: %s", hostFile(t))
		}
	} else {
		t.Logf("Windows build %d mencabut oplock yang tidak dijawab sesudah %v", v.BuildNumber, waited)
	}
	release()
	if owner, err := HostIdentity(); owner != testkit.SidA || err != nil || hostFile(t) != body {
		t.Errorf("pemilik %q, %v, host.json: %s", owner, err, hostFile(t))
	}
	oldHostGone(t)
}

// Yang ditunggu orang ada batasnya. Operasi yang ditinggal tetap memegang gilirannya sampai selesai, jadi penulisan yang terlambat
// tidak menimpa yang sesudahnya.
func TestHostJSONGivesUp(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	tmp := HostJSONPath() + ".tmp"
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	impatient(t, testkit.MustHold(t, tmp, holdAlone), func() {
		if err := WriteHostOwner(testkit.SidA); !errors.Is(err, ErrStuck) {
			t.Errorf("menulis: %v", err)
		}
		if owner, err := recordedOwner(); !errors.Is(err, ErrHostUnread) {
			t.Errorf("membaca selagi penulisan tadi belum selesai: pemilik %q, %v", owner, err)
		}
	})
	if err := WriteHostOwner(testkit.SidB); err != nil {
		t.Errorf("sesudah dilepas: %v", err)
	}
	time.Sleep(200 * time.Millisecond) // yang tadi ditinggal pasti sudah selesai
	if owner, err := recordedOwner(); owner != testkit.SidB {
		t.Errorf("sesudah dilepas: pemilik %q, %v", owner, err)
	}
}

// filled mengisi tiap isian teks dan ya / tidak di v, supaya yang hilang di jalan ketahuan.
func filled(v reflect.Value) {
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString(v.Type().Field(i).Name)
		case reflect.Bool:
			f.SetBool(true)
		}
	}
}

// Semua pengaturan yang dikirim aplikasi sampai ke host SYSTEM: disalin SyncedFrom, dan kuncinya di host.json sama dengan di Config.
// Isian Config lain yang ada di sana ikut sampai, walau belum dikenal SyncedConfig.
func TestHostJSONConfig(t *testing.T) {
	var s SyncedConfig
	filled(reflect.ValueOf(&s).Elem())
	var c Config
	if err := json.Unmarshal([]byte(testkit.AsJSON(t, s)), &c); err != nil {
		t.Fatal(err)
	}
	got := SyncedFrom(&c)
	got.Owner = s.Owner // bukan pengaturan
	if got != s {
		t.Errorf("sampai %+v, harusnya %+v", got, s)
	}

	hostFolder(t)
	var want Config
	filled(reflect.ValueOf(&want).Elem())
	want.ID, want.Key, want.Verify = "111222333", strings.Repeat("k", 32), "acct"
	var body map[string]any
	if err := json.Unmarshal([]byte(testkit.AsJSON(t, want)), &body); err != nil {
		t.Fatal(err)
	}
	body["owner"] = testkit.SidA
	if err := HostOp(nil, func(dir windows.Handle) error { return WriteHost(dir, body) }); err != nil {
		t.Fatal(err)
	}
	cfg, owner, err := WaitHostJSON()
	if err != nil || owner != testkit.SidA || !reflect.DeepEqual(*cfg, want) {
		t.Errorf("pemilik %q, %v, pengaturannya %+v, harusnya %+v", owner, err, cfg, want)
	}
}

// Pemilik tanpa identitas: layanan tahu pemiliknya, tapi host SYSTEM belum punya ID untuk dijalankan.
func TestHostJSONOwnerOnly(t *testing.T) {
	hostFolder(t)
	if owner, err := HostIdentity(); owner != "" || err == nil {
		t.Errorf("tanpa host.json: pemilik %q, %v", owner, err)
	}
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(hostFile(t)), &m); err != nil || len(m) != 1 || m["owner"] != testkit.SidA {
		t.Errorf("isinya %s, %v", hostFile(t), err)
	}
	if owner, err := HostIdentity(); owner != testkit.SidA || err == nil {
		t.Errorf("pemilik saja: pemilik %q, %v", owner, err)
	}
	s := identity("pw")
	s.Owner = testkit.SidA
	if err := writeHostJSON(s); err != nil {
		t.Fatal(err)
	}
	if owner, err := HostIdentity(); owner != testkit.SidA || err != nil {
		t.Errorf("sesudah aplikasinya sinkron: pemilik %q, %v", owner, err)
	}
	s.Unattended = false // dari versi yang masih punya sakelarnya
	if err := writeHostJSON(s); err != nil {
		t.Fatal(err)
	}
	if owner, err := HostIdentity(); owner != testkit.SidA || err == nil {
		t.Errorf("dari versi lama yang mematikannya: pemilik %q, %v", owner, err)
	}
	if err := writeHostJSON(owned(testkit.SidA, "")); err != nil { // dipakai apa adanya, siapa pun bisa masuk tanpa password
		t.Fatal(err)
	}
	if cfg, _, err := WaitHostJSON(); err == nil || cfg != nil {
		t.Errorf("identitas tanpa password dipakai host SYSTEM: %+v, %v", cfg, err)
	}
}

// host.json dari versi yang belum mengenal pemilik, lalu FarGrip diperbarui dari jauh. Layar login tetap dilayani dengan identitas itu,
// supaya PC-nya tidak hilang dari jangkauan, tapi sesi siapa pun yang masuk tidak, dan tidak ada yang bisa mengganti isinya.
func TestHostJSONNoOwner(t *testing.T) {
	hostFolder(t)
	body := testkit.AsJSON(t, identity("pw-lama"))
	writeOldHost(t, body)
	owner, err := HostIdentity()
	if owner != "" || err != nil {
		t.Fatalf("pemilik %q, %v", owner, err)
	}
	if cfg, owner, err := WaitHostJSON(); err != nil || owner != "" || cfg.Password != "pw-lama" {
		t.Errorf("identitas host SYSTEM: %+v, pemilik %q, %v", cfg, owner, err)
	}
	for what, c := range map[string]struct {
		console ConsoleUser
		served  bool
	}{
		"layar login": {ConsoleUser{Nobody: true}, true}, "ada yang masuk": {ConsoleUser{SID: testkit.SidA}, false}, "terkunci": {ConsoleUser{SID: testkit.SidA, Locked: true}, false},
	} {
		if why := SysHostWhy(false, err, owner, func() ConsoleUser { return c.console }); (why == "") != c.served {
			t.Errorf("%s: %q", what, why)
		}
	}
	if r := syncAs(testkit.SidA, identity("pw-baru")); !strings.Contains(r, ErrSyncNoOwner.Error()) || hostFile(t) != body {
		t.Errorf("sinkron: %q, host.json: %s", r, hostFile(t))
	}
}

// Layanan membaca host.json tiap 2 detik selama PC menyala, dan agen menulisnya: tidak ada handle yang tertinggal.
func TestHostJSONHandles(t *testing.T) {
	hostFolder(t)
	if err := WriteHostOwner(testkit.SidA); err != nil {
		t.Fatal(err)
	}
	use := func(times int) {
		for range times {
			if owner, err := HostIdentity(); owner != testkit.SidA {
				t.Fatalf("pemilik %q, %v", owner, err)
			}
			if err := WriteHostOwner(testkit.SidA); err != nil {
				t.Fatal(err)
			}
			if err := InHostDir(InstallDir(), func(dir windows.Handle) error { return hostDirs{dir: dir}.create(nil) }); err == nil {
				t.Fatal("menimpa yang sudah ada")
			}
		}
	}
	use(10) // thread dan pustaka yang baru dipakai pertama kali juga membuka handle
	before := openHandles(t)
	use(100)
	if n := openHandles(t); n > before+50 {
		t.Errorf("%d handle terbuka, tadinya %d", n, before)
	}
}

// Akses tanpa pengawasan selalu aktif (tanpa sakelar): identitas yang dikirim ke layanan selalu
// memintanya, juga dari config lama yang dulu mematikannya ("unattended": false diabaikan).
func TestSyncedAlwaysUnattended(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"id":"111222333","password":"pw","key":"`+strings.Repeat("k", 32)+`","unattended":false}`), &c); err != nil {
		t.Fatal(err)
	}
	if s := SyncedFrom(&c); !s.Unattended || s.ID != "111222333" {
		t.Fatalf("identitas ke layanan: %+v", s)
	}
}
