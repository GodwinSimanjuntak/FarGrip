package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// save menulis c utuh ke config.json uji. Program sungguhan menyimpan lewat configDisk miliknya.
func (c *Config) save() { new(configDisk).save(c) }

func fastConfig(t *testing.T) {
	old := []time.Duration{configLoadWait, configSaveWait, configHalfWait, configAgain}
	configLoadWait, configSaveWait, configHalfWait, configAgain = 300*time.Millisecond, 300*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { configLoadWait, configSaveWait, configHalfWait, configAgain = old[0], old[1], old[2], old[3] })
}

func fullConfig() Config {
	return Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: "https://hub.contoh.id", AcctEmail: acctMail,
		AcctToken: "tok", AcctKey: "kunci", WakeKeys: wolKey, Verify: "pw+ask", NoFiles: true, FileDir: `D:\Unduhan`,
		AcctLeft: []acctLeft{newLeft("https://hub.contoh.id", "tok-lalu", 5)}}
}

// Program yang jalan memegang config.json dengan cara ini (startHost).
type cfgProgram struct {
	*Config
	disk configDisk
}

func openProgram(t *testing.T) *cfgProgram {
	t.Helper()
	c := loadConfig()
	if c == nil {
		t.Fatal("config.json tidak terbaca")
	}
	return &cfgProgram{c, openedConfig(c)}
}

func (p *cfgProgram) edit(f func(c *Config)) (took bool) {
	f(p.Config)
	return p.disk.save(p.Config)
}

// flush = Host.flushCfg.
func (p *cfgProgram) flush() {
	if p.disk.pending() {
		j := p.disk.retry(p.Config)
		now, backup, err := j.run(time.Now().Add(configSaveWait), false)
		p.disk.end(j, p.Config, now, backup, err)
	}
}

// readFails membuat tiap bacaan config.json (dan cadangannya, bila both) gagal dengan galat Windows n sampai restore dipanggil.
func readFails(t *testing.T, n syscall.Errno, both bool) (restore func()) {
	var off atomic.Bool
	configRead = func(p string) ([]byte, error) {
		if name := filepath.Base(p); !off.Load() && (name == "config.json" || both && name == configBackup) {
			return nil, &fs.PathError{Op: "open", Path: p, Err: n}
		}
		return os.ReadFile(p)
	}
	t.Cleanup(func() { configRead = os.ReadFile })
	return func() { off.Store(true) }
}

// config.json yang rusak atau hilang dipulihkan dari cadangannya. Tanpa cadangan PC ini mendapat ID baru, dan itu dikabarkan.
func TestConfigDamaged(t *testing.T) {
	fastConfig(t)
	want := fullConfig()
	for name, spoil := range map[string]func([]byte) []byte{
		"kosong":    func([]byte) []byte { return nil },
		"terpotong": func(b []byte) []byte { return b[:len(b)/2] },
		"nol":       func(b []byte) []byte { return make([]byte, len(b)) },
		"bukan":     func([]byte) []byte { return []byte("<html>") },
	} {
		stayDir(t)
		want.save()
		whole, err := os.ReadFile(configPath())
		if err != nil {
			t.Fatal(err)
		}
		bad := spoil(whole)
		os.WriteFile(configPath(), bad, 0o600)
		if got := loadConfig(); !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: %+v", name, got)
		}
		if b, _ := os.ReadFile(configPath()); !bytes.Equal(b, whole) {
			t.Errorf("%s: config.json tidak dipulihkan: %q", name, b)
		}
		if b, err := os.ReadFile(configSide(configBroken)); err != nil || !bytes.Equal(b, bad) {
			t.Errorf("%s: yang rusak tidak disisihkan: %q, %v", name, b, err)
		}

		// rusak selagi programnya jalan: simpanan berikutnya memulihkannya
		p := openProgram(t)
		os.WriteFile(configPath(), bad, 0o600)
		p.edit(func(c *Config) { c.DropZone = true })
		p.flush()
		after := want
		after.DropZone = true
		if got := loadConfig(); !reflect.DeepEqual(*got, after) || !reflect.DeepEqual(*p.Config, after) {
			t.Errorf("%s: disimpan sesudah rusak: %+v, memori %+v", name, got, p.Config)
		}

		os.WriteFile(configPath(), bad, 0o600)
		os.Remove(configSide(configBackup))
		got := loadConfig()
		if got.ID == want.ID || !idRe.MatchString(got.ID) || got.NewIDAt == 0 {
			t.Errorf("%s, tanpa cadangan: %+v", name, got)
		}
		if again := loadConfig(); !reflect.DeepEqual(again, got) {
			t.Errorf("%s, tanpa cadangan, dibuka lagi: %+v", name, again)
		}
	}

	stayDir(t)
	want.save()
	os.Remove(configPath())
	if got := loadConfig(); !reflect.DeepEqual(*got, want) {
		t.Errorf("hilang: %+v", got)
	}
}

