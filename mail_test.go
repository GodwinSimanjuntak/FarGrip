package main

import (
	"crypto/tls"
	"crypto/x509"
	"log"
	"net"
	"net/http/httptest"
	"net/textproto"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// smtpsServer menerima satu demi satu email lewat TLS sejak awal, seperti port 465, dan mencatat isi percakapannya.
func smtpsServer(t *testing.T) (addr string, roots *x509.CertPool, talk chan string) {
	t.Helper()
	cert := httptest.NewUnstartedServer(nil) // sertifikat uji untuk 127.0.0.1 dan example.com
	cert.StartTLS()
	t.Cleanup(cert.Close)
	roots = x509.NewCertPool()
	roots.AddCert(cert.Certificate())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	talk = make(chan string, 8)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			c, all := textproto.NewConn(nc), ""
			c.PrintfLine("220 uji")
			for {
				line, err := c.ReadLine()
				if err != nil {
					break
				}
				all += line + "\n"
				if strings.HasPrefix(line, "EHLO") {
					c.PrintfLine("250-uji\r\n250 AUTH PLAIN")
				} else if strings.HasPrefix(line, "AUTH") {
					c.PrintfLine("235 ok")
				} else if line == "DATA" {
					c.PrintfLine("354 lanjut")
					b, _ := c.ReadDotBytes()
					all += string(b)
					c.PrintfLine("250 ok")
				} else if line == "QUIT" {
					c.PrintfLine("221 selesai")
					break
				} else {
					c.PrintfLine("250 ok")
				}
			}
			nc.Close()
			talk <- all
		}
	}()
	return ln.Addr().String(), roots, talk
}

func TestMailDirectTLS(t *testing.T) {
	addr, roots, talk := smtpsServer(t)
	m, err := parseMailer(addr + "|user|rahasia|FarGrip <noreply@surat.contoh.id>|bantuan@contoh.id")
	if err != nil {
		t.Fatal(err)
	}
	m.tls = true // port 465 butuh hak root; aturannya diperiksa di bawah
	if err := m.send("a@contoh.id", "Kode", "isi"); err == nil {
		t.Fatal("sertifikat yang tidak dikenal diterima")
	}
	<-talk
	m.roots = roots
	if err := m.send("a@contoh.id", "Kode é", "isi\r\n.titik"); err != nil {
		t.Fatal(err)
	}
	got := <-talk
	for _, want := range []string{
		`^EHLO surat\.contoh\.id\n`, `\nAUTH PLAIN `, `\nMAIL FROM:<noreply@surat\.contoh\.id>`, `\nRCPT TO:<a@contoh\.id>\n`,
		`\nFrom: "FarGrip" <noreply@surat\.contoh\.id>\n`, `\nReply-To: <bantuan@contoh\.id>\n`, `\nSubject: =\?utf-8\?q\?Kode_=C3=A9\?=\n`,
		`\nMessage-ID: <[0-9a-f]{32}@surat\.contoh\.id>\n`, `\nAuto-Submitted: auto-generated\n`, `\n\nisi\n\.titik\n`,
	} {
		if !regexp.MustCompile(want).MatchString(got) {
			t.Errorf("%s tidak ada di percakapannya:\n%s", want, got)
		}
	}
	for spec, want := range map[string]bool{
		"s.id:465|u|p|a@s.id": true, "s.id:587|u|p|a@s.id": false, "s.id:587|u|p|a@s.id|": false, "s.id:587|u|p": false,
	} {
		if m, err := parseMailer(spec); (err == nil && m.tls) != want || err != nil && strings.Count(spec, "|") == 3 {
			t.Errorf("%s: %+v %v", spec, m, err)
		}
	}
}

// Kode lupa password menyusul jawabannya, dicoba lagi bila servernya sedang tidak bisa, dan alamatnya tidak masuk log.
func TestResetMailInBackground(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var calls atomic.Int32
	good := make(chan string, 1)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			n := calls.Add(1)
			c := textproto.NewConn(nc)
			time.Sleep(300 * time.Millisecond)
			c.PrintfLine("220 uji")
			for {
				line, err := c.ReadLine()
				if err != nil {
					break
				}
				if n == 1 && strings.HasPrefix(line, "RCPT") {
					c.PrintfLine("451 %s coba lagi nanti", line)
				} else if line == "DATA" {
					c.PrintfLine("354 lanjut")
					b, _ := c.ReadDotBytes()
					c.PrintfLine("250 ok")
					good <- string(b)
				} else {
					c.PrintfLine("250 ok")
				}
			}
			nc.Close()
		}
	}()
	hub, base := proxiedHub(t)
	hub.accts.mail, err = parseMailer(ln.Addr().String() + "|||FarGrip <noreply@contoh.id>")
	if err != nil {
		t.Fatal(err)
	}
	hub.accts.register("ada@contoh.id", "password-kuat")
	lg := &syncLog{}
	log.SetOutput(lg)
	defer log.SetOutput(os.Stderr)
	for _, who := range []string{"ada", "tidak-ada"} {
		at := time.Now()
		code, out := acctFrom(t, base, "forgot", "36.86.1.2", "", map[string]string{"email": who + "@contoh.id"})
		if code != 200 || time.Since(at) > 250*time.Millisecond {
			t.Errorf("%s: %d %v sesudah %v", who, code, out, time.Since(at))
		}
	}
	select {
	case m := <-good:
		if !regexp.MustCompile(`(?s)^From: .*account password: \d{6}\n`).MatchString(m) {
			t.Errorf("isinya: %s", m)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("tidak dicoba lagi")
	}
	if s := lg.String(); !strings.Contains(s, "tidak terkirim: 451") || strings.Contains(s, "contoh.id") {
		t.Errorf("log: %s", s)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("%d sambungan ke server email, seharusnya 2 (hanya untuk yang punya akun)", n)
	}
}
