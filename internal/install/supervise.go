package install

// Aturan layanan menjaga prosesnya sendiri: kapan agen dijalankan lagi, proses mana yang ditinggalkan layanan sebelumnya, dan
// kapan memasang atau memulai ulang layanan boleh disebut berhasil. Lapisan Win32-nya di supervise_windows.go dan svc_windows.go;
// yang di sini supaya dites juga di Linux.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"fargrip/internal/common"
)

// Jeda antara dua kali menjalankan agen yang terus berhenti: PaceMin, lalu dua kalinya tiap kali, paling lama paceMax.
// Agen yang bertahan paceSteady dianggap sehat, jadi yang berikutnya langsung jalan.
const (
	PaceMin    = 2 * time.Second
	paceMax    = time.Minute
	paceSteady = time.Minute
)

// AgentPace mengatur kapan agen dijalankan.
type AgentPace struct {
	session uint32        // sesi Windows agen terakhir
	born    time.Time     // saat agen terakhir dijalankan; nol = belum pernah
	wait    time.Duration // jeda sejak born sebelum agen berikutnya
}

// Due: jalankan agen untuk sesi cur sekarang. alive = agen terakhir masih jalan. Sesi yang berganti langsung dilayani,
// berapa pun jedanya: di sesi baru belum ada agen sama sekali.
func (p *AgentPace) Due(cur uint32, alive bool, now time.Time) bool {
	switch {
	case p.born.IsZero() || cur != p.session:
		p.wait = 0
	case alive:
		if now.Sub(p.born) >= paceSteady {
			p.wait = 0
		}
		return false
	case now.Sub(p.born) < p.wait:
		return false
	}
	p.session, p.born, p.wait = cur, now, min(max(2*p.wait, PaceMin), paceMax)
	return true
}

// procFacts = satu proses yang sedang jalan; "" / nil = tidak terbaca.
type procFacts struct {
	dir  string   // folder exe-nya
	Sid  string   // pengguna yang menjalankannya
	Args []string // argumennya, tanpa nama exe
}

// leftover: p agen atau host SYSTEM yang ditinggalkan layanan sebelumnya, dilihat dari layanan svc yang baru mulai dan belum
// menjalankan keduanya. Pada versi lama keduanya tetap jalan bila layanannya mati mendadak, juga sesudah naik versi: dengan izin
// pipa yang lama, dan dengan ID yang sama dengan host yang baru. Yang lain dari folder itu (perintah "service …" yang sedang memulai
// layanan ini, aplikasi penggunanya, ffmpeg) bukan urusannya.
func (p procFacts) leftover(svc procFacts) bool {
	if p.dir == "" || !strings.EqualFold(p.dir, svc.dir) || p.Sid == "" || p.Sid != svc.Sid || len(p.Args) == 0 {
		return false
	}
	return p.Args[0] == "agent" || p.Args[0] == "host" && slices.Contains(p.Args, "-system")
}

// Keadaan layanan (SERVICE_STATUS_PROCESS.dwCurrentState).
const (
	unitStopped     = 1
	unitStopPending = 3
	unitRunning     = 4
)

// SvcUnit = layanan Windows yang dihentikan dan dijalankan.
type SvcUnit interface {
	query() (state, pid uint32, err error)
	stop() error
	start() error
}

const (
	unitPoll  = 300 * time.Millisecond
	unitPolls = 100 // ±30 detik untuk berhenti, dan sebanyak itu lagi untuk jalan
)

// RestartService menghentikan layanan lalu menjalankannya lagi. nil hanya bila yang jalan sesudahnya proses baru: update
// baru berlaku kalau exe barunya yang jalan, dan layanan lama yang tidak mau berhenti terlihat sama dari luar.
func RestartService(u SvcUnit, pause func(time.Duration)) error {
	old, err := StopService(u, pause)
	if err != nil {
		return err
	}
	return startService(u, old, pause)
}

// StopService menghentikan layanan dan menunggunya sungguh berhenti. old = nomor proses yang tadi jalan (0 = tidak ada).
func StopService(u SvcUnit, pause func(time.Duration)) (old uint32, err error) {
	why := errors.New("perintah berhenti diterima, tapi tidak selesai")
	for i := 0; ; i++ {
		st, pid, err := u.query()
		if err != nil {
			return old, fmt.Errorf("keadaan layanan tidak terbaca: %w", err)
		}
		if st == unitStopped {
			return old, nil
		}
		if i == unitPolls {
			return old, fmt.Errorf("layanan yang lama tidak berhenti: %w", why)
		}
		old = pid
		if st != unitStopPending && i%10 == 0 { // diulang: layanan yang baru mulai belum menerima perintah berhenti
			if err := u.stop(); err != nil {
				why = err
			}
		}
		pause(unitPoll)
	}
}

