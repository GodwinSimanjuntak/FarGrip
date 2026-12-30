package host

import (
	"strings"
	"testing"

	"fargrip/internal/input"
	"fargrip/internal/media"
)

// Gerak mouse dari kanalnya sendiri sampai ke agen sebagai pesan yang sudah dikenalnya, dalam urutan yang benar terhadap klik; sesi
// lihat saja dan sesi yang sudah ditutup tidak mengirim apa pun.
func TestMoveChannelViaAgent(t *testing.T) {
	var sent []string
	s := &Session{Input: input.NewInput(&media.Media{}, nil)}
	s.Input.Virt = true // posisi tidak bergantung monitor runner CI
	s.Input.ViaAgent = func(d []byte) bool { sent = append(sent, string(d)); return true }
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
	s.Input.ViewOnly.Store(true)
	s.onMove([]byte(`["m",0.5,0.5,6,1]`))
	check("lihat saja", "")
	s.Input.ViewOnly.Store(false)
	s.gone.Store(true)
	s.onMove([]byte(`["m",0.1,0.5,7,1]`))
	check("sesi ditutup", "")
}
