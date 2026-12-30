package config

// config.json di disk. Berkas ini dipakai bersama aplikasi dan "FarGrip.exe host" di PC yang sama, dan isinya identitas PC ini:
// kalau hilang, PC ini berganti ID, keluar dari akunnya, dan tidak terjangkau dari jauh sampai ada orang di depannya.
//
//   - Berkasnya diganti sekaligus dengan isi yang sudah sampai ke disk (putFile), jadi listrik mati atau disk penuh meninggalkan
//     isi lama atau isi baru, tidak pernah berkas kosong atau terpotong.
//   - Isi terakhir yang baik juga ada di ConfigBackup. config.json yang rusak disisihkan (configBroken) dan dipulihkan dari sana.
//     Identitas baru hanya dibuat bila keduanya tidak ada atau rusak, tidak pernah karena Windows belum bisa membukanya (configHeld).
//     Selama itu tidak ada berkas yang disentuh, dan yang disimpan menunggu.
//   - Tiap program hanya menulis isian yang memang diubahnya di atas isi berkas saat itu (ConfigDisk.save), bergiliran (LockConfig).
//
// Host SYSTEM tidak memakai semua ini: pengaturannya dari host.json (ConfigPathOverride).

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

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

// Di samping config.json.
const (
	ConfigBackup = "config-cadangan.json" // isi config.json terakhir yang baik
	configBroken = "config-rusak.json"    // config.json rusak yang terakhir disisihkan
	configLock   = "config.lock"          // giliran menulis; isinya kosong
	configApp    = "aplikasi.lock"        // dipegang aplikasi selama jalan (HoldAppLock); isinya kosong
)

// Var karena tes memendekkannya.
var (
	ConfigLoadWait  = 5 * time.Second        // saat mulai: berkas yang dikunci program lain, mis. antivirus
	ConfigSaveWait  = 2 * time.Second        // menyimpan di luar Host.mu (configJob.run); cukup singkat untuk saat keluar
	configShortWait = 200 * time.Millisecond // menyimpan selagi Host.mu dipegang; yang gagal diteruskan syncLoop
	ConfigHalfWait  = time.Second            // isi yang terpotong bisa sedang ditulis aplikasi versi lama
	ConfigAgain     = time.Second            // jeda LoadConfig selagi berkasnya tidak bisa dibaca
)

var (
	errConfigBad  = errors.New("rusak")
	errConfigNoID = errors.New("tidak berisi ID dan kunci PC ini")
)

// ConfigStuck (aplikasi) menampilkan ke orang di PC ini bahwa FarGrip masih menunggu config.json; tidak boleh menunggu jawabannya.
var ConfigStuck func(text string)

// ConfigRead = os.ReadFile; diganti tes untuk galat yang hanya ada di Windows.
var ConfigRead = os.ReadFile

func ConfigSide(name string) string { return filepath.Join(filepath.Dir(ConfigPath()), name) }

// ConfigMissing: berkasnya memang tidak ada. Go menganggap server jaringan yang tidak terjangkau (53) juga begitu, padahal di sana
// bisa ada identitas PC ini.
func ConfigMissing(err error) bool {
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
	return err != nil && !ConfigMissing(err) && !errors.Is(err, errConfigBad) && !errors.Is(err, errConfigNoID)
}

// configGone: disknya sudah kehilangan isinya (ERROR_CRC, ERROR_FILE_CORRUPT, ERROR_DISK_CORRUPT), jadi menunggu tidak menolong.
func configGone(err error) bool {
	var n syscall.Errno
	return errors.As(err, &n) && (n == 23 || n == 1392 || n == 1393)
}

