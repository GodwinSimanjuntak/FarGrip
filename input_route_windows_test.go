package main

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Input desktop biasa lewat agen SYSTEM (jendela Administrator seperti Task Manager tetap bisa dikendalikan):
// posisi mouse dihitung di host, clipboard tetap di host, tampilan-saja tetap menolak semuanya.
func TestInputViaAgent(t *testing.T) {
	var sent []string
	clip := ""
	in := NewInput(&Media{}, func(s string) { clip = s })
	in.virt = true // posisi tidak bergantung monitor runner CI
	in.viaAgent = func(d []byte) bool { sent = append(sent, string(d)); return true }

	in.Handle([]byte(`["m",0.5,0.25]`))
	in.Handle([]byte(`["k","KeyA",1]`))
	in.Handle([]byte(`["b",0,1]`))
	in.Handle([]byte(`["w",0,-120]`))
	in.Handle([]byte(`["t","halo"]`))
	in.Handle([]byte(`["c","isi clipboard"]`))
	in.Handle([]byte(`["rel"]`))
	want := []string{`["M",32767,16383]`, `["k","KeyA",1]`, `["b",0,1]`, `["w",0,-120]`, `["t","halo"]`}
	if strings.Join(sent, " ") != strings.Join(want, " ") {
		t.Fatalf("ke agen:\n  %v\nharusnya\n  %v", sent, want)
	}
	if clip != "isi clipboard" {
		t.Fatalf("clipboard harus diisi di host, dapat %q", clip)
	}

	sent = nil
	in.viewOnly.Store(true)
	in.Handle([]byte(`["k","KeyA",1]`))
	in.Combo([]string{"MetaLeft"})
	if len(sent) != 0 {
		t.Fatalf("tampilan-saja tetap mengirim input: %v", sent)
	}
}

// Gerak mouse dari kanalnya sendiri sampai ke agen sebagai pesan yang sudah dikenalnya, dalam urutan yang benar terhadap klik; sesi
// lihat saja dan sesi yang sudah ditutup tidak mengirim apa pun.
func TestMoveChannelViaAgent(t *testing.T) {
	var sent []string
	s := &Session{input: NewInput(&Media{}, nil)}
	s.input.virt = true // posisi tidak bergantung monitor runner CI
	s.input.viaAgent = func(d []byte) bool { sent = append(sent, string(d)); return true }
	check := func(what, want string) {
		t.Helper()
		if got := strings.Join(sent, " "); got != want {
			t.Fatalf("%s, ke agen:\n  %s\nharusnya\n  %s", what, got, want)
		}
		sent = nil
	}
	s.onMove([]byte(`["m",0.5,0.5,1,0]`))
	s.onMove([]byte(`["m",1,1,4,1]`)) // sesudah klik, tapi datang lebih dulu
	s.onInput([]byte(`["m",0.5,0.25,3]`))
	s.onInput([]byte(`["b",0,1]`))
	s.onMove([]byte(`["m",0,0,2,0]`)) // sebelum klik, tapi datang terlambat
	s.onMove([]byte(`["R",7,-3,5,1]`))
	check("dua kanal", `["M",32767,32767] ["M",32767,16383] ["b",0,1] ["M",65535,65535] ["r",7,-3]`)
	s.input.viewOnly.Store(true)
	s.onMove([]byte(`["m",0.5,0.5,6,1]`))
	check("lihat saja", "")
	s.input.viewOnly.Store(false)
	s.gone.Store(true)
	s.onMove([]byte(`["m",0.1,0.5,7,1]`))
	check("sesi ditutup", "")
}

func TestComboViaAgent(t *testing.T) {
	var sent []string
	in := NewInput(&Media{}, nil)
	in.viaAgent = func(d []byte) bool { sent = append(sent, string(d)); return true }
	in.Combo([]string{"ControlLeft", "ShiftLeft", "Escape"})
	want := `["k","ControlLeft",1] ["k","ShiftLeft",1] ["k","Escape",1] ["k","Escape",0] ["k","ShiftLeft",0] ["k","ControlLeft",0]`
	if got := strings.Join(sent, " "); got != want {
		t.Fatalf("kombinasi lewat agen:\n  %s\nharusnya\n  %s", got, want)
	}
}

