package main

// Update: urutan menukar exe, dan apakah versi barunya sungguh jalan sesudah itu. Lapisan Win32-nya di update_windows.go.
//
// "Terpasang" belum berarti versinya berubah: layanan bisa gagal dimulai ulang, antivirus bisa mengembalikan exe lama,
// atau rilisnya ternyata berisi versi lama. Jadi agen hanya menjawab berhasil untuk rilis yang diminta (updateSlot), dan
// aplikasi mencatat versi yang diharapkan lalu memeriksanya saat mulai berikutnya. Yang tidak berhasil terus dijelaskan di dasbor
// dan panel Update (updateOutcome).

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// exeID membedakan satu build FarGrip dari yang lain.
type exeID struct {
	sum  string // sha256 (heksadesimal); "" = tidak dihitung
	size int64
}

// readExe membaca exeID dari f. Yang ukurannya bukan size (-1 = berapa pun) sudah pasti lain, jadi isinya tidak dibaca.
func readExe(f *os.File, size int64) (exeID, error) {
	st, err := f.Stat()
	if err != nil {
		return exeID{}, err
	}
	if size >= 0 && st.Size() != size {
		return exeID{size: st.Size()}, nil
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return exeID{}, err
	}
	return exeID{hex.EncodeToString(h.Sum(nil)), n}, nil
}

// retryHint = saran untuk sebab yang biasanya hilang sendiri, dan paling lambat hilang saat PC dimulai ulang.
const retryHint = "Coba lagi; kalau tetap begitu, mulai ulang PC ini dulu"

// ---------- menukar exe ----------

// Var karena tes memendekkannya.
var (
	// swapWait = paling lama menunggu exe ditukar. Lebih lama dari dua kali 10 detik: sesudah selama itu Windows Server 2025 mencabut
	// sendiri oplock yang tidak dijawab, jadi di sana penukarannya tetap berhasil walau kedua berkasnya ditahan.
	swapWait = 30 * time.Second
	// swapHold = paling lama menunggu tiap berkas yang dibuka program lain tanpa berbagi, atau yang isinya ia kunci (retryHeld).
	// Jauh di dalam swapWait, supaya masih ada waktu untuk menukarnya.
	swapHold = 5 * time.Second
)

// retryHeld mengulang open, yang membuka berkas untuk ditukar, selama berkas itu dipegang program lain (errHeld). Windows tidak
// menunggu pemegang seperti itu: pembukaannya gagal seketika, padahal ia sering hanya sebentar. Antivirus, misalnya, memeriksa
// berkas yang baru selesai ditulis dan exe yang baru dijalankan. Pemegang oplock sudah ditunggu pembukanya (errStuck).
func retryHeld[T any](open func() (T, error)) (T, error) {
	for end := time.Now().Add(swapHold); ; time.Sleep(swapHold / 50) {
		if f, err := open(); err != errHeld || !time.Now().Before(end) {
			return f, err
		}
	}
}

// swapWithin menjalankan put, yang menukar exe (swapNames) atau baru mencobanya (tryOld), dan menunggunya sampai limit. Ganti nama
// menunggu program lain yang memegang oplock pada berkasnya, di Windows Server 2022 tanpa batas, dan selama itu pemasangnya tidak
// bisa melaporkan apa pun. put yang ditinggal selesai begitu berkasnya dilepas, tapi lalu batal: exe lamanya tetap.
//
// taken = sudah diputuskan jadi atau batal, oleh yang lebih dulu: langkah terakhir penukarannya, atau batas waktu ini.
func swapWithin(limit <-chan time.Time, put func(taken *atomic.Bool) error) error {
	var taken atomic.Bool
	done := make(chan error, 1)
	go func() { done <- put(&taken) }()
	var err error
	select {
	case err = <-done:
	case <-limit:
		if err = fmt.Errorf("berkas FarGrip %w", errStuck); !taken.CompareAndSwap(false, true) {
			err = <-done // tinggal langkah terakhirnya, yang tidak menunggu siapa pun
		}
	}
	if errors.Is(err, errHeld) {
		err = fmt.Errorf("%w. %s", err, retryHint)
	}
	return err
}