// PC yang belum punya config, dan berkas dari versi lama: tidak ada yang dikabarkan, dan cadangannya langsung ada.
func TestConfigFirstRun(t *testing.T) {
	fastConfig(t)
	stayDir(t)
	c := loadConfig()
	if !idRe.MatchString(c.ID) || len(c.Key) < 16 || c.Password == "" || c.NewIDAt != 0 {
		t.Fatalf("PC baru: %+v", c)
	}
	if again := loadConfig(); !reflect.DeepEqual(again, c) {
		t.Fatalf("dibuka lagi: %+v", again)
	}

	stayDir(t)
	os.MkdirAll(filepath.Dir(configPath()), 0o700)
	old := []byte(`{"id":"` + testHostID + `","password":"pw","key":"` + strings.Repeat("k", 32) + `","unattended":true,"closeQuit":"ya"}`)
	os.WriteFile(configPath(), old, 0o600)
	c = loadConfig()
	if want := (Config{ID: testHostID, Password: "pw", Key: strings.Repeat("k", 32)}); !reflect.DeepEqual(*c, want) {
		t.Fatalf("versi lama: %+v", c)
	}
	if b, _ := os.ReadFile(configPath()); !bytes.Equal(b, old) {
		t.Fatalf("versi lama ditulis ulang hanya karena dibuka: %s", b)
	}
	os.WriteFile(configPath(), nil, 0o600)
	if c = loadConfig(); c.ID != testHostID || c.Password != "pw" {
		t.Fatalf("versi lama, lalu rusak: %+v", c)
	}
}

// Berkas yang ditahan dicoba lagi, lalu cadangannya dipakai tanpa menyentuh berkas itu; tanpa cadangan programnya menunggu. Begitu juga
// disk jaringan yang tidak terjangkau (53), yang menurut Go "tidak ada". Kuncian sungguhan: TestHeadlessHostHeldConfig.
func TestConfigHeld(t *testing.T) {
	fastConfig(t)
	for _, n := range []syscall.Errno{32, 33, 53} {
		stayDir(t)
		want := fullConfig()
		want.save()
		time.AfterFunc(100*time.Millisecond, readFails(t, n, false))
		if got := loadConfig(); !reflect.DeepEqual(*got, want) {
			t.Fatalf("%d: dilepas sebentar kemudian: %+v", n, got)
		}

		release := readFails(t, n, false)
		p := openProgram(t)
		if !reflect.DeepEqual(*p.Config, want) {
			t.Fatalf("%d: dari cadangan: %+v", n, p.Config)
		}
		p.edit(func(c *Config) { c.Password = "rahasia2" })
		if p.flush(); !p.disk.pending() || p.Password != "rahasia2" {
			t.Fatalf("%d: selagi ditahan: %+v", n, p)
		}
		release()
		p.flush()
		want.Password = "rahasia2"
		if got := loadConfig(); p.disk.pending() || !reflect.DeepEqual(*got, want) {
			t.Fatalf("%d: sesudah dilepas: %+v", n, got)
		}

		release = readFails(t, n, true)
		told := make(chan string, 9)
		configStuck = func(text string) { told <- text }
		got := make(chan *Config, 1)
		go func() { got <- loadConfig() }()
		if text := <-told; !strings.Contains(text, configPath()) || !strings.Contains(text, n.Error()) {
			t.Errorf("%d: kabarnya tanpa nama berkas atau galatnya: %s", n, text)
		}
		select {
		case c := <-got:
			t.Fatalf("%d: jalan dengan identitas lain: %+v", n, c)
		case <-time.After(100 * time.Millisecond):
		}
		release()
		if c := <-got; !reflect.DeepEqual(*c, want) || len(told) != 0 {
			t.Fatalf("%d: sesudah menunggu: %+v, dikabari %d kali lagi", n, c, len(told))
		}
		configStuck = nil
	}
}

