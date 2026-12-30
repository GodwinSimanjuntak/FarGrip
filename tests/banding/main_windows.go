package main

// Di PC pengontrol:
//
//	go run ./tests/banding -halaman uji.html      menulis halaman ujinya; dibuka penuh layar (F11) di PC yang diremote
//	go run ./tests/banding -ping 100.x.y.z        menunggu sesinya tampil penuh layar, mengukur semenit, menyimpan satu berkas di hasil-banding
//	go run ./tests/banding -ringkas               tabel dari semua berkas itu
//
// Yang dibaca hanya kotak-kotak halaman uji di layar. Yang dikirim hanya gerakan dan klik mouse di tengah halaman itu, dan berhenti begitu
// jendela lain dibuka. Tidak ada yang keluar dari PC ini selain ping.

import (
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed uji.html
var halamanUji []byte

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	iphlpapi = windows.NewLazySystemDLL("iphlpapi.dll")
	qpcPer   = func() (f int64) {
		kernel32.NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&f)))
		return f
	}()
	procQPC = kernel32.NewProc("QueryPerformanceCounter")
)

func qpc() (c int64) { procQPC.Call(uintptr(unsafe.Pointer(&c))); return c }

func keUS(tik int64) int64 { return tik/qpcPer*1e6 + tik%qpcPer*1e6/qpcPer }

// com memanggil metode ke-n sebuah objek COM.
func com(obj uintptr, n int, a ...uintptr) uint32 {
	tabel := *(*uintptr)(unsafe.Pointer(obj))
	r, _, _ := syscall.SyscallN(*(*uintptr)(unsafe.Pointer(tabel + uintptr(n)*unsafe.Sizeof(uintptr(0)))), append([]uintptr{obj}, a...)...)
	return uint32(r)
}

// perekam = Desktop Duplication di satu monitor.
type perekam struct {
	pegang             []uintptr // dilepas berurutan dari belakang
	dev, ctx, dup      uintptr
	salin              uintptr // tekstur yang bisa dibaca, sebesar salinUkuran
	salinW, salinH     uint32
	Monitor            kotak // di koordinat desktop
	Nama               [32]uint16
	hidup              bool
	teksturX, teksturY int32
}

var errHilang = errors.New("perekam layarnya diputus Windows")

func (p *perekam) tutup() {
	if p.salin != 0 {
		com(p.salin, 2)
		p.salin = 0
	}
	for _, o := range slices.Backward(p.pegang) {
		com(o, 2)
	}
	p.pegang, p.hidup = nil, false
}

