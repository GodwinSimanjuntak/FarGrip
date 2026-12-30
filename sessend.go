package main

// Urutan mengakhiri sesi, tanpa Win32, supaya bisa dites di Linux. Session.Close (host_windows.go) mengisi langkahnya.
// Dulu file yang sedang diterima dibuang sebelum koneksinya ditutup: selama disk-nya macet (folder jaringan yang putus,
// antivirus yang menahan file), pengontrolnya tetap memegang kendali, juga sesudah akses akunnya dicabut.

import (
	"sync"
	"time"
)

// byeFlush = jeda antara kabar "bye" lewat jalur langsung dan ditutupnya koneksi itu, supaya kabarnya sempat sampai. Ini
// juga waktu terlama sampai koneksinya mulai ditutup sejak Close dipanggil.
const byeFlush = 300 * time.Millisecond

// byeQuit = alasan "bye" ke pengontrol saat orang di PC ini menutup FarGrip (Host.sayQuit): jendela sesinya langsung tertutup, dengan
// sebabnya (REASONS di web/app.js). Pengontrol versi lama tidak mengenalnya, dan mengakhiri sesinya juga: "Sesi ditutup oleh PC itu".
const byeQuit = "fargrip ditutup"

// byeOff = alasan "bye" ke pengontrol saat Windows di PC ini dimatikan (Host.sayOff): jendela sesinya langsung tertutup, tanpa mencoba
// menyambung ulang. Saat Windows dimulai ulang tidak ada kabar: di sana pengontrolnya memang harus menyambung ulang sendiri.
const byeOff = "pc dimatikan"

// closeWait = paling lama closeAll ditunggu pemanggil yang harus meneruskan pekerjaannya, mis. loop pesan hub.
const closeWait = 2 * time.Second

// releaseWait = paling lama pelepasan tombol ditunggu. Yang lebih lama (Windows atau agennya macet) dilanjutkan di latar: kunci PC dan
// password baru (leave) tidak boleh menunggunya, dan harus selesai sebelum penerima pesan hub jalan lagi (closeWait).
const releaseWait = time.Second

// sessEnd = langkah mengakhiri satu sesi.
type sessEnd struct {
	tellHub func() // kabar "bye" lewat hub; nil = pengontrolnya sendiri yang pergi. Boleh lama: hub bisa macet
	hangUp  func() // kabar lewat jalur langsung, lalu koneksinya ditutup (byeFlush). Tidak boleh menunggu apa pun
	release func() // tombol dan klik yang masih ditahan sesi ini dilepas; ditunggu paling lama releaseWait
	leave   func() // sesinya keluar dari daftar; sesudah sesi terakhir juga password baru dan kunci PC (sessafter.go)
	discard func() // file yang belum selesai diterima dibuang; nil = tidak ada. Bisa selama disk-nya macet
	rest    func() // sisanya: shell, encoder, suara
}

// run kembali setelah semuanya selesai, kecuali discard: disk tidak pernah ditunggu.
func (e sessEnd) run() {
	e.hangUp()
	released := make(chan struct{})
	go func() {
		defer close(released)
		defer guard("lepas tombol sesi")
		e.release()
	}()
	waitClosed(released, releaseWait)
	e.leave()
	told := make(chan struct{}) // baru sekarang: hub yang berhenti membaca tidak boleh menahan yang di atas
	go func() {
		defer close(told)
		defer guard("kabar sesi berakhir")
		if e.tellHub != nil {
			e.tellHub()
		}
	}()
	if e.discard != nil {
		go func() {
			defer guard("buang file sesi")
			e.discard()
		}()
	}
	e.rest()
	<-told
}

// closeSoon menutup satu sesi di latar dan menunggunya paling lama closeWait: dipakai penerima pesan hub, supaya langkah yang macet
// (layanan suara, agen, atau hub yang berhenti membaca) tidak menahan pesan untuk sesi lain. Biasanya selesai dalam beberapa
// milidetik, jadi sambungan berikutnya dari pengontrol yang sama tetap datang sesudah sesi lamanya beres.
func closeSoon(s closer, reason string, notify bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer guard("tutup sesi")
		s.Close(reason, notify)
	}()
	waitClosed(done, closeWait)
}

// takeInput menjalankan handle untuk satu pesan input. Sesi yang ditutup di tengahnya sudah melepas tombolnya lebih dulu, jadi
// tombol yang baru ditekan pesan ini dilepas sekali lagi. gone menyala sebelum Close melepas tombol, jadi tidak ada celah: tombol
// ini dilepas di sana, atau di sini.
func takeInput(gone func() bool, handle, release func()) {
	if gone() {
		return
	}
	handle()
	if gone() {
		release()
	}
}

// viewer mencatat satu sesi sebagai penonton perekam layar dan suara, tepat sekali, dan melepasnya tepat sekali, juga bila sesinya
// ditutup persis saat dibuat. Dulu yang ditutup di sela itu meninggalkan perekamnya menyala tanpa penonton.
type viewer struct {
	mu    sync.Mutex
	on    bool
	ended bool
}

// start menjalankan add, kecuali sesinya sudah selesai (false).
func (v *viewer) start(add func()) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return false
	}
	v.on = true
	add()
	return true
}

// end menjalankan remove bila sesinya sempat dihitung; sesudahnya start tidak berlaku lagi.
func (v *viewer) end(remove func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	was := v.on
	v.on, v.ended = false, true
	if was {
		remove()
	}
}

// closeAll menutup semua sesi di list bersamaan (satu yang macet tidak menahan yang lain); done tertutup setelah semuanya.
func closeAll(list []closer, reason string) (done <-chan struct{}) {
	var wg sync.WaitGroup
	for _, s := range list {
		wg.Go(func() {
			defer guard("tutup sesi")
			s.Close(reason, true)
		})
	}
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	return all
}

// waitClosed menunggu done, mis. dari closeAll, paling lama wait: kabar lewat hub masih keluar di koneksi hub yang sekarang, tapi hub yang
// macet tidak menahan pemanggilnya.
func waitClosed(done <-chan struct{}, wait time.Duration) {
	select {
	case <-done:
	case <-time.After(wait):
	}
}