// Berkas yang ditolak Windows (akses ditolak, sumber daya habis) bisa saja utuh: tidak satu pun disentuh. Cadangan yang terbaca dipakai,
// dan begitu config.json terbaca isinya yang berlaku, kecuali yang diubah program ini. Tanpa cadangan programnya menunggu.
func TestConfigDenied(t *testing.T) {
	fastConfig(t)
	files := func() (all string) {
		list, _ := filepath.Glob(configSide("config*.json*"))
		for _, p := range list {
			b, _ := os.ReadFile(p)
			all += p + string(b)
		}
		return all
	}
	for _, n := range []syscall.Errno{5, 1450} {
		stayDir(t)
		want := fullConfig()
		want.save()
		newer := want // cadangannya tertinggal
		newer.Password, newer.Turn, newer.CloseQuit = "rahasia2", "turn:berkas", true
		os.WriteFile(configPath(), configJSON(newer), 0o600)
		before := files()
		release := readFails(t, n, false)
		p := openProgram(t)
		if !reflect.DeepEqual(*p.Config, want) {
			t.Errorf("%d: dari cadangan: %+v", n, p.Config)
		}
		p.edit(func(c *Config) { c.KeepAwake, c.Turn = true, "turn:sendiri" })
		if p.flush(); !p.disk.pending() || files() != before {
			t.Errorf("%d: selagi ditolak: tertunda %v, berkas %s", n, p.disk.pending(), files())
		}
		release()
		p.flush()
		newer.KeepAwake, newer.Turn = true, "turn:sendiri"
		if got := loadConfig(); !reflect.DeepEqual(*got, newer) || !reflect.DeepEqual(*p.Config, newer) || p.disk.pending() {
			t.Errorf("%d: sesudah terbaca: berkas %+v, memori %+v", n, got, p.Config)
		}

		before = files()
		release = readFails(t, n, true)
		got := make(chan *Config, 1)
		go func() { got <- loadConfig() }()
		select {
		case c := <-got:
			t.Fatalf("%d: tidak menunggu: %+v", n, c)
		case <-time.After(time.Second):
		}
		release()
		if c := <-got; !reflect.DeepEqual(*c, newer) || files() != before {
			t.Errorf("%d: sesudah menunggu: %+v, berkas %s", n, c, files())
		}
	}

	// disknya kehilangan isinya: seperti berkas yang rusak
	for _, n := range []syscall.Errno{23, 1392} {
		stayDir(t)
		want := fullConfig()
		want.save()
		whole, _ := os.ReadFile(configPath())
		for _, backup := range []bool{true, false} {
			if !backup {
				os.Remove(configSide(configBackup))
			}
			os.Remove(configSide(configBroken))
			release := readFails(t, n, false)
			got := loadConfig()
			release()
			if same := reflect.DeepEqual(*got, want); same != backup || (got.NewIDAt == 0) != backup || (got.ID == want.ID) != backup {
				t.Errorf("%d, cadangan %v: %+v", n, backup, got)
			}
			if b, _ := os.ReadFile(configSide(configBroken)); !bytes.Equal(b, whole) {
				t.Errorf("%d, cadangan %v: tidak disisihkan: %q", n, backup, b)
			}
			if again := loadConfig(); !reflect.DeepEqual(again, got) {
				t.Errorf("%d, cadangan %v, dibuka lagi: %+v", n, backup, again)
			}
		}
	}
}

