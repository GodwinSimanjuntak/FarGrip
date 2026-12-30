package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Folder Downloads di jaringan yang mati bisa lama tidak menjawab saat halaman Pengaturan dibuka. Pencabutan akses akun dan
// "Putuskan semua" tetap jalan selama itu (BUG-27): foldernya dicari sebelum h.mu dikunci.
func TestSlowDownloadsFolderHoldsNothing(t *testing.T) {
	for name, end := range map[string]func(h *Host){
		"akses akun dicabut": func(h *Host) { h.acctRevoked("token", h.effHub(), "") },
		"putuskan semua": func(h *Host) {
			h.afterAuth(h.hubWS.Load(), Msg{T: "connect", SID: "putuskan", Action: "kick"}, make([]byte, 32))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			srv, _, _ := revokeHub(t)
			h := revokeWinHost(t, &Config{ID: testHostID, AcctEmail: acctMail, AcctToken: "token", AcctKey: "kunci"}, "app")
			h.hubWS.Store(newWS(hubDial(t, wsBase(srv.URL)+"/ws/client")))
			m := endMedia(3)
			var list []*Session
			for i := range 3 {
				list = append(list, endSess(t, h, m, fmt.Sprint("sesi-", i), newSessCred("acct", "kunci")))
			}
			was, asked, answer := downloadsDir, make(chan struct{}), make(chan struct{})
			downloadsDir = func() string { close(asked); <-answer; return `C:\unduhan` }
			unduhan = lateDir{}
			start := time.Now()
			release := sync.OnceFunc(func() { close(answer) })
			page := make(chan map[string]any, 1)
			go func() { page <- h.settingsInfo() }()
			defer func() {
				release()
				if got := <-page; got["fileDir"] != "" || got["fileDirWait"] != true || got["allowRemote"] != true {
					t.Errorf("Pengaturan selagi foldernya dicari: %v", got)
				}
				for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) { // begitu ada, dipakai
					unduhan.mu.Lock()
					p, busy := unduhan.path, unduhan.done != nil
					unduhan.mu.Unlock()
					if p == `C:\unduhan` && !busy {
						break
					} else if time.Now().After(end) {
						t.Fatalf("folder yang ditemukan belakangan: %q", p)
					}
				}
				downloadsDir = was
			}()
			<-asked
			late := time.AfterFunc(5*time.Second, func() { // yang tertahan h.mu tidak pernah selesai sendiri
				t.Error("tertahan folder Downloads yang tidak menjawab")
				release()
			})
			defer late.Stop()
			go end(h)
			wantEnded(t, h, list, start, 10*time.Second)
			select { // halamannya terbuka tanpa menunggu foldernya
			case got := <-page:
				page <- got
			case <-time.After(dirWait + 2*time.Second):
				t.Error("Pengaturan menunggu folder yang tidak menjawab")
			}
		})
	}
}

// Folder bawaan yang sedang tidak menjawab: "Buka folder" tidak menahan permintaan lain, dan folder yang dipilih sendiri tetap
// tersimpan walau sama dengan letak bawaan yang terakhir diketahui.
func TestUnansweredDefaultFolder(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	dir, was, answer := t.TempDir(), downloadsDir, make(chan struct{})
	downloadsDir = func() string { <-answer; return `C:\unduhan` }
	unduhan = lateDir{path: dir}
	defer func() {
		close(answer)
		waitFor(t, "pencarian foldernya selesai", func() bool { unduhan.mu.Lock(); defer unduhan.mu.Unlock(); return unduhan.done == nil })
		downloadsDir = was
	}()
	h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1"}, "app")
	start := time.Now()
	if got, known := h.saveDir(); known || got != dir {
		t.Errorf("letaknya belum pasti: %q %v", got, known)
	}
	body, _ := json.Marshal(map[string]string{"fileDir": dir})
	if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", bytes.NewReader(body))); msg != "" || h.cfg.FileDir != dir {
		t.Errorf("folder yang dipilih: %q, tersimpan %q", msg, h.cfg.FileDir)
	}
	if got, known := h.saveDir(); !known || got != dir {
		t.Errorf("sesudah dipilih: %q %v", got, known)
	}
	if d := time.Since(start); d > 2*dirWait+3*time.Second {
		t.Errorf("menunggu folder yang tidak menjawab: %v", d)
	}
}
