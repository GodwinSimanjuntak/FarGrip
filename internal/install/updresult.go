package install

// Update: urutan menukar exe, dan apakah versi barunya sungguh jalan sesudah itu. Lapisan Win32-nya di update_windows.go.
//
// "Terpasang" belum berarti versinya berubah: layanan bisa gagal dimulai ulang, antivirus bisa mengembalikan exe lama,
// atau rilisnya ternyata berisi versi lama. Jadi agen hanya menjawab berhasil untuk rilis yang diminta (UpdateSlot), dan
// aplikasi mencatat versi yang diharapkan lalu memeriksanya saat mulai berikutnya. Yang tidak berhasil terus dijelaskan di dasbor
// dan panel Update (UpdateOutcome).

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

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/release"
)

// ExeID membedakan satu build FarGrip dari yang lain.
type ExeID struct {
	Sum  string // sha256 (heksadesimal); "" = tidak dihitung
	Size int64
}

// ReadExe membaca ExeID dari f. Yang ukurannya bukan size (-1 = berapa pun) sudah pasti lain, jadi isinya tidak dibaca.
func ReadExe(f *os.File, size int64) (ExeID, error) {
	st, err := f.Stat()
	if err != nil {
		return ExeID{}, err
	}
	if size >= 0 && st.Size() != size {
		return ExeID{Size: st.Size()}, nil
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return ExeID{}, err
	}
	return ExeID{hex.EncodeToString(h.Sum(nil)), n}, nil
}

// RetryHint = saran untuk sebab yang biasanya hilang sendiri, dan paling lambat hilang saat PC dimulai ulang.
const RetryHint = "Coba lagi; kalau tetap begitu, mulai ulang PC ini dulu"

// ---------- menukar exe ----------

// Var karena tes memendekkannya.
var (
	// SwapWait = paling lama menunggu exe ditukar. Lebih lama dari dua kali 10 detik: sesudah selama itu Windows Server 2025 mencabut
	// sendiri oplock yang tidak dijawab, jadi di sana penukarannya tetap berhasil walau kedua berkasnya ditahan.
	SwapWait = 30 * time.Second
	// SwapHold = paling lama menunggu tiap berkas yang dibuka program lain tanpa berbagi, atau yang isinya ia kunci (RetryHeld).
	// Jauh di dalam SwapWait, supaya masih ada waktu untuk menukarnya.
	SwapHold = 5 * time.Second
)

// RetryHeld mengulang open, yang membuka berkas untuk ditukar, selama berkas itu dipegang program lain (ErrHeld). Windows tidak
// menunggu pemegang seperti itu: pembukaannya gagal seketika, padahal ia sering hanya sebentar. Antivirus, misalnya, memeriksa
// berkas yang baru selesai ditulis dan exe yang baru dijalankan. Pemegang oplock sudah ditunggu pembukanya (ErrStuck).
func RetryHeld[T any](open func() (T, error)) (T, error) {
	for end := time.Now().Add(SwapHold); ; time.Sleep(SwapHold / 50) {
		if f, err := open(); err != config.ErrHeld || !time.Now().Before(end) {
			return f, err
		}
	}
}

// SwapWithin menjalankan put, yang menukar exe (SwapNames) atau baru mencobanya (tryOld), dan menunggunya sampai limit. Ganti nama
// menunggu program lain yang memegang oplock pada berkasnya, di Windows Server 2022 tanpa batas, dan selama itu pemasangnya tidak
// bisa melaporkan apa pun. put yang ditinggal selesai begitu berkasnya dilepas, tapi lalu batal: exe lamanya tetap.
//
// taken = sudah diputuskan jadi atau batal, oleh yang lebih dulu: langkah terakhir penukarannya, atau batas waktu ini.
func SwapWithin(limit <-chan time.Time, put func(taken *atomic.Bool) error) error {
	var taken atomic.Bool
	done := make(chan error, 1)
	go func() { done <- put(&taken) }()
	var err error
	select {
	case err = <-done:
	case <-limit:
		if err = fmt.Errorf("berkas FarGrip %w", config.ErrStuck); !taken.CompareAndSwap(false, true) {
			err = <-done // tinggal langkah terakhirnya, yang tidak menunggu siapa pun
		}
	}
	if errors.Is(err, config.ErrHeld) {
		err = fmt.Errorf("%w. %s", err, RetryHint)
	}
	return err
}

