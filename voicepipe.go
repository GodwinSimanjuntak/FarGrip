package main

// Suara pengontrol yang diputar proses tersendiri ("FarGrip.exe suara <perangkat>"). Dipakai bila kabelnya sekaligus speaker utama PC ini,
// seperti di PC tanpa speaker: sesi merekam speaker utama itu, jadi pengontrolnya mendengar suaranya sendiri. Windows bisa merekam semua
// suara kecuali dari satu proses (openRec di audio_windows.go), tetapi anak-anaknya ikut dikecualikan. Karena itu bukan proses FarGrip
// sendiri: Zoom yang dibuka lewat Peluncur Cepat ikut hilang dari sesi.
//
// Penyangganya (voiceBuf) tetap di FarGrip. Pemutarnya hanya memegang kartu suara, dan meminta isinya lewat pipa dengan irama kartu itu.
// Semua angkanya little-endian:
//
//	pemutar -> FarGrip   voicePipeOpen sesudah perangkatnya terbuka, lalu banyaknya sampel yang diminta (uint16) berulang kali;
//	                     0 = berhenti, dan sebabnya menyusul sebagai teks
//	FarGrip -> pemutar   sampel int16 sebanyak itu; pipanya ditutup = selesai

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	voicePipeOpen = 0xffff
	voicePipeMax  = voiceRate / 5 // paling banyak sekali minta
)

// serveVoice melayani satu pemutar sampai ia berhenti atau pipanya tertutup, dan mengembalikan sebabnya. opened dipanggil begitu
// perangkatnya terbuka.
func serveVoice(r io.Reader, w io.Writer, pull func([]int16), opened func()) error {
	var pcm [voicePipeMax]int16
	raw := make([]byte, 2*voicePipeMax)
	for {
		if _, err := io.ReadFull(r, raw[:2]); err != nil {
			return errors.New("pemutarnya berakhir")
		}
		switch n := int(binary.LittleEndian.Uint16(raw)); {
		case n == voicePipeOpen:
			opened()
		case n == 0:
			why, _ := io.ReadAll(io.LimitReader(r, 500))
			return errors.New(strings.TrimSpace(string(why)))
		case n > voicePipeMax:
			return fmt.Errorf("pemutarnya meminta %d sampel sekaligus", n)
		default:
			pull(pcm[:n])
			for i, v := range pcm[:n] {
				binary.LittleEndian.PutUint16(raw[2*i:], uint16(v))
			}
			if _, err := w.Write(raw[:2*n]); err != nil {
				return errors.New("pemutarnya berakhir")
			}
		}
	}
}

// voiceAsker = sisi pemutarnya.
type voiceAsker struct {
	r    io.Reader
	w    io.Writer
	quit chan struct{} // tertutup begitu FarGrip menutup pipanya
	over bool          // sudah tertutup; hanya disentuh utas audionya
	raw  [2 * voicePipeMax]byte
}

func newVoiceAsker(r io.Reader, w io.Writer) *voiceAsker {
	return &voiceAsker{r: r, w: w, quit: make(chan struct{})}
}

func (a *voiceAsker) say(n int) error {
	_, err := a.w.Write(binary.LittleEndian.AppendUint16(nil, uint16(n)))
	return err
}

func (a *voiceAsker) opened() { a.say(voicePipeOpen) }

// pull mengisi out dengan jawaban FarGrip; sunyi sesudah pipanya tertutup.
func (a *voiceAsker) pull(out []int16) {
	for len(out) > 0 && !a.over {
		n := min(len(out), voicePipeMax)
		err := a.say(n)
		if err == nil {
			_, err = io.ReadFull(a.r, a.raw[:2*n])
		}
		if err != nil {
			a.over = true
			close(a.quit)
			break
		}
		for i := range out[:n] {
			out[i] = int16(binary.LittleEndian.Uint16(a.raw[2*i:]))
		}
		out = out[n:]
	}
	clear(out)
}

// ended mengabarkan sebab berhentinya.
func (a *voiceAsker) ended(err error) {
	if a.say(0) == nil {
		io.WriteString(a.w, err.Error())
	}
}
