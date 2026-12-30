package privacy

// Layar virtual untuk "Matikan layar" (monoff.go): layar laptop, monitor DisplayPort, dan monitor yang tidak mengenal DDC/CI tidak punya perintah
// mati. Desktopnya dipindah ke layar virtual, lalu monitor aslinya dilepas dari Windows: sinyalnya hilang, dan ia mati sendiri, seperti dengan
// "Second screen only" di Win+P.
//
// Layar virtualnya buatan Virtual Display Driver (MIT, bertanda tangan SignPath Foundation), tidak diubah, ikut di dalam FarGrip.exe (build tag
// layarembed, disiapkan build.sh). Yang menjaga supaya layar aslinya selalu kembali:
//
//   - Drivernya hanya ditaruh di gudang driver Windows, sekali, atas permintaan orangnya. Selama tidak dipakai tidak ada perangkat atau
//     monitor tambahan di PC itu.
//   - Perangkatnya dibuat agen SYSTEM dan hidup selama pipa dari pemegang monitornya terbuka. FarGrip, pemegang itu, atau agennya yang
//     berhenti dengan cara apa pun menutupnya: layar virtualnya hilang, dan Windows kembali ke monitor aslinya sendiri.
//   - Susunan layarnya tidak pernah disimpan ke Windows, jadi sesudah PC-nya dimulai ulang semuanya seperti semula.
//   - Bila gambar dari layar virtualnya tidak sampai ke sesi, layar aslinya dikembalikan dan hanya digelapkan (Host.watchVirt).
//
// Aturannya di sini, tanpa Win32, supaya dites di Linux. Susunan layarnya: virtscreen_windows.go; driver dan perangkatnya: virtdriver_windows.go.

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
)

const (
	vddVersion = "26.12.3" // dibaca build.sh
	vddMonitor = "MTT1337" // pengenal monitor buatannya di jalur perangkat Windows
	vddDevice  = "MttVDD"  // pengenal perangkatnya di MttVDD.inf
	vddConfig  = "vdd_settings.xml"
)

// vddFiles = yang dibawa FarGrip.exe. Yang pertama dipasang; .cat memuat tanda tangannya.
var vddFiles = []string{"MttVDD.inf", "MttVDD.cat", "MttVDD.dll", "MttVDD-LICENSE.txt", "MttVDD-SUMBER.txt"}

// virtMode = layar virtual yang diminta: sebesar monitor yang digantikannya, dan digambar kartu grafis yang sama (nama menurut Windows; "" =
// biar drivernya yang memilih), supaya perekam layarnya tidak perlu berganti kartu.
type virtMode struct {
	W, H, Hz int
	GPU      string
}

// fit merapikan permintaan dari luar agen: ukuran yang tidak masuk akal diganti, dan nama kartu yang bukan teks biasa dibuang.
func (m virtMode) fit() virtMode {
	if m.W < 640 || m.W > 7680 || m.H < 480 || m.H > 4320 {
		m.W, m.H = 1920, 1080
	}
	m.W, m.H = m.W&^1, m.H&^1
	if m.Hz = min(m.Hz, 240); m.Hz < 24 {
		m.Hz = 60
	}
	if len(m.GPU) > 128 || strings.ContainsFunc(m.GPU, func(r rune) bool { return !unicode.IsPrint(r) }) {
		m.GPU = ""
	}
	return m
}