// ReadUsable membaca berkas config di path dan mencoba lagi sampai until. Galatnya: ConfigMissing, configHeld, errConfigNoID (JSON
// utuh tanpa ID atau kuncinya; isian lainnya tetap dikembalikan), atau errConfigBad.
func ReadUsable(path string, until time.Time) (c Config, err error) {
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		late := !time.Now().Before(until)
		raw, err := ConfigRead(path)
		if err == nil {
			c = Config{}
			err = json.Unmarshal(raw, &c)
			var kind *json.UnmarshalTypeError
			if err == nil || errors.As(err, &kind) { // satu isian berbentuk lain: sisanya tetap dipakai
				if !common.IdRe.MatchString(c.ID) || len(c.Key) < 16 {
					return c, fmt.Errorf("%s %w", path, errConfigNoID)
				}
				return c, nil
			}
			if late || time.Since(start) >= ConfigHalfWait {
				return Config{}, fmt.Errorf("%s %w (%d byte): %v", path, errConfigBad, len(raw), err)
			}
			continue
		}
		if late && configGone(err) {
			err = fmt.Errorf("%s %w: %w", path, errConfigBad, err)
		}
		if late || ConfigMissing(err) {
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

// WriteConfig menulis c ke config.json, lalu ke cadangannya. err = config.json belum berubah; cadangan yang gagal ditulis hanya
// dilaporkan lewat backup.
func WriteConfig(c Config, until time.Time) (backup, err error) {
	b := configJSON(c)
	if err := putFile(ConfigPath(), b, until); err != nil {
		return nil, err
	}
	return putFile(ConfigSide(ConfigBackup), b, until), nil
}

// setAsideConfig menyisihkan config.json yang rusak.
func setAsideConfig(why error) {
	log.Printf("%v; disisihkan sebagai %s", why, configBroken)
	if err := os.Rename(ConfigPath(), ConfigSide(configBroken)); err != nil {
		log.Printf("config.json yang rusak tidak bisa disisihkan: %v", err)
	}
}

// LockConfig menunggu giliran menulis sampai until. Proses yang mati melepas gilirannya sendiri. Berkas giliran yang tidak bisa dipakai
// karena sebab lain tidak menghalangi penyimpanan.
func LockConfig(until time.Time) (unlock func(), err error) {
	os.MkdirAll(filepath.Dir(ConfigPath()), 0o700)
	for ; ; time.Sleep(20 * time.Millisecond) {
		if unlock, err = tryLockFile(ConfigSide(configLock)); err == nil {
			return unlock, nil
		}
		if !time.Now().Before(until) {
			if lockBusy(err) {
				return nil, fmt.Errorf("menunggu giliran: %w", err)
			}
			common.LogRare("giliran menulis config.json tidak bisa dipakai: %v", err)
			return func() {}, nil
		}
	}
}

// AppLock = pegangan HoldAppLock, sampai prosesnya berakhir.
var AppLock func()

// HoldAppLock dipanggil aplikasi saat mulai: "FarGrip.exe host" dengan config.json yang sama, jadi ID yang sama, lalu menyerahkan hub
// publik kepadanya (runHubLoop). Dua program dengan satu ID saling menggantikan di hub tiap beberapa detik. Diulang karena host itu
// memeriksanya dengan mencoba memegangnya sebentar.
func HoldAppLock(wait time.Duration) bool {
	for end := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		unlock, err := tryLockFile(ConfigSide(configApp))
		if err == nil {
			AppLock = unlock
			return true
		}
		if !time.Now().Before(end) {
			log.Printf("host tanpa jendela di PC ini tidak akan tahu bahwa aplikasinya jalan: %v", err)
			return false
		}
	}
}

// AppRunning: aplikasi dengan config.json yang sama sedang jalan.
func AppRunning() bool {
	if _, err := os.Stat(ConfigSide(configApp)); err != nil {
		return false
	}
	unlock, err := tryLockFile(ConfigSide(configApp))
	if err == nil {
		unlock()
	}
	return err != nil && lockBusy(err)
}

// LoadConfig membaca pengaturan PC ini saat program dimulai, dan membuat identitas baru di PC yang belum punya. Selama berkasnya belum
// bisa dibaca dan tidak ada cadangan yang bisa dipakai, ia menunggu, seperti WaitHostJSON: programnya tidak boleh jalan dengan
// identitas lain, dan kalau berhenti, PC ini tidak bisa diremote sampai ada orang yang membukanya lagi.
func LoadConfig() *Config {
	for first := true; ; first = false {
		c, err := openConfig()
		if err == nil {
			return c
		}
		if first {
			text := configWaitText(err)
			log.Print(text)
			if ConfigStuck != nil {
				ConfigStuck(text)
			}
		}
		time.Sleep(ConfigAgain)
	}
}

func configWaitText(err error) string {
	return common.Lt("FarGrip belum bisa dibuka, karena Windows belum bisa membaca pengaturan PC ini. FarGrip terbuka sendiri begitu salah satu berkas di bawah ini bisa dibaca. "+
		"Kalau masih begini setelah PC dimulai ulang, periksa izin berkasnya. Selama menunggu, PC ini mungkin masih bisa diremote lewat layanan FarGrip.",
		"FarGrip can't open yet, because Windows can't read this PC's settings. It opens by itself as soon as one of the files below can be read. "+
			"If this doesn't change after you restart the PC, check the permissions of those files. Meanwhile, this PC may still be controlled through the FarGrip service.") + "\n\n" + err.Error()
}

// openConfig = satu percobaan LoadConfig. Galat: lihat di sana.
func openConfig() (*Config, error) {
	until := time.Now().Add(ConfigLoadWait)
	write := ConfigPathOverride == ""
	if write {
		if unlock, err := LockConfig(until); err == nil {
			defer unlock()
		} else {
			log.Printf("config.json: %v", err)
		}
	}
	c, err := ReadUsable(ConfigPath(), until)
	lost := errors.Is(err, errConfigBad)
	if err != nil {
		b, berr := ReadUsable(ConfigSide(ConfigBackup), until)
		switch {
		case berr == nil:
			log.Printf("config.json tidak bisa dipakai (%v): ID, password, akun, dan pengaturan diambil dari %s", err, ConfigBackup)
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
	if !common.IdRe.MatchString(c.ID) {
		lost = lost || c.ID != ""
		c.ID = common.RandDigits(9)
		if lost {
			c.NewIDAt = time.Now().Unix()
			log.Printf("ID PC ini berganti menjadi %s: config.json tidak bisa dipakai (%v) dan tidak ada cadangan yang bisa dipakai", common.FormatID(c.ID), err)
		}
	}
	if c.Password == "" {
		c.Password = common.RandPassword(8)
		changed = true
	}
	if len(c.Key) < 16 {
		k := make([]byte, 16)
		rand.Read(k)
		c.Key = hex.EncodeToString(k)
	}
	if left, conv := proto.SettleLeft(c.AcctLeft); conv {
		c.AcctLeft, changed = left, true
	}
	if held {
		fromBackup = &c
	}
	if !write || held {
		return &c, nil
	}
	until = time.Now().Add(ConfigSaveWait)
	if changed {
		if err := putFile(ConfigPath(), configJSON(c), until); err != nil {
			log.Printf("gagal simpan config: %v", err)
		}
	}
	if err := putFile(ConfigSide(ConfigBackup), configJSON(c), until); err != nil { // juga berkas dari versi yang belum punya cadangan
		log.Printf("cadangan config.json tidak bisa ditulis: %v", err)
	}
	return &c, nil
}

// ConfigDisk = config.json seperti yang terakhir diketahui satu program, untuk menulis hanya isian yang diubah program itu.
// Dijaga penguncian yang sama dengan Config-nya (Host.mu).
type ConfigDisk struct {
	Base *Config // nil = belum diketahui: save menulis semuanya
	late *Config // Config saat penyimpanan terakhir gagal; nil = semuanya sudah sampai ke berkas

	guess   bool      // base dari cadangan, karena config.json belum bisa dibaca: bedanya dari berkas itu bukan perubahan program lain
	seen    fileMark  // config.json saat itu; berkas yang sudah lain sejak itu diubah program lain
	failAt  time.Time // sejak kapan ada perubahan yang tidak bisa ditulis ke config.json; nol = tidak ada
	Revoked string    // token yang terakhir ditolak hub (AcctLocal.drop): akunnya hilang bukan karena Keluar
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

// OpenedConfig dipanggil sesudah LoadConfig, sebelum c diubah.
func OpenedConfig(c *Config) ConfigDisk {
	base := *c
	d := ConfigDisk{Base: &base, guess: c == fromBackup}
	if d.guess {
		d.seen = markFile(ConfigPath())
	}
	return d
}

// Invented: password c baru saja dibuat program ini sendiri. Selagi jalan dari cadangan itu bukan perubahan, jadi password yang
// diketik pemiliknya di program lain tetap menang begitu config.json terbaca lagi.
func (d *ConfigDisk) Invented(c *Config) {
	if d.guess {
		d.Base.Password = c.Password
	}
}

// old = perubahan yang kalah oleh isi berkasnya (late di mergeConfig).
func (d *ConfigDisk) old(late *Config) *Config {
	return configJob{late: late, guess: d.guess, seen: d.seen}.old()
}

// Unsaved: sudah lebih dari semenit ada perubahan yang hanya ada di memori, jadi hilang bila program ini ditutup.
func (d *ConfigDisk) Unsaved(now time.Time) bool {
	return !d.failAt.IsZero() && now.Sub(d.failAt) > time.Minute
}

// configJob = satu penyimpanan. Isinya salinan, jadi run boleh dijalankan tanpa penguncian Config-nya.
type configJob struct {
	base, late *Config
	mine       Config
	revoked    string
	guess      bool     // lihat ConfigDisk
	seen       fileMark // begitu juga
}

// old = j.late, kecuali base dari cadangan dan config.json masih yang tadinya belum bisa dibaca: bedanya dari base lalu bukan
// perubahan yang lebih baru.
func (j configJob) old() *Config {
	if j.guess {
		if now := markFile(ConfigPath()); now == j.seen || now == (fileMark{}) || j.seen == (fileMark{}) {
			return nil
		}
	}
	return j.late
}

func (d *ConfigDisk) Pending() bool { return d.late != nil }

// Save mencoba sekali dan sebentar, karena pemanggilnya memegang Host.mu: menulis isian c yang berubah sejak berkasnya terakhir
// diketahui, dan c mengambil isian yang sementara itu diubah program lain (took = ada yang diambil). Yang gagal tetap di c dan ditandai
// pending, untuk retry.
func (d *ConfigDisk) Save(c *Config) (took bool) {
	if ConfigPathOverride != "" {
		return false // host SYSTEM: config milik layanan hanya ditulis lewat sinkron dari aplikasi, dan DropHostJSONAcct
	}
	j := configJob{base: d.Base, late: d.late, mine: *c, revoked: d.Revoked, guess: d.guess, seen: d.seen}
	now, backup, err := j.Run(time.Now().Add(configShortWait), true)
	if err != nil {
		late := *c
		d.late = &late
	}
	return d.End(j, c, now, backup, err)
}

// Retry = yang masih pending di c. Semuanya perubahan lama: yang sementara itu diubah program lain di berkasnya tidak ditimpa.
func (d *ConfigDisk) Retry(c *Config) configJob {
	mine := *c
	return configJob{base: d.Base, late: &mine, mine: mine, revoked: d.Revoked, guess: d.guess, seen: d.seen}
}

// End mencatat hasil run di d dan c. c bisa sudah berubah lagi sejak j dibuat; perubahan itu tetap di c. Yang disinkronkan ke layanan
// (OnConfigSaved) adalah isi berkasnya.
func (d *ConfigDisk) End(j configJob, c *Config, now Config, backup, err error) (took bool) {
	if err != nil || backup != nil {
		common.LogRare("gagal simpan config, dicoba lagi: %v", errors.Join(err, backup))
	}
	if err != nil {
		if d.failAt.IsZero() {
			d.failAt = time.Now()
		}
		return false
	}
	d.failAt = time.Time{}
	if d.Base != j.base { // sesudah j dibuat ada yang tersimpan, termasuk semua isi j
		return false
	}
	base, cur, left := now, mergeConfig(j.mine, *c, now, nil, d.Revoked), now
	d.Base, d.guess = &base, false
	took = c.take(cur)
	if !left.take(cur) {
		d.late = nil
	}
	if backup != nil && d.late == nil {
		d.late = &cur
	}
	if f := OnConfigSaved; f != nil && (j.base == nil || !reflect.DeepEqual(*j.base, now)) {
		go f(&now)
	}
	return took
}

// Adopt mengambil isi berkas file ke c tanpa menulis apa pun; perubahan c yang belum tersimpan tetap. took: lihat save.
func (d *ConfigDisk) Adopt(c *Config, file Config) (took bool) {
	if d.Base == nil || file.ID != c.ID || reflect.DeepEqual(*d.Base, file) {
		return false
	}
	took = c.take(mergeConfig(*d.Base, *c, file, d.old(d.late), d.Revoked))
	d.Base, d.guess = &file, false
	return took
}

// Run menulis berkasnya, dan mengembalikan isinya sesudah itu. short = berkas yang bukan config utuh dibiarkan: retry yang menilai
// apakah ia rusak.
func (j configJob) Run(until time.Time, short bool) (now Config, backup, err error) {
	unlock, err := LockConfig(until)
	if err != nil {
		return now, nil, err
	}
	defer unlock()
	now = j.mine
	if j.base != nil {
		file, err := ReadUsable(ConfigPath(), until)
		if err != nil {
			if short || configHeld(err) {
				return now, nil, err
			}
			b, berr := ReadUsable(ConfigSide(ConfigBackup), until)
			if configHeld(berr) {
				return now, nil, berr
			}
			if file = b; berr != nil || b.ID != j.mine.ID {
				file = *j.base
			}
			if !ConfigMissing(err) {
				setAsideConfig(err)
			}
		}
		now = mergeConfig(*j.base, j.mine, file, j.old(), j.revoked)
	}
	backup, err = WriteConfig(now, until)
	return now, backup, err
}

// View = yang akan ditulis save sekarang bila isi berkasnya file. Berkas yang tidak terbaca (err): isi memori.
func (d *ConfigDisk) View(c, file Config, err error) Config {
	if d.Base == nil || err != nil {
		return c
	}
	return mergeConfig(*d.Base, c, file, d.old(d.late), d.Revoked)
}

// NoteAcct: akun dan alamat hub di c baru saja diambil dari berkasnya (takeConfigAcct), jadi bukan perubahan program ini.
func (d *ConfigDisk) NoteAcct(c *Config) {
	if d.Base != nil {
		d.Base.acctFrom(c)
	}
}

// mergeConfig = isi berkas file dengan perubahan program ini, yaitu yang berbeda antara base dan mine. late = isi mine saat
// penyimpanan yang lalu gagal: perubahan dari waktu itu kalah oleh yang sementara itu ditulis program lain. revoked = token yang
// ditolak hub (ConfigDisk.revoked). ID dan kuncinya selalu milik berkas.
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
	signed, hubSet := mine.Acct() != base.Acct(), !mine.sameHub(&base)
	oldAcct := late.Acct() == mine.Acct() && late.sameHub(&mine)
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
	out.LearnWakeKeys(mine.AcctKey, mine.WakeKeys)

	// pesan keluar: yang ditambah dan dibuang di sini saja, supaya pesan dari program lain tidak hilang
	out.AcctLeft = nil
	for _, l := range file.AcctLeft {
		if i := slices.IndexFunc(mine.AcctLeft, l.Same); i >= 0 {
			out.AcctLeft = append(out.AcctLeft, mine.AcctLeft[i]) // dengan token yang hanya ada di memori (live)
		} else if !slices.ContainsFunc(base.AcctLeft, l.Same) {
			out.AcctLeft = append(out.AcctLeft, l)
		}
	}
	for _, l := range mine.AcctLeft {
		if !slices.ContainsFunc(base.AcctLeft, l.Same) && !slices.ContainsFunc(file.AcctLeft, l.Same) {
			out.AcctLeft = proto.AddLeft(out.AcctLeft, l)
		}
	}
	return out
}
