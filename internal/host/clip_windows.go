package host

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/transfer"
)

// Clipboard PC ini dan pengontrolnya memegang isi yang sama: yang terakhir disalin, di sisi mana pun.
//
// Yang disalin di sini dikabarkan saat itu juga ("clipnew"), lalu isinya menyusul bila bisa dipindahkan: teks atau gambar. Pengontrol
// lalu tidak menimpanya dengan isi lamanya waktu Ctrl+V: file yang barusan disalin di sini tetap tertempel di sini, dan tabel dari
// Excel tetap tabel. Yang sudah ada di clipboard sebelum sesinya tidak dikirim (bisa saja password).

const (
	clipLook  = 40 * time.Millisecond // jeda memeriksa nomor urut clipboard
	clipTries = 4                     // percobaan membaca, masing-masing sampai satu detik
)

// clipDesk = yang diketahui FarGrip tentang clipboard PC ini.
type clipDesk struct {
	mu    sync.Mutex // menulis clipboard + mencatat nomor urutnya sekaligus, supaya isi dari pengontrol tidak dikirim balik
	watch input.ClipWatch
	text  string        // teks yang sekarang ada di sini, selama nomor urutnya ...
	at    uint32        // ... masih ini
	gen   atomic.Uint64 // naik tiap isinya berganti: kiriman yang lama berhenti
}

// wrote mencatat isi yang barusan ditulis FarGrip. mu dipegang.
func (c *clipDesk) wrote(text string) {
	seq := input.ClipSeq()
	c.watch.Skip(seq)
	c.text, c.at = text, seq
}

// eachClip = sesi layar yang ikut memegang isi clipboard: isi clipboard PC ini hanya dikirim ke sana. Yang hanya diizinkan melihat tidak
// mendapatnya: yang disalin orang di PC ini, mis. password, tidak ada di layarnya (KAM-30).
func (h *Host) eachClip(f func(*Session)) {
	h.eachScreen(func(s *Session) {
		if !s.noClip.Load() && !s.Input.ViewOnly.Load() {
			f(s)
		}
	})
}

// setClip mengisi clipboard PC ini dengan isi dari sesi yang input-nya from: write menulisnya, text = isinya bila teks. Isinya tidak
// dikirim balik ke sana, dan pengontrol lain diberi tahu bahwa yang pernah mereka kirim sudah tidak ada.
func (h *Host) setClip(from *input.Input, text string, write func() error) error {
	c := &h.clip
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen.Add(1)
	if err := write(); err != nil {
		return err
	}
	c.wrote(text)
	input.ClipSettle()
	h.eachClip(func(s *Session) {
		if s.Input != from && s.newClip.Load() {
			s.send(map[string]any{"t": "clipnew", "gone": true})
		}
	})
	return nil
}

func (h *Host) setClipText(from *input.Input, text string) error {
	c := &h.clip
	c.mu.Lock()
	same := c.at != 0 && c.at == input.ClipSeq() && input.SameClipText(text, c.text)
	c.mu.Unlock()
	if same { // sudah ada di sini. Ditulis ulang, format lainnya (huruf tebal, tabel) hilang.
		return nil
	}
	return h.setClip(from, text, func() error { return input.WriteClipboardText(text) })
}

// setClipFiles mengisi clipboard PC ini dengan daftar file dari pengontrol (seperti Ctrl+C di File Explorer).
func (h *Host) setClipFiles(from *input.Input, paths []string) error {
	return h.setClip(from, "", func() error { return transfer.WriteClipboardFiles(paths) })
}

// onClipText menerima teks clipboard pengontrol lewat kanal input. Ctrl+V-nya menyusul di kanal yang sama.
func (s *Session) onClipText(text string) {
	if err := s.H.setClipText(s.Input, text); err != nil {
		log.Printf("clipboard: %v", err)
		s.send(map[string]any{"t": "clip-err"})
	}
}

