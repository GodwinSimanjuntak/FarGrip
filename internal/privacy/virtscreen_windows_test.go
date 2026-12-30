package privacy

import (
	"bufio"
	"crypto/x509"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Pembuat drivernya terbaca dari katalognya, dan hanya satu: yang dipercaya selama memasang tidak lebih dari itu.
func TestVirtSigner(t *testing.T) {
	cat, err := virtFile("MttVDD.cat")
	if err != nil {
		t.Skip("dibangun tanpa -tags layarembed")
	}
	var names []string
	if err := eachSigner(cat, func(_ *windows.CertContext, x *x509.Certificate) error {
		names = append(names, x.Subject.CommonName)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ", ") != "SignPath Foundation" {
		t.Errorf("pembuatnya %q", names)
	}
}

// Susunan layar mesin ini terbaca, dan monitor aslinya tidak dikira layar virtual.
func TestDisplaysRead(t *testing.T) {
	paths, modes, err := queryDisplays(qdcActive)
	if err != nil || len(paths) == 0 {
		t.Skipf("mesin tanpa susunan layar: %v", err)
	}
	m, scale := mainDisplay(paths, modes)
	n, err := realCount()
	_, there := findVirt()
	t.Logf("%d layar, %d asli, layar virtual %v; utama %+v, skala %d%%", len(paths), n, there, m, scale)
	if err != nil || m != m.fit() || n == 0 && !there {
		t.Errorf("tidak masuk akal: %d monitor asli, %v", n, err)
	}
}

type closeFunc func()

func (f closeFunc) Close() error { f(); return nil }

func makeHere(m virtMode) (io.Closer, error) {
	done, err := createVirt(m)
	return closeFunc(done), err
}

// realVirt melewati tes yang memasang driver dan memindahkan desktop mesin ini, kecuali diminta. Butuh -tags layarembed, hak Administrator, dan
// sesi yang tampil di layar mesinnya, bukan Remote Desktop.
func realVirt(t *testing.T) {
	if os.Getenv("FARGRIP_UJI_LAYAR") == "" {
		t.Skip("FARGRIP_UJI_LAYAR tidak diisi: desktop mesin ini tidak disentuh")
	}
	if !agent.OnConsole() {
		t.Skip("sesi ini tidak tampil di layar mesinnya")
	}
	if !hasVirtFiles() || !winapi.IsElevated() {
		t.Fatal("butuh -tags layarembed dan hak Administrator")
	}
	if err := installVirt(); err != nil {
		t.Fatalf("drivernya tidak terpasang: %v", err)
	}
}

// layout = susunan layar mesin ini, untuk dibandingkan.
func layout(t *testing.T) string {
	t.Helper()
	paths, modes, err := queryDisplays(qdcActive)
	if err != nil {
		t.Fatal(err)
	}
	m, scale := mainDisplay(paths, modes)
	n, _ := realCount()
	return fmt.Sprintf("%d layar, %d asli, %dx%d %d Hz, skala %d%%", len(paths), n, m.W, m.H, m.Hz, scale)
}

// arranged = letak dan ukuran tiap layar.
func arranged(t *testing.T) string {
	t.Helper()
	paths, modes, err := queryDisplays(qdcActive)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, p := range paths {
		if int(p.SrcMode) < len(modes) {
			s := modes[p.SrcMode].src()
			all = append(all, fmt.Sprintf("%dx%d di %d,%d", s.W, s.H, s.X, s.Y))
		}
	}
	slices.Sort(all)
	return strings.Join(all, "; ")
}

// Susunan layar mesin ini sekarang, untuk uji dari luar (go test -run TestLayoutNow -v).
func TestLayoutNow(t *testing.T) {
	if _, _, err := queryDisplays(qdcActive); err != nil {
		t.Skip(err)
	}
	t.Log(layout(t), "|", arranged(t))
}

// hereVirt = layar virtual yang perangkatnya dibuat tes ini sendiri, tanpa layanan FarGrip.
type hereVirt struct{ *winVirt }

func (hereVirt) need() string { return "" }

// darkHere = pemegang monitornya, dengan monitor dan susunan layar mesin ini.
func darkHere() *monDark {
	m := newMonDark(&winMonitors{}, monNote{}, func(monNote) error { return nil }, func(d time.Duration) bool { time.Sleep(d); return true })
	m.virt = hereVirt{&winVirt{make: makeHere}}
	return m
}

// Desktopnya pindah ke layar virtual sebesar monitor aslinya, monitor aslinya lepas dan tetap lepas, dan semuanya kembali seperti semula.
// Berkali-kali: Windows kadang menyusun layarnya sendiri sesaat sesudah layar virtualnya datang.
func TestVirtReal(t *testing.T) {
	realVirt(t)
	moveAndBack(t, 8)
}

func moveAndBack(t *testing.T, times int) {
	t.Helper()
	was, all := layout(t), arranged(t)
	n, err := realCount()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sebelum: %s | %s", was, all)
	size := was[strings.Index(was, "asli"):]
	for i := range times {
		m, at := darkHere(), time.Now()
		if rep, ok := m.step(); !ok || rep != (MonReport{N: n, Off: n, Virt: true}) || m.backs != 0 {
			m.on()
			t.Fatalf("putaran %d: %+v, terganggu %d kali", i, rep, m.backs)
		}
		moved, now := time.Since(at), layout(t)
		if now != "1 layar, 0 "+size {
			t.Errorf("putaran %d: ukuran, kecepatan, atau skalanya tidak mengikuti monitor aslinya: %s", i, now)
		}
		for range 6 {
			time.Sleep(500 * time.Millisecond)
			if left, _, err := m.virt.lit(); left != 0 || err != nil {
				t.Errorf("putaran %d: monitor aslinya menyala lagi sendiri: %d, %v", i, left, err)
				break
			}
		}
		at = time.Now()
		m.on()
		back := time.Since(at)
		if now := layout(t); now != was {
			t.Errorf("putaran %d: sesudahnya %s, harusnya %s", i, now, was)
		}
		time.Sleep(time.Second)
		if now := arranged(t); now != all {
			t.Errorf("putaran %d: letaknya sesudahnya %s, harusnya %s", i, now, all)
		}
		t.Logf("putaran %d: pindah dalam %v, kembali dalam %v", i, moved.Round(time.Millisecond), back.Round(time.Millisecond))
	}
}

// Dua monitor: yang kedua di sebelah kiri, dengan ukuran lain. Letak dan ukurannya kembali persis.
func TestVirtRealTwo(t *testing.T) {
	realVirt(t)
	was := arranged(t)
	paths, modes, err := queryDisplays(qdcActive)
	if err != nil || len(paths) != 2 {
		t.Skipf("butuh dua monitor: %d, %v", len(paths), err)
	}
	const sdcSave = sdcTemporary | 0x200 // diingat Windows, seperti dari Settings
	defer func() {
		setDisplays(paths, modes, sdcSave)
		testkit.WaitUntil("letaknya seperti semula", t, func() bool { return arranged(t) == was })
	}()
	ps, ms := slices.Clone(paths), []dcMode{modes[paths[0].SrcMode], modes[paths[1].SrcMode]}
	for i := range ps {
		ps[i].SrcMode, ps[i].DstMode, ps[i].ScanUp, ps[i].RateNum, ps[i].RateDen = uint32(i), dcNoMode, 0, 0, 0
	}
	second := 1
	if s := ms[1].src(); s.X == 0 && s.Y == 0 {
		second = 0
	}
	main, left := ms[1-second].src(), ms[second].src()
	main.W, main.H = 1600, 900
	left.W, left.H, left.X, left.Y = 1280, 720, -1280, 100
	if err := setDisplays(ps, ms, sdcSave); err != nil {
		t.Skipf("susunan itu ditolak mesin ini: %v", err)
	}
	time.Sleep(2 * time.Second)
	moveAndBack(t, 4)
}

// Ukuran dan skala monitor aslinya ikut terbawa: tulisan di sesi tidak tiba-tiba mengecil atau membesar.
func TestVirtRealScale(t *testing.T) {
	realVirt(t)
	was := layout(t)
	paths, modes, err := queryDisplays(qdcActive)
	if err != nil || len(paths) != 1 {
		t.Skipf("butuh satu monitor: %d, %v", len(paths), err)
	}
	const sdcSave = sdcTemporary | 0x200 // diingat Windows, seperti dari Settings: susunan itu yang dipakainya sesudah layar virtualnya hilang
	_, scale := mainDisplay(paths, modes)
	defer func() {
		setDisplays(paths, modes, sdcSave)
		setScale(paths[0], scale)
		testkit.WaitUntil("susunannya seperti semula", t, func() bool { return layout(t) == was })
	}()
	for _, c := range []struct{ w, h, scale int }{{1920, 1080, 125}, {1600, 900, 100}, {1920, 1080, 150}} {
		p, mode := paths[0], modes[paths[0].SrcMode]
		p.SrcMode, p.DstMode = 0, dcNoMode
		p.ScanUp, p.RateNum, p.RateDen = 0, 0, 0
		mode.src().W, mode.src().H = uint32(c.w), uint32(c.h)
		if err := setDisplays([]dcPath{p}, []dcMode{mode}, sdcSave); err != nil {
			t.Logf("%dx%d ditolak monitor ini: %v", c.w, c.h, err)
			continue
		}
		time.Sleep(time.Second)
		now, _, _ := queryDisplays(qdcActive)
		setScale(now[0], c.scale)
		time.Sleep(time.Second)
		size := layout(t)
		m := darkHere()
		rep, _ := m.step()
		moved := layout(t)
		m.on()
		t.Logf("%s -> %s -> %s", size, moved, layout(t))
		if !rep.Virt || moved != strings.Replace(size, "1 asli", "0 asli", 1) || layout(t) != size {
			t.Errorf("%dx%d skala %d%%: tidak sama", c.w, c.h, c.scale)
		}
	}
}

// Pemegang yang dihentikan paksa: layar virtualnya hilang bersamanya, dan Windows sendiri menyalakan monitor aslinya. Pemegangnya biner uji ini
// juga, yang menjalankan tes ini dengan FARGRIP_UJI_LAYAR=pegang.
func TestVirtRealCrash(t *testing.T) {
	realVirt(t)
	if os.Getenv("FARGRIP_UJI_LAYAR") == "pegang" {
		rep, _ := darkHere().step()
		fmt.Printf("pindah: %+v\n", rep)
		time.Sleep(time.Hour)
	}
	was := layout(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run", "^TestVirtRealCrash$")
	cmd.Env = append(os.Environ(), "FARGRIP_UJI_LAYAR=pegang")
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	said := ""
	for s := bufio.NewScanner(out); !strings.HasPrefix(said, "pindah") && s.Scan(); {
		said = s.Text()
	}
	if n, err := realCount(); !strings.Contains(said, "Virt:true") || n != 0 || err != nil {
		t.Errorf("belum pindah: %q, %d monitor asli, %v", said, n, err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	at := time.Now()
	testkit.WaitUntil("monitor aslinya menyala lagi", t, func() bool { n, err := realCount(); return err == nil && n > 0 })
	t.Logf("kembali sendiri dalam %v", time.Since(at).Round(time.Millisecond))
	testkit.WaitUntil("susunannya seperti semula", t, func() bool { return layout(t) == was })
}