// bukaPerekam merekam monitor mon.
func bukaPerekam(mon uintptr) (*perekam, error) {
	pabrik1 := windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	keluaran1 := windows.GUID{Data1: 0x00cddea8, Data2: 0x939b, Data3: 0x4b83, Data4: [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	p := &perekam{}
	var pabrik uintptr
	if hr, _, _ := windows.NewLazySystemDLL("dxgi.dll").NewProc("CreateDXGIFactory1").Call(uintptr(unsafe.Pointer(&pabrik1)), uintptr(unsafe.Pointer(&pabrik))); hr != 0 {
		return nil, fmt.Errorf("CreateDXGIFactory1 0x%08x", uint32(hr))
	}
	p.pegang = append(p.pegang, pabrik)
	for i := uintptr(0); ; i++ {
		var kartuGrafis uintptr
		if com(pabrik, 7, i, uintptr(unsafe.Pointer(&kartuGrafis))) != 0 {
			p.tutup()
			return nil, errors.New("monitor itu tidak dipegang kartu grafis mana pun")
		}
		p.pegang = append(p.pegang, kartuGrafis)
		for j := uintptr(0); ; j++ {
			var keluaran, k1 uintptr
			if com(kartuGrafis, 7, j, uintptr(unsafe.Pointer(&keluaran))) != 0 {
				break
			}
			p.pegang = append(p.pegang, keluaran)
			var d struct {
				Nama     [32]uint16
				Letak    kotak
				Terpakai int32
				Putar    uint32
				Monitor  uintptr
			}
			if com(keluaran, 7, uintptr(unsafe.Pointer(&d))) != 0 || d.Monitor != mon {
				continue
			}
			if d.Putar > 1 {
				p.tutup()
				return nil, errors.New("monitor yang diputar tidak bisa diukur; pakai monitor yang mendatar")
			}
			if hr := com(keluaran, 0, uintptr(unsafe.Pointer(&keluaran1)), uintptr(unsafe.Pointer(&k1))); hr != 0 {
				p.tutup()
				return nil, fmt.Errorf("IDXGIOutput1 0x%08x", hr)
			}
			p.pegang = append(p.pegang, k1)
			if hr, _, _ := windows.NewLazySystemDLL("d3d11.dll").NewProc("D3D11CreateDevice").Call(kartuGrafis, 0, 0, 0, 0, 0, 7,
				uintptr(unsafe.Pointer(&p.dev)), 0, uintptr(unsafe.Pointer(&p.ctx))); uint32(hr) != 0 {
				p.tutup()
				return nil, fmt.Errorf("D3D11CreateDevice 0x%08x", uint32(hr))
			}
			p.pegang = append(p.pegang, p.ctx, p.dev)
			if hr := com(k1, 22, p.dev, uintptr(unsafe.Pointer(&p.dup))); hr != 0 {
				p.tutup()
				return nil, fmt.Errorf("DuplicateOutput 0x%08x", hr)
			}
			p.pegang = append(p.pegang, p.dup)
			p.Monitor, p.Nama, p.hidup = d.Letak, d.Nama, true
			return p, nil
		}
	}
}

// ambil menunggu gambar layar berikutnya paling lama ms, dan memberikan isi kotak b (koordinat monitor) ke pakai. t = saat Windows
// menampilkannya (QPC), 0 = tidak ada gambar baru.
func (p *perekam) ambil(ms int, b kotak, pakai func(piksel []byte, jarak int)) (t int64, err error) {
	var f struct {
		Tampil, Mouse         int64
		Gambar                uint32
		Gabung, Tertutup      int32
		X, Y, Terlihat        int32
		UkuranMeta, UkuranPtr uint32
	}
	var sumber, tekstur uintptr
	switch hr := com(p.dup, 8, uintptr(ms), uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&sumber))); hr {
	case 0:
	case 0x887a0027: // tidak ada yang berubah
		return 0, nil
	default:
		return 0, errHilang
	}
	defer com(p.dup, 14)
	defer com(sumber, 2)
	if f.Tampil == 0 {
		return 0, nil // hanya mouse-nya
	}
	tex2D := windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	if hr := com(sumber, 0, uintptr(unsafe.Pointer(&tex2D)), uintptr(unsafe.Pointer(&tekstur))); hr != 0 {
		return 0, fmt.Errorf("ID3D11Texture2D 0x%08x", hr)
	}
	defer com(tekstur, 2)
	w, h := uint32(b.X1-b.X0), uint32(b.Y1-b.Y0)
	if p.salin == 0 || p.salinW != w || p.salinH != h {
		if p.salin != 0 {
			com(p.salin, 2)
			p.salin = 0
		}
		var d [11]uint32
		com(tekstur, 10, uintptr(unsafe.Pointer(&d)))
		if d[4] != 87 && d[4] != 91 {
			return 0, fmt.Errorf("format layar %d tidak dikenal", d[4])
		}
		d = [11]uint32{w, h, 1, 1, d[4], 1, 0, 3, 0, 0x20000, 0} // STAGING, CPU_ACCESS_READ
		if hr := com(p.dev, 5, uintptr(unsafe.Pointer(&d)), 0, uintptr(unsafe.Pointer(&p.salin))); hr != 0 {
			return 0, fmt.Errorf("CreateTexture2D 0x%08x", hr)
		}
		p.salinW, p.salinH = w, h
	}
	box := [6]uint32{uint32(b.X0), uint32(b.Y0), 0, uint32(b.X1), uint32(b.Y1), 1}
	com(p.ctx, 46, p.salin, 0, 0, 0, 0, tekstur, 0, uintptr(unsafe.Pointer(&box)))
	var peta struct {
		Data         uintptr
		Baris, Dalam uint32
	}
	if hr := com(p.ctx, 14, p.salin, 0, 1, 0, uintptr(unsafe.Pointer(&peta))); hr != 0 {
		return 0, fmt.Errorf("Map 0x%08x", hr)
	}
	pakai(unsafe.Slice((*byte)(unsafe.Pointer(peta.Data)), int(peta.Baris)*int(h)), int(peta.Baris))
	com(p.ctx, 15, p.salin, 0)
	return f.Tampil, nil
}