// Host tanpa jendela yang mulai dari cadangan tidak menimpa password yang sementara itu diganti di aplikasi. Perubahannya yang
// lain, dan perubahannya sendiri bila config.json tidak disentuh siapa pun, tetap tersimpan.
func TestConfigBackupLosesToApp(t *testing.T) {
	fastConfig(t)
	for _, touched := range []bool{true, false} {
		stayDir(t)
		first := fullConfig()
		first.save()
		app := openProgram(t)
		release := readFails(t, 5, false)
		host := openProgram(t)
		host.edit(func(c *Config) { c.Password, c.KeepAwake = "pw-acak", true })
		release()
		want := first
		want.Password, want.KeepAwake = "pw-acak", true
		if touched {
			app.edit(func(c *Config) { c.Password = "pw-pengguna-baru" })
			want.Password = "pw-pengguna-baru"
		}
		host.flush()
		if got := loadConfig(); !reflect.DeepEqual(*got, want) || !reflect.DeepEqual(*host.Config, want) || host.disk.pending() {
			t.Errorf("diubah aplikasi %v: berkas %+v, memori %+v", touched, got, host.Config)
		}
	}
}

// Password acak yang dibuat host tanpa jendela saat mulai (-new-password) kalah dari yang diketik di aplikasi selagi config.json belum
// terbaca, siapa pun yang lebih dulu sampai ke berkasnya. Kalau berkasnya terbaca, password acak itu berlaku seperti biasa.
func TestConfigInventedPassword(t *testing.T) {
	fastConfig(t)
	invent := func(p *cfgProgram) {
		p.Password = "pw-acak"
		p.disk.invented(p.Config)
		p.edit(func(*Config) {})
	}
	for _, order := range []string{"host app", "app host", "host app host", "app host app"} {
		stayDir(t)
		first := fullConfig()
		first.save()
		release := readFails(t, 5, false)
		app, host := openProgram(t), openProgram(t)
		invent(host)
		app.edit(func(c *Config) { c.Password = "pw-pemilik" })
		release()
		for _, who := range strings.Fields(order) {
			map[string]*cfgProgram{"app": app, "host": host}[who].flush()
		}
		if got := loadConfig().Password; got != "pw-pemilik" {
			t.Errorf("%s: password di berkas %q", order, got)
		}
	}
	stayDir(t)
	first := fullConfig()
	first.save()
	if invent(openProgram(t)); loadConfig().Password != "pw-acak" {
		t.Errorf("-new-password tidak tersimpan: %q", loadConfig().Password)
	}
}

// Dasbor dikabari bila sebuah perubahan sudah semenit hanya ada di memori, sampai ia tersimpan.
func TestConfigUnsaved(t *testing.T) {
	fastConfig(t)
	stayDir(t)
	first := fullConfig()
	first.save()
	release := readFails(t, 5, false)
	p := openProgram(t)
	soon, late := time.Now().Add(30*time.Second), time.Now().Add(2*time.Minute)
	if p.disk.unsaved(late) {
		t.Error("tanpa perubahan apa pun")
	}
	p.edit(func(c *Config) { c.Password = "rahasia2" })
	p.flush() // percobaan berikutnya tidak memulai hitungannya lagi
	if p.disk.unsaved(soon) || !p.disk.unsaved(late) {
		t.Errorf("tertunda: 30 detik %v, 2 menit %v", p.disk.unsaved(soon), p.disk.unsaved(late))
	}
	release()
	if p.flush(); p.disk.unsaved(late) {
		t.Error("sesudah tersimpan")
	}
}

