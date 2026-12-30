package lend

// Mikrofon virtual di PC yang diremote (rencana/desain/mic-kamera.md): suara dari pengontrol diputar ke ujung "putar" sebuah kabel
// audio virtual, dan program di PC ini memilih ujung "rekam"-nya sebagai mikrofon. Di sini, tanpa Win32 supaya bisa dites di Linux:
// dari daftar perangkat suara, cari kedua ujung yang berpasangan. FarGrip tidak memasang drivernya.
//
// Nama perangkat di Windows = "<ujung> (<driver>)", menurut WASAPI. Bagian depannya mengikuti bahasa
// Windows ("Speakers", "Lautsprecher") dan bisa diganti pengguna; nama drivernya tidak. Karena itu yang dicocokkan nama drivernya,
// dan bagian depan hanya untuk membedakan beberapa ujung milik satu driver.

import (
	"regexp"
	"slices"
	"strings"
)

// AudioEnd = satu perangkat suara Windows yang aktif.
type AudioEnd struct {
	ID      string
	Name    string // nama lengkapnya, mis. "CABLE Input (VB-Audio Virtual Cable)"
	Driver  string // nama drivernya; kosong = ambil dari kurung terakhir Name
	Out     bool   // true = perangkat putar, false = perangkat rekam
	Default bool   // perangkat bawaan Windows; loopback sesi merekam yang ini
	Calls   bool   // perangkat bawaan Windows untuk program komunikasi: rapat biasanya memutar suaranya ke sini
}

// AudioCable = satu kabel virtual: yang diputar ke Play terdengar di Mic.
type AudioCable struct {
	Kind  string // jenisnya, untuk teks bantuan: "vbcable", "vac", "steam", "voicemeeter"
	Play  AudioEnd
	Spare []AudioEnd // ujung putar lain dari kabel yang sama; dipakai bila Play menolak dibuka
	Mic   AudioEnd
	Mixer bool // hanya tersambung selama programnya (VoiceMeeter) terbuka dan jalurnya menyala
	// Salah satu ujung putarnya sedang menjadi speaker bawaan PC ini, jadi suara PC (Speaker) atau suara rapat (Calls) ikut masuk ke
	// mikrofonnya. Alone = PC ini tidak punya perangkat putar lain, jadi tidak ada yang bisa dipilih sebagai gantinya; tanpa itu
	// cukup minta orangnya memilih speaker lain di Windows.
	Speaker bool
	Calls   bool
	Alone   bool
}

// busy: kabelnya belum bisa dipakai tanpa gema.
func (c AudioCable) busy() bool { return c.Speaker || c.Calls }

// cableRule = satu jenis kabel. key mengambil nomor / nama kabel dari bagian depan nama; dua ujung berpasangan bila kuncinya sama.
type cableRule struct {
	kind   string
	driver *regexp.Regexp // terhadap nama driver dengan huruf kecil
	key    func(driver, front string, out bool) (key string, ok bool)
	mixer  bool
}

func byDriver(driver, _ string, _ bool) (string, bool) { return driver, true }

// vbKey: kabel A sampai D pernah tercatat dengan dan tanpa "Virtual" di nama drivernya.
func vbKey(driver, _ string, _ bool) (string, bool) {
	return strings.Replace(driver, "virtual ", "", 1), true
}

// Urutannya = urutan pilihan bila ada beberapa.
var cableRules = []cableRule{
	{kind: "vbcable", driver: regexp.MustCompile(`^vb-audio ((virtual )?cable( [a-d])?|hi-fi cable)$`), key: vbKey},
	{kind: "vac", driver: regexp.MustCompile(`^virtual audio cable$`), key: vacKey},
	// "Steam Streaming Speakers" sengaja tidak: itu speaker, tanpa ujung rekam
	{kind: "steam", driver: regexp.MustCompile(`^steam streaming microphone$`), key: byDriver},
	{kind: "voicemeeter", driver: regexp.MustCompile(`^vb-audio voicemeeter( aux)? vaio3?$`), key: meeterKey, mixer: true},
}

var (
	vacLine = regexp.MustCompile(`^(.*\S)\s+(\d+)$`)
	dupName = regexp.MustCompile(`^\d+- `) // awalan Windows untuk driver bernama sama: "2- Steam Streaming Microphone"
)