type inputMouse struct {
	Jenis  uint32
	_      uint32
	X, Y   int32
	Data   uint32
	Tanda  uint32
	Waktu  uint32
	_      uint32
	Ekstra uintptr
}

func kirimMouse(m ...inputMouse) {
	user32.NewProc("SendInput").Call(uintptr(len(m)), uintptr(unsafe.Pointer(&m[0])), unsafe.Sizeof(m[0]))
}

func geserKe(x, y int32) inputMouse {
	ukur := func(i uintptr) int32 { r, _, _ := user32.NewProc("GetSystemMetrics").Call(i); return int32(r) }
	vx, vy, vw, vh := ukur(76), ukur(77), ukur(78), ukur(79)
	return inputMouse{X: int32((int64(x-vx)*65536 + 32768) / int64(vw)), Y: int32((int64(y-vy)*65536 + 32768) / int64(vh)), Tanda: 0x0001 | 0x8000 | 0x4000}
}

func namaExe(w windows.HWND) string {
	var pid uint32
	windows.GetWindowThreadProcessId(w, &pid)
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "tidak-dikenal"
	}
	defer windows.CloseHandle(h)
	b, n := make([]uint16, 1024), uint32(1024)
	if windows.QueryFullProcessImageName(h, 0, &b[0], &n) != nil {
		return "tidak-dikenal"
	}
	return strings.TrimSuffix(strings.TrimSuffix(filepath.Base(windows.UTF16ToString(b[:n])), ".exe"), ".EXE")
}

func monitorDepan() (windows.HWND, uintptr) {
	w := windows.GetForegroundWindow()
	m, _, _ := user32.NewProc("MonitorFromWindow").Call(uintptr(w), 2)
	return w, m
}

func hzLayar(nama [32]uint16) uint32 {
	var m [220]byte
	binary.LittleEndian.PutUint16(m[68:], 220)
	user32.NewProc("EnumDisplaySettingsW").Call(uintptr(unsafe.Pointer(&nama)), 0xffffffff, uintptr(unsafe.Pointer(&m)))
	return binary.LittleEndian.Uint32(m[184:])
}

func bunyi(n int) {
	for range n {
		kernel32.NewProc("Beep").Call(880, 140)
		time.Sleep(90 * time.Millisecond)
	}
}

type hitungan struct{ masuk, keluar uint64 }

// kartuJaringan = jumlah byte tiap kartu yang hidup sejak Windows menyala.
func kartuJaringan() map[string]hitungan {
	out := map[string]hitungan{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		r := windows.MibIfRow2{InterfaceIndex: uint32(i.Index)}
		if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &r) == nil {
			out[i.Name] = hitungan{r.InOctets, r.OutOctets}
		}
	}
	return out
}

func sibuk() (diam, semua uint64) {
	var i, k, u windows.Filetime
	kernel32.NewProc("GetSystemTimes").Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	n := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return n(i), n(k) + n(u)
}

// ping mengirim lima ping per detik ke ip sampai stop ditutup; hasilnya ms, -1 = hilang.
func ping(ip net.IP, stop <-chan struct{}) (rtt []float64) {
	h, _, _ := iphlpapi.NewProc("IcmpCreateFile").Call()
	if h == ^uintptr(0) {
		return nil
	}
	defer iphlpapi.NewProc("IcmpCloseHandle").Call(h)
	data, balas := make([]byte, 32), make([]byte, 256)
	for {
		mulai := qpc()
		n, _, _ := iphlpapi.NewProc("IcmpSendEcho").Call(h, uintptr(binary.LittleEndian.Uint32(ip.To4())), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0,
			uintptr(unsafe.Pointer(&balas[0])), uintptr(len(balas)), 1500)
		ms := float64(keUS(qpc()-mulai)) / 1000
		if n == 0 || binary.LittleEndian.Uint32(balas[4:]) != 0 {
			ms = -1
		}
		rtt = append(rtt, ms)
		select {
		case <-stop:
			return rtt
		case <-time.After(max(0, 200*time.Millisecond-time.Duration(ms)*time.Millisecond)):
		}
	}
}

