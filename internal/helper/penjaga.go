package helper

// Penjaga di perangkat kecil yang selalu menyala (Raspberry Pi, NAS, router; FIT-13): `fargrip-linux penjaga`. Ia
// tersambung ke hub sebagai penjaga yang bukan PC (serveGuard di bangun.go), memeriksa perintah bangun dengan WolGate, dan
// mengirim paket ajaib. Tidak ada yang lain: ia bukan hub, tidak membuka port, dan pesan hub selain itu diabaikan.
//
// `penjaga pasang '<tautan>'` menukarkan kode di tautan dengan kredensial dan menyimpannya bersama paruh pemeriksa kunci
// bangun. Penjaga yang sedang jalan membaca berkas itu lagi, jadi tidak perlu dimulai ulang. Bagian yang bergantung pada
// Linux ada di penjaga_linux.go.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

// Perintah untuk memasangkan; sama dengan yang di README.md dan di dialog aplikasi (GUARD_CMD di web/shell.js). Di Docker
// perintahnya dijalankan dari luar container, jadi Dockerfile mengisi awalannya.
var (
	GuardPairAsk = os.Getenv("BD_PENJAGA_AWALAN") + "fargrip-linux penjaga pasang" // tautannya ditanyakan
	GuardPairCmd = GuardPairAsk + " '<tautan>'"
)

// guardFile = yang disimpan penjaga, di berkas yang hanya bisa dibaca penggunanya.
type guardFile struct {
	Hub  string `json:"hub"`
	ID   string `json:"id"`
	Name string `json:"name"`
	Cred string `json:"cred"`
	Keys string `json:"keys"` // paruh pemeriksa kunci bangun, dipisah titik (OpenHalves): tidak bisa menandatangani
}

func ReadGuardFile(path string) (g guardFile, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return g, err
	}
	if err = json.Unmarshal(b, &g); err == nil && (g.Hub == "" || g.Cred == "") {
		err = errors.New("isinya tidak lengkap")
	}
	return g, err
}

// ---------------- memasangkan ----------------

// ParseGuardLink membuka tautan <hub>/bangun#<kode>.<paruh>.<paruh>… (PairLink). Tautan yang terpotong saat ditempel ditolak
// di sini, sebelum kodenya habis.
func ParseGuardLink(link string) (hub, code, keys string, err error) {
	page, secret, _ := strings.Cut(strings.Trim(link, " \t\r\n'\""), "#")
	hub, ok := strings.CutSuffix(page, "/bangun")
	code, keys, _ = strings.Cut(secret, ".")
	u, e := url.Parse(hub)
	switch {
	case !ok || e != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || !proto.PairCodeRe.MatchString(code):
		return "", "", "", errors.New("itu bukan tautan penjaga yang utuh. Salin lagi tautannya dari aplikasi FarGrip, dan apit dengan tanda kutip")
	case !common.SecureHub(u):
		return "", "", "", errors.New("alamat hub di tautan itu harus https://")
	case keys == "":
		return "", "", "", errors.New("tautan ini untuk HP atau browser, bukan untuk penjaga. Buat tautan untuk penjaga di aplikasi FarGrip")
	case len(wake.OpenHalves(keys)) != len(strings.Split(keys, ".")):
		return "", "", "", errors.New("tautan ini terpotong. Jalankan perintah ini tanpa tautan, lalu tempel tautannya saat diminta: " + GuardPairAsk)
	}
	return hub, code, keys, nil
}

