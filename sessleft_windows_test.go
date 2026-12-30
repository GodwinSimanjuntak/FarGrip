//go:build windows

package main

import (
	"bufio"
	"bytes"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Sesi yang macet saat ditutup karena pesan hub (pamit, pengontrol yang hilang, atau jawaban yang tidak sah) tidak menahan pesan
// berikutnya: permintaan sambung sesudahnya tetap dijawab.
func TestSlowCloseDoesNotHoldHub(t *testing.T) {
	for name, m := range map[string]Msg{
		"pamit":               {T: "bye"},
		"pengontrol hilang":   {T: "bye", Reason: "client-lost"},
		"jawaban tidak sah":   {T: "answer", SDP: "v=0\r\n", Mac: "salah"},
		"jawaban tak terbaca": {T: "answer", SDP: "bukan SDP"},
	} {
		t.Run(name, func(t *testing.T) {
			h := revokeWinHost(t, &Config{ID: testHostID}, "app")
			say, answered := make(chan struct{}), make(chan time.Time, 1)
			srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close()
				<-say
				m.SID = "sesi-macet"
				c.WriteJSON(m)
				c.WriteJSON(Msg{T: "connect", SID: "sesi-baru", V: pakeVersion, Mode: "tidak dikenal"})
				for {
					var in Msg
					if c.ReadJSON(&in) != nil {
						return
					}
					if in.T == "reject" && in.SID == "sesi-baru" {
						answered <- time.Now()
					}
				}
			})
			gone := background(func() { h.runHubOnce(wsBase(srv.URL), true) })
			waitFor(t, "terhubung ke hub", func() bool { return h.hubWS.Load() != nil })
			s := endSess(t, h, endMedia(1), "sesi-macet", newSessCred("pw", ""))
			if name == "jawaban tidak sah" {
				s.ke = []byte("kunci sesi")
			}
			s.view.mu.Lock() // perekam layarnya tidak bisa dihentikan, jadi Close tertahan
			start := time.Now()
			close(say)
			select {
			case at := <-answered:
				t.Logf("dijawab sesudah %v", at.Sub(start).Round(time.Millisecond))
			case <-time.After(closeWait + 3*time.Second):
				t.Error("permintaan sambung berikutnya tidak dijawab")
			}
			if !s.gone.Load() {
				t.Error("sesinya tidak ditutup, jadi tidak ada yang diuji")
			}
			s.view.mu.Unlock()
			waitFor(t, "sesinya selesai ditutup", func() bool { s.view.mu.Lock(); defer s.view.mu.Unlock(); return s.view.ended })
			s.sig.close()
			soon(t, gone, "loop pesan hub tidak berhenti")
		})
	}
}

// Isi clipboard yang lama ditulis tidak menahan pelepasan tombol saat sesinya ditutup.
func TestClipboardDoesNotHoldRelease(t *testing.T) {
	in, free := make(chan struct{}), make(chan struct{})
	i := NewInput(nil, func(string) { close(in); <-free })
	done := background(func() { i.Handle([]byte(`["c","isi"]`)) })
	soon(t, in, "clipboard tidak ditulis")
	soon(t, background(i.ReleaseAll), "pelepasan tombol menunggu clipboard")
	close(free)
	soon(t, done, "clipboard tidak selesai")
}