// tunggu menunggu halaman ujinya tampil penuh dan terbaca beberapa kali berturut-turut.
func tunggu(lama time.Duration) (p *perekam, halaman kotak, w windows.HWND, err error) {
	fmt.Println("Menunggu halaman uji tampil penuh layar di jendela sesinya (paling lama", lama, ")...")
	var kini uintptr
	kabar := time.Time{}
	for akhir := time.Now().Add(lama); time.Now().Before(akhir); {
		var m uintptr
		if w, m = monitorDepan(); w == 0 || m == 0 {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if p == nil || !p.hidup || m != kini {
			if p != nil {
				p.tutup()
			}
			if p, err = bukaPerekam(m); err != nil {
				p = nil
				time.Sleep(500 * time.Millisecond)
				continue
			}
			kini = m
		}
		penuh, ada := kotak{0, 0, p.Monitor.X1 - p.Monitor.X0, p.Monitor.Y1 - p.Monitor.Y0}, false
		if _, e := p.ambil(300, penuh, func(px []byte, jarak int) { halaman, ada = cariHalaman(px, jarak, int(penuh.X1), int(penuh.Y1)) }); e != nil {
			p.tutup()
			continue
		}
		if !ada {
			if time.Since(kabar) > 5*time.Second && halaman.X1 > halaman.X0 {
				kabar = time.Now()
				fmt.Println("  ada warna hijau, tetapi keempat sudut halamannya belum terlihat: penuhkan layar sesinya, dan F11 di browser PC itu")
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		baik := 0
		for range 40 {
			var g gambar
			t, e := p.ambil(100, halaman.kode(), func(px []byte, jarak int) { g, ada = baca(terang(px, jarak, halaman.kode())) })
			if e != nil {
				p.tutup()
				break
			}
			if t != 0 && ada && g.Nomor >= 0 {
				baik++
			}
		}
		if baik >= 5 {
			return p, halaman, w, nil
		}
		fmt.Println("  sudutnya terlihat, tetapi kotak hitam putihnya tidak terbaca: adakah yang menutupinya?")
	}
	if p != nil {
		p.tutup()
	}
	return nil, halaman, 0, errors.Join(errors.New("halaman ujinya tidak pernah tampil"), err)
}

func ukur(detik int, nama string, ip net.IP, tanpaKlik bool, sampai time.Duration) (*hasil, error) {
	runtime.LockOSThread()
	p, halaman, jendela, err := tunggu(sampai)
	if err != nil {
		return nil, err
	}
	defer func() { p.tutup() }()
	h := &hasil{Aplikasi: namaExe(jendela), Halaman: halaman.String(), Layar: fmt.Sprintf("%v @ %d Hz", p.Monitor, hzLayar(p.Nama)), Ping: [3]float64{-1, -1, -1}}
	if nama != "" {
		h.Aplikasi = nama
	}
	fmt.Printf("Terbaca di jendela %s. Lepaskan mouse dan keyboard: mulai dalam 3 detik, selama %d detik.\n", h.Aplikasi, detik)
	bunyi(1)
	time.Sleep(3 * time.Second)

	var mu sync.Mutex
	kini, pindah := gambar{Nomor: -1}, false
	stop := make(chan struct{})
	var lain sync.WaitGroup
	mulai, jamMulai := qpc(), time.Now()
	h.Mulai = jamMulai.Format("2006-01-02 15:04:05")
	awal := kartuJaringan()
	diam0, semua0 := sibuk()
	if ip != nil {
		lain.Go(func() {
			runtime.LockOSThread()
			rtt, baik, hilang := ping(ip, stop), []float64{}, 0
			for i, v := range rtt {
				if v < 0 {
					hilang++
					h.PingRTT = append(h.PingRTT, [2]string{fmt.Sprintf("%.1f", float64(i)/5), "hilang"})
					continue
				}
				baik = append(baik, v)
				h.PingRTT = append(h.PingRTT, [2]string{fmt.Sprintf("%.1f", float64(i)/5), fmt.Sprintf("%.1f", v)})
			}
			if len(rtt) > 0 {
				h.Ping = [3]float64{persentil(baik, 50), persentil(baik, 95), float64(hilang) / float64(len(rtt)) * 100}
			}
		})
	}
	lain.Go(func() { // lalu lintas tiap detik
		lalu := awal
		for t := time.NewTicker(time.Second); ; {
			select {
			case <-stop:
				t.Stop()
				return
			case <-t.C:
				baru, ramai := kartuJaringan(), 0.0
				for n, v := range baru {
					if a, ada := lalu[n]; ada && v.masuk >= a.masuk {
						ramai = max(ramai, float64(v.masuk-a.masuk)*8/1e6)
					}
				}
				h.PerDetik, lalu = append(h.PerDetik, fmt.Sprintf("%.1f", ramai)), baru
			}
		}
	})
	var in []masukan
	lain.Go(func() { // mouse
		runtime.LockOSThread()
		x := func(kanan bool) int32 {
			w := float64(halaman.X1 - halaman.X0)
			if kanan {
				return p.Monitor.X0 + halaman.X0 + int32(w*0.65)
			}
			return p.Monitor.X0 + halaman.X0 + int32(w*0.35)
		}
		y := p.Monitor.Y0 + halaman.Y0 + int32(float64(halaman.Y1-halaman.Y0)*0.35)
		kanan := true
		kirimMouse(geserKe(x(kanan), y))
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(250+rand.IntN(350)) * time.Millisecond):
			}
			if windows.GetForegroundWindow() != jendela {
				mu.Lock()
				pindah = true
				mu.Unlock()
				continue
			}
			mu.Lock()
			dari := kini
			mu.Unlock()
			m := masukan{Klik: i%2 == 1 && !tanpaKlik}
			if m.Klik {
				m.T = keUS(qpc() - mulai)
				kirimMouse(inputMouse{Tanda: 0x0002})
				time.Sleep(25 * time.Millisecond)
				kirimMouse(inputMouse{Tanda: 0x0004})
			} else {
				kanan = !dari.Kanan
				g := geserKe(x(kanan), y)
				m.T = keUS(qpc() - mulai)
				kirimMouse(g)
			}
			for batas := time.Now().Add(1500 * time.Millisecond); m.Balo == 0 && time.Now().Before(batas); time.Sleep(time.Millisecond) {
				mu.Lock()
				if kini.T > m.T && (m.Klik && kini.Klik != dari.Klik || !m.Klik && kini.Kanan == kanan) {
					m.Balo = kini.T
				}
				mu.Unlock()
			}
			in = append(in, m)
		}
	})

	var gs []gambar
	k := halaman.kode()
	for akhir := jamMulai.Add(time.Duration(detik) * time.Second); time.Now().Before(akhir); {
		var g gambar
		var ada bool
		t, e := p.ambil(50, k, func(px []byte, jarak int) { g, ada = baca(terang(px, jarak, k)) })
		if e != nil { // mis. mode layarnya berganti
			h.Catatan = append(h.Catatan, fmt.Sprintf("detik %.1f: %v, dibuka lagi", time.Since(jamMulai).Seconds(), e))
			p.tutup()
			for p2 := (*perekam)(nil); p2 == nil && time.Now().Before(akhir); time.Sleep(50 * time.Millisecond) {
				_, m := monitorDepan()
				if p2, _ = bukaPerekam(m); p2 != nil {
					p = p2
				}
			}
			continue
		}
		if t == 0 || t < mulai {
			continue
		}
		g.T = keUS(t - mulai)
		gs = append(gs, g)
		if ada {
			mu.Lock()
			kini = g
			mu.Unlock()
		}
	}
	close(stop)
	lain.Wait()
	bunyi(3)
	h.Detik = time.Since(jamMulai).Seconds()
	diam1, semua1 := sibuk()
	if semua1 > semua0 {
		h.CPU = 100 - float64(diam1-diam0)/float64(semua1-semua0)*100
	}
	for n, v := range kartuJaringan() {
		a, ada := awal[n]
		if turun, naik := float64(v.masuk-a.masuk)*8/1e6/h.Detik, float64(v.keluar-a.keluar)*8/1e6/h.Detik; ada && v.masuk >= a.masuk && turun+naik > 0.05 {
			h.Kartu = append(h.Kartu, kartu{n, turun, naik})
		}
	}
	slices.SortFunc(h.Kartu, func(a, b kartu) int { return int((b.Turun - a.Turun) * 1000) })
	if pindah {
		h.Catatan = append(h.Catatan, "jendela lain dibuka di tengah pengukuran")
	}
	h.Diam, h.Gerak = hitung(gs, in, func(g gambar) bool { return !g.Gerak }), hitung(gs, in, func(g gambar) bool { return g.Gerak })
	for _, g := range gs {
		h.Gambar = append(h.Gambar, [4]int64{g.T, int64(g.Nomor), int64(g.Jam), int64(btoi(g.Kanan) | btoi(g.Gerak)<<1 | g.Klik<<2)})
	}
	for _, m := range in {
		h.Masukan = append(h.Masukan, [3]int64{m.T, int64(btoi(m.Klik)), m.Balo})
	}
	return h, nil
}