// settings = vdd_settings.xml untuk layar itu. Yang pertama di daftarnya dipakai Windows begitu layarnya muncul; sisanya supaya resolusinya masih
// bisa diganti dari sesi. Setelan lainnya bawaan drivernya.
func (m virtMode) settings() []byte {
	m = m.fit()
	gpu := "default"
	if m.GPU != "" {
		var b bytes.Buffer
		xml.EscapeText(&b, []byte(m.GPU))
		gpu = b.String()
	}
	var res strings.Builder
	seen := map[[2]int]bool{}
	for _, r := range [][2]int{{m.W, m.H}, {3840, 2160}, {2560, 1600}, {2560, 1440}, {1920, 1200}, {1920, 1080}, {1600, 900}, {1366, 768}, {1280, 720}} {
		if !seen[r] {
			seen[r] = true
			fmt.Fprintf(&res, "    <resolution><width>%d</width><height>%d</height><refresh_rate>%d</refresh_rate></resolution>\n", r[0], r[1], m.Hz)
		}
	}
	return []byte(`<?xml version='1.0' encoding='utf-8'?>
<!-- Ditulis FarGrip tiap kali layar virtualnya dibuat -->
<vdd_settings>
  <monitors><count>1</count></monitors>
  <gpu><friendlyname>` + gpu + `</friendlyname></gpu>
  <resolutions>
` + res.String() + `  </resolutions>
  <logging><SendLogsThroughPipe>false</SendLogsThroughPipe><logging>false</logging><debuglogging>false</debuglogging></logging>
  <colour><SDR10bit>false</SDR10bit><HDRPlus>false</HDRPlus><ColourFormat>RGB</ColourFormat></colour>
  <cursor><HardwareCursor>true</HardwareCursor><CursorMaxX>128</CursorMaxX><CursorMaxY>128</CursorMaxY><AlphaCursorSupport>true</AlphaCursorSupport><XorCursorSupportLevel>2</XorCursorSupportLevel></cursor>
  <edid><CustomEdid>false</CustomEdid><CustomDisplayId>false</CustomDisplayId><PreventSpoof>false</PreventSpoof><EdidCeaOverride>false</EdidCeaOverride></edid>
  <iddcx><D3D12SwapChain>true</D3D12SwapChain><VirtualI2c>false</VirtualI2c><StaticDesktopReencodeFrameCount>0</StaticDesktopReencodeFrameCount></iddcx>
</vdd_settings>
`)
}

// Peran "layar" di pipa agen (AgentHello.Act), dijawab dengan satu baris virtReply.
const (
	VirtSetup = "pasang" // taruh drivernya di Windows
	virtOpen  = "buka"   // buat layar virtualnya; ia ada selama pipanya terbuka
)

// virtReply: Err kosong = berhasil. Kalimatnya tampil di pengontrol.
type virtReply struct {
	Err string `json:"err,omitempty"`
}

// Yang belum ada supaya monitornya bisa dimatikan lewat layar virtual (MonReport.Need).
const (
	needSetup   = "pasang"  // drivernya; bisa dipasang dari jendela sesi
	needService = "layanan" // layanan FarGrip: tanpa itu tidak ada yang boleh membuat perangkatnya
	needUnlock  = "kunci"   // Windows-nya sedang terkunci; begitu dibuka monitornya dimatikan
	needNever   = "tidak"   // PC ini, atau FarGrip ini, tidak bisa
)

var (
	errVirtGone  = errors.New("layar virtualnya hilang")               // di tengah jalan, mis. agennya dimulai ulang
	errVirtLater = errors.New("Windows sedang terkunci atau bertanya") // susunan layarnya baru boleh diubah sesudahnya
)

// virtHW = layar virtual dan susunan layar PC ini (winVirt; tiruan di tes).
type virtHW interface {
	need() string                 // yang belum ada; "" = siap dipakai
	open() error                  // mencatat susunannya, membuat layar virtualnya, dan menunggu Windows mengenalnya
	lit() (n, all int, err error) // n = monitor asli yang masih menampilkan desktop, dari all
	only() error                  // melepas semuanya dari desktop
	close()                       // mengembalikan susunannya, lalu menghapus layar virtualnya. Juga bila open gagal di tengah jalan
}

const (
	virtTries = 4 // percobaan melepas monitor aslinya, berjarak virtPause
	virtBacks = 5 // sebanyak ini gangguannya (upset); sesudah monRested tanpa gangguan hitungannya dari awal
)

var virtPause = time.Second // var karena tes memakai yang pendek

// short: ada monitor yang tidak menuruti perintah matinya sendiri.
func (m *monDark) short() bool {
	list, err := m.hw.list()
	if err != nil {
		return false
	}
	for _, d := range list {
		_, dead := m.dead[d.Key]
		if why, _ := m.refuses(d, dead); why != "" {
			return true
		}
	}
	return false
}

