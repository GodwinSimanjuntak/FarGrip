package config

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"unsafe"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Jawaban Windows tentang siapa yang masuk. Hanya ERROR_NO_TOKEN yang berarti layar login; galat lain, juga token yang tidak bisa
// dibaca, berarti tidak terbaca, dan token itu ditutup.
func TestConsoleToken(t *testing.T) {
	self := testkit.OwnToken(t)
	me, err := winapi.TokenSID(self)
	if err != nil {
		t.Fatal(err)
	}
	var blind windows.Token // tanpa hak membaca isinya
	if err := windows.DuplicateTokenEx(self, windows.TOKEN_DUPLICATE, nil, windows.SecurityIdentification, windows.TokenPrimary, &blind); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what   string
		tok    windows.Token
		err    error
		nobody bool
		sid    string // "" = bukan pengguna yang dikenali
	}{
		{"layar login", 0, windows.ERROR_NO_TOKEN, true, ""},
		{"bukan SYSTEM", 0, windows.ERROR_PRIVILEGE_NOT_HELD, false, ""},
		{"sesinya tidak ada", 0, windows.ERROR_FILE_NOT_FOUND, false, ""},
		{"ada penggunanya", testkit.CopyToken(t, self), nil, false, me},
		{"tokennya tidak terbaca", blind, nil, false, ""},
	} {
		testkit.SetVar(t, &queryUserToken, func(_ uint32, tok *windows.Token) error { *tok = c.tok; return c.err })
		got := ConsoleOf(1)
		if got.Nobody != c.nobody || got.SID != c.sid || (got.Err != nil) != (!c.nobody && c.sid == "") {
			t.Errorf("%s: %+v", c.what, got)
		}
		if c.tok != 0 && c.tok.Close() == nil {
			t.Errorf("%s: tokennya tidak ditutup", c.what)
		}
	}
	// selagi sesinya berganti tidak ada sesi yang bisa ditanyakan, apa pun jawaban Windows untuk nomor itu
	testkit.SetVar(t, &queryUserToken, func(uint32, *windows.Token) error { return windows.ERROR_NO_TOKEN })
	if got := ConsoleOf(NoSession); got.Nobody || got.Err == nil {
		t.Errorf("tidak ada sesi di layar: %+v", got)
	}
}

// Tanpa hak SYSTEM, siapa yang masuk tidak bisa dibaca. Itu harus terlihat sebagai tidak terbaca, bukan sebagai layar login.
func TestConsoleStateUnread(t *testing.T) {
	if sid, _ := winapi.ProcessSID(windows.GetCurrentProcessId()); sid == winapi.SidSystem {
		t.Skip("tes ini tidak untuk proses SYSTEM")
	}
	for what, session := range map[string]uint32{"sesi tes ini": testkit.MySession(t), "sesi yang sedang berganti": NoSession} {
		if c := ConsoleOf(session); c.Err == nil || c.Deny(testkit.SidA) == "" {
			t.Errorf("%s: %+v", what, c)
		}
	}
}

// Isi flag -owner: SID atau nama akun pengguna. Grup, akun layanan, dan yang tidak ada ditolak.
func TestOwnerLookup(t *testing.T) {
	me, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil || !userSID(me) {
		t.Skipf("tes ini harus jalan sebagai akun pengguna biasa: %s %v", me, err)
	}
	for _, s := range []string{me, strings.ToLower(me), RunnerAccount().Name} {
		if got, err := LookupOwner(s); got != me || err != nil {
			t.Errorf("%q: %q, %v; harusnya %q", s, got, err, me)
		}
	}
	group := me[:strings.LastIndex(me, "-")] + "-513" // grup utama semua akun di PC atau domain ini: hanya jenisnya yang membedakan SID-nya
	for _, s := range []string{winapi.SidAdmins, winapi.SidSystem, "S-1-1-0", "S-1-5-21-1-2-3-1001", "S-1-", "SYSTEM", accountName(winapi.SidAdmins), group, accountName(group),
		`fargrip-uji\tidak-ada`} {
		if got, err := LookupOwner(s); err == nil || got != "" || !strings.Contains(err.Error(), "-owner") {
			t.Errorf("%q diterima sebagai %q, %v", s, got, err)
		}
	}
	for _, sid := range []string{winapi.SidAdmins, group} { // sesi yang namanya sama dengan nama grup
		if got := findUser(accountName(sid)); got != "" {
			t.Errorf("grup %s dianggap pengguna %s", accountName(sid), got)
		}
	}
}

