package main

// Windows benar-benar tidur (tutup lid, Start › Sleep, masuk Modern Standby) atau bangun lagi. Permintaan daya di
// awake.go hanya menahan tidur karena idle, bukan tidur yang diminta orang. Urutannya di sini, tanpa Win32, supaya bisa
// dites di Linux; pendaftaran ke Windows ada di power_windows.go.

import (
	"log"
	"sync"
	"time"
)

// jenis kabar daya Windows (PBT_*)
const (
	pbtSuspend         uint32 = 0x04 // PC akan tidur; Windows menunggu ±2 detik
	pbtResumeSuspend   uint32 = 0x07 // bangun karena / lalu disentuh orang; menyusul pbtResumeAutomatic, bisa lama sesudahnya
	pbtResumeAutomatic uint32 = 0x12 // bangun; selalu dikirim sekali tiap bangun
)

// byeSuspend = alasan "bye" ke pengontrol. Pengontrol versi ini menampilkannya sebagai "PC itu masuk mode tidur…"
// (REASONS di web/app.js); versi lama tidak mengenalnya dan mengakhiri sesi dengan "Sesi ditutup oleh PC itu"
// (buatan sebelum 9914804 menampilkan kode ini apa adanya).
const byeSuspend = "pc tidur"

// beforeSuspend dijalankan tepat sebelum PC ini tidur, sebelum sesi ditutup, juga bila tidak ada sesi. Bawaannya tidak
// melakukan apa-apa. Harus cepat: setelah suspendHookWait sesi tetap ditutup tanpa menunggunya. Pasang sebelum
// Host.watchPower dijalankan.
var beforeSuspend = func() {}

// Batas waktu sebelum tidur: seluruhnya harus di bawah ±2 detik yang diberikan Windows.
const (
	suspendWait     = 1500 * time.Millisecond // seluruh persiapan tidur
	suspendHookWait = 500 * time.Millisecond  // bagian beforeSuspend
	suspendFlush    = 350 * time.Millisecond  // setelah sesi ditutup: beri waktu kabarnya keluar dari kartu jaringan
)

// resumeSettle = waktu bagi sesi yang sedang menyambung saat PC bangun, sebelum koneksi hub diganti.
const resumeSettle = 5 * time.Second

type closer interface {
	Close(reason string, notify bool)
}

// suspendWatch menerjemahkan kabar daya Windows menjadi tindakan host.
type suspendWatch struct {
	before     func()
	sessions   func() []closer
	connecting func() bool // ada sesi yang masih menyambung lewat koneksi hub yang sekarang
	reconnect  func()      // daftar ulang ke hub sekarang
	renew      func()      // pasang ulang permintaan daya (awake.go)
	alone      func(bool)  // PC bangun dan belum ada orang (true), atau ada orang / PC tidur lagi (awakeState.setAlone); boleh nil
	wait       time.Duration
	settle     time.Duration

	mu      sync.Mutex
	asleep  bool            // sudah dikabari akan tidur, belum dikabari bangun
	closing <-chan struct{} // tertutup setelah semua sesi yang ada saat kabar tidur selesai ditutup
}

// event menangani satu kabar. Kabar tidur ditangani sampai selesai (paling lama w.wait) sebelum kembali, karena PC
// tidur setelah itu; kabar bangun dikerjakan di belakang.
func (w *suspendWatch) event(typ uint32) {
	switch typ {
	case pbtSuspend:
		w.setAlone(false)
		w.mu.Lock()
		w.asleep = true
		w.mu.Unlock()
		w.suspend()
	case pbtResumeAutomatic, pbtResumeSuspend:
		// Orang yang membangunkan PC-nya diketahui dari pbtResumeSuspend, yang langsung menyusul. Dicatat sebelum renew, jadi
		// permintaan yang dipasang ulang sudah memuatnya.
		w.setAlone(typ == pbtResumeAutomatic)
		w.renew()
		w.mu.Lock()
		was, closing := w.asleep, w.closing
		w.asleep, w.closing = false, nil
		w.mu.Unlock()
		// pbtResumeSuspend bisa datang lama setelah PC bangun (mis. saat mouse pertama kali digerakkan, juga dari sesi
		// remote yang baru tersambung): sesi itu tidak boleh ikut ditutup dan koneksi hub-nya tidak boleh diputus
		if was || typ == pbtResumeAutomatic {
			go w.resume(closing)
		}
	}
}

func (w *suspendWatch) setAlone(on bool) {
	if w.alone != nil {
		w.alone(on)
	}
}

func (w *suspendWatch) suspend() {
	limit := time.After(w.wait)
	hook := make(chan struct{})
	go func() {
		defer close(hook)
		defer guard("sebelum tidur")
		w.before()
	}()
	select {
	case <-hook:
	case <-time.After(min(suspendHookWait, w.wait)):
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
	case <-time.After(suspendFlush):
	case <-limit:
	}
}

// resume: closing = penutupan sesi yang dimulai saat kabar tidur (nil bila tidak ada). Yang belum selesai karena PC
// keburu tidur ditunggu sebentar, supaya kabarnya masih keluar lewat koneksi hub lama. Sesi yang dibuka setelah kabar
// tidur dibiarkan: di PC Modern Standby host bisa masih jalan saat itu, dan sesi itulah yang membangunkan PC-nya.
func (w *suspendWatch) resume(closing <-chan struct{}) {
	defer guard("bangun")
	if closing != nil {
		select {
		case <-closing:
		case <-time.After(suspendHookWait): // koneksi hub lama bisa macet; jangan menahan pendaftaran ulang
		}
	}
	// Sesi yang masih menyambung butuh koneksi hub ini untuk jawaban dan kandidat ICE-nya. Di PC Modern Standby sesi itu
	// sendiri yang membangunkan layar, jadi kabar bangun bisa datang di tengahnya.
	if w.connecting() {
		log.Printf("daya: PC ini bangun, sebuah sesi sedang menyambung; mendaftar ulang ke hub %v lagi", w.settle)
		time.Sleep(w.settle)
		w.mu.Lock()
		asleep := w.asleep
		w.mu.Unlock()
		if asleep { // tidur lagi sementara itu: kabar bangun berikutnya yang mendaftar ulang
			return
		}
	}
	log.Printf("daya: PC ini bangun, mendaftar ulang ke hub")
	w.reconnect()
}

// endSessions menutup semua sesi bersamaan; done tertutup setelah semuanya.
func (w *suspendWatch) endSessions() (int, <-chan struct{}) {
	list := w.sessions()
	return len(list), closeAll(list, byeSuspend)
}