// SwapNames menaruh berkas baru di nama exe. next mengganti nama berkas baru itu, cur mengganti nama exe yang lama; spare =
// awalan nama sementara keduanya; taken = lihat SwapWithin.
//
// Selama tidak ada exe di nama itu, layanan dan aplikasinya tidak bisa dimulai lagi, jadi exe lama baru dipindah sesudah berkas
// barunya terbukti bisa diganti namanya: yang menghalangi atau menahannya ketahuan selagi exe lamanya belum disentuh.
func SwapNames(exe, spare string, cur, next func(name string) error, taken *atomic.Bool) error {
	err := next(spare + "-baru.exe")
	if err == nil && taken.Load() { // baru dilepas sesudah pemanggilnya pergi
		err = config.ErrStuck
	}
	if err != nil {
		return fmt.Errorf("exe baru tidak bisa dipasang: %w", err)
	}
	if err := cur(spare + ".exe"); err != nil {
		return fmt.Errorf("exe lama tidak bisa diganti: %w", err)
	}
	if err = config.ErrStuck; taken.CompareAndSwap(false, true) {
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

// UpdateSlot: agen memasang paling banyak satu rilis sebelum layanannya dimulai ulang.
type UpdateSlot struct {
	mu   sync.Mutex
	done *release.ReleaseInfo // sudah terpasang, menunggu layanan dimulai ulang
}

// Run memasang rel lalu memulai ulang layanan. nil hanya bila rilis yang diminta ini yang terpasang, dan proses yang
// memulai ulang layanan sudah jalan. Rilis yang sama diminta lagi: tinggal mulai ulangnya yang dicoba lagi.
func (s *UpdateSlot) Run(rel *release.ReleaseInfo, install, restart func() error) error {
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

// UpdateQuiet = paling lama menunggu kabar berikutnya dari agen. Selama mengunduh, kabarnya datang tiap 5%.
const UpdateQuiet = 5 * time.Minute

// ErrUpdateCut: agen memutus pipanya tanpa menjawab.
var ErrUpdateCut = errors.New("layanan berhenti sebelum update selesai; coba lagi")

// UpdateReplies membaca jawaban agen atas permintaan update sampai selesai, sambil meneruskan progres unduhannya. nil = terpasang.
// Agen yang diam selama quiet dianggap macet: tanpa batas itu update otomatis berhenti selamanya, tanpa kabar apa pun.
func UpdateReplies(pipe interface {
	io.Reader
	SetReadDeadline(time.Time) error
}, quiet time.Duration, progress func(int)) error {
	for sc := bufio.NewScanner(pipe); ; {
		pipe.SetReadDeadline(time.Now().Add(quiet))
		if !sc.Scan() {
			if errors.Is(sc.Err(), os.ErrDeadlineExceeded) {
				return fmt.Errorf("layanan FarGrip tidak memberi kabar selama %v menit. Mulai ulang PC ini, lalu coba lagi", quiet.Minutes())
			}
			return ErrUpdateCut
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

// UpdateOutcome = hasil update terakhir di PC ini, sejauh yang diketahui aplikasi. Cek ke hub tidak mengubahnya.
type UpdateOutcome struct {
	mu     sync.Mutex
	failed string // kenapa update terakhir tidak berhasil; tampil di dasbor dan panel Update sampai ada hasil yang baru
	Skip   string // versi yang sudah dipasang tapi tidak jalan: tidak dipasang otomatis lagi
	late   string // layanannya belum memakai exe ini
}

// fail mencatat update yang tidak berhasil (o.mu dipegang). text = apa yang terjadi, versi mana yang jalan, dan apa yang bisa
// dilakukan pengguna.
func (o *UpdateOutcome) fail(text string) {
	o.failed = strings.TrimSuffix(text, ".") + "."
	log.Print(o.failed)
}

// Installed dipanggil sesudah pemasang selesai (err = galatnya): berhasil hanya bila exe di disk (got) sungguh rilis itu.
// Versinya dicatat juga bila pemasangnya galat sesudah exe-nya berganti (mis. layanan tidak bisa dimulai ulang), karena
// exe baru itulah yang dipakai pada mulai berikutnya.
func (o *UpdateOutcome) Installed(rel *release.ReleaseInfo, got ExeID, exe, note string, err error) error {
	if strings.EqualFold(got.Sum, rel.SHA256) {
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
		o.fail(fmt.Sprintf("Update ke versi %s tidak berhasil, jadi FarGrip masih versi %s. Sebabnya: %v", rel.Version, common.Version, err))
		return err
	}
	o.failed, o.Skip, o.late = "", "", ""
	return nil
}

// Started (saat aplikasi mulai) membandingkan versi yang jalan dengan catatan update. true = versinya sudah benar, dan
// pemanggil menghapus catatannya begitu semua yang lain juga beres.
func (o *UpdateOutcome) Started(note, exe, running string) bool {
	b, err := os.ReadFile(note)
	if err != nil {
		return false
	}
	var n updateNote
	json.Unmarshal(b, &n) // catatan rusak = tidak ada versi yang ditunggu
	if n.Exe != "" && !strings.EqualFold(n.Exe, exe) {
		return false
	}
	if release.NewerVersion(n.Version, running) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.Skip = n.Version
		o.fail(fmt.Sprintf("Update ke versi %s tidak berhasil: sesudah dimulai ulang, FarGrip masih versi %s. Coba pasang lagi, atau pakai installer versi terbaru", n.Version, running))
		return false
	}
	return true
}

// ServiceLate: aplikasi ini sudah versi running, tapi layanannya tidak juga menerimanya.
func (o *UpdateOutcome) ServiceLate(running string) {
	common.LogRare("update ke %s: layanan belum menerima aplikasi ini, jadi masih versi lama atau tidak jalan", running)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.late = fmt.Sprintf("FarGrip sudah versi %s, tapi layanannya belum ikut, jadi layar kunci dan jendela Administrator di PC ini belum bisa dikendalikan dari jauh. Klik \"Perbarui layanan\" di dasbor, atau restart PC ini.", running)
}

// ServiceOld: layanannya masih versi lama, padahal exe-nya di Program Files sudah versi ini.
func (o *UpdateOutcome) ServiceOld() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.late != ""
}

// ServiceReset melepas tanda itu: layanannya sudah menerima aplikasi ini, atau sedang dipasang ulang. Bila sesudah itu pun
// belum, ServiceLate menandainya lagi.
func (o *UpdateOutcome) ServiceReset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.late = ""
}

// Skips: versi ini sudah pernah dipasang dan tidak jalan, jadi update otomatis tidak mengulanginya. Pengguna masih bisa
// memasangnya sendiri, dan versi yang lebih baru dicoba seperti biasa.
func (o *UpdateOutcome) Skips(v string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return v == o.Skip
}

// Report = yang ditampilkan: failed di dasbor, dan text, yang memuat semuanya, di panel Update. check = galat cek ke hub yang
// terakhir. Selama memasang, hasil yang lama tidak tampil.
func (o *UpdateOutcome) Report(check string, busy bool) (text, failed string) {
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

// ConfirmService menunggu layanan menerima aplikasi ini, tanda layanannya sudah memakai exe yang sama. Tiap ±2 menit
// tanpa hasil late dipanggil, dan tetap ditunggu: memperbarui layanan atau restart PC masih bisa membereskannya.
// counts=false = jawaban kali ini belum berarti apa-apa.
func ConfirmService(accepted func() (ok, counts bool), late func(), pause func(time.Duration)) {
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