// Agen tidak bisa dihubungi: input disuntikkan proses ini seperti dulu (di sini dengan pesan yang tidak menyuntikkan
// apa pun ke desktop runner: roda 0 dan kode tombol yang tidak dikenal).
func TestInputViaAgentFallback(t *testing.T) {
	calls := 0
	in := NewInput(&Media{}, nil)
	in.virt = true
	in.viaAgent = func([]byte) bool { calls++; return false }
	in.Handle([]byte(`["w",0,0]`))
	in.Combo([]string{"BukanTombol"})
	if calls != 2 {
		t.Fatalf("agen dicoba %d kali, harusnya 2", calls)
	}
}

func TestIntegrityLevel(t *testing.T) {
	lvl, err := integrityLevel(windows.GetCurrentProcessToken())
	if err != nil {
		t.Fatal(err)
	}
	if lvl < 0x2000 || lvl > 0x4000 {
		t.Fatalf("tingkat integritas proses tes 0x%x, harusnya medium..system", lvl)
	}
	t.Logf("tingkat integritas proses tes: 0x%x", lvl)
	name, blocked := foregroundBlocked()
	t.Logf("jendela di depan: %q, diblokir: %v", name, blocked)
}

func TestElevMsg(t *testing.T) {
	m := elevMsg(true, "Taskmgr.exe", "none")
	if m["t"] != "elev" || m["on"] != true || m["app"] != "Taskmgr" || m["svc"] != "none" {
		t.Fatalf("pesan: %v", m)
	}
	if m := elevMsg(false, "", ""); m["on"] != false || m["app"] != "" {
		t.Fatalf("pesan mati: %v", m)
	}
}

// Setiap jalur input mengenali pintasan darurat yang diketik pengontrol sebelum F12-nya dikirim (Input.onShortcut). F12
// lainnya, dan F12 saat layar privasi tidak menyala (onShortcut = false), tetap dikirim.
func TestInputCatchesShortcut(t *testing.T) {
	defer privSent.clear()
	all := []string{"ControlLeft", "AltLeft", "ShiftLeft", "F12"}
	for _, path := range []string{"agen", "layar aman"} {
		for _, c := range []struct {
			what         string
			open, caught bool
			do           func(in *Input, press func(down bool, codes ...string))
		}{
			{"diketik", true, true, func(in *Input, press func(bool, ...string)) { press(true, all...) }},
			{"kombinasi", true, true, func(in *Input, press func(bool, ...string)) { in.Combo(all) }},
			{"tidak menyala", false, false, func(in *Input, press func(bool, ...string)) { press(true, all...) }},
			{"F12 saja", true, false, func(in *Input, press func(bool, ...string)) { press(true, "F12") }},
			{"dilepas dulu", true, false, func(in *Input, press func(bool, ...string)) {
				press(true, all[:3]...)
				press(false, all[1])
				press(true, "F12")
			}},
			{"sesi berakhir", true, false, func(in *Input, press func(bool, ...string)) {
				press(true, all[:3]...)
				in.ReleaseAll()
				press(true, "F12")
			}},
		} {
			privSent.clear()
			sent, caught := "", 0
			took := func(d []byte) bool { sent += string(d); return true }
			in := NewInput(&Media{}, nil)
			in.viaAgent = took // kombinasi juga lewat sini
			if path == "layar aman" {
				in.fwd = took
			}
			in.onShortcut = func() bool { caught++; return c.open }
			c.do(in, func(down bool, codes ...string) {
				for _, code := range codes {
					in.Handle(keyMsg(code, down))
				}
			})
			if got := strings.Contains(sent, string(keyMsg("F12", true))); got == c.caught || c.open && (caught == 1) != c.caught {
				t.Errorf("%s, %s: F12 dikirim %v, dikenali %d kali; harusnya dikenali %v", path, c.what, got, caught, c.caught)
			}
		}
	}
}