// swapNames menaruh berkas baru di nama exe. next mengganti nama berkas baru itu, cur mengganti nama exe yang lama; spare =
// awalan nama sementara keduanya; taken = lihat swapWithin.
//
// Selama tidak ada exe di nama itu, layanan dan aplikasinya tidak bisa dimulai lagi, jadi exe lama baru dipindah sesudah berkas
// barunya terbukti bisa diganti namanya: yang menghalangi atau menahannya ketahuan selagi exe lamanya belum disentuh.
func swapNames(exe, spare string, cur, next func(name string) error, taken *atomic.Bool) error {
	err := next(spare + "-baru.exe")
	if err == nil && taken.Load() { // baru dilepas sesudah pemanggilnya pergi
		err = errStuck
	}
	if err != nil {
		return fmt.Errorf("exe baru tidak bisa dipasang: %w", err)
	}
	if err := cur(spare + ".exe"); err != nil {
		return fmt.Errorf("exe lama tidak bisa diganti: %w", err)
	}
	if err = errStuck; taken.CompareAndSwap(false, true) {
		err = next(exe)
	}
	if err == nil {
		return nil
	}
	err = fmt.Errorf("exe baru tidak bisa dipasang: %w", err)
	if back := cur(exe); back != nil {
		err = fmt.Errorf("%w. Exe lama juga tidak bisa dikembalikan dari %s.exe (%w): coba pasang lagi sebelum PC ini dimulai ulang, atau pakai installer versi terbaru", err, spare, back)
		log.Print(err)
	}
	return err
}

// ---------- agen ----------

// updateSlot: agen memasang paling banyak satu rilis sebelum layanannya dimulai ulang.
type updateSlot struct {
	mu   sync.Mutex
	done *releaseInfo // sudah terpasang, menunggu layanan dimulai ulang
}

// run memasang rel lalu memulai ulang layanan. nil hanya bila rilis yang diminta ini yang terpasang, dan proses yang
// memulai ulang layanan sudah jalan. Rilis yang sama diminta lagi: tinggal mulai ulangnya yang dicoba lagi.
func (s *updateSlot) run(rel *releaseInfo, install, restart func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.done == nil:
		if err := install(); err != nil {
			return err
		}
		s.done = rel
	case s.done.SHA256 != rel.SHA256:
		return fmt.Errorf("versi %s sudah terpasang dan menunggu layanan dimulai ulang; coba lagi sesudah itu", s.done.Version)
	}
	if err := restart(); err != nil {
		return fmt.Errorf("versi %s sudah terpasang, tapi layanannya tidak bisa dimulai ulang (%w). Restart PC ini untuk memakainya", rel.Version, err)
	}
	return nil
}

// ---------- aplikasi ----------

// updateQuiet = paling lama menunggu kabar berikutnya dari agen. Selama mengunduh, kabarnya datang tiap 5%.
const updateQuiet = 5 * time.Minute

// errUpdateCut: agen memutus pipanya tanpa menjawab.
var errUpdateCut = errors.New("layanan berhenti sebelum update selesai; coba lagi")

