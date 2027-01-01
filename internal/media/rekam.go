package media

// Perekam layar FarGrip sendiri (perekam/perekam.c), pengganti program ffmpeg untuk gambar layar. Bedanya:
//   - gambarnya dikirim begitu Windows selesai menggambarnya, bukan menurut jam 1/60 detik yang bisa meleset hampir satu gambar penuh.
//     Layar yang diam hanya mengirim satu gambar per detik;
//   - gambar utuh, bitrate, dan kursor diganti lewat perintah, tanpa memulai ulang encodernya (±0,4 detik tanpa gambar);
//   - tiap gambar membawa kapan ia tampil di layar itu, jadi jedanya bisa diukur sampai ke layar pengontrol.
// Yang tidak bisa memakainya (perekamnya gagal, atau exe ini tidak membawanya) tetap memakai ffmpeg seperti dulu. Bagian yang tidak butuh
// Windows ada di sini supaya bisa dites di Linux; prosesnya di rekam_windows.go dan media_windows.go.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"fargrip/internal/network"
)

const (
	rekamHeadSize = 40
	rekamMaxFrame = 64 << 20 // byte: kepala yang menyebut lebih dari ini bukan dari perekam
	// Kode keluar perekam.c. Yang lain berarti perekamnya sendiri yang tidak bisa.
	rekamScreenChanged = 3 // ukuran atau susunan layarnya berganti: dimulai lagi sekarang juga
	rekamScreenGone    = 4 // layarnya sedang tidak boleh direkam, mis. layar kunci, atau monitornya dicabut
	rekamEncoderFailed = 5
)

// rekamHead = PotonganKepala di perekam.c. Waktunya QueryPerformanceCounter PC itu.
type rekamHead struct {
	Size              int
	Key, Fresh        bool          // gambar utuh; gambar baru, bukan ulangan gambar sebelumnya
	Work              time.Duration // lama mengerjakannya, tanpa menunggu gilirannya dikirim
	Shown, Took, Done int64         // selesai digambar Windows, ditangkap, dan selesai dikodekan
}

var errRekamHead = errors.New("aliran perekam rusak")

func readRekamHead(r io.Reader) (h rekamHead, err error) {
	var b [rekamHeadSize]byte
	if _, err = io.ReadFull(r, b[:]); err != nil {
		return h, err
	}
	n := binary.LittleEndian.Uint32(b[4:])
	if string(b[:4]) != "FGR1" || n > rekamMaxFrame {
		return h, errRekamHead
	}
	kind := binary.LittleEndian.Uint32(b[8:])
	at := func(i int) int64 { return int64(binary.LittleEndian.Uint64(b[i:])) }
	return rekamHead{Size: int(n), Key: kind&1 != 0, Fresh: kind&2 != 0, Work: time.Duration(binary.LittleEndian.Uint32(b[12:])) * time.Microsecond,
		Shown: at(16), Took: at(24), Done: at(32)}, nil
}

// rekamArgs = argumen perekam untuk encoder enc dan pengaturan s di layar bernama screen (nama Windows, mis. \\.\DISPLAY1). test: cukup
// beberapa gambar, tanpa dikirim. Pilihan encodernya sama dengan Media.Args, ditambah:
//   - strict=unofficial (Intel): tanpa itu encodernya mengisi tiap gambar sampai sebesar bitrate-nya, juga layar yang diam (±52 Mbps terus
//     menerus di 55 Mbps);
//   - gambar utuh yang diminta selalu IDR.
func rekamArgs(enc string, s network.VideoSettings, screen string, test bool) []string {
	chain, opts := "", ""
	switch enc {
	case "h264_qsv":
		chain, opts = "hwmap=derive_device=qsv,format=qsv", "preset=veryfast:low_power=1:look_ahead=0:async_depth=1:strict=unofficial:forced_idr=1"
		if s.MaxWidth > 0 {
			chain += fmt.Sprintf(",vpp_qsv=w=%d:h=-1", s.MaxWidth)
		}
	case "h264_nvenc", "h264_amf":
		if s.MaxWidth > 0 {
			chain = fmt.Sprintf("scale_d3d11=w=%d:h=-2", s.MaxWidth)
		}
		opts = "rc=cbr:preset=p1:tune=ull:zerolatency=1:delay=0:forced-idr=1"
		if enc == "h264_amf" { // lihat Media.Args
			opts = "rc=cbr:usage=ultralowlatency:quality=speed:async_depth=1:frame_skipping=0:forced_idr=1"
		}
	default:
		chain = "hwdownload,format=bgra"
		if s.MaxWidth > 0 {
			chain += fmt.Sprintf(",scale=%d:-2", s.MaxWidth)
		}
		chain += ",format=yuv420p"
		preset := "ultrafast"
		if s.Mode == network.ModeSmooth {
			preset = "superfast"
		}
		opts = "preset=" + preset + ":tune=zerolatency:forced-idr=1"
	}
	cursor := "0"
	if s.DrawCursor {
		cursor = "1"
	}
	a := []string{"-layar", screen, "-enc", enc, "-fps", strconv.Itoa(s.FPS), "-kbps", strconv.Itoa(s.BitrateKbps), "-vbv", strconv.Itoa(s.Vbv()),
		"-kursor", cursor, "-ekor", strconv.Itoa(max(network.TailFrames(s), 20)), "-opsi", opts}
	if chain != "" {
		a = append(a, "-rantai", chain)
	}
	if test {
		a = append(a, "-uji", "6")
	}
	return a
}

