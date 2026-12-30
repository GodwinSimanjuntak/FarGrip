package power

// Windows benar-benar tidur (tutup lid, Start › Sleep, masuk Modern Standby) atau bangun lagi. Permintaan daya di
// awake.go hanya menahan tidur karena idle, bukan tidur yang diminta orang. Urutannya di sini, tanpa Win32, supaya bisa
// dites di Linux; pendaftaran ke Windows ada di power_windows.go.

import (
	"log"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/winapi"
)

// jenis kabar daya Windows (PBT_*)

// ByeSuspend = alasan "bye" ke pengontrol. Pengontrol versi ini menampilkannya sebagai "PC itu masuk mode tidur…"
// (REASONS di web/app.js); versi lama tidak mengenalnya dan mengakhiri sesi dengan "Sesi ditutup oleh PC itu"
// (buatan sebelum 9914804 menampilkan kode ini apa adanya).
const ByeSuspend = "pc tidur"

// BeforeSuspend dijalankan tepat sebelum PC ini tidur, sebelum sesi ditutup, juga bila tidak ada sesi. Bawaannya tidak
// melakukan apa-apa. Harus cepat: setelah SuspendHookWait sesi tetap ditutup tanpa menunggunya. Pasang sebelum
// Host.watchPower dijalankan.
var BeforeSuspend = func() {}

// Batas waktu sebelum tidur: seluruhnya harus di bawah ±2 detik yang diberikan Windows.
const (
	SuspendWait     = 1500 * time.Millisecond // seluruh persiapan tidur
	SuspendHookWait = 500 * time.Millisecond  // bagian BeforeSuspend
	SuspendFlush    = 350 * time.Millisecond  // setelah sesi ditutup: beri waktu kabarnya keluar dari kartu jaringan
)

// ResumeSettle = waktu bagi sesi yang sedang menyambung saat PC bangun, sebelum koneksi hub diganti.
const ResumeSettle = 5 * time.Second

// SuspendWatch menerjemahkan kabar daya Windows menjadi tindakan host.
type SuspendWatch struct {
	Before     func()
	Sessions   func() []common.Closer
	Connecting func() bool // ada sesi yang masih menyambung lewat koneksi hub yang sekarang
	Reconnect  func()      // daftar ulang ke hub sekarang
	Renew      func()      // pasang ulang permintaan daya (awake.go)
	Alone      func(bool)  // PC bangun dan belum ada orang (true), atau ada orang / PC tidur lagi (awakeState.SetAlone); boleh nil
	Wait       time.Duration
	Settle     time.Duration

	mu      sync.Mutex
	asleep  bool            // sudah dikabari akan tidur, belum dikabari bangun
	closing <-chan struct{} // tertutup setelah semua sesi yang ada saat kabar tidur selesai ditutup
}

// Event menangani satu kabar. Kabar tidur ditangani sampai selesai (paling lama w.wait) sebelum kembali, karena PC
// tidur setelah itu; kabar bangun dikerjakan di belakang.
func (w *SuspendWatch) Event(typ uint32) {
	switch typ {
	case winapi.PbtSuspend:
		w.SetAlone(false)
		w.mu.Lock()
		w.asleep = true
		w.mu.Unlock()
		w.Suspend()
	case winapi.PbtResumeAutomatic, winapi.PbtResumeSuspend:
		// Orang yang membangunkan PC-nya diketahui dari PbtResumeSuspend, yang langsung menyusul. Dicatat sebelum renew, jadi
		// permintaan yang dipasang ulang sudah memuatnya.
		w.SetAlone(typ == winapi.PbtResumeAutomatic)
		w.Renew()
		w.mu.Lock()
		was, closing := w.asleep, w.closing
		w.asleep, w.closing = false, nil
		w.mu.Unlock()
		// PbtResumeSuspend bisa datang lama setelah PC bangun (mis. saat mouse pertama kali digerakkan, juga dari sesi
		// remote yang baru tersambung): sesi itu tidak boleh ikut ditutup dan koneksi hub-nya tidak boleh diputus
		if was || typ == winapi.PbtResumeAutomatic {
			go w.resume(closing)
		}
	}
}

func (w *SuspendWatch) SetAlone(on bool) {
	if w.Alone != nil {
		w.Alone(on)
	}
}

func (w *SuspendWatch) Suspend() {
	limit := time.After(w.Wait)
	hook := make(chan struct{})
	go func() {
		defer close(hook)
		defer common.Guard("sebelum tidur")
		w.Before()
	}()
	select {
	case <-hook:
	case <-time.After(min(SuspendHookWait, w.Wait)):
		log.Printf("daya: persiapan sebelum tidur belum selesai, sesi ditutup dulu")
	}
	n, done := w.endSessions()
	w.mu.Lock()
	w.closing = done
	w.mu.Unlock()
	log.Printf("daya: PC ini tidur, %d sesi diakhiri", n)
	if n == 0 {
		return
	}
	select {
	case <-done:
	case <-limit:
		log.Printf("daya: belum semua sesi tertutup sebelum tidur; dilanjutkan saat bangun")
		return
	}
	select {
	case <-time.After(SuspendFlush):
	case <-limit:
	}
}

// resume: closing = penutupan sesi yang dimulai saat kabar tidur (nil bila tidak ada). Yang belum selesai karena PC
// keburu tidur ditunggu sebentar, supaya kabarnya masih keluar lewat koneksi hub lama. Sesi yang dibuka setelah kabar
// tidur dibiarkan: di PC Modern Standby host bisa masih jalan saat itu, dan sesi itulah yang membangunkan PC-nya.
func (w *SuspendWatch) resume(closing <-chan struct{}) {
	defer common.Guard("bangun")
	if closing != nil {
		select {
		case <-closing:
		case <-time.After(SuspendHookWait): // koneksi hub lama bisa macet; jangan menahan pendaftaran ulang
		}
	}
	// Sesi yang masih menyambung butuh koneksi hub ini untuk jawaban dan kandidat ICE-nya. Di PC Modern Standby sesi itu
	// sendiri yang membangunkan layar, jadi kabar bangun bisa datang di tengahnya.
	if w.Connecting() {
		log.Printf("daya: PC ini bangun, sebuah sesi sedang menyambung; mendaftar ulang ke hub %v lagi", w.Settle)
		time.Sleep(w.Settle)
		w.mu.Lock()
		asleep := w.asleep
		w.mu.Unlock()
		if asleep { // tidur lagi sementara itu: kabar bangun berikutnya yang mendaftar ulang
			return
		}
	}
	log.Printf("daya: PC ini bangun, mendaftar ulang ke hub")
	w.Reconnect()
}

// endSessions menutup semua sesi bersamaan; done tertutup setelah semuanya.
func (w *SuspendWatch) endSessions() (int, <-chan struct{}) {
	list := w.Sessions()
	return len(list), common.CloseAll(list, ByeSuspend)
}
