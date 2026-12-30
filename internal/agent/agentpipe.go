package agent

// Pipa antara aplikasi FarGrip dan agen SYSTEM: aturan di kedua ujungnya. Lapisan Win32-nya di agentpipe_windows.go;
// yang di sini supaya dites juga di Linux.
//
// Lewat pipa ini mengalir identitas PC (ID, password, key, kunci akun), semua input dari jauh, dan permintaan update.
// Karena itu:
//   - nama pipanya hanya bisa dibuat SYSTEM / Administrator, dan agen tidak pernah bergabung ke pipa yang sudah ada,
//   - nama itu dipegang terus selama agen hidup, jadi tidak pernah lowong; nama lamanya dipegang layanan, tanpa dilayani,
//   - pengguna hanya boleh membaca dan menulis data, tidak ikut melayani nama itu,
//   - aplikasi memastikan yang melayani memang agen SYSTEM sebelum mengirim apa pun.

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/winapi"
)

// AgentPipePath = nama pipa agen. Di bawah awalan ini Windows hanya mengizinkan SYSTEM dan Administrator membuat pipa;
// yang boleh membukanya tetap ditentukan izin pipanya. Var karena tes memakai nama acak sendiri.
var AgentPipePath = `\\.\pipe\ProtectedPrefix\Administrators\FarGripAgent`

// OldAgentPipePath = nama pipa agen sebelum pindah ke awalan terlindung. Program biasa bisa membuatnya, padahal aplikasi
// dari sebelum itu yang masih jalan (belum dimulai ulang sesudah update, milik pengguna Windows lain, exe lepas)
// mengirim identitas dan input ke siapa pun yang melayaninya. Karena itu layanan memegang nama ini tanpa melayaninya.
// Boleh dihapus bersama HoldOldPipe dan occupyPipe bila aplikasi selama itu sudah tidak dipakai siapa pun.
var OldAgentPipePath = `\\.\pipe\BebasDeskAgent`

// OldAgentPipeDACL: tidak ada pengguna biasa yang boleh membukanya.
const OldAgentPipeDACL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)"

// agentPipeRights = hak pengguna interaktif atas pipa, dan persis hak yang diminta aplikasi saat membukanya: baca data,
// tulis data, baca atribut, READ_CONTROL (melihat pemilik pipa), SYNCHRONIZE. Bukan GENERIC_WRITE: di pipa itu memuat hak
// menambah instance, jadi pemegangnya bisa ikut melayani nama ini dan menerima isi yang ditujukan ke agen.
const agentPipeRights = 0x00120083

// AgentPipeDACL: SYSTEM dan Administrators penuh, pengguna interaktif hanya agentPipeRights.
var AgentPipeDACL = fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x%08x;;;IU)", agentPipeRights)

// ---------- agen: melayani pipa ----------

// Agen menyerah sesudah PipeTries kegagalan berturut-turut (±5 detik).
const (
	PipeTries = 10
	pipeRetry = 500 * time.Millisecond
)

// PipeInstance = satu ujung server pipa. Selama agen memegang satu saja, nama pipanya tetap miliknya.
type PipeInstance interface {
	Wait() error    // tunggu klien tersambung
	Refuse() string // kenapa klien itu ditolak; "" = diterima
	Reset()         // putuskan klien; instance ini bisa menunggu lagi
	Serve()         // layani klien itu di latar; sesudah ini instance-nya milik pelayan itu
}

// ServeAgentPipe melayani pipa agen. Instance pertama hanya dibuat bila nama itu belum ada: instance tambahan di pipa
// buatan program lain memakai pemilik dan izin program itu. Kembali hanya bila gagal terus-menerus; pemanggil lalu
// keluar, dan layanan menjalankan agen baru.
func ServeAgentPipe(create func(first bool) (PipeInstance, error), pause func(time.Duration)) error {
	cur, err := create(true)
	for i := 1; err != nil && i < PipeTries; i++ { // agen sebelumnya mungkin baru dihentikan dan belum melepas namanya
		pause(pipeRetry)
		cur, err = create(true)
	}
	if err != nil {
		return fmt.Errorf("nama pipa agen tidak bisa dimiliki (dipakai proses lain?): %w", err)
	}
	for fails := 0; fails < PipeTries; {
		if err = cur.Wait(); err == nil {
			if why := cur.Refuse(); why != "" {
				common.LogRare("klien pipa ditolak: %s", why)
				cur.Reset()
				continue
			}
			// yang berikutnya dibuat selagi yang ini masih dipegang, supaya namanya tidak pernah lowong
			var next PipeInstance
			if next, err = create(false); err == nil {
				cur.Serve()
				cur, fails = next, 0
				continue
			}
		}
		fails++
		common.LogRare("pipa agen: %v", err)
		cur.Reset()
		pause(pipeRetry)
	}
	return err
}

