package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestAudioCables(t *testing.T) {
	const cabO, cabI = `>CABLE Input (VB-Audio Virtual Cable)`, `<CABLE Output (VB-Audio Virtual Cable)`
	const real = `>Speakers (Realtek(R) Audio) | <Microphone Array (Realtek(R) Audio) | `
	for name, c := range map[string]struct{ devs, want string }{
		"tidak ada kabel":                                   {real + `>Headphones (USB Audio (CABLE Input))`, ``},
		"tidak ada perangkat sama sekali":                   {``, ``},
		"VB-CABLE":                                          {real + cabO + ` | ` + cabI, `vbcable CABLE Input>CABLE Output`},
		"VB-CABLE dengan ujung 16 kanal lebih dulu":         {`>CABLE In 16ch (VB-Audio Virtual Cable) | ` + cabO + ` | ` + cabI, `vbcable CABLE Input>CABLE Output cadangan CABLE In 16ch`},
		"hanya satu ujung (yang lain dimatikan di Windows)": {real + cabO, ``},
		"namanya diganti pengguna, Windows bahasa lain": {
			`>Lautsprecher (VB-Audio Virtual Cable) | <Mikrofon Rapat (VB-Audio Virtual Cable)`, `vbcable Lautsprecher>Mikrofon Rapat`},
		"A dan B berpasangan masing-masing": {
			`>CABLE-B Input (VB-Audio Cable B) | >CABLE-A Input (VB-Audio Cable A) | <CABLE-A Output (VB-Audio Cable A) | <CABLE-B Output (VB-Audio Cable B)`,
			`vbcable CABLE-A Input>CABLE-A Output, vbcable CABLE-B Input>CABLE-B Output`},
		"ujung A tidak dipasangkan dengan ujung B": {`>CABLE-A Input (VB-Audio Cable A) | <CABLE-B Output (VB-Audio Cable B)`, ``},
		"kabel yang menjadi speaker bawaan PC ini paling akhir": {
			`!` + cabO + ` | ` + cabI + ` | >Speakers (Steam Streaming Microphone) | <Microphone (Steam Streaming Microphone)`,
			`steam Speakers>Microphone, vbcable CABLE Input>CABLE Output speaker`},
		"mikrofon Steam, bukan speakernya": {
			`>Speakers (Steam Streaming Speakers) | >Altavoces (2- Steam Streaming Microphone) | <Micrófono (2- Steam Streaming Microphone)`,
			`steam Altavoces>Micrófono`},
		"speaker Steam saja": {`>Speakers (Steam Streaming Speakers) | <Microphone (Realtek(R) Audio)`, ``},
		"Virtual Audio Cable: nomor yang sama": {
			`>Line 2 (Virtual Audio Cable) | >Line 1 (Virtual Audio Cable) | <Line 1 (Virtual Audio Cable) | <Mic 2 (Virtual Audio Cable)`,
			`vac Line 1>Line 1, vac Line 2>Mic 2`},
		"Virtual Audio Cable tanpa nomor: satu kabel":  {`>Speakers (Virtual Audio Cable) | <Microphone (Virtual Audio Cable)`, `vac Speakers>Microphone`},
		"Virtual Audio Cable tanpa nomor: tidak pasti": {`>Speakers (Virtual Audio Cable) | >Speakers (Virtual Audio Cable) | <Microphone (Virtual Audio Cable)`, ``},
		// daftar yang tercatat di PC sungguhan, atau di tes proyek lain yang menirunya
		"Windows build 26100, Driver Pack 46: ujung utamanya Speakers": {
			`>CABLE In 16 Ch (VB-Audio Virtual Cable) | !>Speakers (VB-Audio Virtual Cable) | <CABLE Output (VB-Audio Virtual Cable)`,
			`vbcable Speakers>CABLE Output cadangan CABLE In 16 Ch speaker sendirian`},
		"Windows 10, Inggris": {
			`!` + cabO + ` | >Speakers (FxSound Audio Enhancer) | >Headphones (2- PWFMT4 Stereo) | >Speakers (Realtek High Definition Audio) | ` +
				`>CABLE In 16ch (VB-Audio Virtual Cable) | ` + cabI, `vbcable CABLE Input>CABLE Output cadangan CABLE In 16ch speaker`},
		"Windows Tionghoa": {
			`>扬声器 (Realtek(R) Audio) | >扬声器 (VB-Audio Virtual Cable) | >CABLE In 16 Ch (VB-Audio Virtual Cable) | <麦克风阵列 (Realtek(R) Audio) | ` + cabI,
			`vbcable 扬声器>CABLE Output cadangan CABLE In 16 Ch`},
		"Windows Tionghoa, dengan perangkat Steam": {
			`>扬声器 (Realtek(R) Audio) | >扬声器 (VIVE Virtual Audio Device) | ` + cabO + ` | >扬声器 (Steam Streaming Microphone) | >扬声器 (Steam Streaming Speakers) | ` +
				`>CABLE In 16ch (VB-Audio Virtual Cable) | ` + cabI, `vbcable CABLE Input>CABLE Output cadangan CABLE In 16ch`},
		"Windows Prancis": {
			`>Haut-parleurs (VB-Audio Virtual Cable) | >CABLE In 16 Ch (VB-Audio Virtual Cable) | <Microphone (USB Headset) | ` + cabI,
			`vbcable Haut-parleurs>CABLE Output cadangan CABLE In 16 Ch`},
		"Windows Italia": {
			`>CABLE In 16 Ch (VB-Audio Virtual Cable) | >Altoparlanti (Logitech G432 Gaming Headset) | >Altoparlanti (VB-Audio Virtual Cable) | ` + cabI,
			`vbcable Altoparlanti>CABLE Output cadangan CABLE In 16 Ch`},
		"Windows Tionghoa, kabel A": {`>虚拟扬声器 (VB-Audio Cable A) | <虚拟麦克风 (VB-Audio Cable A)`, `vbcable 虚拟扬声器>虚拟麦克风`},
		"nama driver kabel A dan B dengan Virtual": {
			`>CABLE-A In 16ch (VB-Audio Virtual Cable A) | >CABLE-B In 16ch (VB-Audio Virtual Cable B) | >CABLE-C Input (VB-Audio Cable C) | ` +
				`>CABLE-C Input (VB-Audio Voicemeeter VAIO) | >Voicemeeter In 1 (VB-Audio Voicemeeter VAIO) | !>Voicemeeter Input (VB-Audio Voicemeeter VAIO) | ` +
				`<CABLE-A Output (VB-Audio Cable A) | <CABLE-C Output (VB-Audio Cable C) | <Hi-Fi Cable Output (VB-Audio Hi-Fi Cable) | ` +
				`<Voicemeeter Out A1 (VB-Audio Voicemeeter VAIO) | <Voicemeeter Out B1 (VB-Audio Voicemeeter VAIO)`,
			`vbcable CABLE-A In 16ch>CABLE-A Output, vbcable CABLE-C Input>CABLE-C Output, voicemeeter Voicemeeter Input>Voicemeeter Out B1 mixer speaker`},
		"ujung 16 kanal diganti namanya":                        {cabO + ` | >Cadangan (VB-Audio Virtual Cable) | ` + cabI, `vbcable CABLE Input>CABLE Output cadangan Cadangan`},
		"speaker bawaan untuk panggilan saja":                   {real + `?` + cabO + ` | ` + cabI, `vbcable CABLE Input>CABLE Output panggilan`},
		"kabel satu-satunya perangkat putar, untuk semua peran": {`!?` + cabO + ` | ` + cabI, `vbcable CABLE Input>CABLE Output speaker panggilan sendirian`},
		"VB-CABLE didahulukan dari VoiceMeeter yang baru": {
			`>Voicemeeter Input (VB-Audio Voicemeeter VAIO) | <Voicemeeter Out B1 (VB-Audio Voicemeeter VAIO) | <Voicemeeter Out A1 (VB-Audio Voicemeeter VAIO) | ` + cabO + ` | ` + cabI,
			`vbcable CABLE Input>CABLE Output, voicemeeter Voicemeeter Input>Voicemeeter Out B1 mixer`},
		"VoiceMeeter lama, tiga jalur": {
			`>VoiceMeeter VAIO3 Input (VB-Audio VoiceMeeter VAIO3) | >VoiceMeeter Aux Input (VB-Audio VoiceMeeter AUX VAIO) | >VoiceMeeter Input (VB-Audio VoiceMeeter VAIO) | ` +
				`<VoiceMeeter Output (VB-Audio VoiceMeeter VAIO) | <VoiceMeeter Aux Output (VB-Audio VoiceMeeter AUX VAIO) | <VoiceMeeter VAIO3 Output (VB-Audio VoiceMeeter VAIO3)`,
			`voicemeeter VoiceMeeter Input>VoiceMeeter Output mixer, voicemeeter VoiceMeeter Aux Input>VoiceMeeter Aux Output mixer, ` +
				`voicemeeter VoiceMeeter VAIO3 Input>VoiceMeeter VAIO3 Output mixer`},
	} {
		var devs []audioEnd
		for i, s := range strings.Split(c.devs, " | ") { // ">" putar, "<" rekam; di depannya "!" = bawaan, "?" = bawaan untuk panggilan
			if s == "" {
				continue
			}
			rest, def := strings.CutPrefix(s, "!")
			rest, calls := strings.CutPrefix(rest, "?")
			devs = append(devs, audioEnd{ID: fmt.Sprint(i), Name: rest[1:], Out: rest[0] == '>', Default: def, Calls: calls})
		}
		var got []string
		for _, x := range audioCables(devs) {
			play, _ := x.Play.split()
			mic, _ := x.Mic.split()
			s := x.Kind + " " + play + ">" + mic
			if x.Mixer {
				s += " mixer"
			}
			for _, d := range x.Spare {
				front, _ := d.split()
				s += " cadangan " + front
			}
			for _, w := range []struct {
				on   bool
				word string
			}{{x.Speaker, " speaker"}, {x.Calls, " panggilan"}, {x.Alone, " sendirian"}} {
				if w.on {
					s += w.word
				}
			}
			got = append(got, s)
		}
		if g := strings.Join(got, ", "); g != c.want {
			t.Errorf("%s:\n  %s\nseharusnya\n  %s", name, g, c.want)
		}
	}
	// nama driver dari Windows mengalahkan yang tertulis di dalam kurung
	if n := len(audioCables([]audioEnd{{ID: "1", Name: "Suara rapat", Driver: "VB-Audio Virtual Cable", Out: true}, {ID: "2", Name: "CABLE Output (x)", Driver: "VB-Audio Virtual Cable"}})); n != 1 {
		t.Errorf("nama driver dari Windows tidak dipakai: %d kabel", n)
	}
}
