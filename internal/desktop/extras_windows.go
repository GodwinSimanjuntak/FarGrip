package desktop

// Fitur pelengkap aplikasi desktop:
//   - Wake-on-LAN: kirim paket ajaib ke PC akun yang mati, langsung (satu LAN) dan lewat penjaga di jaringannya (wol.go)
//   - Cek update: versi terbaru dari hub (/api/version), unduh + cek sha256, ganti exe, mulai ulang
//   - Proxy: lalu lintas hub / akun / unduhan lewat proxy HTTP atau SOCKS5
//   - Deteksi undangan di clipboard ("ID: ... Password: ...")
//   - Kirim file dari PC ini ke perangkat yang sedang meremote (dl-* di kanal file)

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/release"
	"fargrip/internal/wake"
)

// ---------------- proxy ----------------

var proxyURL *url.URL // diatur sekali saat mulai (perubahan berlaku setelah mulai ulang)

// ProxyFor dipakai http.Transport dan websocket.Dialer.
func ProxyFor(r *http.Request) (*url.URL, error) {
	if proxyURL == nil || common.PrivateHost(r.URL.Host) {
		if proxyURL == nil {
			return http.ProxyFromEnvironment(r)
		}
		return nil, nil
	}
	return proxyURL, nil
}

// ApplyProxy memasang proxy untuk HTTP bawaan (akun, ICE, unduhan ffmpeg/update) dan WebView2.
func ApplyProxy(p string) {
	if p == "" {
		return
	}
	u, err := url.Parse(p)
	if err != nil {
		return
	}
	proxyURL = u
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.Proxy = ProxyFor
	}
	// WebView2 (halaman sesi menyambung ke hub publik dari sini); jaringan lokal tetap langsung
	os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--proxy-server="+u.Scheme+"://"+u.Host+
		` --proxy-bypass-list=<local>;127.0.0.0/8;10.0.0.0/8;172.16.0.0/12;192.168.0.0/16;100.64.0.0/10;169.254.0.0/16`)
	log.Printf("proxy: %s://%s", u.Scheme, u.Host)
}

// ---------------- Wake-on-LAN ----------------

type nicInfo struct {
	MAC   string
	Wired bool
}

// Nics = kartu jaringan fisik (Ethernet / Wi-Fi) yang menyala. Kabel lebih dulu.
func Nics() (out []nicInfo) {
	for _, c := range wake.PhysCards() {
		if c.Up {
			out = append(out, nicInfo{MAC: c.Mac, Wired: c.Wired})
		}
	}
	return out
}

// CardsUp = MAC semua kartu di nics.
func CardsUp() (out []string) {
	for _, n := range Nics() {
		out = append(out, n.MAC)
	}
	return out
}

// SendMagic mengirim paket ajaib WoL ke broadcast umum dan broadcast tiap jaringan PC ini.
func SendMagic(macs []string) int {
	targets := []string{"255.255.255.255:9"}
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagBroadcast == 0 {
				continue
			}
			addrs, _ := i.Addrs()
			for _, a := range addrs {
				n, ok := a.(*net.IPNet)
				if !ok || n.IP.To4() == nil || n.IP.IsLoopback() {
					continue
				}
				ip, b := n.IP.To4(), make(net.IP, 4)
				for k := range b {
					b[k] = ip[k] | ^n.Mask[len(n.Mask)-4+k]
				}
				targets = append(targets, b.String()+":9")
			}
		}
	}
	sent := 0
	for _, m := range proto.CleanMacs(macs) {
		pkt := wake.MagicPacket(m)
		for _, t := range targets {
			if c, err := net.Dial("udp4", t); err == nil {
				if _, err := c.Write(pkt); err == nil {
					sent++
				}
				c.Close()
			}
		}
	}
	return sent
}

// ---------------- update ----------------

type updater struct {
	Mu       sync.Mutex
	Latest   *release.ReleaseInfo
	Checked  time.Time
	Err      string // galat cek terakhir; hasil pemasangannya di UpdOutcome
	Busy     bool
	Ready    bool // exe baru sudah terpasang, tinggal mulai ulang
	Progress int
}

var Upd updater

// RequestRestart diisi aplikasi desktop: keluar lalu jalankan exe (yang baru) lagi.
var RequestRestart func()

// OpenSite membuka halaman aturan layanan bawaan (/terms atau /privacy) di browser PC ini.
func OpenSite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Page string `json:"page"`
	}
	if r.Method != http.MethodPost || common.DefaultHub == "" || json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil ||
		in.Page != "terms" && in.Page != "privacy" {
		http.Error(w, "halaman tidak dikenal", http.StatusBadRequest)
		return
	}
	exec.Command("explorer.exe", strings.TrimRight(common.DefaultHub, "/")+"/"+in.Page).Start()
	common.WriteJSON(w, map[string]bool{"ok": true})
}

// ---------------- undangan di clipboard ----------------

// ---------------- kirim file ke yang meremote ----------------
