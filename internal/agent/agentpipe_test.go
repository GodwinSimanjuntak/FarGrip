package agent

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/winapi"
)

// fakePipe meniru satu nama pipa Windows: namanya ada selama masih ada instance yang dipegang. steps = yang terjadi
// tiap kali agen menunggu klien:
//
//	"klien"   klien diterima        "asing"     klien ditolak
//	"putus"   menunggu gagal        "sesak"     klien diterima, tapi instance berikutnya tidak bisa dibuat
//
// Sesudah steps habis, menunggu selalu gagal, jadi ServeAgentPipe berakhir.
type fakePipe struct {
	t     *testing.T
	taken int // sebanyak ini pembuatan pertama ditolak: namanya masih dipegang proses lain
	steps []string
	why   string // kenapa klien asing ditolak
	now   string
	held  int // instance yang dipegang agen (belum diserahkan ke pelayan)
	log   []string
}

type fakeInstance struct{ p *fakePipe }

func (p *fakePipe) add(format string, a ...any) { p.log = append(p.log, fmt.Sprintf(format, a...)) }

func (p *fakePipe) create(first bool) (PipeInstance, error) {
	if first {
		if p.held > 0 {
			p.t.Error("instance pertama dibuat lagi padahal namanya sudah dipegang")
		}
		if p.taken != 0 {
			p.taken--
			p.add("ditolak")
			return nil, errors.New("Access is denied.")
		}
	} else {
		if p.held == 0 {
			p.t.Error("bergabung ke nama yang tidak sedang dipegang agen sendiri")
		}
		if p.now == "sesak" {
			p.add("sesak")
			return nil, errors.New("tidak cukup memori")
		}
	}
	p.held++
	p.add("buat")
	return fakeInstance{p}, nil
}

func (i fakeInstance) Wait() error {
	p := i.p
	if p.now = "putus"; len(p.steps) > 0 {
		p.now, p.steps = p.steps[0], p.steps[1:]
	}
	if p.now == "putus" {
		return errors.New("menunggu gagal")
	}
	return nil
}

func (i fakeInstance) Refuse() string {
	if i.p.now == "asing" {
		return "bukan FarGrip" + i.p.why
	}
	return ""
}

func (i fakeInstance) Reset() { i.p.add("putuskan") }

func (i fakeInstance) Serve() {
	i.p.add("layani")
	if i.p.held--; i.p.held == 0 {
		i.p.t.Error("nama pipa lowong saat klien diserahkan ke pelayannya")
	}
}

// run menjalankan ServeAgentPipe sampai berakhir; hasilnya urutan kejadian tanpa kegagalan penutupnya.
func (p *fakePipe) run() (string, error) {
	err := ServeAgentPipe(p.create, func(time.Duration) {})
	s := strings.Join(p.log, " ")
	return strings.TrimSuffix(s, strings.Repeat(" putuskan", PipeTries)), err
}

// Instance pertama hanya dibuat bila namanya belum ada. Selama nama itu dipegang proses lain agen mencoba lagi, lalu
// menyerah: tidak pernah ikut melayani pipa milik proses lain.
func TestAgentPipeFirst(t *testing.T) {
	p := &fakePipe{t: t, taken: 3, steps: []string{"klien"}}
	if got, err := p.run(); got != "ditolak ditolak ditolak buat buat layani" || err == nil {
		t.Errorf("nama baru bebas pada percobaan keempat: %s, %v", got, err)
	}
	p = &fakePipe{t: t, taken: -1, steps: []string{"klien"}}
	if got, err := p.run(); got != strings.TrimSpace(strings.Repeat("ditolak ", PipeTries)) || err == nil || !strings.Contains(err.Error(), "Access is denied") {
		t.Errorf("nama terus dipegang proses lain: %s, %v", got, err)
	}
}

// Nama pipa tidak pernah lowong selama agen hidup, apa pun yang terjadi pada klien dan instance berikutnya.
func TestAgentPipeNeverVacant(t *testing.T) {
	for _, c := range []struct{ steps, want string }{
		{"klien klien", "buat buat layani buat layani"},
		{"asing klien", "buat putuskan buat layani"},                // klien ditolak: instance yang sama dipakai lagi
		{"sesak klien", "buat sesak putuskan buat layani"},          // klien ini diputus, namanya tetap dipegang
		{"putus klien asing", "buat putuskan buat layani putuskan"}, // galat sesaat
		{"asing asing asing", "buat putuskan putuskan putuskan"},    // tanpa instance baru
		{"klien sesak klien", "buat buat layani sesak putuskan buat layani"},
	} {
		p := &fakePipe{t: t, steps: strings.Fields(c.steps)}
		if got, err := p.run(); got != c.want || err == nil {
			t.Errorf("%s: %s (%v), harusnya %s", c.steps, got, err, c.want)
		}
	}
}

