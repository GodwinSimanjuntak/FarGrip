package media

// Bisu speaker PC ini selama sesi, tanpa Win32, supaya bisa dites di Linux. Pemanggilannya ke Windows: SetHostMute
// (audio_windows.go).

import (
	"fmt"
	"log"
	"sync"
	"time"

	"fargrip/internal/common"
)

// HostMuteWait = paling lama pemanggil menunggu layanan suara Windows. Yang lewat ditinggal: layanan yang macet tidak boleh menahan
// sesi yang sedang ditutup, atau penerima pesan hub.
const HostMuteWait = 2 * time.Second

// Jeda mencoba lagi bila suaranya tidak bisa dikembalikan, mis. layanan suaranya sedang mati: makin panjang sampai hostMuteRetryMax.
const (
	hostMuteRetry    = time.Second
	hostMuteRetryMax = 10 * time.Second // selama ini pilihan orang di PC itu bisa tertimpa sekali, jadi tidak panjang
)

// HostMutes menghitung sesi yang membisukan PC ini; status aslinya dikembalikan sesudah yang terakhir.
type HostMutes struct {
	Set   func(on bool) (prev bool, err error) // diisi sebelum dipakai; nil = tidak ada speaker yang diatur
	Pause time.Duration                        // jeda pertama mencoba lagi; 0 = hostMuteRetry

	Mu    sync.Mutex
	n     int
	orig  bool          // status bisu sebelum sesi pertama membisukan
	kept  bool          // orig terisi dan belum dikembalikan
	Retry bool          // again sedang jalan
	last  chan struct{} // tertutup setelah perintah terakhir selesai
}

func (m *HostMutes) On() {
	m.Mu.Lock()
	m.n++
	m.runLocked("bisukan PC", func() error {
		prev, err := m.Set(true)
		m.Mu.Lock()
		defer m.Mu.Unlock()
		if err == nil && !m.kept { // yang belum dikembalikan tetap yang asli, bukan bisu buatan sesi sebelumnya
			m.orig, m.kept = prev, true
		}
		return err
	})
}

// Off: satu sesi tidak lagi membisukan PC ini. restore = kembalikan suaranya, bila tidak ada sesi lain yang membisukannya.
func (m *HostMutes) Off(restore bool) {
	m.Mu.Lock()
	m.n--
	if m.n > 0 {
		m.Mu.Unlock()
		return
	}
	m.runLocked("kembalikan suara PC", func() error {
		if !restore { // pengontrol memilih membiarkannya bisu
			m.Mu.Lock()
			m.kept = false
			m.Mu.Unlock()
			return nil
		}
		err := m.restore()
		if err != nil {
			m.Mu.Lock()
			start := !m.Retry
			m.Retry = true
			m.Mu.Unlock()
			if start {
				go m.again()
			}
			err = fmt.Errorf("%w; dicoba lagi sampai berhasil", err)
		}
		return err
	})
}

// restore mengembalikan status asli. Perintah membisukan yang gagal tidak mengubah apa pun, jadi juga tidak ada yang dikembalikan.
func (m *HostMutes) restore() error {
	m.Mu.Lock()
	orig, kept := m.orig, m.kept
	m.Mu.Unlock()
	if !kept {
		return nil
	}
	var err error
	if !orig { // yang sudah bisu sejak awal masih bisu, atau sudah dinyalakan orang di PC itu
		_, err = m.Set(false)
	}
	if err == nil {
		m.Mu.Lock()
		m.kept = false
		m.Mu.Unlock()
	}
	return err
}

// again mencoba restore lagi sampai berhasil, atau sampai ada sesi yang membisukan lagi: akhir sesi itu yang mengembalikannya. Tidak
// menulis log tiap kali.
func (m *HostMutes) again() {
	defer common.Guard("kembalikan suara PC")
	pause := m.Pause
	if pause == 0 {
		pause = hostMuteRetry
	}
	for ; ; pause = min(2*pause, hostMuteRetryMax) {
		time.Sleep(pause)
		m.Mu.Lock()
		if m.n > 0 || !m.kept {
			m.Retry = false
			m.Mu.Unlock()
			return
		}
		done := m.queueLocked("kembalikan suara PC", func() error { m.restore(); return nil })
		m.Mu.Unlock()
		<-done
	}
}

// queueLocked menjalankan f sesudah perintah sebelumnya. Dipanggil dengan mu terkunci, supaya urutannya sama dengan hitungannya: suara
// yang dikembalikan tidak dibisukan lagi oleh perintah lama yang baru selesai.
func (m *HostMutes) queueLocked(what string, f func() error) (done chan struct{}) {
	prev := m.last
	done = make(chan struct{})
	m.last = done
	go func() {
		defer close(done)
		defer common.Guard(what)
		if prev != nil {
			<-prev
		}
		if err := f(); err != nil {
			log.Printf("%s: %v", what, err)
		}
	}()
	return done
}

// runLocked = queueLocked yang melepas mu dan menunggu f paling lama HostMuteWait.
func (m *HostMutes) runLocked(what string, f func() error) {
	if m.Set == nil {
		m.Mu.Unlock()
		return
	}
	done := m.queueLocked(what, f)
	m.Mu.Unlock()
	select {
	case <-done:
	case <-time.After(HostMuteWait):
		log.Printf("%s: layanan suara Windows tidak menjawab dalam %v, ditinggal", what, HostMuteWait)
	}
}