// PairGuard menukarkan kode di link dan menyimpan hasilnya di path. Tempatnya disiapkan dulu: kode hanya berlaku sekali.
func PairGuard(path, link string) (g guardFile, err error) {
	hub, code, keys, err := ParseGuardLink(link)
	if err != nil {
		return g, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return g, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".penjaga-*") // 0600
	if err != nil {
		return g, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err = giveToOwner(tmp, filepath.Dir(path)); err != nil {
		return g, err
	}

	body, _ := json.Marshal(map[string]string{"code": code, "kind": proto.WakerGuard})
	resp, err := proto.AcctClient.Post(hub+proto.WakePath+"/pasang", "application/json", bytes.NewReader(body))
	if err != nil {
		return g, fmt.Errorf("server FarGrip tidak bisa dihubungi: %w", err)
	}
	defer resp.Body.Close()
	var out struct{ ID, Name, Cred, Error string }
	json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out)
	switch {
	case resp.StatusCode != http.StatusOK:
		return g, errors.New(proto.AcctRep{Error: out.Error}.Reason(resp.StatusCode, "Server FarGrip-mu masih versi lama. Perbarui server dulu untuk memakai penjaga."))
	case !common.IdRe.MatchString(out.ID) || out.Cred == "":
		return g, errors.New("jawaban server tidak sah")
	}
	g = guardFile{Hub: hub, ID: out.ID, Name: out.Name, Cred: out.Cred, Keys: keys}
	b, _ := json.MarshalIndent(g, "", "  ")
	_, err = tmp.Write(b)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return g, err
}

// ---------------- jaringan ----------------

// GuardNIC = satu kartu jaringan yang menyala, dengan alamat IPv4-nya.
type GuardNIC struct {
	Name      string
	Mac       net.HardwareAddr
	Broadcast bool
	Addrs     []net.IPNet
}

type gateway struct {
	Dev    string
	Ip     net.IP
	metric int
}

// RouteGateways = semua gateway di isi /proc/net/route, gateway bawaan dulu, lalu metrik terkecil.
func RouteGateways(route string) (out []gateway) {
	var rest []gateway
	for _, line := range strings.Split(route, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		gw, err := hex.DecodeString(f[2])
		flags, _ := strconv.ParseUint(f[3], 16, 32)
		if err != nil || len(gw) != 4 || flags&3 != 3 { // RTF_UP | RTF_GATEWAY; juga melewatkan baris judulnya
			continue
		}
		// kernel mencetak alamatnya sebagai bilangan menurut urutan byte mesinnya
		ip := make(net.IP, 4)
		binary.NativeEndian.PutUint32(ip, binary.BigEndian.Uint32(gw))
		g := gateway{Dev: f[0], Ip: ip}
		g.metric, _ = strconv.Atoi(f[6])
		if f[1] == "00000000" && f[7] == "00000000" {
			out = append(out, g)
		} else {
			rest = append(rest, g)
		}
	}
	for _, l := range [][]gateway{out, rest} {
		slices.SortStableFunc(l, func(a, b gateway) int { return a.metric - b.metric })
	}
	return append(out, rest...)
}

// arpTable = MAC tetangga di isi /proc/net/arp, dengan kunci "<kartu> <IP>".
func arpTable(arp string) map[string]net.HardwareAddr {
	out := map[string]net.HardwareAddr{}
	for _, line := range strings.Split(arp, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		mac, err := net.ParseMAC(f[3])
		flags, _ := strconv.ParseUint(f[2], 0, 32)
		if err == nil && flags&2 != 0 { // ATF_COM: MAC-nya sudah diketahui
			out[f[5]+" "+f[0]] = mac
		}
	}
	return out
}

// GuardHomes = jaringan perangkat ini (HomeID), dari kartu jaringan, tabel rute, dan tabel ARP-nya:
//   - tiap jaringan yang punya gateway, sama seperti yang dihitung PC di sana;
//   - tiap jaringan privat dengan MAC perangkat ini sendiri. Di router, jaringan rumahnya tidak punya gateway, dan PC di
//     belakangnya memakai justru MAC itu. Di perangkat lain tanda ini tidak cocok dengan siapa pun.
//
// Yang bergateway di depan: hub membuang tanda yang lewat batasnya (guardTagMax). wait = gateway yang MAC-nya belum diketahui.
func GuardHomes(nics []GuardNIC, route, arp string) (homes []string, wait []gateway) {
	add := func(ip, gw net.IP, m net.IPMask, mac net.HardwareAddr) {
		bits, _ := m.Size()
		if id := wake.HomeID(wake.HomeNet{Ip: ip, Gw: gw, Bits: bits}, mac); id != "" && !slices.Contains(homes, id) {
			homes = append(homes, id)
		}
	}
	known := arpTable(arp)
	for _, g := range RouteGateways(route) {
		for _, n := range nics {
			if n.Name != g.Dev || len(n.Mac) != 6 {
				continue
			}
			mac := known[g.Dev+" "+g.Ip.String()]
			if mac == nil {
				wait = append(wait, g)
			}
			for _, a := range n.Addrs {
				add(a.IP, g.Ip, a.Mask, mac)
			}
		}
	}
	for _, n := range nics {
		for _, a := range n.Addrs {
			if a.IP.IsPrivate() {
				add(a.IP, a.IP, a.Mask, n.Mac)
			}
		}
	}
	return homes, wait
}

