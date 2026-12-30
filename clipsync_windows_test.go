package main

import (
	"sort"
	"strings"
	"testing"
)

// Sinkronkan clipboard (Pusat Kontrol): pengontrol yang mematikannya tidak lagi menerima isi clipboard PC ini
// (teks, gambar, kabar gambar terlalu besar); sesi lain dan sesi terminal tidak terpengaruh / tidak pernah menerima.
func TestClipSyncCtrl(t *testing.T) {
	in := func() *Input { return NewInput(nil, nil) }
	s := &Session{input: in()}
	s.onCtrl([]byte(`{"t":"clipsync","on":false}`))
	if !s.noClip.Load() {
		t.Fatal("clipsync off tidak dicatat")
	}
	s.onCtrl([]byte(`{"t":"clipsync","on":true}`))
	if s.noClip.Load() {
		t.Fatal("clipsync on tidak dicatat")
	}

	on, off, term := &Session{sid: "nyala", input: in()}, &Session{sid: "mati", input: in()}, &Session{sid: "terminal", term: &termSess{}, input: in()}
	view := &Session{sid: "lihat saja", input: in()} // hanya diizinkan melihat: yang disalin di PC ini tidak ada di layarnya
	view.input.viewOnly.Store(true)
	off.noClip.Store(true)
	h := &Host{sessions: map[string]*Session{"a": on, "b": off, "c": term, "d": view}}
	var got []string
	h.eachClip(func(s *Session) { got = append(got, s.sid) })
	sort.Strings(got)
	if strings.Join(got, ",") != "nyala" {
		t.Fatalf("clipboard dikirim ke: %v", got)
	}

	for _, s := range []*Session{view, on, term} { // yang hanya diizinkan melihat juga tidak boleh mengunci PC ini
		s.onCtrl([]byte(`{"t":"lockafter","on":true}`))
	}
	if view.lockAfter || !on.lockAfter || !term.lockAfter {
		t.Errorf("kunci setelah sesi: lihat saja %v, biasa %v, terminal %v", view.lockAfter, on.lockAfter, term.lockAfter)
	}
}
