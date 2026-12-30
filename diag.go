package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// Data diagnostik otomatis (izin ditanya sekali di dasbor, bisa diubah di Pengaturan) dan bahan laporan bug: antrean
// event, crash Go yang tertangkap, potongan log yang disensor. Semuanya dikirim ke hub milik pemilik FarGrip
// (reports.go), bukan ke pihak ketiga, dan hanya bila diizinkan (laporan bug: hanya saat pengguna menekan Kirim).

const (
	diagQueueMax    = 300       // event dalam antrean; yang tertua dibuang
	diagQueueBytes  = 512 << 10 // ukuran antrean di disk
	diagBatchBytes  = 200 << 10 // per kiriman (batas hub 256 KB)
	crashStackMax   = 32 << 10
	crashPendingMax = 10 // crash yang menunggu dikirim per folder; yang tertua dibuang
)

// diagQueue = antrean event diagnostik di disk (satu JSON per baris), bertahan walau aplikasi ditutup sebelum terkirim.
type diagQueue struct {
	path string
	mu   sync.Mutex
	now  func() time.Time
}

func newDiagQueue(path string) *diagQueue { return &diagQueue{path: path, now: time.Now} }

func (q *diagQueue) loadLocked() []map[string]any {
	b, err := os.ReadFile(q.path)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		var ev map[string]any
		if len(line) > 0 && json.Unmarshal(line, &ev) == nil {
			out = append(out, ev)
		}
	}
	return out
}

func (q *diagQueue) saveLocked(evs []map[string]any) {
	var lines [][]byte
	for _, ev := range evs {
		b, _ := json.Marshal(ev)
		lines = append(lines, b)
	}
	// batas jumlah dan ukuran: yang tertua dibuang
	if len(lines) > diagQueueMax {
		lines = lines[len(lines)-diagQueueMax:]
	}
	total := 0
	for _, l := range lines {
		total += len(l) + 1
	}
	for len(lines) > 0 && total > diagQueueBytes {
		total -= len(lines[0]) + 1
		lines = lines[1:]
	}
	if len(lines) == 0 {
		os.Remove(q.path)
		return
	}
	os.MkdirAll(filepath.Dir(q.path), 0o755)
	if err := writeFileAtomic(q.path, append(bytes.Join(lines, []byte{'\n'}), '\n')); err != nil {
		log.Printf("diagnostik: antrean: %v", err)
	}
}

// add menyaring event (cleanDiagEvent, sama dengan hub) lalu menambahkannya ke antrean dengan waktu PC ini (ct, ms).
func (q *diagQueue) add(evs ...map[string]any) int {
	var keep []map[string]any
	for _, ev := range evs {
		c, ok := cleanDiagEvent(ev)
		if !ok {
			continue
		}
		if _, has := c["ct"]; !has {
			c["ct"] = float64(q.now().UnixMilli())
		}
		keep = append(keep, c)
	}
	if len(keep) == 0 {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.saveLocked(append(q.loadLocked(), keep...))
	return len(keep)
}

func (q *diagQueue) list() []map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.loadLocked()
}

// drop membuang n event terdepan (sudah terkirim).
func (q *diagQueue) drop(n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	evs := q.loadLocked()
	if n > len(evs) {
		n = len(evs)
	}
	q.saveLocked(evs[n:])
}

func (q *diagQueue) clear() {
	q.mu.Lock()
	defer q.mu.Unlock()
	os.Remove(q.path)
}

// diagBatch = kiriman pertama dari antrean: paling banyak dgMaxEvent event dan diagBatchBytes.
func diagBatch(evs []map[string]any) []map[string]any {
	size := 0
	for i, ev := range evs {
		b, _ := json.Marshal(ev)
		if i == dgMaxEvent || (i > 0 && size+len(b) > diagBatchBytes) {
			return evs[:i]
		}
		size += len(b)
	}
	return evs
}

// ---------- crash ----------

var crashNameRe = regexp.MustCompile(`^crash-([a-z]+)-([0-9]+)\.txt$`)

// crashDir = folder berkas crash (safeDir di svcdir_windows.go; tes memakai tiruan). Berkas yang tidak dipercaya
// (tautan, milik orang lain) ditolak oleh semua caranya: tidak dibaca, tidak dipindah, tidak dihapus.
type crashDir interface {
	names() []string
	size(name string) (int64, error)             // gagal seketika bila berkasnya sedang ditahan program lain
	read(name string, max int64) ([]byte, error) // paling banyak max byte pertama
	rename(from, to string) error                // gagal selama berkasnya dipegang proses yang masih jalan
	remove(name string) error                    // sama
	openCrash(role string) (*os.File, error)     // berkas crash proses ini
	dup() crashDir                               // folder yang sama, ditutup sendiri
	close()
}