// updateReplies membaca jawaban agen atas permintaan update sampai selesai, sambil meneruskan progres unduhannya. nil = terpasang.
// Agen yang diam selama quiet dianggap macet: tanpa batas itu update otomatis berhenti selamanya, tanpa kabar apa pun.
func updateReplies(pipe interface {
	io.Reader
	SetReadDeadline(time.Time) error
}, quiet time.Duration, progress func(int)) error {
	for sc := bufio.NewScanner(pipe); ; {
		pipe.SetReadDeadline(time.Now().Add(quiet))
		if !sc.Scan() {
			if errors.Is(sc.Err(), os.ErrDeadlineExceeded) {
				return fmt.Errorf("layanan FarGrip tidak memberi kabar selama %v menit. Mulai ulang PC ini, lalu coba lagi", quiet.Minutes())
			}
			return errUpdateCut
		}
		var m struct {
			Pct   *int   `json:"pct"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch {
		case m.Error != "":
			return errors.New(m.Error)
		case m.OK:
			return nil
		case m.Pct != nil:
			progress(*m.Pct)
		}
	}
}

// updateNote = update yang menunggu dibuktikan, di berkas kecil milik pengguna ini.
type updateNote struct {
	Version string `json:"version"` // versi yang seharusnya jalan sesudah mulai ulang
	Exe     string `json:"exe"`     // exe yang ditukar; salinan FarGrip lain di PC ini tidak terkait
}

// updateOutcome = hasil update terakhir di PC ini, sejauh yang diketahui aplikasi. Cek ke hub tidak mengubahnya.
type updateOutcome struct {
	mu     sync.Mutex
	failed string // kenapa update terakhir tidak berhasil; tampil di dasbor dan panel Update sampai ada hasil yang baru
	skip   string // versi yang sudah dipasang tapi tidak jalan: tidak dipasang otomatis lagi
	late   string // layanannya belum memakai exe ini
}

// fail mencatat update yang tidak berhasil (o.mu dipegang). text = apa yang terjadi, versi mana yang jalan, dan apa yang bisa
// dilakukan pengguna.
func (o *updateOutcome) fail(text string) {
	o.failed = strings.TrimSuffix(text, ".") + "."
	log.Print(o.failed)
}

// installed dipanggil sesudah pemasang selesai (err = galatnya): berhasil hanya bila exe di disk (got) sungguh rilis itu.
// Versinya dicatat juga bila pemasangnya galat sesudah exe-nya berganti (mis. layanan tidak bisa dimulai ulang), karena
// exe baru itulah yang dipakai pada mulai berikutnya.
func (o *updateOutcome) installed(rel *releaseInfo, got exeID, exe, note string, err error) error {
	if strings.EqualFold(got.sum, rel.SHA256) {
		b, _ := json.Marshal(updateNote{Version: rel.Version, Exe: exe})
		werr := os.MkdirAll(filepath.Dir(note), 0o755)
		if werr == nil {
			werr = os.WriteFile(note, b, 0o600)
		}
		if werr != nil {
			log.Printf("catatan update: %v", werr)
		}
	} else if err == nil {
		err = fmt.Errorf("update dilaporkan selesai, tapi FarGrip.exe di PC ini bukan versi %s. Coba lagi, atau pasang dengan installer versi terbaru", rel.Version)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil {
		o.fail(fmt.Sprintf("Update ke versi %s tidak berhasil, jadi FarGrip masih versi %s. Sebabnya: %v", rel.Version, version, err))
		return err
	}
	o.failed, o.skip, o.late = "", "", ""
	return nil
}

// started (saat aplikasi mulai) membandingkan versi yang jalan dengan catatan update. true = versinya sudah benar, dan
// pemanggil menghapus catatannya begitu semua yang lain juga beres.
func (o *updateOutcome) started(note, exe, running string) bool {
	b, err := os.ReadFile(note)
	if err != nil {
		return false
	}
	var n updateNote
	json.Unmarshal(b, &n) // catatan rusak = tidak ada versi yang ditunggu
	if n.Exe != "" && !strings.EqualFold(n.Exe, exe) {
		return false
	}
	if newerVersion(n.Version, running) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.skip = n.Version
		o.fail(fmt.Sprintf("Update ke versi %s tidak berhasil: sesudah dimulai ulang, FarGrip masih versi %s. Coba pasang lagi, atau pakai installer versi terbaru", n.Version, running))
		return false
	}
	return true
}

// serviceLate: aplikasi ini sudah versi running, tapi layanannya tidak juga menerimanya.
func (o *updateOutcome) serviceLate(running string) {
	logRare("update ke %s: layanan belum menerima aplikasi ini, jadi masih versi lama atau tidak jalan", running)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.late = fmt.Sprintf("FarGrip sudah versi %s, tapi layanannya belum ikut, jadi layar kunci dan jendela Administrator di PC ini belum bisa dikendalikan dari jauh. Klik \"Perbarui layanan\" di dasbor, atau restart PC ini.", running)
}

// serviceOld: layanannya masih versi lama, padahal exe-nya di Program Files sudah versi ini.
func (o *updateOutcome) serviceOld() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.late != ""
}

// serviceReset melepas tanda itu: layanannya sudah menerima aplikasi ini, atau sedang dipasang ulang. Bila sesudah itu pun
// belum, serviceLate menandainya lagi.
func (o *updateOutcome) serviceReset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.late = ""
}

// skips: versi ini sudah pernah dipasang dan tidak jalan, jadi update otomatis tidak mengulanginya. Pengguna masih bisa
// memasangnya sendiri, dan versi yang lebih baru dicoba seperti biasa.
func (o *updateOutcome) skips(v string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return v == o.skip
}

// report = yang ditampilkan: failed di dasbor, dan text, yang memuat semuanya, di panel Update. check = galat cek ke hub yang
// terakhir. Selama memasang, hasil yang lama tidak tampil.
func (o *updateOutcome) report(check string, busy bool) (text, failed string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if busy {
		return check, ""
	}
	text = strings.TrimSpace(o.failed + " " + o.late)
	switch {
	case text == "":
		text = check
	case check != "":
		text += " Cek update ke hub juga gagal: " + check
	}
	return text, o.failed
}

const (
	confirmEvery = 10 * time.Second
	confirmTries = 12 // ±2 menit
)

// confirmService menunggu layanan menerima aplikasi ini, tanda layanannya sudah memakai exe yang sama. Tiap ±2 menit
// tanpa hasil late dipanggil, dan tetap ditunggu: memperbarui layanan atau restart PC masih bisa membereskannya.
// counts=false = jawaban kali ini belum berarti apa-apa.
func confirmService(accepted func() (ok, counts bool), late func(), pause func(time.Duration)) {
	for n := 0; ; {
		ok, counts := accepted()
		if ok {
			return
		}
		if counts {
			if n++; n%confirmTries == 0 {
				late()
			}
		}
		pause(confirmEvery)
	}
}
