package helper

// `fargrip-linux penjaga` di Linux: perintahnya, dan kartu jaringan, rute, serta tetangga dari kernel. Tidak perlu root.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"syscall"
	"time"

	"fargrip/internal/common"
)

const guardUsage = `Pemakaian:
  fargrip-linux penjaga pasang '<tautan>'   memasangkan perangkat ini, sekali; tautannya dari aplikasi FarGrip
                                              (tanpa tautan: ditanyakan, untuk tautan yang terlalu panjang)
  fargrip-linux penjaga                     menjaga: menyalakan PC di jaringan ini saat diminta dari aplikasi
`

// GuardPath = tempat data penjaga. Di OpenWrt (berkas openwrt ada), root memakai /etc: layanannya jalan sebagai pengguna lain
// yang tidak bisa membuka /root, dan /etc bisa ikut dibawa saat firmware diperbarui. XDG_CONFIG_HOME selalu menang.
func GuardPath(openwrt string, root bool) (string, error) {
	dir, err := os.UserConfigDir()
	if _, e := os.Stat(openwrt); e == nil && root && os.Getenv("XDG_CONFIG_HOME") == "" {
		dir, err = "/etc", nil
	}
	return common.OldDir(dir, "penjaga.json"), err
}

// giveToOwner: berkas yang dibuat root menjadi milik pemilik foldernya, yaitu pengguna yang menjalankan layanannya.
func giveToOwner(f *os.File, dir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok && s.Uid != 0 {
		return f.Chown(int(s.Uid), int(s.Gid))
	}
	return nil
}

func RunPenjaga(args []string) {
	path, err := GuardPath("/etc/openwrt_release", os.Geteuid() == 0)
	if err != nil {
		log.Fatalf("tempat menyimpan data penjaga tidak diketahui: isi HOME atau XDG_CONFIG_HOME (%v)", err)
	}
	switch {
	case len(args) == 0:
		log.Printf("%s %s penjaga, data di %s", common.AppName, common.Version, path)
		(&Penjaga{Path: path, Homes: homesNow, Send: func(macs []string) int { return SendHops(macs, GuardHops(guardNICs())) },
			Every: 30 * time.Second, Unit: time.Second}).Run(context.Background())
	case args[0] == "pasang" && len(args) <= 2:
		link := ""
		if len(args) == 2 {
			link = args[1]
		} else {
			fmt.Print("Tempel tautan dari aplikasi FarGrip, lalu tekan Enter: ")
			link, _ = bufio.NewReader(io.LimitReader(os.Stdin, 64<<10)).ReadString('\n')
		}
		g, err := PairGuard(path, link)
		if err != nil {
			log.Fatalf("belum terpasang: %v", err)
		}
		fmt.Printf("Terpasang sebagai penjaga %q (data di %s).\nLayanan penjaga yang sudah jalan menyambung sendiri dalam setengah menit. Kalau belum ada: fargrip-linux penjaga\n", g.Name, path)
	default:
		fmt.Fprint(os.Stderr, guardUsage)
		os.Exit(2)
	}
}

func guardNICs() (out []GuardNIC) {
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		n := GuardNIC{Name: i.Name, Mac: i.HardwareAddr, Broadcast: i.Flags&net.FlagBroadcast != 0}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if x, ok := a.(*net.IPNet); ok && x.IP.To4() != nil {
				n.Addrs = append(n.Addrs, *x)
			}
		}
		out = append(out, n)
	}
	return out
}

// homesNow = jaringan perangkat ini sekarang (GuardHomes). Gateway yang belum ada di tabel ARP dipancing dulu.
func homesNow() (homes []string) {
	for try := 0; ; try++ {
		route, _ := os.ReadFile("/proc/net/route")
		arp, _ := os.ReadFile("/proc/net/arp")
		var wait []gateway
		if homes, wait = GuardHomes(guardNICs(), string(route), string(arp)); len(wait) == 0 || try == 4 {
			return homes
		}
		if try == 0 {
			for _, g := range wait {
				pokeGateway(g)
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// pokeGateway mengirim satu byte ke port "discard" gateway lewat kartunya, supaya kernel menanyakan MAC-nya.
func pokeGateway(g gateway) {
	d := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) { syscall.BindToDevice(int(fd), g.Dev) }) // kernel sebelum 5.7: hanya root; tabel rute yang memilih
	}}
	if c, err := d.Dial("udp4", g.Ip.String()+":9"); err == nil {
		c.Write([]byte{0})
		c.Close()
	}
}