// Aplikasi mengambil yang disimpan program lain tanpa harus menyimpan apa pun (syncConfig); perubahannya sendiri yang tertunda tetap.
func TestConfigAdopt(t *testing.T) {
	stayDir(t)
	first := fullConfig()
	first.save()
	app, host := openProgram(t), openProgram(t)
	readFails(t, 32, false)
	app.edit(func(c *Config) { c.Turn = "turn:aplikasi" })
	configRead = os.ReadFile
	host.edit(func(c *Config) { c.setHub("https://lain.contoh.id", ""); c.Password = "pw-sesi" })
	if !app.disk.adopt(app.Config, *loadConfig()) || app.Hub != host.Hub || app.AcctHub != host.AcctHub || app.Password != "pw-sesi" || app.Turn != "turn:aplikasi" {
		t.Fatalf("aplikasi: %+v", app.Config)
	}
	if app.disk.adopt(app.Config, *loadConfig()) || !app.disk.pending() {
		t.Fatal("isi yang sama dianggap baru, atau yang tertunda dilupakan")
	}
	app.flush()
	if got := loadConfig(); got.Turn != "turn:aplikasi" || got.Password != "pw-sesi" || got.Hub != host.Hub {
		t.Fatalf("sesudah yang tertunda tersimpan: %+v", got)
	}
	other := *loadConfig()
	other.ID, other.Password = "987654321", "pw-lain"
	if app.disk.adopt(app.Config, other) || app.Password != "pw-sesi" {
		t.Fatal("mengambil pengaturan identitas lain")
	}
}