// Kegagalan sesaat tidak menghentikan agen; yang berturut-turut iya, supaya layanan memulai agen baru.
func TestAgentPipeGivesUp(t *testing.T) {
	bad := strings.Repeat("putus ", PipeTries-1)
	p := &fakePipe{t: t, steps: strings.Fields(bad + "klien " + bad + "klien")}
	if got, _ := p.run(); strings.Count(got, "layani") != 2 {
		t.Errorf("agen menyerah sebelum %d kegagalan berturut-turut: %s", PipeTries, got)
	}
	p = &fakePipe{t: t, steps: strings.Fields(strings.Repeat("sesak ", PipeTries) + "klien")}
	if got, err := p.run(); strings.Contains(got, "layani") || err == nil {
		t.Errorf("agen yang tidak bisa melayani siapa pun tetap jalan: %s, %v", got, err)
	}
}

// Klien yang ditolak terus-menerus dengan sebab yang sama (mis. aplikasi yang layanannya versi lain) tidak membanjiri log.
func TestAgentPipeRefusedLog(t *testing.T) {
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	p := &fakePipe{t: t, steps: strings.Fields(strings.Repeat("asing ", 50)), why: fmt.Sprint(" pada ", time.Now())} // belum pernah dicatat
	p.run()
	if n := strings.Count(out.String(), "klien pipa ditolak"); n != 1 {
		t.Errorf("50 penolakan yang sama ditulis %d kali", n)
	}
}