// ---------- layanan: memegang nama pipa lama ----------

// Jeda antara dua percobaan memegang nama lama. Pendek, karena program lain bisa menunggu nama itu lowong juga.
const (
	oldPipeRetry = 50 * time.Millisecond
	oldPipeTries = 100 // ±5 detik: sesudah itu yang memegangnya bukan lagi layanan atau agen lama yang sedang berakhir
)

// HoldOldPipe mencoba memegang nama pipa lama (occupy) sampai berhasil, atau sampai pause menjawab false. Kegagalannya hanya
// dicatat: aplikasi versi ini tidak memakai nama itu.
func HoldOldPipe(occupy func() error, pause func(time.Duration) bool) {
	for i := 1; ; i++ {
		err := occupy()
		if err == nil {
			return
		}
		if i == oldPipeTries {
			log.Printf("nama pipa lama dipegang program lain, dan aplikasi FarGrip versi lama yang masih jalan bisa mengiranya agen: %v", err)
		}
		if !pause(oldPipeRetry) {
			return
		}
	}
}

// ---------- aplikasi: memastikan servernya agen SYSTEM ----------

// PipeServer = siapa yang melayani pipa, dibaca dari handle klien yang sudah terbuka. "" = tidak terbaca.
type PipeServer struct {
	Owner string // SID pemilik pipa
	Proc  string // SID pengguna proses servernya
}

// agentDistrustFor: selama ini sesudah server yang terbukti bukan agen SYSTEM terlihat, agen dianggap tidak menjawab.
// Tampilan lalu mengatakannya apa adanya, dan percobaan yang berulang tiap detik tidak membuka pipa itu terus.
const agentDistrustFor = 30 * time.Second

// trustGate menilai server pipa, dan mengingat server lain yang baru saja terlihat.
type trustGate struct {
	Mu    sync.Mutex
	why   error
	Until time.Time
}

var AgentGate trustGate

// Check: nil hanya bila s terbukti LocalSystem. Pemilik pipa dan prosesnya harus cocok: pemilik tidak bisa dipalsukan
// tanpa hak Administrator, sedangkan nomor proses server bisa sudah dipakai ulang proses lain. Yang tidak terbaca hanya
// ditolak kali ini: agen yang sah pun memutus klien (mis. dari sesi Windows lain) sebelum sempat diperiksa.
func (g *trustGate) Check(s PipeServer, now time.Time) error {
	var why error
	switch {
	case s.Owner != "" && s.Owner != winapi.SidSystem:
		why = fmt.Errorf("pemilik pipa %s, bukan SYSTEM", s.Owner)
	case s.Proc != "" && s.Proc != winapi.SidSystem:
		why = fmt.Errorf("proses servernya milik %s, bukan SYSTEM", s.Proc)
	case s.Owner == "":
		return errors.New("pipa agen tidak bisa diperiksa: pemiliknya tidak terbaca")
	case s.Proc == "":
		return errors.New("pipa agen tidak bisa diperiksa: pengguna proses servernya tidak terbaca")
	default:
		return nil
	}
	why = fmt.Errorf("yang melayani pipa agen bukan layanan FarGrip: %w", why)
	common.LogRare("%v", why)
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.why, g.Until = why, now.Add(agentDistrustFor)
	return why
}

// Blocked = kenapa agen belum boleh dicoba lagi; nil = boleh.
func (g *trustGate) Blocked(now time.Time) error {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if now.Before(g.Until) {
		return g.why
	}
	return nil
}

// ---------- aplikasi: identitas yang sudah diterima layanan ----------

// syncDeniedRetry: sesudah ditolak karena pemiliknya (RefusalIn), selama ini identitas yang sama tidak dikirim lagi ke layanan yang
// sama.
const syncDeniedRetry = 10 * time.Minute

// SyncMemo mengingat identitas yang terakhir dijawab layanan, supaya yang sama tidak dikirim terus.
type SyncMemo struct {
	last   string
	denied time.Time // saat ditolak; nol = diterima
}

// Due: identitas cur perlu dikirim sekarang. Yang ditolak dicoba lagi sesekali: pemiliknya bisa saja sudah menghapus
// layanannya.
func (m *SyncMemo) Due(cur string, now time.Time) bool {
	return cur != m.last || !m.denied.IsZero() && now.Sub(m.denied) > syncDeniedRetry
}

// Done mencatat hasil mengirim cur. Yang tidak dijawab layanan (belum dipasang, agennya belum siap) tidak dicatat, jadi
// dikirim lagi pada putaran berikutnya.
func (m *SyncMemo) Done(cur string, sent, denied bool, now time.Time) {
	*m = SyncMemo{}
	if sent || denied {
		m.last = cur
	}
	if denied {
		m.denied = now
	}
}

// ---------- log yang tidak membanjir ----------