// Menyimpan selagi berkasnya ditahan tidak menahan pemanggilnya (Host.mu), dan yang diteruskan belakangan tidak menimpa yang sementara
// itu disimpan program lain.
func TestConfigLateSave(t *testing.T) {
	stayDir(t)
	first := fullConfig()
	first.save()
	app, host := openProgram(t), openProgram(t)
	release := readFails(t, 32, false)
	start := time.Now()
	host.edit(func(c *Config) { c.Password, c.KeepAwake = "pw-sesi", true })
	if d := time.Since(start); d > time.Second || !host.disk.pending() {
		t.Fatalf("menyimpan selagi ditahan: %v, tertunda %v", d, host.disk.pending())
	}
	release()
	app.edit(func(c *Config) { c.Password = "pw-pengguna" })
	want := first
	want.Password, want.KeepAwake = "pw-pengguna", true
	host.flush()
	if got := loadConfig(); !reflect.DeepEqual(*got, want) || !reflect.DeepEqual(*host.Config, want) || host.disk.pending() {
		t.Fatalf("berkas %+v, memori %+v", got, host.Config)
	}

	// simpanan berikutnya juga membawa yang tertunda; yang diubah sekarang tetap berlaku
	readFails(t, 32, false)
	host.edit(func(c *Config) { c.Password, c.Turn = "pw-sesi-2", "turn:lama" })
	configRead = os.ReadFile
	app.edit(func(c *Config) { c.Password, c.Turn = "pw-pengguna-2", "turn:aplikasi" })
	host.edit(func(c *Config) { c.Turn = "turn:baru" })
	if got := loadConfig(); got.Password != "pw-pengguna-2" || got.Turn != "turn:baru" || host.disk.pending() {
		t.Fatalf("simpanan berikutnya: %+v", got)
	}

	// perubahan selagi penyimpanan yang tertunda sedang ditulis tidak hilang
	readFails(t, 32, false)
	host.edit(func(c *Config) { c.Turn = "turn:1" })
	configRead = os.ReadFile
	j := host.disk.retry(host.Config)
	now, backup, err := j.run(time.Now().Add(configSaveWait), false)
	host.FileDir = `E:\`
	host.disk.end(j, host.Config, now, backup, err)
	if host.FileDir != `E:\` || host.Turn != "turn:1" || !host.disk.pending() {
		t.Fatalf("%+v, tertunda %v", host.Config, host.disk.pending())
	}
	host.disk.save(host.Config)
	if got := loadConfig(); got.FileDir != `E:\` || got.Turn != "turn:1" || got.Password != "pw-pengguna-2" {
		t.Fatalf("%+v", got)
	}
}

// Password kosong di berkas tidak diambil: PC ini akan menerima siapa pun.
func TestConfigEmptyPassword(t *testing.T) {
	stayDir(t)
	c := fullConfig()
	c.save()
	p := openProgram(t)
	c.Password = ""
	os.WriteFile(configPath(), configJSON(c), 0o600)
	p.edit(func(c *Config) { c.KeepAwake = true })
	if got := loadConfig(); p.Password != "rahasia1" || got.Password != "rahasia1" {
		t.Fatalf("memori %q, berkas %q", p.Password, got.Password)
	}
}

// Host tanpa jendela tahu aplikasi dengan config.json yang sama sedang jalan, sampai aplikasi itu berhenti.
func TestAppRunning(t *testing.T) {
	stayDir(t)
	os.MkdirAll(filepath.Dir(configPath()), 0o700)
	if appRunning() {
		t.Fatal("belum ada aplikasi")
	}
	if !holdAppLock(time.Second) || !appRunning() || !appRunning() {
		t.Fatal("aplikasinya tidak terlihat")
	}
	if appLock(); appRunning() {
		t.Fatal("aplikasinya sudah berhenti")
	}
}

// Aplikasi menyimpan akun, verifikasi, dan pengaturan lain selagi "FarGrip.exe host" jalan, lalu host itu mengganti password
// sesudah sesi terakhir dan membuang pesan keluar yang sudah sampai: tidak ada yang hilang, dan yang disinkronkan ke layanan
// isi berkasnya. Begitu juga sebaliknya.
func TestConfigTwoPrograms(t *testing.T) {
	fastConfig(t)
	stayDir(t)
	first := fullConfig()
	first.AcctEmail, first.AcctToken, first.AcctKey, first.WakeKeys, first.Verify = "", "", "", "", ""
	first.save()
	app, host := openProgram(t), openProgram(t)
	sent := make(chan Config, 9)
	onConfigSaved = func(c *Config) { sent <- *c }
	t.Cleanup(func() { onConfigSaved = nil })

	later := newLeft("https://hub.contoh.id", "tok-nanti", 9)
	app.edit(func(c *Config) { c.setAcct(acctSess{acctMail, "tok-2", "kunci-2"}); c.WakeKeys = wolKey })
	app.edit(func(c *Config) { c.Verify, c.NoRemote = "acct", true })
	app.edit(func(c *Config) { c.AcctLeft = addLeft(c.AcctLeft, later) })
	app.edit(func(c *Config) { c.Password = "pw-aplikasi" })
	want := *app.Config
	for range 4 {
		<-sent
	}
	check := func(when string, p *cfgProgram) {
		t.Helper()
		if got := loadConfig(); !reflect.DeepEqual(*got, want) || !reflect.DeepEqual(*p.Config, want) {
			t.Fatalf("%s:\nberkas   %+v\nmemori   %+v\nharusnya %+v", when, *got, *p.Config, want)
		}
		if s := <-sent; !reflect.DeepEqual(s, want) {
			t.Fatalf("%s: disinkronkan %+v", when, s)
		}
	}

	// urutannya: pesan keluar dulu, supaya password aplikasi yang harus bertahan
	want.AcctLeft = []acctLeft{later}
	if !host.edit(func(c *Config) { c.AcctLeft = dropLeft(c.AcctLeft, first.AcctLeft[0]) }) {
		t.Fatal("host tidak diberi tahu bahwa pengaturannya berubah")
	}
	check("pesan keluar sampai", host)
	want.Password = "pw-sesi"
	host.edit(func(c *Config) { c.Password = "pw-sesi" })
	check("password baru sesudah sesi", host)

	if v := app.disk.view(*app.Config, *loadConfig(), nil); v.Password != "pw-sesi" {
		t.Fatalf("sinkron berkala aplikasi menghidupkan lagi password %q", v.Password)
	}
	want.KeepAwake = true
	app.edit(func(c *Config) { c.KeepAwake = true })
	check("aplikasi menyimpan lagi", app)
}

// Akun yang dihapus satu program hanya hilang bila di berkasnya masih akun itu.
func TestConfigMergeAccount(t *testing.T) {
	base := fullConfig()
	out := base
	out.setAcct(acctSess{})
	revoked := out
	revoked.StayHub = true
	newer := base
	newer.setAcct(acctSess{acctMail, "tok-2", "kunci-2"})
	moved := base
	moved.setHub("https://lain.contoh.id", "https://bawaan.contoh.id")
	gone := out
	gone.Hub = moved.Hub
	keys := base
	keys.WakeKeys = wolKeyAlien
	both := base
	both.WakeKeys = wolKeyAlien + " " + wolKey
	for name, tc := range map[string]struct {
		mine, file, want Config
		revoked          string
	}{
		"dicabut":                       {revoked, base, revoked, "tok"},
		"dicabut, sudah masuk lagi":     {revoked, newer, newer, "tok"},
		"masuk lagi, berkasnya dicabut": {newer, revoked, newer, ""},
		"dicabut, sudah Keluar":         {revoked, out, out, "tok"},
		"Keluar, sudah dicabut":         {out, revoked, out, ""},
		"tidak menyentuh akun":          {base, revoked, revoked, ""},
		"kunci bangun":                  {base, keys, both, ""},
		// akun dan alamat hub dari sisi yang sama
		"masuk di hub lama, alamatnya diganti": {newer, moved, newer, ""},
		"dicabut di hub lama, sudah pindah":    {revoked, moved, moved, "tok"},
		"pindah hub, berkasnya masuk lagi":     {moved, newer, newer, ""},
		"pindah hub, berkasnya dicabut":        {moved, revoked, gone, ""},
		"Keluar, alamatnya sudah diganti -hub": {out, moved, gone, ""},
		"pindah hub":                           {moved, base, moved, ""},
	} {
		if got := mergeConfig(base, tc.mine, tc.file, nil, tc.revoked); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n%+v\nharusnya\n%+v", name, got, tc.want)
		}
	}
}

// Tiap isian Config ikut tersimpan: yang diubah di sini sampai ke berkas, dan yang diubah program lain diambil.
func TestConfigMergeEveryField(t *testing.T) {
	typ := reflect.TypeFor[Config]()
	for i := range typ.NumField() {
		var base, other Config
		base.AcctToken, base.AcctKey = "tok", "kunci" // AcctHub dan WakeKeys hanya ada bersama akun
		other = base
		name := typ.Field(i).Name
		switch f := reflect.ValueOf(&other).Elem().Field(i); {
		case name == "ID" || name == "Key":
			continue
		case name == "WakeKeys":
			f.SetString(wolKey)
		case name == "AcctLeft":
			f.Set(reflect.ValueOf([]acctLeft{newLeft("h", "t", 1)}))
		case f.Kind() == reflect.String:
			f.SetString("lain")
		case f.Kind() == reflect.Bool:
			f.SetBool(true)
		default:
			f.SetInt(7)
		}
		if got := mergeConfig(base, other, base, nil, ""); !reflect.DeepEqual(got, other) {
			t.Errorf("%s: perubahan sendiri: %+v", name, got)
		}
		c := base
		if got := mergeConfig(base, base, other, nil, ""); !reflect.DeepEqual(got, other) || !c.take(got) || !reflect.DeepEqual(c, other) {
			t.Errorf("%s: perubahan program lain: %+v, %+v", name, got, c)
		}
	}
}

// Dua program yang menyimpan bersamaan tidak saling menghilangkan perubahan, dan config.json tidak pernah terbaca sebagian.
func TestConfigConcurrentSaves(t *testing.T) {
	stayDir(t)
	c := fullConfig()
	c.AcctLeft = nil
	c.save()
	a, b := openProgram(t), openProgram(t)
	done := make(chan bool, 2)
	for i, p := range []*cfgProgram{a, b} {
		go func() {
			for n := range 25 {
				if i == 0 {
					p.edit(func(c *Config) { c.Turn = fmt.Sprint("turn:", n) })
				} else {
					p.edit(func(c *Config) { c.Password = fmt.Sprint("pw-", n) })
				}
			}
			for n := 0; p.disk.pending() && n < 10; n++ {
				p.flush()
			}
			done <- true
		}()
	}
	for left := 2; left > 0; {
		select {
		case <-done:
			left--
		default:
			if raw, err := os.ReadFile(configPath()); err == nil && !json.Valid(raw) {
				t.Fatalf("terbaca sebagian: %q", raw)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if got := loadConfig(); got.Turn != "turn:24" || got.Password != "pw-24" || got.AcctToken != "tok" {
		t.Fatalf("%+v", got)
	}
}