// setupCrashOutput: crash Go proses ini (panic yang tidak tertangkap, fatal error) ditulis juga ke crash-<peran>-<pid>.txt di d.
// Berkas milik proses peran yang sama yang sudah berhenti lalu diambil di latar (collectCrashFiles; done ditutup sesudahnya):
// lamanya menurut isi foldernya, yang bisa ditambahi dan ditahan pengguna, sedangkan proses ini harus segera melayani.
func setupCrashOutput(d crashDir, role string) (done <-chan struct{}) {
	if f, err := d.openCrash(role); err != nil {
		log.Printf("berkas crash: %v", err)
	} else {
		if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
			log.Printf("berkas crash: %v", err)
		}
		f.Close() // SetCrashOutput memakai salinan handle-nya sendiri
	}
	own, end := d.dup(), make(chan struct{})
	go func() {
		defer close(end)
		defer own.close()
		collectCrashFiles(own, role, time.Now())
	}()
	return end
}

// collectCrashFiles memindahkan crash berisi milik proses role yang sudah berhenti menjadi crash-pending untuk pengirim
// diagnostik, membuang berkas kosong, dan menyisakan paling banyak crashPendingMax crash tertunda. Yang sedang ditahan program
// lain dilewati, sampai proses role berikutnya.
func collectCrashFiles(d crashDir, role string, now time.Time) {
	for _, name := range d.names() {
		m := crashNameRe.FindStringSubmatch(name)
		if m == nil || m[1] != role || m[2] == fmt.Sprint(os.Getpid()) {
			continue
		}
		switch n, err := d.size(name); {
		case err != nil:
		case n == 0:
			d.remove(name) // gagal = proses itu masih jalan
		default:
			d.rename(name, fmt.Sprintf("crash-pending-%d-%s-%s.txt", now.UnixNano(), role, m[2]))
		}
	}
	pending := pendingCrashFiles(d)
	for len(pending) > crashPendingMax {
		d.remove(pending[0])
		pending = pending[1:]
	}
}

// pendingCrashFiles = nama crash tertunda yang dipercaya di d, dari yang tertua.
func pendingCrashFiles(d crashDir) []string {
	var out []string
	for _, name := range d.names() {
		if strings.HasPrefix(name, "crash-pending-") && strings.HasSuffix(name, ".txt") {
			if _, err := d.size(name); err == nil {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out) // nama diawali waktu (UnixNano, panjangnya sama sampai tahun 2286)
	return out
}

// takeCrashes menyerahkan crash tertunda di d yang belum ada di seen ke add, lalu menghapus berkasnya. left = nama yang
// tidak bisa dihapus (folder layanan hanya bisa diubah SYSTEM / Administrators), supaya diingat pemanggil.
func takeCrashes(d crashDir, seen map[string]bool, add func(ev map[string]any)) (left []string) {
	for _, name := range pendingCrashFiles(d) {
		if seen[name] {
			continue
		}
		// bagian awal: pesan panic dan goroutine yang crash ada di depan
		raw, err := d.read(name, crashStackMax)
		if err != nil {
			continue
		}
		if stack := truncUTF8(strings.ToValidUTF8(string(raw), "�"), crashStackMax); stack != "" {
			add(crashEvent(stack, roleOfPending(name)))
		}
		if d.remove(name) != nil {
			left = append(left, name)
		}
	}
	return left
}

// crashEvent = event diagnostik dari isi berkas crash (role = peran proses: app, agent, service, host).
func crashEvent(stack, role string) map[string]any {
	return map[string]any{"t": "crash", "role": role, "stack": truncUTF8(stack, crashStackMax)}
}

// roleOfPending = peran proses dari nama crash-pending-<waktu>-<peran>-<pid>.txt.
func roleOfPending(name string) string {
	parts := strings.Split(strings.TrimPrefix(name, "crash-pending-"), "-")
	if len(parts) < 3 {
		return ""
	}
	return parts[1]
}

// ---------- log untuk laporan bug ----------

var redactRes = []*regexp.Regexp{
	// nilai setelah nama rahasia: password=..., "token": "...", key: ...
	regexp.MustCompile(`(?i)(\b(?:password|passwd|pwd|pass|token|secret|apikey|api_key|accountkey|accounttoken|key|auth)["']?\s*[:=]\s*["']?)[^\s"',;&]+`),
	regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9._~+/=-]+`),
	regexp.MustCompile(`()\b[0-9a-fA-F]{32,}\b`),       // token / kunci hex
	regexp.MustCompile(`()[A-Za-z0-9+/_-]{40,}={0,2}`), // blob base64 panjang
}

// redactLog menyensor rahasia di log sebelum ikut laporan bug (pengguna tetap melihat isinya sebelum mengirim).
func redactLog(s string) string {
	for _, re := range redactRes {
		s = re.ReplaceAllString(s, "${1}[disensor]")
	}
	return s
}

// tailText = paling banyak max byte terakhir berkas path, dimulai dari awal baris.
func tailText(path string, max int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	return tailFile(f, max)
}

func tailFile(f *os.File, max int64) string {
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	off := st.Size() - max
	if off < 0 {
		off = 0
	}
	f.Seek(off, io.SeekStart)
	b, _ := io.ReadAll(io.LimitReader(f, max))
	if off > 0 {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	return strings.ToValidUTF8(string(b), "�")
}
