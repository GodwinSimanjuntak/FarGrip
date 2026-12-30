package install

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/testkit"
	"fargrip/internal/winapi"
)

// Agen yang terus berhenti dijalankan lagi dengan jeda yang makin panjang; yang sempat sehat, dan yang sesinya berganti,
// langsung.
func TestAgentPace(t *testing.T) {
	var p AgentPace
	now := time.Now()
	start := now
	// starts = kapan saja agen dijalankan (detik sejak awal) bila pengawas memeriksa tiap 2 detik selama d.
	starts := func(session uint32, d time.Duration, alive func(age time.Duration) bool) (out []int) {
		born := now
		for end := now.Add(d); now.Before(end); now = now.Add(2 * time.Second) {
			if p.Due(session, alive(now.Sub(born)), now) {
				born = now
				out = append(out, int(now.Sub(start)/time.Second))
			}
		}
		return out
	}
	dead := func(time.Duration) bool { return false }
	if got := starts(1, 4*time.Minute, dead); !slices.Equal(got, []int{0, 2, 6, 14, 30, 62, 122, 182}) {
		t.Errorf("agen yang selalu langsung berhenti: %v", got)
	}
	// sesi lain (ganti pengguna): langsung, walau jeda sesi sebelumnya belum habis
	start = now
	if got := starts(2, 10*time.Second, func(age time.Duration) bool { return age > 0 }); !slices.Equal(got, []int{0}) {
		t.Errorf("sesi berganti: %v", got)
	}
	if !p.Due(3, true, now) {
		t.Error("agen di sesi lama masih hidup, jadi sesi baru tidak dilayani")
	}
	// pernah sehat lebih dari semenit lalu berhenti: langsung, dan jedanya mulai dari awal
	p = AgentPace{}
	start = now
	if got := starts(1, 100*time.Second, func(age time.Duration) bool { return age < 70*time.Second && now.Sub(start) < 80*time.Second }); !slices.Equal(got, []int{0, 70, 80, 84, 92}) {
		t.Errorf("agen yang sempat sehat: %v", got)
	}
}

// Layanan yang baru mulai hanya menghentikan agen dan host SYSTEM peninggalan layanan sebelumnya: dari foldernya sendiri, jalan
// sebagai SYSTEM, dan dengan argumen yang dipakai layanan. Yang keadaannya tidak terbaca dibiarkan.
func TestServiceLeftover(t *testing.T) {
	const dir, user = `C:\Program Files\FarGrip`, "S-1-5-21-1-2-3-1001"
	svc := procFacts{dir, winapi.SidSystem, []string{"service", "run"}}
	for _, c := range []struct {
		dir, sid, args string
		want           bool
	}{
		{dir, winapi.SidSystem, "agent -session 2", true},
		{`c:\program files\fargrip`, winapi.SidSystem, "host -system", true},
		{dir, winapi.SidSystem, "service run", false},
		{dir, winapi.SidSystem, "service restart", false},
		{dir, winapi.SidSystem, "host", false},
		{dir, winapi.SidSystem, "-hide_banner -i agent", false}, // ffmpeg milik agen
		{dir, user, "agent -session 2", false},
		{dir, user, "host -system", false},
		{`C:\Program Files\Lain`, winapi.SidSystem, "agent -session 2", false},
		{"", winapi.SidSystem, "agent -session 2", false},
		{dir, "", "agent -session 2", false},
		{dir, winapi.SidSystem, "", false},
	} {
		if got := (procFacts{c.dir, c.sid, strings.Fields(c.args)}).leftover(svc); got != c.want {
			t.Errorf("%q dari %s sebagai %q: dihentikan = %v", c.args, c.dir, c.sid, got)
		}
	}
	if (procFacts{Args: svc.Args}).leftover(procFacts{}) || (procFacts{dir: dir, Args: []string{"agent"}}).leftover(procFacts{dir: dir}) {
		t.Error("layanan yang keadaannya sendiri tidak terbaca tetap menghentikan proses lain")
	}
}

// fakeUnit meniru layanan Windows. stopIn / runIn = sesudah berapa kali ditanya ia berhenti / jalan (-1 = tidak pernah).
type fakeUnit struct {
	state, pid    uint32
	next          uint32 // nomor proses sesudah dijalankan lagi
	refuseStop    int    // sebanyak ini perintah berhenti ditolak
	stopIn, runIn int
	startErr      error
	queryErr      error
	log           []string
	waited        time.Duration
}

const (
	unitStartPending = 2
	oldPID, newPID   = 100, 200
)

