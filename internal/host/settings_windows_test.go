package host

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// Folder Downloads di jaringan yang mati bisa lama tidak menjawab saat halaman Pengaturan dibuka. Pencabutan akses akun dan
// "Putuskan semua" tetap jalan selama itu (BUG-27): foldernya dicari sebelum h.mu dikunci.
func TestSlowDownloadsFolderHoldsNothing(t *testing.T) {
	for name, end := range map[string]func(h *Host){
		"akses akun dicabut": func(h *Host) { h.acctRevoked("token", h.effHub(), "") },
		"putuskan semua": func(h *Host) {
			h.afterAuth(h.HubWS.Load(), proto.Msg{T: "connect", SID: "putuskan", Action: "kick"}, make([]byte, 32))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			srv, _, _ := revokeHub(t)
			h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, AcctEmail: testkit.AcctMail, AcctToken: "token", AcctKey: "kunci"}, "app")
			h.HubWS.Store(proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")))
			m := endMedia(3)
			var list []*Session
			for i := range 3 {
				list = append(list, endSess(t, h, m, fmt.Sprint("sesi-", i), proto.NewSessCred("acct", "kunci")))
			}
			was, asked, answer := downloadsDir, make(chan struct{}), make(chan struct{})
			downloadsDir = func() string { close(asked); <-answer; return `C:\unduhan` }
			unduhan = common.LateDir{}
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
					unduhan.Mu.Lock()
					p, busy := unduhan.Path, unduhan.Done != nil
					unduhan.Mu.Unlock()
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
			case <-time.After(common.DirWait + 2*time.Second):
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
	unduhan = common.LateDir{Path: dir}
	defer func() {
		close(answer)
		testkit.WaitFor(t, "pencarian foldernya selesai", func() bool { unduhan.Mu.Lock(); defer unduhan.Mu.Unlock(); return unduhan.Done == nil })
		downloadsDir = was
	}()
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1"}, "app")
	start := time.Now()
	if got, known := h.saveDir(); known || got != dir {
		t.Errorf("letaknya belum pasti: %q %v", got, known)
	}
	body, _ := json.Marshal(map[string]string{"fileDir": dir})
	if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", bytes.NewReader(body))); msg != "" || h.Cfg.FileDir != dir {
		t.Errorf("folder yang dipilih: %q, tersimpan %q", msg, h.Cfg.FileDir)
	}
	if got, known := h.saveDir(); !known || got != dir {
		t.Errorf("sesudah dipilih: %q %v", got, known)
	}
	if d := time.Since(start); d > 2*common.DirWait+3*time.Second {
		t.Errorf("menunggu folder yang tidak menjawab: %v", d)
	}
}
