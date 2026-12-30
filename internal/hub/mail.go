package hub

// Pengirim email sederhana lewat SMTP (dipakai hub untuk kode lupa password).
// Flag server: -smtp "smtp.domainmu.com:465|user|pass|FarGrip <noreply@domainmu.com>[|bantuan@domainmu.com]", atau env BD_SMTP dengan isi
// yang sama: password-nya lalu tidak terlihat di daftar proses. Bagian kelima = alamat untuk membalas (Reply-To).

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"

	"fargrip/internal/common"
)

type Mailer struct {
	addr, host, user, pass string
	from, reply            *mail.Address
	tls                    bool           // TLS sejak awal (port 465); selain itu STARTTLS
	roots                  *x509.CertPool // sertifikat yang dipercaya; nil = milik sistem (diisi tes)
}

const mailWait = 30 * time.Second // seluruh percakapan dengan server SMTP

// ParseMailer membaca flag -smtp; "" = tanpa email (nil, nil).
func ParseMailer(spec string) (*Mailer, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	p := strings.SplitN(spec, "|", 5)
	if len(p) < 4 {
		return nil, errors.New(`format -smtp: "host:port|user|pass|Nama <alamat@domain>[|alamat untuk membalas]"`)
	}
	host, port, err := net.SplitHostPort(p[0])
	if err != nil {
		return nil, fmt.Errorf("alamat SMTP: %w", err)
	}
	m := &Mailer{addr: p[0], host: host, user: p[1], pass: p[2], tls: port == "465"}
	if m.from, err = mail.ParseAddress(p[3]); err != nil {
		return nil, fmt.Errorf("alamat pengirim: %w", err)
	}
	if len(p) == 5 {
		if m.reply, err = mail.ParseAddress(p[4]); err != nil {
			return nil, fmt.Errorf("alamat untuk membalas: %w", err)
		}
	}
	return m, nil
}

// message = email teks polos lengkap dengan kepalanya.
func (m *Mailer) message(to, subject, body string, now time.Time) string {
	_, domain, _ := strings.Cut(m.from.Address, "@")
	h := "From: " + m.from.String() + "\r\n" +
		"To: " + to + "\r\n"
	if m.reply != nil {
		h += "Reply-To: " + m.reply.String() + "\r\n"
	}
	return h + "Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n" +
		"Date: " + now.Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: <" + common.RandHex(16) + "@" + domain + ">\r\n" +
		"Auto-Submitted: auto-generated\r\n" + // supaya balasan otomatis tidak datang
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n"
}

// send mengirim email teks polos.
func (m *Mailer) send(to, subject, body string) error {
	if strings.ContainsAny(to, "\r\n") || strings.ContainsAny(subject, "\r\n") {
		return errors.New("alamat / subjek tidak valid")
	}
	d, conf := net.Dialer{Timeout: mailWait / 2}, &tls.Config{ServerName: m.host, RootCAs: m.roots}
	var nc net.Conn
	var err error
	if m.tls {
		nc, err = tls.DialWithDialer(&d, "tcp", m.addr, conf)
	} else {
		nc, err = d.Dial("tcp", m.addr)
	}
	if err != nil {
		return err
	}
	nc.SetDeadline(time.Now().Add(mailWait))
	c, err := smtp.NewClient(nc, m.host)
	if err != nil {
		nc.Close()
		return err
	}
	defer c.Close()
	if _, domain, ok := strings.Cut(m.from.Address, "@"); ok {
		if err := c.Hello(domain); err != nil {
			return err
		}
	}
	if ok, _ := c.Extension("STARTTLS"); ok && !m.tls {
		if err := c.StartTLS(conf); err != nil {
			return err
		}
	}
	if m.user != "" {
		// PlainAuth menolak mengirim password tanpa TLS (kecuali ke localhost)
		if err := c.Auth(smtp.PlainAuth("", m.user, m.pass, m.host)); err != nil {
			return err
		}
	}
	if err := c.Mail(m.from.Address); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(m.message(to, subject, body, time.Now()))); err != nil {
		return err
	}
	if err := w.Close(); err != nil { // sesudah ini emailnya diterima server
		return err
	}
	c.Quit()
	return nil
}
