package host

import (
	"sort"
	"strings"
	"testing"

	"fargrip/internal/input"
)

// Sinkronkan clipboard (Pusat Kontrol): pengontrol yang mematikannya tidak lagi menerima isi clipboard PC ini
// (teks, gambar, kabar gambar terlalu besar); sesi lain dan sesi terminal tidak terpengaruh / tidak pernah menerima.
func TestClipSyncCtrl(t *testing.T) {
	in := func() *input.Input { return input.NewInput(nil, nil) }
	s := &Session{Input: in()}
	s.OnCtrl([]byte(`{"t":"clipsync","on":false}`))
	if !s.noClip.Load() {
		t.Fatal("clipsync off tidak dicatat")
	}
	s.OnCtrl([]byte(`{"t":"clipsync","on":true}`))
	if s.noClip.Load() {
		t.Fatal("clipsync on tidak dicatat")
	}

	on, off, term := &Session{Sid: "nyala", Input: in()}, &Session{Sid: "mati", Input: in()}, &Session{Sid: "terminal", Term: &TermSess{}, Input: in()}
	view := &Session{Sid: "lihat saja", Input: in()} // hanya diizinkan melihat: yang disalin di PC ini tidak ada di layarnya
	view.Input.ViewOnly.Store(true)
	off.noClip.Store(true)
	h := &Host{Sessions: map[string]*Session{"a": on, "b": off, "c": term, "d": view}}
	var got []string
	h.eachClip(func(s *Session) { got = append(got, s.Sid) })
	sort.Strings(got)
	if strings.Join(got, ",") != "nyala" {
		t.Fatalf("clipboard dikirim ke: %v", got)
	}

	for _, s := range []*Session{view, on, term} { // yang hanya diizinkan melihat juga tidak boleh mengunci PC ini
		s.OnCtrl([]byte(`{"t":"lockafter","on":true}`))
	}
	if view.lockAfter || !on.lockAfter || !term.lockAfter {
		t.Errorf("kunci setelah sesi: lihat saja %v, biasa %v, terminal %v", view.lockAfter, on.lockAfter, term.lockAfter)
	}
}