func (u *fakeUnit) query() (uint32, uint32, error) {
	switch u.state {
	case unitStopPending:
		if u.stopIn--; u.stopIn == 0 {
			u.state, u.pid = unitStopped, 0
		}
	case unitStartPending:
		if u.runIn--; u.runIn == 0 {
			u.state = unitRunning
		}
	}
	return u.state, u.pid, u.queryErr
}

func (u *fakeUnit) stop() error {
	u.log = append(u.log, "henti")
	if u.refuseStop != 0 {
		u.refuseStop--
		return errors.New("layanan belum menerima perintah")
	}
	u.state = unitStopPending
	return nil
}

func (u *fakeUnit) start() error {
	u.log = append(u.log, "jalan")
	if u.startErr != nil {
		return u.startErr
	}
	u.state, u.pid = unitStartPending, u.next
	return nil
}

// Mulai ulang layanan baru disebut berhasil kalau proses BARU sungguh jalan.
func TestRestartService(t *testing.T) {
	for _, c := range []struct {
		name string
		u    fakeUnit
		log  string
		err  string // "" = berhasil
	}{
		{"biasa", fakeUnit{state: unitRunning, pid: oldPID, next: newPID, stopIn: 5, runIn: 3}, "henti jalan", ""},
		{"layanan sedang tidak jalan", fakeUnit{state: unitStopped, next: newPID, runIn: 1}, "jalan", ""},
		{"sudah sedang berhenti", fakeUnit{state: unitStopPending, pid: oldPID, next: newPID, stopIn: 4, runIn: 1}, "jalan", ""},
		{"baru mulai, belum menerima perintah", fakeUnit{state: unitRunning, pid: oldPID, next: newPID, refuseStop: 2, stopIn: 1, runIn: 1}, "henti henti henti jalan", ""},
		{"layanan lama tidak mau berhenti", fakeUnit{state: unitRunning, pid: oldPID, next: newPID, stopIn: -1, runIn: 1}, "henti", "tidak berhenti"},
		{"perintah berhenti selalu ditolak", fakeUnit{state: unitRunning, pid: oldPID, next: newPID, refuseStop: -1}, strings.TrimSpace(strings.Repeat("henti ", unitPolls/10)), "belum menerima perintah"},
		{"sudah jalan lagi, bukan dari sini", fakeUnit{state: unitRunning, pid: oldPID, stopIn: 1, startErr: errors.New("An instance of the service is already running.")}, "henti jalan", "already running"},
		{"yang jalan proses lama", fakeUnit{state: unitRunning, pid: oldPID, next: oldPID, stopIn: 1, runIn: 1}, "henti jalan", "yang lama"},
		{"tidak pernah jalan lagi", fakeUnit{state: unitRunning, pid: oldPID, next: newPID, stopIn: 1, runIn: -1}, "henti jalan", "tidak jalan lagi"},
		{"keadaannya tidak terbaca", fakeUnit{state: unitRunning, pid: oldPID, queryErr: errors.New("Access is denied.")}, "", "Access is denied"},
	} {
		u := c.u
		err := RestartService(&u, func(d time.Duration) { u.waited += d })
		if got := strings.Join(u.log, " "); got != c.log {
			t.Errorf("%s: %s, harusnya %s", c.name, got, c.log)
		}
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, harusnya %q", c.name, err, c.err)
		}
		if u.waited > 61*time.Second {
			t.Errorf("%s: menunggu %v", c.name, u.waited)
		}
	}
}

// Yang bertanya apakah exe layanan beda tidak pernah menunggu berkasnya: selama belum terbaca jawabannya hasil terakhir, dan
// yang belum pernah terbaca tidak dianggap beda. Berkas yang tidak berubah tidak dibaca lagi.
func TestExeDiff(t *testing.T) {
	var d ExeDiff
	held, other := errors.New("sedang ditahan"), false
	var fail error
	reads := 0
	step := func(stat string, wantReads int, want bool) {
		t.Helper()
		reads = 0
		for range 3 {
			d.check(stat, func() (bool, error) { reads++; return other, fail })
		}
		if reads != wantReads || d.differs() != want {
			t.Errorf("berkas %q: dibaca %d kali (harusnya %d), beda = %v (harusnya %v)", stat, reads, wantReads, d.differs(), want)
		}
	}
	if d.differs() {
		t.Error("belum pernah dibandingkan, tapi dianggap beda")
	}
	fail, other = held, true
	step("lama", 3, false) // tidak terbaca: dicoba lagi terus
	fail = nil
	step("lama", 1, true)
	fail, other = held, false
	step("baru", 3, true) // berubah, tapi belum terbaca: hasil terakhir
	fail = nil
	step("baru", 1, false)
	step("", 1, false) // dihapus

	reading, release, answer := make(chan bool), make(chan bool), make(chan bool, 1)
	defer close(release)
	go d.check("ditahan", func() (bool, error) { reading <- true; <-release; return true, nil })
	<-reading
	go func() { answer <- d.differs() }()
	select {
	case got := <-answer:
		if got {
			t.Error("selagi berkasnya ditahan, jawabannya bukan hasil terakhir")
		}
	case <-time.After(5 * time.Second):
		t.Error("yang bertanya ikut menunggu berkas yang ditahan")
	}
}