// MagicHop = satu tujuan paket ajaib. from menentukan kartunya: Linux mengirim 255.255.255.255 lewat kartu pemegang alamat
// asalnya, jadi dua kartu dengan subnet yang sama pun masing-masing kebagian.
type MagicHop struct {
	From net.IP
	To   string
}

// GuardHops = siaran umum dan siaran subnet untuk tiap alamat perangkat ini.
func GuardHops(nics []GuardNIC) (out []MagicHop) {
	for _, n := range nics {
		if !n.Broadcast {
			continue
		}
		for _, a := range n.Addrs {
			ip := a.IP.To4()
			if ip == nil || ip.IsLoopback() || len(a.Mask) != 4 {
				continue
			}
			out = append(out, MagicHop{ip, "255.255.255.255:9"})
			if bits, _ := a.Mask.Size(); bits < 31 {
				b := make(net.IP, 4)
				for i := range b {
					b[i] = ip[i] | ^a.Mask[i]
				}
				out = append(out, MagicHop{ip, b.String() + ":9"})
			}
		}
	}
	return out
}

// SendHops mengirim paket ajaib untuk tiap MAC ke tiap tujuan; hasilnya jumlah paket yang terkirim.
func SendHops(macs []string, hops []MagicHop) (sent int) {
	for _, m := range proto.CleanMacs(macs) {
		pkt := wake.MagicPacket(m)
		for _, h := range hops {
			c, err := (&net.Dialer{LocalAddr: &net.UDPAddr{IP: h.From}}).Dial("udp4", h.To)
			if err != nil {
				continue
			}
			if _, err = c.Write(pkt); err == nil {
				sent++
			}
			c.Close()
		}
	}
	return sent
}

// ---------------- jalan terus ----------------

type Penjaga struct {
	Path  string
	Homes func() []string    // jaringan perangkat ini sekarang (GuardHomes)
	Send  func([]string) int // paket ajaib untuk MAC itu, ke semua jaringannya
	Every time.Duration      // seberapa sering jaringan dan berkasnya dilihat lagi
	Unit  time.Duration      // satu detik, kecuali di tes

	Gate   wake.WolGate
	logged time.Time    // gangguan sambungan terakhir yang dicatat; nol = sedang tidak terganggu
	reason guardRefused // alasan penolakan hub yang dicatat waktu itu; kosong = hub tidak terjangkau
}

// guardEnded = hub mengakhiri kredensialnya; isinya alasannya.
type guardEnded string

func (e guardEnded) Error() string {
	if string(e) == proto.WakerAgain {
		return "password akun FarGrip sudah diganti"
	}
	return "penjaga ini sudah dikeluarkan dari akun, atau lebih dari 400 hari tidak tersambung"
}

// guardRefused = hub menjawab, tetapi menolak pendaftarannya.
type guardRefused string

func (e guardRefused) Error() string {
	if e == "bad-register" {
		return "server FarGrip-nya masih versi lama dan belum mengenal penjaga; perbarui server dulu"
	}
	return "ditolak hub: " + strconv.Quote(string(e))
}

var errGuardMoved = errors.New("jaringan atau pasangannya berubah")