// vacKey: "Line 1", "Mic 2", ...: nomornya nomor kabel. Tanpa nomor hanya berpasangan bila cuma ada satu (AudioCables).
func vacKey(_, front string, _ bool) (string, bool) {
	if m := vacLine.FindStringSubmatch(front); m != nil {
		return m[2], true
	}
	return "", true
}

// meeterKey: Input / AUX Input / VAIO3 Input berpasangan dengan Out B1 / B2 / B3, dulu bernama Output / Aux Output / VAIO3 Output.
// Out A1..A5 milik keluaran perangkat keras, bukan mikrofon ini.
func meeterKey(_, front string, out bool) (string, bool) {
	f := strings.Join(strings.Fields(strings.ToLower(front)), " ")
	if out {
		k, ok := map[string]string{"voicemeeter input": "1", "voicemeeter aux input": "2", "voicemeeter vaio3 input": "3"}[f]
		return k, ok
	}
	k, ok := map[string]string{"voicemeeter out b1": "1", "voicemeeter output": "1", "voicemeeter out b2": "2",
		"voicemeeter aux output": "2", "voicemeeter out b3": "3", "voicemeeter vaio3 output": "3"}[f]
	return k, ok
}

// split memisahkan "<ujung> (<driver>)".
func (e AudioEnd) split() (front, driver string) {
	front, driver = strings.TrimSpace(e.Name), e.Driver
	if i := strings.LastIndex(front, " ("); i >= 0 && strings.HasSuffix(front, ")") {
		if driver == "" {
			driver = front[i+2 : len(front)-1]
		}
		front = front[:i]
	}
	return front, strings.ToLower(dupName.ReplaceAllString(strings.TrimSpace(driver), ""))
}

// is16: ujung 16 kanal VB-CABLE, "CABLE In 16ch" atau "CABLE In 16 Ch" menurut versi drivernya.
func is16(e AudioEnd) int {
	if strings.Contains(strings.ToLower(strings.ReplaceAll(e.Name, " ", "")), "in16ch") {
		return 1
	}
	return 0
}

// countOuts = banyaknya perangkat putar.
func countOuts(devs []AudioEnd) (n int) {
	for _, d := range devs {
		if d.Out {
			n++
		}
	}
	return n
}

// AudioCables = semua kabel virtual yang kedua ujungnya ada, yang paling cocok lebih dulu; kosong = tidak ada. Ujung yang
// pasangannya tidak pasti dilewati: mikrofon yang salah membuat suaranya hilang tanpa sebab yang terlihat.
func AudioCables(devs []AudioEnd) []AudioCable {
	var found []AudioCable
	for _, r := range cableRules {
		outs, ins := map[string][]AudioEnd{}, map[string][]AudioEnd{}
		var keys []string
		for _, d := range devs {
			front, driver := d.split()
			if !r.driver.MatchString(driver) {
				continue
			}
			k, ok := r.key(driver, front, d.Out)
			switch {
			case !ok:
			case d.Out:
				if outs[k] == nil {
					keys = append(keys, k)
				}
				outs[k] = append(outs[k], d)
			default:
				ins[k] = append(ins[k], d)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			play := outs[k]
			if r.kind == "vbcable" { // semua ujung putarnya menuju ujung rekam yang sama; yang 16 kanal hanya cadangan
				slices.SortStableFunc(play, func(a, b AudioEnd) int { return is16(a) - is16(b) })
			} else if len(play) != 1 {
				continue
			}
			if len(ins[k]) != 1 {
				continue
			}
			c := AudioCable{Kind: r.kind, Play: play[0], Spare: play[1:], Mic: ins[k][0], Mixer: r.mixer}
			for _, d := range play {
				c.Speaker, c.Calls = c.Speaker || d.Default, c.Calls || d.Calls
			}
			c.Alone = c.busy() && countOuts(devs) == len(play)
			found = append(found, c)
		}
	}
	// kabel yang sudah dipakai sebagai speaker PC ini paling akhir; selain itu urutannya tetap
	slices.SortStableFunc(found, func(a, b AudioCable) int {
		switch {
		case a.busy() == b.busy():
			return 0
		case b.busy():
			return -1
		}
		return 1
	})
	return found
}

// has: id salah satu ujung putar kabel ini.
func (c AudioCable) has(id string) bool {
	return c.Play.ID == id || slices.ContainsFunc(c.Spare, func(e AudioEnd) bool { return e.ID == id })
}
