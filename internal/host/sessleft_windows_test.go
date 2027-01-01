//go:build windows

package host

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

	"fargrip/internal/agent"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Sesi yang macet saat ditutup karena pesan hub (pamit, pengontrol yang hilang, atau jawaban yang tidak sah) tidak menahan pesan
// berikutnya: permintaan sambung sesudahnya tetap dijawab.
func TestSlowCloseDoesNotHoldHub(t *testing.T) {
	for name, m := range map[string]proto.Msg{
		"pamit":               {T: "bye"},
		"pengontrol hilang":   {T: "bye", Reason: "client-lost"},
		"jawaban tidak sah":   {T: "answer", SDP: "v=0\r\n", Mac: "salah"},
		"jawaban tak terbaca": {T: "answer", SDP: "bukan SDP"},
	} {
		t.Run(name, func(t *testing.T) {
			h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
			say, answered := make(chan struct{}), make(chan time.Time, 1)
			srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close()
				<-say
				m.SID = "sesi-macet"
				c.WriteJSON(m)
				c.WriteJSON(proto.Msg{T: "connect", SID: "sesi-baru", V: proto.PakeVersion, Mode: "tidak dikenal"})
				for {
					var in proto.Msg
					if c.ReadJSON(&in) != nil {
						return
					}
					if in.T == "reject" && in.SID == "sesi-baru" {
						answered <- time.Now()
					}
				}
			})
			gone := testkit.Background(func() { h.runHubOnce(testkit.WsBase(srv.URL), true, false) })
			testkit.WaitFor(t, "terhubung ke hub", func() bool { return h.HubWS.Load() != nil })
			s := endSess(t, h, endMedia(1), "sesi-macet", proto.NewSessCred("pw", ""))
			if name == "jawaban tidak sah" {
				s.Ke = []byte("kunci sesi")
			}
			s.View.mu.Lock() // perekam layarnya tidak bisa dihentikan, jadi Close tertahan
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
			s.View.mu.Unlock()
			testkit.WaitFor(t, "sesinya selesai ditutup", func() bool { s.View.mu.Lock(); defer s.View.mu.Unlock(); return s.View.ended })
			s.Sig.Close()
			testkit.Soon(t, gone, "loop pesan hub tidak berhenti")
		})
	}
}

// Isi clipboard yang lama ditulis tidak menahan pelepasan tombol saat sesinya ditutup.
func TestClipboardDoesNotHoldRelease(t *testing.T) {
	in, free := make(chan struct{}), make(chan struct{})
	i := input.NewInput(nil, func(string) { close(in); <-free })
	done := testkit.Background(func() { i.Handle([]byte(`["c","isi"]`)) })
	testkit.Soon(t, in, "clipboard tidak ditulis")
	testkit.Soon(t, testkit.Background(i.ReleaseAll), "pelepasan tombol menunggu clipboard")
	close(free)
	testkit.Soon(t, done, "clipboard tidak selesai")
}

// Tombol yang sedang diproses tepat saat sesinya ditutup tetap dilepas, lewat proses ini maupun lewat agen SYSTEM.
func TestKeyPressedDuringClose(t *testing.T) {
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	s := endSess(t, h, endMedia(1), "sesi-langsung", proto.NewSessCred("pw", ""))
	s.Input.ViaAgent = func([]byte) bool { s.Close("diputus dari PC ini", false); return false } // agen tidak ada
	s.onInput(input.KeyMsg("ControlRight", true))
	s.Input.Mu.Lock()
	if len(s.Input.Keys) != 0 {
		t.Errorf("masih tertekan: %v", s.Input.Keys)
	}
	s.Input.Mu.Unlock()

	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	agent.AgentIn.Mu.Lock()
	agent.AgentIn.F = wr // pipa input agen yang sudah terbuka
	agent.AgentIn.Mu.Unlock()
	s = endSess(t, h, endMedia(1), "sesi-lewat-agen", proto.NewSessCred("pw", ""))
	s.Input.Fwd = func(d []byte) bool { s.Close("diputus dari PC ini", false); return agent.AgentSendInput(d, 0) == nil }
	s.onInput(input.KeyMsg("ControlRight", true))
	agent.AgentIn.Mu.Lock()
	if agent.AgentIn.F == wr {
		wr.Close()
	} else {
		t.Error("pipa ujinya diganti")
	}
	agent.AgentIn.F = nil
	agent.AgentIn.Mu.Unlock()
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
	s.Input.Mu.Lock()
	closeSoon(s, "client keluar", false)
	n := h.SessionCount()
	wantAfter(t, h, locks, "pelepasan tombol macet", testkit.PwOnce, 1)
	if n != 0 {
		t.Errorf("%d sesi masih di daftar", n)
	}
	s.Input.Mu.Unlock()
}