// Tombol yang sedang diproses tepat saat sesinya ditutup tetap dilepas, lewat proses ini maupun lewat agen SYSTEM.
func TestKeyPressedDuringClose(t *testing.T) {
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	s := endSess(t, h, endMedia(1), "sesi-langsung", newSessCred("pw", ""))
	s.input.viaAgent = func([]byte) bool { s.Close("diputus dari PC ini", false); return false } // agen tidak ada
	s.onInput(keyMsg("ControlRight", true))
	s.input.mu.Lock()
	if len(s.input.keys) != 0 {
		t.Errorf("masih tertekan: %v", s.input.keys)
	}
	s.input.mu.Unlock()

	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	agentIn.mu.Lock()
	agentIn.f = wr // pipa input agen yang sudah terbuka
	agentIn.mu.Unlock()
	s = endSess(t, h, endMedia(1), "sesi-lewat-agen", newSessCred("pw", ""))
	s.input.fwd = func(d []byte) bool { s.Close("diputus dari PC ini", false); return agentSendInput(d, 0) == nil }
	s.onInput(keyMsg("ControlRight", true))
	agentIn.mu.Lock()
	if agentIn.f == wr {
		wr.Close()
	} else {
		t.Error("pipa ujinya diganti")
	}
	agentIn.f = nil
	agentIn.mu.Unlock()
	var got []string
	for sc := bufio.NewScanner(rd); sc.Scan(); {
		got = append(got, sc.Text())
	}
	if want := `["k","ControlRight",1] ["k","ControlRight",0]`; strings.Join(got, " ") != want {
		t.Errorf("sampai ke agen: %s\nharusnya: %s", strings.Join(got, " "), want)
	}
}

// Pelepasan tombol yang macet: begitu penerima pesan hub jalan lagi, PC-nya sudah dikunci dan password sekali pakainya sudah diganti,
// jadi sesi berikutnya tidak bisa masuk dengan yang lama.
func TestStuckReleaseStillLocks(t *testing.T) {
	h, _, locks := afterHost(t)
	s := afterOpen(t, h, "sesi-macet", "")
	s.lockAfter = true
	s.input.mu.Lock()
	closeSoon(s, "client keluar", false)
	n := h.sessionCount()
	wantAfter(t, h, locks, "pelepasan tombol macet", pwOnce, 1)
	if n != 0 {
		t.Errorf("%d sesi masih di daftar", n)
	}
	s.input.mu.Unlock()
}

// Pipa ke agen dipakai bersama: sesi yang berakhir hanya melepas tombolnya sendiri, dan seretan pengontrol lain tidak terputus.
func TestAgentReleasesOwnKeysOnly(t *testing.T) {
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	agentIn.mu.Lock()
	agentIn.f = wr
	agentIn.mu.Unlock()
	open := func(sid string) *Session {
		s := endSess(t, h, endMedia(1), sid, newSessCred("pw", ""))
		s.input.virt = true
		s.input.viaAgent = func(d []byte) bool { return agentSendInput(d, 0) == nil }
		return s
	}
	drag, other := open("sesi-penyeret"), open("sesi-penonton")
	drag.onInput([]byte(`["b",0,1]`))
	other.Close("client keluar", false) // tidak menahan apa pun lewat agen
	third := open("sesi-ketiga")
	third.onInput(keyMsg("ShiftLeft", true))
	third.onInput(keyMsg("BukanTombol", true))
	third.input.Combo([]string{"ControlLeft", "KeyC"})
	third.Close("client keluar", false)
	drag.onInput([]byte(`["m",1,1]`))
	drag.Close("client keluar", false)
	agentIn.mu.Lock()
	agentIn.f = nil
	agentIn.mu.Unlock()
	wr.Close()
	b, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`["b",0,1]`, `["k","ShiftLeft",1]`, `["k","BukanTombol",1]`, `["k","ControlLeft",1]`, `["k","KeyC",1]`, `["k","KeyC",0]`,
		`["k","ControlLeft",0]`, `["k","ShiftLeft",0]`, `["M",65535,65535]`, `["b",0,0]`}
	if got := strings.Split(strings.TrimSpace(string(b)), "\n"); !slices.Equal(got, want) {
		t.Errorf("sampai ke agen:\n  %s\nharusnya\n  %s", strings.Join(got, " "), strings.Join(want, " "))
	}
}

