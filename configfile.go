package main

// config.json di disk. Berkas ini dipakai bersama aplikasi dan "FarGrip.exe host" di PC yang sama, dan isinya identitas PC ini:
// kalau hilang, PC ini berganti ID, keluar dari akunnya, dan tidak terjangkau dari jauh sampai ada orang di depannya.
//
//   - Berkasnya diganti sekaligus dengan isi yang sudah sampai ke disk (putFile), jadi listrik mati atau disk penuh meninggalkan
//     isi lama atau isi baru, tidak pernah berkas kosong atau terpotong.
//   - Isi terakhir yang baik juga ada di configBackup. config.json yang rusak disisihkan (configBroken) dan dipulihkan dari sana.
//     Identitas baru hanya dibuat bila keduanya tidak ada atau rusak, tidak pernah karena Windows belum bisa membukanya (configHeld).
//     Selama itu tidak ada berkas yang disentuh, dan yang disimpan menunggu.
//   - Tiap program hanya menulis isian yang memang diubahnya di atas isi berkas saat itu (configDisk.save), bergiliran (lockConfig).
//
// Host SYSTEM tidak memakai semua ini: pengaturannya dari host.json (configPathOverride).

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"time"
)

// Di samping config.json.
const (
	configBackup = "config-cadangan.json" // isi config.json terakhir yang baik
	configBroken = "config-rusak.json"    // config.json rusak yang terakhir disisihkan
	configLock   = "config.lock"          // giliran menulis; isinya kosong
	configApp    = "aplikasi.lock"        // dipegang aplikasi selama jalan (holdAppLock); isinya kosong
)

// Var karena tes memendekkannya.
var (
	configLoadWait  = 5 * time.Second        // saat mulai: berkas yang dikunci program lain, mis. antivirus
	configSaveWait  = 2 * time.Second        // menyimpan di luar Host.mu (configJob.run); cukup singkat untuk saat keluar
	configShortWait = 200 * time.Millisecond // menyimpan selagi Host.mu dipegang; yang gagal diteruskan syncLoop
	configHalfWait  = time.Second            // isi yang terpotong bisa sedang ditulis aplikasi versi lama
	configAgain     = time.Second            // jeda loadConfig selagi berkasnya tidak bisa dibaca
)

var (
	errConfigBad  = errors.New("rusak")
	errConfigNoID = errors.New("tidak berisi ID dan kunci PC ini")
)

// configStuck (aplikasi) menampilkan ke orang di PC ini bahwa FarGrip masih menunggu config.json; tidak boleh menunggu jawabannya.
var configStuck func(text string)

// configRead = os.ReadFile; diganti tes untuk galat yang hanya ada di Windows.
var configRead = os.ReadFile

func configSide(name string) string { return filepath.Join(filepath.Dir(configPath()), name) }

