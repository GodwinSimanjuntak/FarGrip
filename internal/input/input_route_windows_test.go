package input

import (
	"strings"
	"testing"

	"fargrip/internal/agent"
	"fargrip/internal/media"

	"golang.org/x/sys/windows"
)

// Input desktop biasa lewat agen SYSTEM (jendela Administrator seperti Task Manager tetap bisa dikendalikan):
// posisi mouse dihitung di host, clipboard tetap di host, tampilan-saja tetap menolak semuanya.
func TestInputViaAgent(t *testing.T) {
	var sent []string
	clip := ""
	in := NewInput(&media.Media{}, func(s string) { clip = s })
	in.Virt = true // posisi tidak bergantung monitor runner CI
	in.ViaAgent = func(d []byte) bool { sent = append(sent, string(d)); return true }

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
	in.ViewOnly.Store(true)
	in.Handle([]byte(`["k","KeyA",1]`))
	in.Combo([]string{"MetaLeft"})
	if len(sent) != 0 {
		t.Fatalf("tampilan-saja tetap mengirim input: %v", sent)
	}
}

func TestComboViaAgent(t *testing.T) {
	var sent []string
	in := NewInput(&media.Media{}, nil)
	in.ViaAgent = func(d []byte) bool { sent = append(sent, string(d)); return true }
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
	in := NewInput(&media.Media{}, nil)
	in.Virt = true
	in.ViaAgent = func([]byte) bool { calls++; return false }
	in.Handle([]byte(`["w",0,0]`))
	in.Combo([]string{"BukanTombol"})
	if calls != 2 {
		t.Fatalf("agen dicoba %d kali, harusnya 2", calls)
	}
}

func TestIntegrityLevel(t *testing.T) {
	lvl, err := agent.IntegrityLevel(windows.GetCurrentProcessToken())
	if err != nil {
		t.Fatal(err)
	}
	if lvl < 0x2000 || lvl > 0x4000 {
		t.Fatalf("tingkat integritas proses tes 0x%x, harusnya medium..system", lvl)
	}
	t.Logf("tingkat integritas proses tes: 0x%x", lvl)
	name, blocked := agent.ForegroundBlocked()
	t.Logf("jendela di depan: %q, diblokir: %v", name, blocked)
}

func TestElevMsg(t *testing.T) {
	m := agent.ElevMsg(true, "Taskmgr.exe", "none")
	if m["t"] != "elev" || m["on"] != true || m["app"] != "Taskmgr" || m["svc"] != "none" {
		t.Fatalf("pesan: %v", m)
	}
	if m := agent.ElevMsg(false, "", ""); m["on"] != false || m["app"] != "" {
		t.Fatalf("pesan mati: %v", m)
	}
}

// Setiap jalur input mengenali pintasan darurat yang diketik pengontrol sebelum F12-nya dikirim (Input.OnShortcut). F12
// lainnya, dan F12 saat layar privasi tidak menyala (OnShortcut = false), tetap dikirim.
func TestInputCatchesShortcut(t *testing.T) {
	defer PrivSent.Clear()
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
			PrivSent.Clear()
			sent, caught := "", 0
			took := func(d []byte) bool { sent += string(d); return true }
			in := NewInput(&media.Media{}, nil)
			in.ViaAgent = took // kombinasi juga lewat sini
			if path == "layar aman" {
				in.Fwd = took
			}
			in.OnShortcut = func() bool { caught++; return c.open }
			c.do(in, func(down bool, codes ...string) {
				for _, code := range codes {
					in.Handle(KeyMsg(code, down))
				}
			})
			if got := strings.Contains(sent, string(KeyMsg("F12", true))); got == c.caught || c.open && (caught == 1) != c.caught {
				t.Errorf("%s, %s: F12 dikirim %v, dikenali %d kali; harusnya dikenali %v", path, c.what, got, caught, c.caught)
			}
		}
	}
}