// Pipa ke agen dipakai bersama: sesi yang berakhir hanya melepas tombolnya sendiri, dan seretan pengontrol lain tidak terputus.
func TestAgentReleasesOwnKeysOnly(t *testing.T) {
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	agent.AgentIn.Mu.Lock()
	agent.AgentIn.F = wr
	agent.AgentIn.Mu.Unlock()
	open := func(sid string) *Session {
		s := endSess(t, h, endMedia(1), sid, proto.NewSessCred("pw", ""))
		s.Input.Virt = true
		s.Input.ViaAgent = func(d []byte) bool { return agent.AgentSendInput(d, 0) == nil }
		return s
	}
	drag, other := open("sesi-penyeret"), open("sesi-penonton")
	drag.onInput([]byte(`["b",0,1]`))
	other.Close("client keluar", false) // tidak menahan apa pun lewat agen
	third := open("sesi-ketiga")
	third.onInput(input.KeyMsg("ShiftLeft", true))
	third.onInput(input.KeyMsg("BukanTombol", true))
	third.Input.Combo([]string{"ControlLeft", "KeyC"})
	third.Close("client keluar", false)
	drag.onInput([]byte(`["m",1,1]`))
	drag.Close("client keluar", false)
	agent.AgentIn.Mu.Lock()
	agent.AgentIn.F = nil
	agent.AgentIn.Mu.Unlock()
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
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, AcctKey: "kunci baru"}, "app")
	srv, _, _ := revokeHub(t)
	h.HubWS.Store(proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")))
	s := endSess(t, h, endMedia(1), "sesi-dicabut", proto.NewSessCred("acct", "kunci lama"))
	s.Sig.Mu.Lock()
	done := testkit.Background(func() {
		if h.AddSession(s) {
			t.Error("sesinya diterima")
		}
	})
	select {
	case <-done:
	case <-time.After(closeWait + 2*time.Second):
		t.Error("tertahan hub yang macet")
	}
	s.Sig.Mu.Unlock()
	testkit.Soon(t, done, "tidak pernah selesai")
}

// Sesi baru lewat LAN tidak menunggu kabar jumlah sesi ke hub publik yang berhenti membaca.
func TestStuckPublicHubDoesNotHoldLAN(t *testing.T) {
	if _, err := net.Interfaces(); err != nil {
		t.Skipf("sesi WebRTC tidak bisa dibuat, adapter jaringan tidak terbaca di sini: %v", err)
	}
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	srv, _, _ := revokeHub(t)
	hub, lan := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")), proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client"))
	h.HubWS.Store(hub)
	hub.Mu.Lock()
	done := testkit.Background(func() {
		h.afterAuth(lan, proto.Msg{T: "connect", SID: "terminal-lan", Action: "term", Mode: "pw", Name: "UJI", Cred: proto.NewSessCred("pw", "")}, make([]byte, 32))
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("penerima pesan LAN tertahan hub publik")
	}
	s := sessionOf(h, "terminal-lan")
	hub.Mu.Unlock()
	testkit.Soon(t, done, "tidak pernah selesai")
	if s == nil {
		t.Fatal("terminalnya tidak terbuka, jadi tidak ada yang diuji")
	}
	s.Close("tes selesai", false)
}

// Sesi yang ditutup di sela antara masuk daftar dan dihitung tidak meninggalkan perekam layar yang menyala, dan yang ditutup
// sesudahnya mengembalikannya ke nol. Speaker PC juga tidak dibisukan lagi oleh sesi yang sudah ditutup.
func TestClosedSessionLeavesNoViewer(t *testing.T) {
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	mutes := 0
	h.mutes.Set = func(bool) (bool, error) { mutes++; return false, nil }
	for _, early := range []bool{true, false} {
		m := endMedia(0)
		s := endSess(t, h, m, "sesi-singkat", proto.NewSessCred("pw", ""))
		s.View.On = false
		if early {
			s.Close("diputus dari PC ini", false)
		}
		if s.watch() == early {
			t.Errorf("ditutup lebih dulu %v: dihitung %v", early, !early)
		}
		if !early {
			s.Close("diputus dari PC ini", false)
		}
		m.Mu.Lock()
		if m.Users != 0 || m.Cmd != nil {
			t.Errorf("ditutup lebih dulu %v: %d penonton, perekam menyala %v", early, m.Users, m.Cmd != nil)
		}
		m.Mu.Unlock()
		if s.setMute(true, true); mutes != 0 {
			t.Error("sesi yang sudah ditutup membisukan PC ini")
		}
	}
}

// Kanal ctrl tidak menjalankan aksi daya yang tidak ada di menu sesi.
func TestSessionCannotSleepPC(t *testing.T) {
	t.Setenv("BD_POWER_DRYRUN", "1")
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest}, "app")
	s := endSess(t, h, endMedia(1), "sesi-daya", proto.NewSessCred("pw", ""))
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	for a := range power.PowerActions {
		if a == "shutdown" { // mengakhiri sesinya: TestShutdownEndsSessions
			continue
		}
		out.Reset()
		s.OnCtrl([]byte(`{"t":"power","action":"` + a + `"}`))
		if ran := strings.Contains(out.String(), "aksi daya "+a); ran == (a == "sleep") {
			t.Errorf("%s dari dalam sesi: dijalankan %v", a, ran)
		}
	}
	if n := h.SessionCount(); n != 1 {
		t.Errorf("tersisa %d sesi", n)
	}
}