// onClipPart menerima satu potongan gambar (clipimg) atau teks panjang (cliptext) dari clipboard pengontrol. Setelah lengkap isinya
// dimasukkan ke clipboard PC ini lalu dijawab "-ok", baru pengontrol menekan Ctrl+V di sini.
func (s *Session) onClipPart(t, id string, i, n int, d string) {
	fail := func(msg string) { s.send(map[string]any{"t": t + "-err", "id": id, "err": msg}) }
	if config.SystemMode || s.Input.ViewOnly.Load() {
		if i == 0 {
			fail("Tidak tersedia di sesi ini")
		}
		return
	}
	p, done, err := s.clipIn.Add(id, i, n, d)
	switch {
	case err != nil:
		log.Printf("%s dari client: %v", t, err)
		fail(err.Error())
	case done && t == "clipimg":
		if err := s.H.setClip(s.Input, "", func() error { return input.WriteClipboardImage(p) }); err != nil {
			log.Printf("gambar clipboard dari client: %v", err)
			fail("Gambar tidak bisa dimasukkan ke clipboard PC itu")
			return
		}
		s.send(map[string]any{"t": "clipimg-ok", "id": id})
	case done:
		if err := s.H.setClipText(s.Input, string(p)); err != nil {
			log.Printf("teks clipboard dari client: %v", err)
			fail("Teks tidak bisa dimasukkan ke clipboard PC itu")
			return
		}
		s.send(map[string]any{"t": "cliptext-ok", "id": id})
	}
}

// watchClip mengirim yang disalin di PC ini ke pengontrolnya.
func (h *Host) watchClip() {
	t := time.NewTicker(clipLook)
	defer t.Stop()
	idle, tries := true, 0
	for range t.C {
		n := 0
		h.eachClip(func(*Session) { n++ })
		if n == 0 {
			idle = true
			continue
		}
		c := &h.clip
		c.mu.Lock()
		seq := input.ClipSeq()
		if idle { // baru ada pengontrolnya: yang disalin sebelum itu bukan untuknya
			idle = false
			c.watch.Skip(seq)
		}
		fresh, ready := c.watch.Look(seq, time.Now())
		c.mu.Unlock()
		if fresh {
			tries = 0
			c.gen.Add(1)
			h.eachClip(func(s *Session) {
				if s.newClip.Load() {
					s.send(map[string]any{"t": "clipnew"})
				}
			})
		}
		if ready && !h.sendClip(seq) {
			if tries++; tries < clipTries {
				c.mu.Lock()
				c.watch.Again(time.Now())
				c.mu.Unlock()
			}
		}
	}
}

// sendClip mengirim isi clipboard PC ini, yang bernomor seq. false = belum terbaca karena sedang dipegang program lain.
func (h *Host) sendClip(seq uint32) bool {
	defer common.Guard("clipboard")
	c, gen := &h.clip, h.clip.gen.Load()
	switch input.ClipKind() {
	case "":
		h.eachClip(func(s *Session) {
			if s.newClip.Load() {
				s.send(map[string]any{"t": "clipnew", "gone": true})
			}
		})
	case "image":
		go h.sendClipImage(gen) // dibaca dan dijadikan PNG di luar loop ini: gambar 4K bisa satu detik
	case "text":
		text, err := input.ReadClipboardText()
		if errors.Is(err, input.ErrClipboardBig) {
			h.eachClip(func(s *Session) { s.send(map[string]any{"t": "cliptext-big"}) })
			return true
		}
		if err != nil {
			log.Printf("clipboard: %v", err)
			return !errors.Is(err, input.ErrClipboardBusy)
		}
		c.mu.Lock()
		stale := c.gen.Load() != gen // selagi dibaca, pengontrol mengisinya dengan yang lebih baru
		if !stale {
			c.text, c.at = text, seq
		}
		c.mu.Unlock()
		if text != "" && !stale {
			h.sendClipText(text, gen)
		}
	}
	return true
}

func (h *Host) sendClipText(text string, gen uint64) {
	msg := map[string]any{"t": "clip", "text": text}
	b, _ := json.Marshal(msg)
	var parts []map[string]any
	h.eachClip(func(s *Session) {
		cut := s.newClip.Load()
		switch {
		case len(b) <= input.ClipOneMax || !cut && len(b) <= input.ClipOldMax:
			s.send(msg)
		case cut:
			if parts == nil {
				parts = input.ClipParts("cliptext", strconv.FormatUint(gen, 10), []byte(text))
			}
			go s.sendClipParts(parts, gen)
		}
	})
}