// Pengguna biasa hanya boleh membaca dan menulis data lewat pipa agen, dan nama pipanya hanya bisa dibuat Administrator.
func TestAgentPipeRights(t *testing.T) {
	for bit, what := range map[uint32]string{
		0x4: "menambah instance (ikut melayani)", 0x10000: "DELETE", 0x40000: "WRITE_DAC", 0x80000: "WRITE_OWNER",
		0x10000000: "GENERIC_ALL", 0x40000000: "GENERIC_WRITE", 0x80000000: "GENERIC_READ",
	} {
		if agentPipeRights&bit != 0 {
			t.Errorf("pengguna mendapat hak %s", what)
		}
	}
	for bit, what := range map[uint32]string{0x1: "baca data", 0x2: "tulis data", 0x20000: "READ_CONTROL (melihat pemilik pipa)", 0x100000: "SYNCHRONIZE"} {
		if agentPipeRights&bit == 0 {
			t.Errorf("pengguna tidak mendapat hak %s", what)
		}
	}
	if want := "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x00120083;;;IU)"; AgentPipeDACL != want {
		t.Errorf("izin pipa %s, harusnya %s", AgentPipeDACL, want)
	}
	if !strings.HasPrefix(AgentPipePath, `\\.\pipe\ProtectedPrefix\Administrators\`) {
		t.Errorf("nama pipa bisa dibuat pengguna biasa: %s", AgentPipePath)
	}
}

// Server dipercaya hanya bila pemilik pipa DAN prosesnya terbukti LocalSystem. Yang terbukti lain diingat, jadi agennya
// dianggap tidak menjawab; yang tidak terbaca hanya ditolak kali itu, karena agen yang sah pun bisa memutus klien secepat
// itu (mis. klien dari sesi Windows lain).
func TestAgentPipeTrust(t *testing.T) {
	const user = "S-1-5-21-1-2-3-1001"
	now := time.Now()
	for _, owner := range []string{"", user, winapi.SidAdmins, winapi.SidSystem} {
		for _, proc := range []string{"", user, winapi.SidAdmins, winapi.SidSystem} {
			var g trustGate
			err := g.Check(PipeServer{Owner: owner, Proc: proc}, now)
			if want := owner == winapi.SidSystem && proc == winapi.SidSystem; (err == nil) != want {
				t.Errorf("pemilik %q, proses %q: %v", owner, proc, err)
			}
			foreign := owner == user || owner == winapi.SidAdmins || proc == user || proc == winapi.SidAdmins
			if blocked := g.Blocked(now) != nil; blocked != foreign {
				t.Errorf("pemilik %q, proses %q: sesudahnya agen dianggap tidak menjawab = %v", owner, proc, blocked)
			}
			if err != nil && strings.Contains(err.Error(), "bukan layanan FarGrip") != foreign {
				t.Errorf("pemilik %q, proses %q dijelaskan sebagai %q", owner, proc, err)
			}
		}
	}
}

// Sesudah server palsu terlihat, agen dianggap tidak menjawab selama agentDistrustFor, lalu dicoba lagi.
func TestAgentPipeGate(t *testing.T) {
	var g trustGate
	t0 := time.Now()
	if err := g.Blocked(t0); err != nil {
		t.Fatalf("belum ada yang ditolak: %v", err)
	}
	why := g.Check(PipeServer{Owner: winapi.SidAdmins, Proc: winapi.SidSystem}, t0)
	if why == nil || g.Blocked(t0) != why || g.Blocked(t0.Add(agentDistrustFor-time.Millisecond)) != why {
		t.Error("server yang baru ditolak langsung dicoba lagi")
	}
	if err := g.Blocked(t0.Add(agentDistrustFor)); err != nil {
		t.Errorf("agen tidak pernah dicoba lagi: %v", err)
	}
}

// Nama pipa lama dicoba terus sampai dipegang, dengan jeda pendek: program lain bisa menunggu nama itu lowong juga. Sebabnya
// ditulis sekali, dan hanya bila yang memegangnya jelas bukan layanan lama yang sedang berakhir.
func TestAgentPipeOldHeld(t *testing.T) {
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	for _, c := range []struct{ fails, lines int }{{0, 0}, {oldPipeTries - 1, 0}, {50 * oldPipeTries, 1}} {
		out.Reset()
		tries, waited := 0, time.Duration(0)
		HoldOldPipe(func() error {
			if tries++; tries <= c.fails {
				return errors.New("Access is denied.")
			}
			return nil
		}, func(d time.Duration) bool { waited += d; return true })
		if tries != c.fails+1 || waited > time.Duration(c.fails)*100*time.Millisecond {
			t.Errorf("ditolak %d kali: %d percobaan dalam %v", c.fails, tries, waited)
		}
		if n := strings.Count(out.String(), "Access is denied"); n != c.lines {
			t.Errorf("ditolak %d kali: %d baris log, harusnya %d: %q", c.fails, n, c.lines, out.String())
		}
	}
	tries := 0
	HoldOldPipe(func() error {
		if tries++; tries == 1000 {
			return nil
		}
		return errors.New("Access is denied.")
	}, func(time.Duration) bool { return tries < 3 })
	if tries != 3 {
		t.Errorf("layanannya berhenti sesudah 3 percobaan, tapi namanya dicoba %d kali", tries)
	}
}

// Identitas yang tidak dijawab layanan dikirim lagi pada putaran berikutnya. Yang diterima tidak dikirim lagi sampai
// berubah, dan yang ditolak karena milik pengguna Windows lain hanya sesekali.
func TestSyncMemo(t *testing.T) {
	var m SyncMemo
	t0 := time.Now()
	const sent, denied = "terkirim", "ditolak"
	step := func(at time.Duration, cur, result string, want bool) {
		t.Helper()
		now := t0.Add(at)
		due := m.Due(cur, now)
		if due != want {
			t.Errorf("sesudah %v: identitas %q dikirim = %v, harusnya %v", at, cur, due, want)
		}
		if due {
			m.Done(cur, result == sent, result == denied, now)
		}
	}
	step(0, "a", "", true) // layanan belum dipasang, atau agennya belum siap
	step(20*time.Second, "a", "", true)
	step(40*time.Second, "a", sent, true)
	step(time.Hour, "a", sent, false)
	step(time.Hour, "b", sent, true) // password diganti
	step(2*time.Hour, "b", sent, false)
	step(2*time.Hour, "c", denied, true) // layanannya kini milik pengguna Windows lain
	step(2*time.Hour+20*time.Second, "c", denied, false)
	step(2*time.Hour+20*time.Second, "d", denied, true)
	step(2*time.Hour+11*time.Minute, "d", "", true) // dicoba lagi, tapi layanannya baru saja dihapus
	step(2*time.Hour+12*time.Minute, "d", sent, true)
	step(3*time.Hour, "d", sent, false)
}

// Kegagalan yang sama tiap detik ditulis sekali per rareLogGap; yang berbeda langsung ditulis.
func TestAgentPipeRareLog(t *testing.T) {
	r := common.RareLines{At: map[string]time.Time{}}
	t0 := time.Now()
	n := 0
	for s := 0; s < 3600; s++ { // satu jam, dua sebab bergantian tiap detik
		if r.Due([]string{"sebab a", "sebab b"}[s%2], t0.Add(time.Duration(s)*time.Second)) {
			n++
		}
	}
	if n != 12 {
		t.Errorf("%d baris dalam satu jam, harusnya 12", n)
	}
	for i := 0; i < 1000; i++ {
		if !r.Due(fmt.Sprint("sebab lain ", i), t0) {
			t.Fatal("sebab yang baru tidak ditulis")
		}
	}
	if len(r.At) > 100 {
		t.Errorf("%d baris diingat terus", len(r.At))
	}
}