// step = satu putaran hold. Bila semua monitor menuruti perintah matinya sendiri, desktopnya tidak disentuh; selain itu ia pindah ke layar
// virtual, dan kalau itu tidak bisa, monitornya hanya diredupkan.
func (m *monDark) step() (rep MonReport, ok bool) {
	if !m.wait(0) {
		return rep, false
	}
	if m.moved {
		if rep, ok = m.stay(false); m.moved || !ok {
			return rep, ok
		}
	}
	need := needNever
	m.later = false
	if m.virt != nil && !m.shy {
		if need = m.virt.need(); need == "" && m.short() {
			if rep, ok = m.move(); m.moved || !ok {
				return rep, ok
			}
		}
	}
	if rep, ok = m.off(); !ok || rep.Off >= rep.N {
		return rep, ok
	}
	if need == "" && !m.shy && !m.later { // mengaku mengenal perintahnya, tetapi tidak menurutinya
		if moved, ok := m.move(); m.moved || !ok {
			return moved, ok
		}
	}
	switch {
	case m.later:
		rep.Need = needUnlock
	case need != needNever:
		rep.Need = need
	}
	return rep, true
}

// move memindahkan desktopnya ke layar virtual. Bila tidak jalan di PC ini (moved tetap false), semuanya sudah kembali dan tidak dicoba lagi
// selama monitornya dipegang.
func (m *monDark) move() (rep MonReport, ok bool) {
	if err := m.virt.open(); err != nil {
		log.Printf("layar virtual tidak bisa dibuat: %v", err)
		m.virt.close()
		m.later = errors.Is(err, errVirtLater)
		m.shy = !m.later
		return rep, true
	}
	m.moved, m.since = true, m.now()
	if rep, ok = m.stay(true); ok && m.moved && rep.Off == 0 {
		log.Printf("monitor aslinya belum bisa dilepas, jadi layar virtualnya tidak dipakai (dicoba lagi: %v)", m.later)
		m.leave()
		m.shy = !m.later
	}
	return rep, ok
}

// stay: hanya layar virtualnya yang boleh menyala, juga sesudah kabel monitornya dicabut dan dipasang lagi, atau PC-nya bangun dari tidur.
// first = baru dibuat. moved menjadi false bila ia ditinggalkan: step lalu mencari cara lain, atau membuatnya lagi.
func (m *monDark) stay(first bool) (rep MonReport, ok bool) {
	m.later = false
	for i := 0; ; i++ {
		n, all, err := m.virt.lit()
		if errors.Is(err, errVirtGone) {
			m.leave()
			m.upset()
			return rep, true
		}
		rep = MonReport{N: all, Off: all - n, Virt: true}
		if err == nil && n == 0 {
			m.since = m.now()
			if !first {
				return rep, true
			}
			first = false // begitu layar virtualnya datang, Windows bisa menyusun layarnya sendiri sesudah kita: dilihat sekali lagi
			if !m.wait(virtPause) {
				return rep, false
			}
			continue
		}
		switch {
		case i >= virtTries || m.later:
			return rep, true
		case i > 0 && !m.wait(virtPause):
			return rep, false
		case i == 0 && !first && !m.upset(): // menyala lagi sendiri
			m.leave()
			return rep, true
		}
		if err == nil {
			err = m.virt.only()
		}
		if err != nil {
			log.Printf("monitor aslinya tidak bisa dilepas: %v", err)
		}
		m.later = errors.Is(err, errVirtLater)
	}
}

// upset menghitung gangguan selagi desktopnya di layar virtual: layar virtualnya hilang, atau ada yang menyalakan monitor aslinya lagi. false =
// terlalu sering, jadi tidak dipakai lagi: layarnya akan berkedip terus.
func (m *monDark) upset() bool {
	if m.now().Round(0).Sub(m.since.Round(0)) > monRested {
		m.backs = 0
	}
	if m.backs++; m.backs > virtBacks {
		log.Printf("layar virtualnya terus terganggu, jadi tidak dipakai lagi")
		m.shy = true
	}
	return !m.shy
}

// leave kembali ke monitor aslinya.
func (m *monDark) leave() {
	if m.moved {
		m.virt.close()
		m.moved = false
	}
}
