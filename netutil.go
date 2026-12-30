package main

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// checkProxy: "" atau http://host:port, https://host:port, socks5://host:port.
func checkProxy(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if !strings.Contains(p, "://") {
		p = "http://" + p
	}
	u, err := url.Parse(p)
	if err != nil || u.Host == "" || u.Port() == "" {
		return "", errors.New("Format proxy: http://alamat:port atau socks5://alamat:port")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", errors.New("Proxy harus http://, https:// atau socks5://")
	}
	return u.String(), nil
}

// privateHost: loopback / jaringan lokal / Tailscale tidak lewat proxy.
func privateHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip)
}

// secureHub: HTTP polos hanya untuk loopback dan jaringan Tailscale (100.64.0.0/10, sudah terenkripsi); selain itu
// wajib HTTPS. Dipakai akun, laporan bug / data diagnostik, dan penjaga di Linux.
func secureHub(u *url.URL) bool {
	host := u.Hostname()
	ip := net.ParseIP(host)
	_, tailnet, _ := net.ParseCIDR("100.64.0.0/10")
	return u.Scheme == "https" || host == "localhost" || (ip != nil && (ip.IsLoopback() || tailnet.Contains(ip)))
}

var (
	inviteIDRe = regexp.MustCompile(`(?i)\bID\b\s*[:=]?\s*(\d{3}[ -]?\d{3}[ -]?\d{3,6})\b`)
	invitePwRe = regexp.MustCompile(`(?i)\b(?:password|sandi|pw)\b\s*[:=]?\s*(\S{4,64})`)
)

// parseInvite mengenali teks "ID: 123 456 789 / Password: xxxx" (format tombol Salin ID & password).
func parseInvite(s string) (id, pw string) {
	if len(s) > 4000 {
		return "", ""
	}
	m := inviteIDRe.FindStringSubmatch(s)
	if m == nil {
		return "", ""
	}
	id = strings.NewReplacer(" ", "", "-", "").Replace(m[1])
	if p := invitePwRe.FindStringSubmatch(s); p != nil {
		pw = p[1]
	}
	return id, pw
}