// sendClipImage mengirim gambar di clipboard PC ini (Win+Shift+S, Print Screen, salin gambar) ke semua penonton,
// supaya bisa langsung ditempel di PC mereka. gen = nomor isi clipboard; kiriman berhenti bila isinya berganti.
func (h *Host) sendClipImage(gen uint64) {
	defer common.Guard("clipimg")
	p, err := input.ReadClipboardImage()
	if err != nil {
		if !errors.Is(err, input.ErrClipboardNoImage) {
			log.Printf("gambar clipboard: %v", err)
		}
		return
	}
	if h.clip.gen.Load() != gen {
		return
	}
	if len(p) > input.ClipImgMax {
		log.Printf("gambar clipboard %d KB terlalu besar untuk dikirim (maks %d MB)", len(p)>>10, input.ClipImgMax>>20)
		h.eachClip(func(s *Session) { s.send(map[string]any{"t": "clipimg-big", "size": len(p)}) })
		return
	}
	msgs := input.ClipChunks(strconv.FormatUint(gen, 10), p)
	h.eachClip(func(s *Session) { go s.sendClipParts(msgs, gen) })
}

// sendClipParts mengirim potongannya sedikit demi sedikit, supaya pesan lain di kanal ctrl (kursor, info)
// tidak tertahan lama di belakang isi yang besar.
func (s *Session) sendClipParts(msgs []map[string]any, gen uint64) {
	defer common.Guard("clipboard")
	stop := func() bool { return s.gone.Load() || s.noClip.Load() || s.H.clip.gen.Load() != gen }
	for _, m := range msgs {
		for s.Ctrl != nil && s.Ctrl.BufferedAmount() > 256<<10 {
			if stop() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if stop() {
			return
		}
		s.send(m)
	}
}

// serveClip: clipboard PC ini untuk jendela sesi aplikasi. Halaman biasa hanya boleh membaca dan mengisinya selagi jendelanya aktif,
// dan tidak tahu kapan isinya berganti; lewat sini tahu, dari nomor urutnya.
//
//	GET ?peek=1        {seq} saja
//	GET ?have=NOMOR    {seq, kind, text}; isinya hanya bila nomornya bukan NOMOR
//	POST ?seq=NOMOR    mengisinya dengan teks atau PNG (Content-Type image/png), lalu {seq}. Dengan seq: hanya bila isinya masih yang
//	                   bernomor itu, selain itu 409
func serveClip(w http.ResponseWriter, r *http.Request) {
	seq := input.ClipSeq()
	answer := func(code int, m map[string]any) {
		w.Header().Set("Cache-Control", "no-store")
		if code != http.StatusOK {
			w.WriteHeader(code)
		}
		common.WriteJSON(w, m)
	}
	number := func(k string) (uint32, bool) {
		n, err := strconv.ParseUint(r.URL.Query().Get(k), 10, 32)
		return uint32(n), err == nil
	}
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, input.ClipImgMax))
		if err != nil {
			answer(http.StatusRequestEntityTooLarge, map[string]any{"seq": seq})
			return
		}
		if want, ok := number("seq"); ok && want != seq {
			answer(http.StatusConflict, map[string]any{"seq": seq})
			return
		}
		if r.Header.Get("Content-Type") == "image/png" {
			err = input.WriteClipboardImage(b)
		} else {
			err = input.WriteClipboardText(string(b))
		}
		if err != nil {
			log.Printf("clipboard: %v", err)
			answer(http.StatusServiceUnavailable, map[string]any{"seq": input.ClipSeq()})
			return
		}
		answer(http.StatusOK, map[string]any{"seq": input.ClipSeq()})
		return
	}
	m := map[string]any{"seq": seq}
	if have, ok := number("have"); ok && have == seq || r.URL.Query().Has("peek") {
		answer(http.StatusOK, m)
		return
	}
	m["kind"] = input.ClipKind()
	if m["kind"] == "text" {
		switch text, err := input.ReadClipboardText(); {
		case err == nil:
			m["text"] = text
		case errors.Is(err, input.ErrClipboardBig):
			m["big"] = true
		default:
			answer(http.StatusServiceUnavailable, m)
			return
		}
	}
	answer(http.StatusOK, m)
}