// rekamTunes: encoder itu menerima bitrate baru selagi jalan. Pembungkus AMD di ffmpeg tidak meneruskannya.
func rekamTunes(enc string) bool { return !strings.HasPrefix(enc, "h264_amf") }

// rekamTune = perintah supaya perekam yang jalan dengan was memakai now. ok = false: ada yang hanya bisa diganti dengan memulai ulang.
func rekamTune(enc string, was, now network.VideoSettings) (lines []string, ok bool) {
	same := now
	same.BitrateKbps, same.Spares, same.DrawCursor, same.LongTail = was.BitrateKbps, was.Spares, was.DrawCursor, was.LongTail
	if !cpuEncoder(enc) { // perlakuan Mulus: encoder kartu grafis hanya berbeda VBV-nya
		same.Mode = was.Mode
	}
	if same != was {
		return nil, false
	}
	if now.BitrateKbps != was.BitrateKbps || now.Vbv() != was.Vbv() {
		if !rekamTunes(enc) {
			return nil, false
		}
		lines = append(lines, fmt.Sprintf("b %d %d", now.BitrateKbps, now.Vbv()))
	}
	if now.DrawCursor != was.DrawCursor {
		lines = append(lines, map[bool]string{true: "c 1", false: "c 0"}[now.DrawCursor])
	}
	return lines, true
}

// RekamOrder = perintah line untuk perekam, disusun ulang dari angka-angkanya yang dibatasi; "" = bukan perintah yang dikenal. Dipakai agen
// SYSTEM untuk yang datang lewat pipanya.
func RekamOrder(line string) string {
	f := strings.Fields(line)
	n := func(i, lo, hi int) int {
		v, err := strconv.Atoi(f[i])
		if err != nil {
			v = lo
		}
		return clampInt(v, lo, hi)
	}
	switch {
	case len(f) == 1 && f[0] == "k":
		return "k"
	case len(f) == 3 && f[0] == "b":
		return fmt.Sprintf("b %d %d", n(1, 500, network.PickOldKbps), n(2, 20, 2*network.PickOldKbps/10))
	case len(f) == 2 && f[0] == "c":
		return fmt.Sprintf("c %d", n(1, 0, 1))
	}
	return ""
}

// RekamArgs = argumen perekam untuk agen SYSTEM: s sudah dibatasi OwnPicks.
func RekamArgs(enc string, s network.VideoSettings, screen string) []string {
	return rekamArgs(enc, s, screen, false)
}

// lagMeter = rata-rata bergerak ±20 gambar terakhir, milidetik.
type lagMeter struct{ grab, enc float64 }

func (l *lagMeter) add(grab, enc time.Duration) {
	mix := func(old float64, d time.Duration) float64 {
		ms := max(0, float64(d)/float64(time.Millisecond))
		if old == 0 {
			return ms
		}
		return old + (ms-old)/20
	}
	l.grab, l.enc = mix(l.grab, grab), mix(l.enc, enc)
}

// rtpGap = jarak antara gambar pada at dan gambar sebelumnya pada last, sebagai kelipatan utuh detak RTP. Dihitung dari waktunya sendiri, jadi
// pembulatannya tidak menumpuk: cap waktu RTP selalu menunjukkan kapan gambarnya tampil di PC itu.
func rtpGap(last, at time.Duration) time.Duration {
	ticks := (rtpTicks(at) - rtpTicks(last)) & math.MaxUint32 // cap waktunya 32 bit
	return time.Duration(ticks*int64(time.Second)/90000 + 2)  // yang dibulatkan ke bawah lagi oleh pion tetap ticks
}

func rtpTicks(at time.Duration) int64 {
	s, ns := int64(at/time.Second), int64(at%time.Second)
	return s*90000 + ns*90000/int64(time.Second)
}
