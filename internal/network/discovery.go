package network

// Pencarian PC FarGrip lain tanpa server pusat:
//  - LAN: tiap host mengumumkan {id, nama, port} lewat UDP broadcast port 8781.
//  - Tailscale: daftar peer dari `tailscale status --json`, lalu dicek /api/id di port 8780.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/winapi"
)

const discoveryPort = 8781

type Peer struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Addr  string    `json:"addr"` // ip:port hub peer
	Via   string    `json:"via"`  // LAN, atau nama VPN tempat PC itu terlihat (Tailscale, ZeroTier, ...)
	Seen  time.Time `json:"-"`
	Agoms int64     `json:"ago"`
}

type Discovery struct {
	selfID   string
	name     string
	port     int
	mu       sync.Mutex
	peers    map[string]*Peer // key: id
	tsLookup func() []string
	Ifaces   func() []NetIface // kartu jaringan PC ini; nil = hanya rentang alamat yang dinilai
}

func NewDiscovery(selfID, name string, port int) *Discovery {
	return &Discovery{selfID: selfID, name: name, port: port, peers: map[string]*Peer{}, tsLookup: tailscalePeers}
}

func (d *Discovery) Start() {
	go d.listen()
	go d.announce()
	go d.tailscaleLoop()
}

type announceMsg struct {
	BD   int    `json:"bd"`
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`
}

func (d *Discovery) announce() {
	msg, _ := json.Marshal(announceMsg{BD: 1, ID: d.selfID, Name: d.name, Port: d.port})
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return
	}
	defer conn.Close()
	for {
		for _, b := range broadcastAddrs() {
			conn.WriteToUDP(msg, &net.UDPAddr{IP: b, Port: discoveryPort})
		}
		time.Sleep(3 * time.Second)
	}
}

func broadcastAddrs() []net.IP {
	out := []net.IP{net.IPv4bcast}
	ifs, _ := net.Interfaces()
	for _, it := range ifs {
		if it.Flags&net.FlagUp == 0 || it.Flags&net.FlagBroadcast == 0 || it.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := it.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ip := ipn.IP.To4()
			mask := ipn.Mask
			if len(mask) == 16 {
				mask = mask[12:]
			}
			b := make(net.IP, 4)
			for i := range b {
				b[i] = ip[i] | ^mask[i]
			}
			out = append(out, b)
		}
	}
	return out
}

func (d *Discovery) listen() {
	for {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: discoveryPort})
		if err != nil {
			time.Sleep(10 * time.Second)
			continue
		}
		buf := make([]byte, 1024)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			var m announceMsg
			if json.Unmarshal(buf[:n], &m) != nil || m.BD != 1 || !common.IdRe.MatchString(m.ID) || m.ID == d.selfID {
				continue
			}
			if m.Port <= 0 || m.Port > 65535 {
				continue
			}
			via := d.viaOf(from.IP)
			d.put(&Peer{ID: m.ID, Name: trimName(m.Name), Addr: net.JoinHostPort(from.IP.String(), fmt.Sprint(m.Port)), Via: via})
		}
		conn.Close()
	}
}

func trimName(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// viaOf: pengumuman dari alamat ini datang lewat VPN apa; "LAN" bila lewat kartu biasa.
func (d *Discovery) viaOf(ip net.IP) string {
	var ifs []NetIface
	if d.Ifaces != nil {
		ifs = d.Ifaces()
	}
	if v := remoteVPN(ip.String(), ifs); v != "" {
		return v
	}
	return "LAN"
}

func (d *Discovery) put(p *Peer) {
	p.Seen = time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	// LAN lebih diutamakan daripada VPN untuk ID yang sama (lebih cepat). Yang terlihat lewat dua VPN tetap di VPN
	// pertamanya, supaya tulisannya di daftar tidak berganti-ganti.
	if old, ok := d.peers[p.ID]; ok && old.Via != p.Via && p.Via != "LAN" && time.Since(old.Seen) < 15*time.Second {
		return
	}
	d.peers[p.ID] = p
}

func (d *Discovery) List() []Peer {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []Peer{}
	for id, p := range d.peers {
		limit := 12 * time.Second
		if p.Via == "Tailscale" {
			limit = 75 * time.Second
		}
		if time.Since(p.Seen) > limit {
			delete(d.peers, id)
			continue
		}
		c := *p
		c.Agoms = time.Since(p.Seen).Milliseconds()
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Via == "LAN", out[j].Via == "LAN"; a != b {
			return a
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Lookup mencari alamat hub untuk ID tertentu.
func (d *Discovery) Lookup(id string) *Peer {
	for _, p := range d.List() {
		if p.ID == id {
			return &p
		}
	}
	return nil
}

func (d *Discovery) tailscaleLoop() {
	for {
		ips := d.tsLookup()
		var wg sync.WaitGroup
		for _, ip := range ips {
			wg.Add(1)
			go func(ip string) {
				defer wg.Done()
				if p := probePeer(ip, 8780); p != nil && p.ID != d.selfID {
					p.Via = "Tailscale"
					d.put(p)
				}
			}(ip)
		}
		wg.Wait()
		time.Sleep(30 * time.Second)
	}
}

// probePeer menanyakan ID ke http://ip:port/api/id.
func probePeer(host string, port int) *Peer {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr := net.JoinHostPort(host, fmt.Sprint(port))
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/api/id", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var v struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil || !common.IdRe.MatchString(v.ID) {
		return nil
	}
	return &Peer{ID: v.ID, Name: trimName(v.Name), Addr: addr}
}

func tailscalePeers() []string {
	exe, err := exec.LookPath("tailscale")
	if err != nil {
		return nil
	}
	cmd := exec.Command(exe, "status", "--json")
	winapi.HideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var st struct {
		Peer map[string]struct {
			HostName     string
			OS           string
			Online       bool
			TailscaleIPs []string
		}
	}
	if json.Unmarshal(out, &st) != nil {
		return nil
	}
	var ips []string
	for _, p := range st.Peer {
		if !p.Online || len(p.TailscaleIPs) == 0 {
			continue
		}
		if p.OS != "" && p.OS != "windows" {
			continue // host FarGrip hanya ada di Windows
		}
		for _, ip := range p.TailscaleIPs {
			if strings.Count(ip, ".") == 3 {
				ips = append(ips, ip)
				break
			}
		}
	}
	return ips
}