// startService menjalankan layanan yang sudah berhenti. nil hanya bila yang jalan proses baru, bukan old.
func startService(u SvcUnit, old uint32, pause func(time.Duration)) error {
	if err := u.start(); err != nil { // termasuk "sudah jalan": yang jalan itu bukan dari sini, jadi belum tentu exe baru
		return fmt.Errorf("layanan tidak bisa dijalankan: %w", err)
	}
	for i := 0; i < unitPolls; i++ {
		st, pid, err := u.query()
		if err == nil && st == unitRunning {
			if pid == 0 || pid == old {
				return errors.New("yang jalan masih proses layanan yang lama")
			}
			return nil
		}
		pause(unitPoll)
	}
	return errors.New("layanan tidak jalan lagi sesudah dimulai ulang")
}

// InstallOver = urutan "service install": layanan lama (nil bila belum terpasang) dihentikan sampai sungguh berhenti, setup menyalin
// berkasnya dan mendaftarkan layanannya, record mencatat pemilik akses tanpa pengawasan, lalu layanannya dijalankan. Pemiliknya
// dicatat selagi tidak ada layanan yang jalan: agen lama bisa menulis host.json bersamaan, dan layanan yang baru langsung memakainya.
// Bila setup gagal, layanan yang tadinya jalan dijalankan lagi: pengguna biasa bisa menggagalkannya kapan saja dengan menahan exe di
// Program Files, dan exe lamanya masih di tempatnya.
func InstallOver(old SvcUnit, setup func() (SvcUnit, error), record func() error, pause func(time.Duration)) error {
	var pid uint32
	if old != nil {
		var err error
		if pid, err = StopService(old, pause); err != nil {
			return fmt.Errorf("%w. Mulai ulang PC ini, lalu coba lagi", err)
		}
	}
	u, err := setup()
	if err != nil {
		if pid != 0 {
			if down := startService(old, pid, pause); down != nil {
				common.LogRare("layanan yang lama belum jalan lagi: %v", down)
			}
		}
		return err
	}
	unrecorded := record()
	if err := startService(u, pid, pause); err != nil {
		return err
	}
	if unrecorded != nil { // layar kunci tetap bisa dikendalikan, jadi layanannya tetap dijalankan
		return fmt.Errorf("layanan sudah jalan, tapi pemiliknya tidak bisa dicatat: %w", unrecorded)
	}
	return nil
}

// ExeDiff mengingat apakah satu exe beda dari exe proses ini. Yang bertanya (differs) mendapat hasil terakhir yang diketahui
// tanpa menunggu, karena program lain bisa menahan berkas itu lama sekali. Yang membacanya (check) hanya pemanggil yang boleh
// menunggu.
type ExeDiff struct {
	other atomic.Bool  // belum diketahui = tidak beda
	seen  atomic.Value // keadaan berkas (string) yang hasilnya itu
}

func (d *ExeDiff) differs() bool { return d.other.Load() }

// check membandingkan lagi bila keadaan berkasnya (stat: ukuran dan waktu ubah) bukan yang terakhir dibandingkan. Yang tidak
// terbaca tidak mengubah hasil terakhir, dan dicoba lagi pada panggilan berikutnya.
func (d *ExeDiff) check(stat string, compare func() (other bool, err error)) {
	if d.seen.Load() == any(stat) {
		return
	}
	other, err := compare()
	if err != nil {
		common.LogRare("exe layanan belum bisa dibandingkan dengan exe ini: %v", err)
		return
	}
	d.other.Store(other)
	d.seen.Store(stat)
}

// ServiceTrouble = kenapa layar kunci, UAC, dan jendela Administrator PC ini tidak bisa dikendalikan dari jauh, untuk
// dijelaskan ke pengontrol: "none" layanan belum dipasang, "stopped" tidak berjalan, "stale" masih versi lain (agennya
// menolak aplikasi ini, atau melayani nama pipa yang lain), "other-session" agennya melayani sesi Windows lain (shown =
// aplikasi ini di sesi yang tampil di layar PC), "agent-down" agennya tidak menjawab; "ok" bila bisa.
func ServiceTrouble(installed, running, agent, shown bool, stale func() bool) string {
	switch {
	case !installed:
		return "none"
	case !running:
		return "stopped"
	case stale():
		return "stale"
	case !shown:
		return "other-session"
	case !agent:
		return "agent-down"
	}
	return "ok"
}
