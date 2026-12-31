package host

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	portWait  = 8 * time.Second // paling lama menunggu host SYSTEM melepas port-nya
	portSpare = 5               // port pengganti yang dicoba berurutan sesudahnya
)

// openPort membuka port dasbor di addr (":8780"). ours = yang sekarang menjawab di port itu host PC ini sendiri.
//
// Selama aplikasinya tidak jalan, port itu dipegang host SYSTEM, dan baru dilepas sesudah layanan melihat aplikasinya
// (service.MarkUserHost). Itu ditunggu: port lain berarti alamat lain, sedangkan yang diingat jendela aplikasinya (localStorage dan
// IndexedDB: password PC lain, setelan, overlay buatan sendiri) terikat pada alamatnya, jadi di port lain semuanya tampak hilang.
// Yang dipegang program lain tidak ditunggu. Penggantinya berurutan, supaya alamatnya biasanya tetap sama di PC itu, dan port acak
// hanya bila semuanya terpakai.
func openPort(addr string, ours func(port string) bool, wait time.Duration) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	busy, from := err, time.Now()
	ip, port, e := net.SplitHostPort(addr)
	if e != nil {
		return nil, err
	}
	if ours(port) {
		for err != nil && time.Since(from) < wait {
			time.Sleep(50 * time.Millisecond)
			ln, err = net.Listen("tcp", addr)
		}
		if err == nil {
			log.Printf("port %s dilepas host SYSTEM sesudah %v", addr, time.Since(from).Round(time.Millisecond))
			return ln, nil
		}
	}
	n, _ := strconv.Atoi(port)
	for i := 1; err != nil && n > 0 && i <= portSpare; i++ {
		ln, err = net.Listen("tcp", net.JoinHostPort(ip, strconv.Itoa(n+i)))
	}
	if err != nil {
		ln, err = net.Listen("tcp", net.JoinHostPort(ip, "0"))
	}
	if err == nil {
		log.Printf("port %s dipakai (%v), pakai port %d", addr, busy, ln.Addr().(*net.TCPAddr).Port)
	}
	return ln, err
}

// ownPort: yang menjawab di port ini di PC ini FarGrip dengan ID id, yaitu host SYSTEM-nya.
func ownPort(port, id string) bool {
	c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}} // tanpa proxy
	resp, err := c.Get("http://127.0.0.1:" + port + "/api/id")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var v struct {
		ID string `json:"id"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<12)).Decode(&v) == nil && id != "" && v.ID == id
}
