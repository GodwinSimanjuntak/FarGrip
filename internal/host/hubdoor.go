package host

// Pintu pengontrol: soket ke hub yang dibuka aplikasi untuk jendela sesi yang jalurnya mati (AppSocket di web/app.js).
//
// Sesudah alamat PC ini berganti, Chromium menahan semua permintaannya dua detik penuh, juga yang ke aplikasi ini sendiri: ia menunggu
// sebelum mencari proxy otomatis lagi, dan pencarian itu menyala di Windows bawaan. VPN yang baru dinyalakan atau dimatikan sudah jalan
// jauh sebelumnya. Chromium juga hanya membuka satu WebSocket sekaligus ke satu alamat, jadi percobaan yang macet harus dibatalkan dulu.
// Di sini percobaannya bertumpuk (race), alamat IP hub yang terakhir berhasil dipakai lagi tanpa DNS (addrBook), dan halamannya berbicara
// dengan aplikasi lewat jembatan WebView2, yang tidak memakai jaringan.

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/gorilla/websocket"
)

const (
	doorEvery = 200 * time.Millisecond // jarak percobaannya. Jaringannya bisa siap kapan saja di antaranya
	doorTry   = 4 * time.Second        // satu percobaan: empat kali bolak-balik lewat server VPN yang jauh pun cukup
	doorFor   = 8 * time.Second        // semuanya. Halamannya sendiri menyerah lebih dulu dan membuka pintu yang baru
	doorName  = 4                      // satu dari sekian percobaan menanyakan nama hub-nya lagi: server itu bisa baru pindah alamat
)

// RouteNow = alamat PC ini di jalannya ke internet, "" = tidak ada. VPN yang dinyalakan, dimatikan, atau pindah server mengubahnya.
func RouteNow() string { return routeTo(anywhere) }

var errDoorBase = errors.New("alamat hub-nya tidak dikenali")

// doorURL = alamat pintu pengontrol di hub base. Halaman hanya memilih hub-nya: jalannya tetap.
func doorURL(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "ws" && u.Scheme != "wss" || u.Host == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", errDoorBase
	}
	return u.Scheme + "://" + u.Host + "/ws/client", nil
}

// openDoor membuka pintu di hub mana pun dari bases yang lebih dulu menjawab, dan mengembalikan alamatnya juga.
func openDoor(ctx context.Context, book *addrBook, proxy func(*http.Request) (*url.URL, error), bases []string) (*websocket.Conn, string, error) {
	type opened struct {
		c    *websocket.Conn
		base string
	}
	var at, urls []string
	for _, b := range bases {
		if u, err := doorURL(b); err == nil && !slices.Contains(urls, u) {
			at, urls = append(at, b), append(urls, u)
		}
	}
	if len(urls) == 0 {
		return nil, "", errDoorBase
	}
	ctx, stop := context.WithTimeout(ctx, doorFor)
	defer stop()
	gaps := make([]time.Duration, doorFor/doorEvery)
	for i := range gaps[1:] {
		gaps[i+1] = doorEvery
	}
	got, err := race(ctx, gaps, func(ctx context.Context, n int) (opened, error) {
		ctx, stop := context.WithTimeout(ctx, doorTry)
		defer stop()
		i, known := n%len(urls), n/len(urls)%doorName != doorName-1
		d := &websocket.Dialer{Proxy: proxy, NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return book.dial(ctx, network, addr, known)
		}}
		c, _, err := d.DialContext(ctx, urls[i], nil)
		return opened{c, at[i]}, err
	}, func(o opened) { o.c.Close() })
	return got.c, got.base, err
}