// Run menjaga penjaga ini tersambung ke hub sampai ctx berakhir.
func (p *Penjaga) Run(ctx context.Context) {
	ended, bad := "", "" // kredensial yang sudah diakhiri hub; masalah berkas yang sudah dicatat
	wait := 3 * p.Unit
	for ctx.Err() == nil {
		g, err := ReadGuardFile(p.Path)
		if err != nil {
			fix := "Buat tautannya di aplikasi FarGrip, lalu jalankan: " + GuardPairCmd
			why := "penjaga ini belum dipasangkan"
			switch {
			case errors.Is(err, os.ErrPermission): // tautan baru tidak menolong
				why, fix = "data penjaga tidak bisa dibaca: "+err.Error(), "Berkas dan foldernya harus milik pengguna yang menjalankan penjaga ini"
			case !errors.Is(err, os.ErrNotExist):
				why = "data penjaga tidak bisa dibaca: " + err.Error()
			}
			if why != bad {
				log.Printf("%s. %s", why, fix)
				bad = why
			}
			pause(ctx, 3*p.Unit)
			continue
		}
		bad = ""
		if g.Cred == ended {
			pause(ctx, 3*p.Unit)
			continue
		}
		start := time.Now()
		err = p.connect(ctx, g)
		if time.Since(start) > 60*p.Unit { // yang langsung putus lagi dianggap masih terganggu
			wait = 3 * p.Unit
		}
		var end guardEnded
		switch {
		case ctx.Err() != nil || errors.Is(err, errGuardMoved):
			continue
		case errors.As(err, &end):
			pause(ctx, 3*p.Unit) // `penjaga pasang` mengakhiri kredensial lama sesaat sebelum menyimpan yang baru
			if now, err := ReadGuardFile(p.Path); ctx.Err() == nil && err == nil && now.Cred == g.Cred {
				log.Printf("berhenti menjaga: %v. Penjaga ini tidak menghubungi hub lagi sampai dipasangkan ulang: buat tautan baru di aplikasi FarGrip, lalu jalankan: %s", end, GuardPairCmd)
				ended = g.Cred
			}
			continue
		}
		var no guardRefused
		errors.As(err, &no)
		if p.logged.IsZero() || no != p.reason || time.Since(p.logged) > time.Hour { // hub bisa mati berhari-hari
			log.Printf("sambungan ke %s terganggu: %v (dicoba terus)", g.Hub, err)
			p.logged, p.reason = time.Now(), no
		}
		pause(ctx, wait)
		wait = min(2*wait, 30*p.Unit)
	}
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// connect mendaftar sekali dan menuruti hub sampai sambungannya putus. Hub boleh mengirim perintah bangun sebelum menjawab
// "registered".
func (p *Penjaga) connect(ctx context.Context, g guardFile) error {
	homes := p.Homes()
	conf := wake.WolConf{Token: g.Cred, Ring: wake.OpenHalves(g.Keys)}
	if len(homes) > 0 {
		conf.Home, conf.Also = homes[0], homes[1:]
	}
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second, Proxy: http.ProxyFromEnvironment}
	c, _, err := d.DialContext(ctx, "ws"+strings.TrimPrefix(g.Hub, "http")+"/ws/host", nil)
	if err != nil {
		return err
	}
	ws := proto.NewWS(c)
	defer ws.Close()
	if err := ws.Send(wake.GuardRegister(g.Cred, conf)); err != nil {
		return err
	}

	live, stop := context.WithCancel(ctx)
	defer stop()
	var moved atomic.Bool
	go func() {
		defer ws.Close()
		for {
			pause(live, p.Every)
			if live.Err() != nil {
				return
			}
			now, err := ReadGuardFile(p.Path)
			if (err == nil && now != g) || !slices.Equal(p.Homes(), homes) {
				moved.Store(true)
				return
			}
		}
	}()

	for {
		var m proto.Msg
		if err := c.ReadJSON(&m); err != nil {
			if moved.Load() {
				return errGuardMoved
			}
			return err
		}
		switch m.T {
		case "registered":
			p.logged = time.Time{}
			log.Printf("terhubung ke %s sebagai penjaga %q. Jaringan: %s", g.Hub, m.Name, subnetsOf(homes))
		case proto.AcctRevoked:
			return guardEnded(m.Reason)
		case "error":
			return guardRefused(m.Reason)
		case "wol":
			p.Gate.Handle(conf, m, time.Now(), p.Send, func(what string) { ws.Send(proto.Msg{T: "wol", SID: m.SID, Reason: what}) })
		}
	}
}

// subnetsOf = rentang alamat di homes, untuk log.
func subnetsOf(homes []string) string {
	var out []string
	for _, h := range homes {
		if _, n, _ := strings.Cut(h, " "); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return "belum ada yang dikenal"
	}
	return strings.Join(out, ", ")
}