// Sebab yang dijelaskan ke pengontrol. Layanan versi lain, dan agen yang melayani sesi Windows lain, tidak pernah melayani
// aplikasi ini, entah agennya tampak menjawab atau tidak. Yang harus dilakukan berbeda, jadi keduanya tidak boleh tertukar.
func TestServiceTrouble(t *testing.T) {
	for _, c := range []struct {
		installed, running, agent, away, stale bool
		want                                   string
	}{
		{false, false, false, false, false, "none"},
		{false, false, false, true, true, "none"},
		{true, false, false, true, true, "stopped"},
		{true, true, true, false, false, "ok"},
		{true, true, true, false, true, "stale"},
		{true, true, false, false, true, "stale"},
		{true, true, true, true, true, "stale"},
		{true, true, true, true, false, "other-session"},
		{true, true, false, true, false, "other-session"},
		{true, true, false, false, false, "agent-down"},
	} {
		if got := ServiceTrouble(c.installed, c.running, c.agent, !c.away, func() bool { return c.stale }); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

// Sambungan yang hanya jalan di aplikasi atau layanan sungguhan (layar kunci, izin Administrator, menunggu berjam-jam) dibaca
// dari sumbernya: berkas-berkas ini diubah banyak pihak, dan satu baris yang hilang saat digabung tidak ketahuan dengan cara
// lain.
func TestServiceWiring(t *testing.T) {
	for _, c := range []struct{ file, fn, line, lost string }{
		{"host_windows.go", "func StartHost(", "go install.WatchExes()", "layanan versi lain tidak ketahuan selama dasbor tidak dibuka"},
		{"exe_windows.go", "func WatchExes()", "\tfor {\n\t\tif kept == 0 {\n\t\t\tkept = KeepExe(self)\n", "pengguna lain bisa menahan exe aplikasi ini, lalu agen menolaknya"},
		{"exe_windows.go", "func WatchExes()", "CheckServiceExe()", "layanan versi lain tidak ketahuan selama dasbor tidak dibuka"},
		{"host_windows.go", "func (h *Host) newSession(", "agent.AgentSendInput(d, install.AgentBusyWait)\n\t\t\treturn true", "host SYSTEM: ketikan pertama hilang bila agennya sedang memeriksa klien lain"},
		{"host_windows.go", "func (h *Host) newSession(", "agent.SecureNow.Load() && agent.AgentSendInput(d, install.AgentBusyWait) == nil", "layar kunci: ketikan pertama hilang bila agennya sedang memeriksa klien lain"},
		{"host_windows.go", "func (h *Host) newSession(", "s.Input.ViaAgent = agent.AgentInputDesktop", "jendela Administrator tidak bisa dikendalikan"},
		{"sync_windows.go", "func SyncToService(", `agent.AgentOpen(agent.AgentHello{Role: "sync"}, install.AgentBusyWait)`, "identitas tidak terkirim bila agennya sedang memeriksa klien lain"},
		{"sync_windows.go", "func SyncToService(", "\tf.SetReadDeadline(", "agen yang tidak menjawab menghentikan sinkron sampai aplikasi dimulai ulang"},
		{"unattended_windows.go", "func (h *Host) syncOnce(", "c, err := h.syncConfig()", "host tanpa jendela menghidupkan lagi password lama dari memorinya"},
		{"host_windows.go", "func (s *Session) sendInfo()", "agent.SecureMsg(true, agent.AgentUsable())", "sesi yang dibuka selagi layar terkunci: gambarnya beku tanpa penjelasan"},
		{"unattended_windows.go", "func (h *Host) syncConfig(", "return h.Disk.View(*h.Cfg, file, err), nil", "aplikasi menghidupkan lagi password yang sudah diganti host tanpa jendela"},
		{"unattended_windows.go", "func (h *Host) syncLoop(", "\t\th.flushCfg()\n", "simpanan yang gagal baru dicoba lagi saat ada simpanan lain"},
		{"account_windows.go", "func (h *Host) takeConfigAcct(", "h.Disk.NoteAcct(h.Cfg)", "akun lama host tanpa jendela menimpa akun baru di config.json"},
		{"host_windows.go", "func (h *Host) localInfo(", `info["idChangedAt"] = newID`, "dasbor tidak mengabarkan bahwa ID PC ini berganti"},
		{"host_windows.go", "func (h *Host) localInfo(", `info["unsaved"] = true`, "dasbor tidak mengabarkan bahwa perubahannya belum tersimpan"},
		{"extras_windows.go", "func Nics()", "range wake.PhysCards()", "kartu di balik switch Hyper-V tidak sampai ke hub, dan VPN yang tidak dikenal ikut"},
		{"wakeprep_windows.go", "func cardRows()", "windows.GetIfTable2Ex(", "kartu fisik tanpa alamat IP, mis. di balik switch Hyper-V, tidak terdaftar"},
		{"extras_windows.go", "func Nics()", "if c.Up {", "kartu yang kabelnya tidak terpasang ikut dikirim ke hub, dan mengambil salah satu dari empat tempatnya"},
		{"host_windows.go", "func (h *Host) runHubOnce(", "h.cards.register(desktop.CardsUp())", "kartu jaringan yang baru menyala tidak ketahuan"},
		{"host_windows.go", "func StartHost(", "go h.watchCards()", "kartu jaringan yang baru menyala tidak dilaporkan ke hub"},
		{"extras_windows.go", "func (h *Host) watchCards()", "&& !h.connectingViaHub()", "sesi yang sedang menyambung terputus dari hub"},
		{"svc_windows.go", "func RunService(", "go install.ServiceFirewall()", "PC yang diperbarui dari dalam aplikasi tidak mendapat aturan firewall"},
		{"svc_windows.go", "func setupService(", "install.InstallFirewall()", "layanan yang dipasang dari dasbor tidak mendapat aturan firewall"},
		{"host_windows.go", "func (h *Host) tookCfg(", "go h.closeSessions(", "sesi dengan kunci akun yang sudah diganti program lain tetap jalan"},
		{"host_windows.go", "func (h *Host) tookCfg(", "go h.hubReconnect()", "akun atau alamat hub yang diganti program lain baru dipakai sesudah dimulai ulang"},
		{"host_windows.go", "func StartHost(", "cfg.SetHub(hub, common.DefaultHub)", "-hub: asal akunnya tidak dicatat, jadi penolakan hub baru dianggap pencabutan"},
		{"host_windows.go", "func StartHost(", "go config.HoldAppLock(", "aplikasi dan host tanpa jendela saling menggantikan di hub"},
		{"secure_windows.go", "func (h *Host) watchSecure()", "AgentUsable()", "layar dikunci selama sesi: gambarnya beku tanpa penjelasan"},
		{"secure_windows.go", "func (h *Host) serveService(", "install.UpdOutcome.ServiceReset()", "layanan yang sedang dipasang ulang tetap ditandai belum ikut versi baru"},
		{"extras_windows.go", "func (h *Host) autoUpdateLoop()", "\tupdate.CheckLastUpdate()\n\tgo update.RemoveOldExes(winapi.ExeDir())", "exe lama yang ditahan program lain menunda kabar update yang gagal dan semua cek update"},
		{"extras_windows.go", "func (h *Host) autoUpdateLoop()", "desktop.Upd.Wanted()", "update otomatis mengulang versi yang sudah terbukti tidak jalan"},
		{"svc_windows.go", "func svcRestart()", "return install.RestartService(", "mulai ulang layanan dianggap berhasil tanpa dibuktikan"},
		{"svc_windows.go", "func SuperviseAgent(", "poke <-chan struct{}) {\n\tinstall.EndLeftovers()", "agen dan host SYSTEM versi lama yang tertinggal tetap jalan di samping yang baru"},
		{"supervise_windows.go", "func EndLeftoversIn(", "\tdefer ending.Wait()\n", "agen baru dijalankan selagi yang lama belum berakhir"},
		{"svc_windows.go", "func RunService(", "\t\tinstall.KeepExe(config.InstalledExe())\n\t\ttime.Sleep(time.Second)", "exe yang baru dipasang bisa ditahan sesudah layanan yang lama berhenti menjaganya"},
	} {
		src, err := testkit.ReadRepo(c.file)
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n"+c.fn)
		if body, _, _ = strings.Cut(body, "\n}\n"); !strings.Contains(body, c.line) {
			t.Errorf("%s: %s tanpa %s: %s", c.file, c.fn, c.line, c.lost)
		}
	}
}
