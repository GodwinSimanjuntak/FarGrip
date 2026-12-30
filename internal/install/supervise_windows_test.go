package install

import (
	"testing"
	"time"

	"fargrip/internal/testkit"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// Proses anak layanan ikut berhenti begitu layanannya berakhir, dan tidak sebelum itu.
func TestWatchParent(t *testing.T) {
	const see = windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION
	_, child := testkit.Sleeper(t, see)
	defer windows.CloseHandle(child)
	time.Sleep(50 * time.Millisecond)
	parent, ph := testkit.Sleeper(t, see) // lebih muda dari anaknya, seperti bila jam PC dimundurkan selagi layanan jalan
	watch := func(child windows.Handle) chan bool {
		t.Helper()
		gone := make(chan bool, 1)
		if err := watchParent(uint32(parent.Process.Pid), child, func() { gone <- true }); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	select {
	case <-watch(windows.CurrentProcess()): // exe tes ini tidak satu folder dengan "induk" itu
	case <-time.After(5 * time.Second):
		t.Error("program lain yang memakai ulang nomor induk dianggap induknya")
	}
	gone := watch(child)
	select {
	case <-gone:
		t.Fatal("induk yang masih hidup dianggap berakhir")
	case <-time.After(500 * time.Millisecond):
	}
	parent.Process.Kill()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("induk berakhir, tapi anaknya tidak diberi tahu")
	}
	parent.Wait()
	windows.CloseHandle(ph)
	for i := 0; i < 50; i++ { // nomornya baru hilang sesudah semua handle ke proses itu ditutup, termasuk milik pengawas tadi
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(parent.Process.Pid))
		if err != nil {
			break
		}
		windows.CloseHandle(h)
		time.Sleep(100 * time.Millisecond)
	}
	select {
	case <-watch(child): // sudah tidak ada sejak awal
	case <-time.After(5 * time.Second):
		t.Error("induk yang sudah tidak ada ditunggu terus")
	}
}

// Keadaan layanan terbaca seperti yang dipakai RestartService (di sini layanan Windows yang selalu jalan).
func TestRestartServiceState(t *testing.T) {
	m, err := mgr.Connect()
	if err != nil {
		t.Skipf("perlu hak Administrator: %v", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService("EventLog")
	if err != nil {
		t.Skipf("layanan EventLog tidak bisa dibuka: %v", err)
	}
	defer s.Close()
	if st, pid, err := (ScmUnit{s}).query(); err != nil || st != unitRunning || pid == 0 {
		t.Errorf("keadaan %d, proses %d, %v", st, pid, err)
	}
}