// configMissing: berkasnya memang tidak ada. Go menganggap server jaringan yang tidak terjangkau (53) juga begitu, padahal di sana
// bisa ada identitas PC ini.
func configMissing(err error) bool {
	var n syscall.Errno
	if !errors.As(err, &n) {
		return errors.Is(err, fs.ErrNotExist)
	}
	var at *fs.PathError
	if n == 3 && errors.As(err, &at) { // ERROR_PATH_NOT_FOUND: foldernya belum ada, atau drive jaringannya belum tersambung
		if vol := filepath.VolumeName(at.Path); vol != "" {
			_, err := os.Stat(vol + `\`)
			return err == nil
		}
	}
	return n == 2 || n == 3
}

// configHeld: berkasnya ada, tapi Windows belum bisa memberikan isinya, apa pun sebabnya: ditahan program lain, akses ditolak, disk
// jaringannya tidak terjangkau. Isinya bisa saja utuh, jadi berkas itu ditunggu, tidak disentuh.
func configHeld(err error) bool {
	return err != nil && !configMissing(err) && !errors.Is(err, errConfigBad) && !errors.Is(err, errConfigNoID)
}

// configGone: disknya sudah kehilangan isinya (ERROR_CRC, ERROR_FILE_CORRUPT, ERROR_DISK_CORRUPT), jadi menunggu tidak menolong.
func configGone(err error) bool {
	var n syscall.Errno
	return errors.As(err, &n) && (n == 23 || n == 1392 || n == 1393)
}

// readUsable membaca berkas config di path dan mencoba lagi sampai until. Galatnya: configMissing, configHeld, errConfigNoID (JSON
// utuh tanpa ID atau kuncinya; isian lainnya tetap dikembalikan), atau errConfigBad.
func readUsable(path string, until time.Time) (c Config, err error) {
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		late := !time.Now().Before(until)
		raw, err := configRead(path)
		if err == nil {
			c = Config{}
			err = json.Unmarshal(raw, &c)
			var kind *json.UnmarshalTypeError
			if err == nil || errors.As(err, &kind) { // satu isian berbentuk lain: sisanya tetap dipakai
				if !idRe.MatchString(c.ID) || len(c.Key) < 16 {
					return c, fmt.Errorf("%s %w", path, errConfigNoID)
				}
				return c, nil
			}
			if late || time.Since(start) >= configHalfWait {
				return Config{}, fmt.Errorf("%s %w (%d byte): %v", path, errConfigBad, len(raw), err)
			}
			continue
		}
		if late && configGone(err) {
			err = fmt.Errorf("%s %w: %w", path, errConfigBad, err)
		}
		if late || configMissing(err) {
			return Config{}, err
		}
	}
}

// putFile mengganti seluruh isi path dengan b sekaligus, sesudah b sampai ke disk. Berkas yang sedang dibuka program lain dicoba lagi
// sampai until.
func putFile(path string, b []byte, until time.Time) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return nil
	}
	tmp := path + ".tmp"
	for ; ; time.Sleep(20 * time.Millisecond) {
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err == nil {
			_, err = f.Write(b)
			err = errors.Join(err, f.Sync(), f.Close())
			if err == nil {
				err = os.Rename(tmp, path)
			}
			if err != nil {
				os.Remove(tmp) // isinya password dan kunci PC ini: jangan tertinggal
			}
		}
		if err == nil || !time.Now().Before(until) {
			return err
		}
	}
}

func configJSON(c Config) []byte {
	b, _ := json.MarshalIndent(c, "", "  ")
	return b
}

// writeConfig menulis c ke config.json, lalu ke cadangannya. err = config.json belum berubah; cadangan yang gagal ditulis hanya
// dilaporkan lewat backup.
func writeConfig(c Config, until time.Time) (backup, err error) {
	b := configJSON(c)
	if err := putFile(configPath(), b, until); err != nil {
		return nil, err
	}
	return putFile(configSide(configBackup), b, until), nil
}

// setAsideConfig menyisihkan config.json yang rusak.
func setAsideConfig(why error) {
	log.Printf("%v; disisihkan sebagai %s", why, configBroken)
	if err := os.Rename(configPath(), configSide(configBroken)); err != nil {
		log.Printf("config.json yang rusak tidak bisa disisihkan: %v", err)
	}
}

// lockConfig menunggu giliran menulis sampai until. Proses yang mati melepas gilirannya sendiri. Berkas giliran yang tidak bisa dipakai
// karena sebab lain tidak menghalangi penyimpanan.
func lockConfig(until time.Time) (unlock func(), err error) {
	os.MkdirAll(filepath.Dir(configPath()), 0o700)
	for ; ; time.Sleep(20 * time.Millisecond) {
		if unlock, err = tryLockFile(configSide(configLock)); err == nil {
			return unlock, nil
		}
		if !time.Now().Before(until) {
			if lockBusy(err) {
				return nil, fmt.Errorf("menunggu giliran: %w", err)
			}
			logRare("giliran menulis config.json tidak bisa dipakai: %v", err)
			return func() {}, nil
		}
	}
}

// appLock = pegangan holdAppLock, sampai prosesnya berakhir.
var appLock func()

// holdAppLock dipanggil aplikasi saat mulai: "FarGrip.exe host" dengan config.json yang sama, jadi ID yang sama, lalu menyerahkan hub
// publik kepadanya (runHubLoop). Dua program dengan satu ID saling menggantikan di hub tiap beberapa detik. Diulang karena host itu
// memeriksanya dengan mencoba memegangnya sebentar.
func holdAppLock(wait time.Duration) bool {
	for end := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		unlock, err := tryLockFile(configSide(configApp))
		if err == nil {
			appLock = unlock
			return true
		}
		if !time.Now().Before(end) {
			log.Printf("host tanpa jendela di PC ini tidak akan tahu bahwa aplikasinya jalan: %v", err)
			return false
		}
	}
}

// appRunning: aplikasi dengan config.json yang sama sedang jalan.
func appRunning() bool {
	if _, err := os.Stat(configSide(configApp)); err != nil {
		return false
	}
	unlock, err := tryLockFile(configSide(configApp))
	if err == nil {
		unlock()
	}
	return err != nil && lockBusy(err)
}

// loadConfig membaca pengaturan PC ini saat program dimulai, dan membuat identitas baru di PC yang belum punya. Selama berkasnya belum
// bisa dibaca dan tidak ada cadangan yang bisa dipakai, ia menunggu, seperti waitHostJSON: programnya tidak boleh jalan dengan
// identitas lain, dan kalau berhenti, PC ini tidak bisa diremote sampai ada orang yang membukanya lagi.
func loadConfig() *Config {
	for first := true; ; first = false {
		c, err := openConfig()
		if err == nil {
			return c
		}
		if first {
			text := configWaitText(err)
			log.Print(text)
			if configStuck != nil {
				configStuck(text)
			}
		}
		time.Sleep(configAgain)
	}
}

func configWaitText(err error) string {
	return lt("FarGrip belum bisa dibuka, karena Windows belum bisa membaca pengaturan PC ini. FarGrip terbuka sendiri begitu salah satu berkas di bawah ini bisa dibaca. "+
		"Kalau masih begini setelah PC dimulai ulang, periksa izin berkasnya. Selama menunggu, PC ini mungkin masih bisa diremote lewat layanan FarGrip.",
		"FarGrip can't open yet, because Windows can't read this PC's settings. It opens by itself as soon as one of the files below can be read. "+
			"If this doesn't change after you restart the PC, check the permissions of those files. Meanwhile, this PC may still be controlled through the FarGrip service.") + "\n\n" + err.Error()
}

// openConfig = satu percobaan loadConfig. Galat: lihat di sana.
func openConfig() (*Config, error) {
	until := time.Now().Add(configLoadWait)
	write := configPathOverride == ""
	if write {
		if unlock, err := lockConfig(until); err == nil {
			defer unlock()
		} else {
			log.Printf("config.json: %v", err)
		}
	}
	c, err := readUsable(configPath(), until)
	lost := errors.Is(err, errConfigBad)
	if err != nil {
		b, berr := readUsable(configSide(configBackup), until)
		switch {
		case berr == nil:
			log.Printf("config.json tidak bisa dipakai (%v): ID, password, akun, dan pengaturan diambil dari %s", err, configBackup)
			c, lost = b, false
		case configHeld(err) || configHeld(berr):
			return nil, errors.Join(err, berr)
		}
		lost = lost || errors.Is(berr, errConfigBad)
		if write && (errors.Is(err, errConfigBad) || errors.Is(err, errConfigNoID) && berr == nil) {
			setAsideConfig(err)
		}
	}
	held := configHeld(err) // dipakai dari cadangan; kedua berkasnya tidak disentuh
	changed := err != nil
	if !idRe.MatchString(c.ID) {
		lost = lost || c.ID != ""
		c.ID = randDigits(9)
		if lost {
			c.NewIDAt = time.Now().Unix()
			log.Printf("ID PC ini berganti menjadi %s: config.json tidak bisa dipakai (%v) dan tidak ada cadangan yang bisa dipakai", formatID(c.ID), err)
		}
	}
	if c.Password == "" {
		c.Password = randPassword(8)
		changed = true
	}
	if len(c.Key) < 16 {
		k := make([]byte, 16)
		rand.Read(k)
		c.Key = hex.EncodeToString(k)
	}
	if left, conv := settleLeft(c.AcctLeft); conv {
		c.AcctLeft, changed = left, true
	}
	if held {
		fromBackup = &c
	}
	if !write || held {
		return &c, nil
	}
	until = time.Now().Add(configSaveWait)
	if changed {
		if err := putFile(configPath(), configJSON(c), until); err != nil {
			log.Printf("gagal simpan config: %v", err)
		}
	}
	if err := putFile(configSide(configBackup), configJSON(c), until); err != nil { // juga berkas dari versi yang belum punya cadangan
		log.Printf("cadangan config.json tidak bisa ditulis: %v", err)
	}
	return &c, nil
}

// configDisk = config.json seperti yang terakhir diketahui satu program, untuk menulis hanya isian yang diubah program itu.
// Dijaga penguncian yang sama dengan Config-nya (Host.mu).
type configDisk struct {
	base *Config // nil = belum diketahui: save menulis semuanya
	late *Config // Config saat penyimpanan terakhir gagal; nil = semuanya sudah sampai ke berkas

	guess   bool      // base dari cadangan, karena config.json belum bisa dibaca: bedanya dari berkas itu bukan perubahan program lain
	seen    fileMark  // config.json saat itu; berkas yang sudah lain sejak itu diubah program lain
	failAt  time.Time // sejak kapan ada perubahan yang tidak bisa ditulis ke config.json; nol = tidak ada
	revoked string    // token yang terakhir ditolak hub (acctLocal.drop): akunnya hilang bukan karena Keluar
}

// fileMark = ciri isi sebuah berkas tanpa membacanya; nol = tidak diketahui.
type fileMark struct {
	at   time.Time
	size int64
}

func markFile(path string) fileMark {
	st, err := os.Stat(path)
	if err != nil {
		return fileMark{}
	}
	return fileMark{st.ModTime(), st.Size()}
}

// fromBackup = hasil openConfig yang terakhir diambil dari cadangan selagi config.json belum bisa dibaca.
var fromBackup *Config

// openedConfig dipanggil sesudah loadConfig, sebelum c diubah.
func openedConfig(c *Config) configDisk {
	base := *c
	d := configDisk{base: &base, guess: c == fromBackup}
	if d.guess {
		d.seen = markFile(configPath())
	}
	return d
}

// invented: password c baru saja dibuat program ini sendiri. Selagi jalan dari cadangan itu bukan perubahan, jadi password yang
// diketik pemiliknya di program lain tetap menang begitu config.json terbaca lagi.
func (d *configDisk) invented(c *Config) {
	if d.guess {
		d.base.Password = c.Password
	}
}

// old = perubahan yang kalah oleh isi berkasnya (late di mergeConfig).
func (d *configDisk) old(late *Config) *Config {
	return configJob{late: late, guess: d.guess, seen: d.seen}.old()
}

// unsaved: sudah lebih dari semenit ada perubahan yang hanya ada di memori, jadi hilang bila program ini ditutup.
func (d *configDisk) unsaved(now time.Time) bool {
	return !d.failAt.IsZero() && now.Sub(d.failAt) > time.Minute
}

// configJob = satu penyimpanan. Isinya salinan, jadi run boleh dijalankan tanpa penguncian Config-nya.
type configJob struct {
	base, late *Config
	mine       Config
	revoked    string
	guess      bool     // lihat configDisk
	seen       fileMark // begitu juga
}

// old = j.late, kecuali base dari cadangan dan config.json masih yang tadinya belum bisa dibaca: bedanya dari base lalu bukan
// perubahan yang lebih baru.
func (j configJob) old() *Config {
	if j.guess {
		if now := markFile(configPath()); now == j.seen || now == (fileMark{}) || j.seen == (fileMark{}) {
			return nil
		}
	}
	return j.late
}

func (d *configDisk) pending() bool { return d.late != nil }

// save mencoba sekali dan sebentar, karena pemanggilnya memegang Host.mu: menulis isian c yang berubah sejak berkasnya terakhir
// diketahui, dan c mengambil isian yang sementara itu diubah program lain (took = ada yang diambil). Yang gagal tetap di c dan ditandai
// pending, untuk retry.
func (d *configDisk) save(c *Config) (took bool) {
	if configPathOverride != "" {
		return false // host SYSTEM: config milik layanan hanya ditulis lewat sinkron dari aplikasi, dan dropHostJSONAcct
	}
	j := configJob{base: d.base, late: d.late, mine: *c, revoked: d.revoked, guess: d.guess, seen: d.seen}
	now, backup, err := j.run(time.Now().Add(configShortWait), true)
	if err != nil {
		late := *c
		d.late = &late
	}
	return d.end(j, c, now, backup, err)
}

// retry = yang masih pending di c. Semuanya perubahan lama: yang sementara itu diubah program lain di berkasnya tidak ditimpa.
func (d *configDisk) retry(c *Config) configJob {
	mine := *c
	return configJob{base: d.base, late: &mine, mine: mine, revoked: d.revoked, guess: d.guess, seen: d.seen}
}

// end mencatat hasil run di d dan c. c bisa sudah berubah lagi sejak j dibuat; perubahan itu tetap di c. Yang disinkronkan ke layanan
// (onConfigSaved) adalah isi berkasnya.
func (d *configDisk) end(j configJob, c *Config, now Config, backup, err error) (took bool) {
	if err != nil || backup != nil {
		logRare("gagal simpan config, dicoba lagi: %v", errors.Join(err, backup))
	}
	if err != nil {
		if d.failAt.IsZero() {
			d.failAt = time.Now()
		}
		return false
	}
	d.failAt = time.Time{}
	if d.base != j.base { // sesudah j dibuat ada yang tersimpan, termasuk semua isi j
		return false
	}
	base, cur, left := now, mergeConfig(j.mine, *c, now, nil, d.revoked), now
	d.base, d.guess = &base, false
	took = c.take(cur)
	if !left.take(cur) {
		d.late = nil
	}
	if backup != nil && d.late == nil {
		d.late = &cur
	}
	if f := onConfigSaved; f != nil && (j.base == nil || !reflect.DeepEqual(*j.base, now)) {
		go f(&now)
	}
	return took
}

// adopt mengambil isi berkas file ke c tanpa menulis apa pun; perubahan c yang belum tersimpan tetap. took: lihat save.
func (d *configDisk) adopt(c *Config, file Config) (took bool) {
	if d.base == nil || file.ID != c.ID || reflect.DeepEqual(*d.base, file) {
		return false
	}
	took = c.take(mergeConfig(*d.base, *c, file, d.old(d.late), d.revoked))
	d.base, d.guess = &file, false
	return took
}

// run menulis berkasnya, dan mengembalikan isinya sesudah itu. short = berkas yang bukan config utuh dibiarkan: retry yang menilai
// apakah ia rusak.
func (j configJob) run(until time.Time, short bool) (now Config, backup, err error) {
	unlock, err := lockConfig(until)
	if err != nil {
		return now, nil, err
	}
	defer unlock()
	now = j.mine
	if j.base != nil {
		file, err := readUsable(configPath(), until)
		if err != nil {
			if short || configHeld(err) {
				return now, nil, err
			}
			b, berr := readUsable(configSide(configBackup), until)
			if configHeld(berr) {
				return now, nil, berr
			}
			if file = b; berr != nil || b.ID != j.mine.ID {
				file = *j.base
			}
			if !configMissing(err) {
				setAsideConfig(err)
			}
		}
		now = mergeConfig(*j.base, j.mine, file, j.old(), j.revoked)
	}
	backup, err = writeConfig(now, until)
	return now, backup, err
}

// view = yang akan ditulis save sekarang bila isi berkasnya file. Berkas yang tidak terbaca (err): isi memori.
func (d *configDisk) view(c, file Config, err error) Config {
	if d.base == nil || err != nil {
		return c
	}
	return mergeConfig(*d.base, c, file, d.old(d.late), d.revoked)
}

// noteAcct: akun dan alamat hub di c baru saja diambil dari berkasnya (takeConfigAcct), jadi bukan perubahan program ini.
func (d *configDisk) noteAcct(c *Config) {
	if d.base != nil {
		d.base.acctFrom(c)
	}
}

// acctFrom menyalin akun dari o beserta alamat hubnya dan semua yang hanya berlaku bersamanya.
func (c *Config) acctFrom(o *Config) {
	c.AcctEmail, c.AcctToken, c.AcctKey, c.WakeKeys = o.AcctEmail, o.AcctToken, o.AcctKey, o.WakeKeys
	c.hubFrom(o)
}

func (c *Config) hubFrom(o *Config) { c.Hub, c.AcctHub, c.StayHub = o.Hub, o.AcctHub, o.StayHub }

func (c *Config) acct() acctSess { return acctSess{c.AcctEmail, c.AcctToken, c.AcctKey} }

func (c *Config) sameHub(o *Config) bool {
	return c.Hub == o.Hub && c.AcctHub == o.AcctHub && c.StayHub == o.StayHub
}

// mergeConfig = isi berkas file dengan perubahan program ini, yaitu yang berbeda antara base dan mine. late = isi mine saat
// penyimpanan yang lalu gagal: perubahan dari waktu itu kalah oleh yang sementara itu ditulis program lain. revoked = token yang
// ditolak hub (configDisk.revoked). ID dan kuncinya selalu milik berkas.
func mergeConfig(base, mine, file Config, late *Config, revoked string) Config {
	out := file
	if late == nil {
		late = &base // yang berbeda dari base pasti baru
	}
	b, m, o, l := reflect.ValueOf(base), reflect.ValueOf(mine), reflect.ValueOf(&out).Elem(), reflect.ValueOf(late).Elem()
	same := func(x, y reflect.Value) bool { return reflect.DeepEqual(x.Interface(), y.Interface()) }
	for i := range b.NumField() {
		switch b.Type().Field(i).Name {
		case "ID", "Key", "AcctEmail", "AcctToken", "AcctKey", "WakeKeys", "Hub", "AcctHub", "StayHub", "AcctLeft":
			continue
		}
		if old := same(l.Field(i), m.Field(i)); !same(b.Field(i), m.Field(i)) && (!old || same(b.Field(i), o.Field(i))) {
			o.Field(i).Set(m.Field(i))
		}
	}
	if out.Password == "" {
		out.Password = mine.Password // password kosong di berkas tidak pernah dipakai
	}

	// Akun dan alamat hubnya selalu dari sisi yang sama: token hanya berlaku di hub yang memberikannya.
	signed, hubSet := mine.acct() != base.acct(), !mine.sameHub(&base)
	oldAcct := late.acct() == mine.acct() && late.sameHub(&mine)
	switch {
	case file.AcctToken != "" && file.AcctToken != base.AcctToken && (!signed || mine.AcctToken == "" || oldAcct):
		// program lain sudah masuk akun yang lebih baru
	case signed && mine.AcctToken != "":
		out.acctFrom(&mine)
	case file.AcctToken == base.AcctToken:
		moved := file.Hub != base.Hub && mine.Hub == base.Hub // alamat hubnya sementara itu diganti program lain
		if hubSet && !moved && (!oldAcct || file.sameHub(&base)) {
			out.hubFrom(&mine)
		}
		if signed && !(moved && revoked == base.AcctToken) { // dihapus di sini. Penolakan hub yang lama tidak berlaku di hub yang baru
			out.AcctEmail, out.AcctToken, out.AcctKey, out.WakeKeys = "", "", "", ""
			out.StayHub = out.StayHub && !moved
		}
	case mine.Hub != base.Hub && (!oldAcct || file.Hub == base.Hub): // akunnya sudah dihapus program lain, dan alamat hub diganti di sini
		out.Hub, out.StayHub = mine.Hub, false
	case signed: // dihapus di keduanya: Keluar di salah satunya melepas PC ini dari hub bawaan
		out.StayHub = mine.StayHub && file.StayHub
	}
	if out.AcctToken == "" {
		out.AcctHub = ""
	}
	out.learnWakeKeys(mine.AcctKey, mine.WakeKeys)

	// pesan keluar: yang ditambah dan dibuang di sini saja, supaya pesan dari program lain tidak hilang
	out.AcctLeft = nil
	for _, l := range file.AcctLeft {
		if i := slices.IndexFunc(mine.AcctLeft, l.same); i >= 0 {
			out.AcctLeft = append(out.AcctLeft, mine.AcctLeft[i]) // dengan token yang hanya ada di memori (live)
		} else if !slices.ContainsFunc(base.AcctLeft, l.same) {
			out.AcctLeft = append(out.AcctLeft, l)
		}
	}
	for _, l := range mine.AcctLeft {
		if !slices.ContainsFunc(base.AcctLeft, l.same) && !slices.ContainsFunc(file.AcctLeft, l.same) {
			out.AcctLeft = addLeft(out.AcctLeft, l)
		}
	}
	return out
}

// take mengambil isi berkas now ke c. true = ada yang berbeda. ID dan kuncinya tidak: program yang sedang jalan sudah terdaftar
// dengan keduanya, dan keduanya dibaca tanpa penguncian.
func (c *Config) take(now Config) (took bool) {
	was, to := reflect.ValueOf(c).Elem(), reflect.ValueOf(now)
	for i := range was.NumField() {
		switch was.Type().Field(i).Name {
		case "ID", "Key":
			continue
		case "AcctLeft":
			if slices.EqualFunc(c.AcctLeft, now.AcctLeft, acctLeft.same) {
				c.AcctLeft = now.AcctLeft
				continue
			}
		}
		if !reflect.DeepEqual(was.Field(i).Interface(), to.Field(i).Interface()) {
			was.Field(i).Set(to.Field(i))
			took = true
		}
	}
	return took
}
