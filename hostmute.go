package main

// Bisu speaker PC ini selama sesi, tanpa Win32, supaya bisa dites di Linux. Pemanggilannya ke Windows: setHostMute
// (audio_windows.go).

import (
	"fmt"
	"log"
	"sync"
	"time"
)

// hostMuteWait = paling lama pemanggil menunggu layanan suara Windows. Yang lewat ditinggal: layanan yang macet tidak boleh menahan
// sesi yang sedang ditutup, atau penerima pesan hub.
const hostMuteWait = 2 * time.Second

// Jeda mencoba lagi bila suaranya tidak bisa dikembalikan, mis. layanan suaranya sedang mati: makin panjang sampai hostMuteRetryMax.
const (
	hostMuteRetry    = time.Second
	hostMuteRetryMax = 10 * time.Second // selama ini pilihan orang di PC itu bisa tertimpa sekali, jadi tidak panjang
)

// hostMutes menghitung sesi yang membisukan PC ini; status aslinya dikembalikan sesudah yang terakhir.
type hostMutes struct {
	set   func(on bool) (prev bool, err error) // diisi sebelum dipakai; nil = tidak ada speaker yang diatur
	pause time.Duration                        // jeda pertama mencoba lagi; 0 = hostMuteRetry

	mu    sync.Mutex
	n     int
	orig  bool          // status bisu sebelum sesi pertama membisukan
	kept  bool          // orig terisi dan belum dikembalikan
	retry bool          // again sedang jalan
	last  chan struct{} // tertutup setelah perintah terakhir selesai
}

func (m *hostMutes) on() {
	m.mu.Lock()
	m.n++
	m.runLocked("bisukan PC", func() error {
		prev, err := m.set(true)
		m.mu.Lock()
		defer m.mu.Unlock()
		if err == nil && !m.kept { // yang belum dikembalikan tetap yang asli, bukan bisu buatan sesi sebelumnya
			m.orig, m.kept = prev, true
		}
		return err
	})
}

// off: satu sesi tidak lagi membisukan PC ini. restore = kembalikan suaranya, bila tidak ada sesi lain yang membisukannya.
func (m *hostMutes) off(restore bool) {
	m.mu.Lock()
	m.n--
	if m.n > 0 {
		m.mu.Unlock()
		return
	}
	m.runLocked("kembalikan suara PC", func() error {
		if !restore { // pengontrol memilih membiarkannya bisu
			m.mu.Lock()
			m.kept = false
			m.mu.Unlock()
			return nil
		}
		err := m.restore()
		if err != nil {
			m.mu.Lock()
			start := !m.retry
			m.retry = true
			m.mu.Unlock()
			if start {
				go m.again()
			}
			err = fmt.Errorf("%w; dicoba lagi sampai berhasil", err)
		}
		return err
	})
}

// restore mengembalikan status asli. Perintah membisukan yang gagal tidak mengubah apa pun, jadi juga tidak ada yang dikembalikan.
func (m *hostMutes) restore() error {
	m.mu.Lock()
	orig, kept := m.orig, m.kept
	m.mu.Unlock()
	if !kept {
		return nil
	}
	var err error
	if !orig { // yang sudah bisu sejak awal masih bisu, atau sudah dinyalakan orang di PC itu
		_, err = m.set(false)
	}
	if err == nil {
		m.mu.Lock()
		m.kept = false
		m.mu.Unlock()
	}
	return err
}

// again mencoba restore lagi sampai berhasil, atau sampai ada sesi yang membisukan lagi: akhir sesi itu yang mengembalikannya. Tidak
// menulis log tiap kali.
func (m *hostMutes) again() {
	defer guard("kembalikan suara PC")
	pause := m.pause
	if pause == 0 {
		pause = hostMuteRetry
	}
	for ; ; pause = min(2*pause, hostMuteRetryMax) {
		time.Sleep(pause)
		m.mu.Lock()
		if m.n > 0 || !m.kept {
			m.retry = false
			m.mu.Unlock()
			return
		}
		done := m.queueLocked("kembalikan suara PC", func() error { m.restore(); return nil })
		m.mu.Unlock()
		<-done
	}
}

// queueLocked menjalankan f sesudah perintah sebelumnya. Dipanggil dengan mu terkunci, supaya urutannya sama dengan hitungannya: suara
// yang dikembalikan tidak dibisukan lagi oleh perintah lama yang baru selesai.
func (m *hostMutes) queueLocked(what string, f func() error) (done chan struct{}) {
	prev := m.last
	done = make(chan struct{})
	m.last = done
	go func() {
		defer close(done)
		defer guard(what)
		if prev != nil {
			<-prev
		}
		if err := f(); err != nil {
			log.Printf("%s: %v", what, err)
		}
	}()
	return done
}

// runLocked = queueLocked yang melepas mu dan menunggu f paling lama hostMuteWait.
func (m *hostMutes) runLocked(what string, f func() error) {
	if m.set == nil {
		m.mu.Unlock()
		return
	}
	done := m.queueLocked(what, f)
	m.mu.Unlock()
	select {
	case <-done:
	case <-time.After(hostMuteWait):
		log.Printf("%s: layanan suara Windows tidak menjawab dalam %v, ditinggal", what, hostMuteWait)
	}
}