func simpan(folder string, h *hasil) (string, error) {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", err
	}
	nama := filepath.Join(folder, strings.NewReplacer(":", "", " ", "-").Replace(h.Mulai)+"-"+h.Aplikasi+".json.gz")
	f, err := os.Create(nama)
	if err != nil {
		return "", err
	}
	z := gzip.NewWriter(f)
	return nama, errors.Join(json.NewEncoder(z).Encode(h), z.Close(), f.Close())
}

func bacaSemua(folder string) (hs []hasil, err error) {
	daftar, _ := filepath.Glob(filepath.Join(folder, "*.json.gz"))
	slices.Sort(daftar)
	for _, n := range daftar {
		f, err := os.Open(n)
		if err != nil {
			return hs, err
		}
		var h hasil
		z, err := gzip.NewReader(f)
		if err == nil {
			err = json.NewDecoder(z).Decode(&h)
		}
		if f.Close(); err != nil {
			return hs, fmt.Errorf("%s: %w", n, err)
		}
		hs = append(hs, h)
	}
	return hs, nil
}

func jalan() error {
	halaman := flag.String("halaman", "", "tulis halaman ujinya ke berkas ini, lalu selesai")
	ringkas := flag.Bool("ringkas", false, "tabel dari semua hasil di folder hasil, lalu selesai")
	folder := flag.String("hasil", "hasil-banding", "folder hasil")
	detik := flag.Int("detik", 64, "lamanya satu pengukuran; halamannya berganti diam dan menggulir tiap 8 detik")
	tujuan := flag.String("ping", "", "alamat PC yang diremote, untuk mengukur jaringannya bersamaan")
	nama := flag.String("nama", "", "nama aplikasinya; bawaannya nama exe jendela sesinya")
	tanpaKlik := flag.Bool("tanpa-klik", false, "hanya gerakan mouse, tanpa klik")
	sampai := flag.Duration("tunggu", 3*time.Minute, "berapa lama menunggu halaman ujinya tampil")
	flag.Parse()
	if *halaman != "" {
		return os.WriteFile(*halaman, halamanUji, 0o644)
	}
	if !*ringkas {
		var ip net.IP
		if *tujuan != "" {
			semua, err := net.LookupIP(*tujuan)
			if err != nil {
				return err
			}
			for _, i := range semua {
				if ip == nil && i.To4() != nil {
					ip = i
				}
			}
		}
		user32.NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3)) // PER_MONITOR_AWARE_V2
		windows.TimeBeginPeriod(1)
		h, err := ukur(*detik, *nama, ip, *tanpaKlik, *sampai)
		if err != nil {
			return err
		}
		n, err := simpan(*folder, h)
		if err != nil {
			return err
		}
		fmt.Println("Disimpan:", n)
		fmt.Println(h.kalimat())
		fmt.Println(tabel([]hasil{*h}))
		return nil
	}
	hs, err := bacaSemua(*folder)
	if err != nil {
		return err
	}
	fmt.Println(tabel(hs))
	for _, h := range hs {
		fmt.Println(h.kalimat())
	}
	return nil
}

func main() {
	if err := jalan(); err != nil {
		fmt.Fprintln(os.Stderr, "GAGAL:", err)
		os.Exit(1)
	}
}