// "service install" mencatat pengguna sesi Windows tempat ia dijalankan. Pemilik yang sudah tercatat dipertahankan beserta
// identitasnya, kecuali Administrator menyebut yang lain, dan berkas yang tidak bisa dibaca tidak ditimpa.
func TestOwnerRecord(t *testing.T) {
	hostFolder(t)
	me, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil || !userSID(me) {
		t.Skipf("tes ini harus jalan sebagai akun pengguna biasa: %s %v", me, err)
	}
	only := func(sid string) string { return "{\n  \"owner\": \"" + sid + "\"\n}" }
	step := func(what, asked, want string, said ...string) {
		t.Helper()
		var logged strings.Builder
		log.SetOutput(&logged)
		out := testkit.Printed(t, func() {
			if err := RecordOwner(asked); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		})
		log.SetOutput(os.Stderr)
		if !strings.Contains(logged.String(), strings.TrimSpace(out)) { // di pemasangan massal hanya log-nya yang bisa dilihat
			t.Errorf("%s: log-nya %q", what, &logged)
		}
		if got := hostFile(t); got != want {
			t.Errorf("%s: host.json %q, harusnya %q", what, got, want)
		}
		for _, s := range said {
			if !strings.Contains(out, s) {
				t.Errorf("%s: kabarnya %q, harusnya memuat %q", what, out, s)
			}
		}
	}
	step("belum ada host.json", "", only(me), accountName(me))
	if err := os.Remove(HostJSONPath()); err != nil {
		t.Fatal(err)
	}
	real := WhoInstalls
	testkit.SetVar(t, &WhoInstalls, func() InstallFacts { // password Administrator diisi di jendela UAC pengguna lain
		f := real()
		f.Session, f.Someone = Account{`PC\tamu`, testkit.SidB}, true
		return f
	})
	step("dipasang di sesi pengguna lain", "", only(testkit.SidB), testkit.SidB)
	testkit.SetVar(t, &WhoInstalls, func() InstallFacts { return InstallFacts{Someone: true, Runner: real().Runner} })
	if err := os.Remove(HostJSONPath()); err != nil {
		t.Fatal(err)
	}
	how := OwnerCmd(InstallDir(), `NAMA-PC\nama`)
	step("tidak diketahui siapa pemakainya", "", "", "belum tercatat", how)
	InstTok = "penanda"
	testkit.Printed(t, func() { err = RecordOwner("") })
	InstTok = ""
	if !errors.Is(err, errOwnerUnknown) || !strings.Contains(err.Error(), how) {
		t.Errorf("diminta dari dasbor, tapi pemiliknya tidak diketahui: %v", err)
	}
	testkit.SetVar(t, &WhoInstalls, real)
	step("dicatat belakangan", me, only(me), accountName(me))
	own := identity("pw")
	own.Owner = me
	if err := writeHostJSON(own); err != nil {
		t.Fatal(err)
	}
	full := hostFile(t)
	step("sudah punya pemilik", "", full, "tidak diubah", accountName(me))
	step("diminta, dan memang pemiliknya", me, full, "tidak diubah", accountName(me))
	step("diganti Administrator", testkit.SidB, only(testkit.SidB), "diganti", testkit.SidB)
	step("pemilik lain dipertahankan", "", only(testkit.SidB), "tidak diubah", testkit.SidB, how)
	free := blockWrites(t)
	if out := testkit.Printed(t, func() { err = RecordOwner(me) }); err == nil || out != "" || hostFile(t) != only(testkit.SidB) {
		t.Errorf("tidak bisa ditulis: %v, kabarnya %q, isinya %q", err, out, hostFile(t))
	}
	free()
	if err := writeHostJSON(identity("pw-lama")); err != nil { // identitasnya milik siapa tidak diketahui
		t.Fatal(err)
	}
	step("identitas tanpa pemilik", "", only(me), accountName(me))
	for _, body := range []string{"{", "", `{"id": "111222333", "owner": "` + testkit.SidB} { // pemiliknya tidak diketahui, dan tidak akan terbaca lagi
		if err := os.WriteFile(HostJSONPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		step(fmt.Sprintf("rusak: %q", body), "", only(me), accountName(me))
	}
	impatient(t, testkit.MustHold(t, HostJSONPath(), holdAlone), func() { err = RecordOwner(testkit.SidB) })
	if !errors.Is(err, ErrHostUnread) || hostFile(t) != only(me) {
		t.Errorf("host.json tidak kunjung dilepas: %v, isinya %q", err, hostFile(t))
	}
}

// Pengguna sesi ini dikenali dari namanya, dan dari desktop-nya bila namanya tidak bisa dicari.
func TestOwnerSession(t *testing.T) {
	me, err := winapi.ProcessSID(windows.GetCurrentProcessId())
	if err != nil || !userSID(me) || testkit.MySession(t) == 0 {
		t.Skipf("tes ini harus jalan di sesi Windows seorang pengguna: %s %v", me, err)
	}
	a, someone := mySessionUser(findUser)
	if r := RunnerAccount(); !someone || a.SID != me || !strings.EqualFold(a.Name, r.Name) || r.SID != me {
		t.Errorf("pengguna sesi ini %+v (%v), yang menjalankan tes %+v; harusnya %s", a, someone, r, me)
	}
	if got := desktopOwners(winProcesses(), 0xFFFFFF00); len(got) > 0 {
		t.Errorf("sesi yang tidak ada: %q", got)
	}
	if !explorerRuns(t) {
		t.Skip("explorer.exe tidak jalan di sesi ini")
	}
	b, someone := mySessionUser(func(string) string { return "" })
	if !someone || b != a {
		t.Errorf("namanya tidak bisa dicari: %+v (%v), harusnya %+v", b, someone, a)
	}
}

// explorerRuns: ada explorer.exe di sesi Windows tes ini.
func explorerRuns(t *testing.T) bool {
	t.Helper()
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	p := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &p); err == nil; err = windows.Process32Next(snap, &p) {
		var session uint32
		if strings.EqualFold(windows.UTF16ToString(p.ExeFile[:]), "explorer.exe") && windows.ProcessIdToSessionId(p.ProcessID, &session) == nil && session == testkit.MySession(t) {
			return true
		}
	}
	return false
}