// Akses akun yang dicabut tepat saat sesinya dibuat: hub yang berhenti membaca tidak menahan pemanggilnya, yaitu penerima pesan hub.
func TestRevokedWhileOpeningDoesNotHoldHub(t *testing.T) {
	h := revokeWinHost(t, &Config{ID: testHostID, AcctKey: "kunci baru"}, "app")
	srv, _, _ := revokeHub(t)
	h.hubWS.Store(newWS(hubDial(t, wsBase(srv.URL)+"/ws/client")))
	s := endSess(t, h, endMedia(1), "sesi-dicabut", newSessCred("acct", "kunci lama"))
	s.sig.mu.Lock()
	done := background(func() {
		if h.addSession(s) {
			t.Error("sesinya diterima")
		}
	})
	select {
	case <-done:
	case <-time.After(closeWait + 2*time.Second):
		t.Error("tertahan hub yang macet")
	}
	s.sig.mu.Unlock()
	soon(t, done, "tidak pernah selesai")
}

// Sesi baru lewat LAN tidak menunggu kabar jumlah sesi ke hub publik yang berhenti membaca.
func TestStuckPublicHubDoesNotHoldLAN(t *testing.T) {
	if _, err := net.Interfaces(); err != nil {
		t.Skipf("sesi WebRTC tidak bisa dibuat, adapter jaringan tidak terbaca di sini: %v", err)
	}
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	srv, _, _ := revokeHub(t)
	hub, lan := newWS(hubDial(t, wsBase(srv.URL)+"/ws/client")), newWS(hubDial(t, wsBase(srv.URL)+"/ws/client"))
	h.hubWS.Store(hub)
	hub.mu.Lock()
	done := background(func() {
		h.afterAuth(lan, Msg{T: "connect", SID: "terminal-lan", Action: "term", Mode: "pw", Name: "UJI", cred: newSessCred("pw", "")}, make([]byte, 32))
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("penerima pesan LAN tertahan hub publik")
	}
	s := h.session("terminal-lan")
	hub.mu.Unlock()
	soon(t, done, "tidak pernah selesai")
	if s == nil {
		t.Fatal("terminalnya tidak terbuka, jadi tidak ada yang diuji")
	}
	s.Close("tes selesai", false)
}

// Sesi yang ditutup di sela antara masuk daftar dan dihitung tidak meninggalkan perekam layar yang menyala, dan yang ditutup
// sesudahnya mengembalikannya ke nol. Speaker PC juga tidak dibisukan lagi oleh sesi yang sudah ditutup.
func TestClosedSessionLeavesNoViewer(t *testing.T) {
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	mutes := 0
	h.mutes.set = func(bool) (bool, error) { mutes++; return false, nil }
	for _, early := range []bool{true, false} {
		m := endMedia(0)
		s := endSess(t, h, m, "sesi-singkat", newSessCred("pw", ""))
		s.view.on = false
		if early {
			s.Close("diputus dari PC ini", false)
		}
		if s.watch() == early {
			t.Errorf("ditutup lebih dulu %v: dihitung %v", early, !early)
		}
		if !early {
			s.Close("diputus dari PC ini", false)
		}
		m.mu.Lock()
		if m.users != 0 || m.cmd != nil {
			t.Errorf("ditutup lebih dulu %v: %d penonton, perekam menyala %v", early, m.users, m.cmd != nil)
		}
		m.mu.Unlock()
		if s.setMute(true, true); mutes != 0 {
			t.Error("sesi yang sudah ditutup membisukan PC ini")
		}
	}
}

// Kanal ctrl tidak menjalankan aksi daya yang tidak ada di menu sesi.
func TestSessionCannotSleepPC(t *testing.T) {
	t.Setenv("BD_POWER_DRYRUN", "1")
	h := revokeWinHost(t, &Config{ID: testHostID}, "app")
	s := endSess(t, h, endMedia(1), "sesi-daya", newSessCred("pw", ""))
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	for a := range powerActions {
		if a == "shutdown" { // mengakhiri sesinya: TestShutdownEndsSessions
			continue
		}
		out.Reset()
		s.onCtrl([]byte(`{"t":"power","action":"` + a + `"}`))
		if ran := strings.Contains(out.String(), "aksi daya "+a); ran == (a == "sleep") {
			t.Errorf("%s dari dalam sesi: dijalankan %v", a, ran)
		}
	}
	if n := h.sessionCount(); n != 1 {
		t.Errorf("tersisa %d sesi", n)
	}
}
