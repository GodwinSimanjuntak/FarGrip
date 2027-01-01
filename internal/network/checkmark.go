package network

// Prioritas alamat PC ini di mata pengontrolnya: ditulis di kandidatnya (rank) dan di tiap pemeriksaan jalur yang dikirim (markUDP).
//
// Pengontrolnya Chromium. Jalur yang dipilih PC ini dipakainya, apa pun prioritasnya. Tetapi selama jalur yang sedang dipakai dianggapnya hidup,
// yaitu sampai 2,5 detik sesudah data terakhir, jalur yang prioritasnya lebih rendah tidak dicobanya sama sekali. Sesudah VPN di sini menyala,
// sering hanya relay yang jadi, di bawah jalan langsung yang baru saja mati: gambarnya sudah kembali, tetapi klik dari sana baru sampai sesudah
// 2,5 detik itu. Karena itu:
//   - semuanya ditawarkan jauh di bawah relay pengontrol (16 dan 33 juta), jadi prioritas sebuah pasangan ditentukan di sini;
//   - tiap jalur baru (Again) sedikit lebih tinggi daripada yang sebelumnya, jadi tidak ada yang kalah dari jalur yang mati;
//   - di jalur yang sama, jalan langsung dan relay pengontrol sama tingginya, dan Chromium lalu mendahulukan jalan langsungnya: sesi yang untuk
//     sementara lewat relay tetap pindah ke sana begitu jalannya terbukti.
//
// Alamat yang baru dikenal pengontrol dari kirimannya (prflx), seperti di balik VPN yang memberi port lain untuk tiap tujuan, mendapat prioritas
// yang tertulis di pemeriksaan itu. Pion selalu menulis yang tinggi, jadi diganti di soketnya.

import (
	"encoding/binary"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/pion/stun/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

const (
	markFirst = 1000 // jalur pertama sebuah sesi ...
	markStep  = 100  // ... dan tiap jalur baru sekian lebih tinggi
	markVPN   = 20   // alamat di kartu VPN sekian di bawahnya: selama ia menjawab, Chromium tidak mencoba yang lebih rendah ...
	markRelay = 50   // ... dan relay PC ini sekian
)

// checkMark milik satu sesi, dipakai semua penahannya berturut-turut. nil = prioritas aslinya, kecuali kartu VPN (rank).
type checkMark struct {
	prio atomic.Uint32
	pwd  atomic.Pointer[string] // sandi ICE pengontrol, dari jawabannya
}

// rank: kandidat PC ini dengan prioritasnya. via = VPN kartunya, "" = bukan.
func (m *checkMark) rank(typ, via string, c webrtc.ICECandidateInit) webrtc.ICECandidateInit {
	prio := uint32(100)
	switch {
	case m == nil && via == "":
		return c
	case m == nil:
	case via != "":
		prio = m.prio.Load() - markVPN
	case typ == "relay":
		prio = m.prio.Load() - markRelay
	default:
		prio = m.prio.Load()
	}
	if f := strings.Fields(c.Candidate); len(f) >= 8 {
		f[3] = strconv.FormatUint(uint64(prio), 10)
		c.Candidate = strings.Join(f, " ")
	}
	return c
}

var icePwd = regexp.MustCompile(`(?m)^a=ice-pwd:(\S+)`)

// answer: jawaban pengontrol untuk jalur yang sekarang, dengan sandi ICE-nya.
func (m *checkMark) answer(sdp string) {
	if m == nil {
		return
	}
	var pwd *string
	if f := icePwd.FindStringSubmatch(sdp); f != nil {
		pwd = &f[1]
	}
	m.pwd.Store(pwd)
}

// markUDP = soket ICE yang menulis prioritas m, dikurangi below, di tiap pemeriksaan jalurnya.
type markUDP struct {
	transport.UDPConn
	m     *checkMark
	below uint32
}

// marked: soket c yang dibuka di alamat a, dengan tanda m. Yang sudah bertanda tidak ditandai dua kali. Soket multicast dibiarkan: dengannya pion
// menerjemahkan nama .local pengontrol, dan ia memakai soket aslinya langsung. Tanpa itu jalur LAN baru dipilih sedetik kemudian.
func marked(c transport.UDPConn, a *net.UDPAddr, m *checkMark, below uint32) transport.UDPConn {
	if k, ok := c.(markUDP); ok {
		c = k.UDPConn
	}
	if m == nil || a != nil && a.IP.IsMulticast() {
		return c
	}
	return markUDP{c, m, below}
}

func (c markUDP) WriteTo(b []byte, to net.Addr) (int, error) {
	if iceCheck(b) {
		if pwd := c.m.pwd.Load(); pwd != nil {
			if now := remark(b, c.m.prio.Load()-c.below, *pwd); now != nil {
				if _, err := c.UDPConn.WriteTo(now, to); err != nil {
					return 0, err
				}
				return len(b), nil
			}
		}
	}
	return c.UDPConn.WriteTo(b, to)
}

// remark = pemeriksaan jalur b dengan prioritas prio, ditandatangani lagi dengan pwd. nil = bukan pemeriksaan jalur yang dikenal: dikirim apa adanya.
func remark(b []byte, prio uint32, pwd string) []byte {
	was := &stun.Message{Raw: append([]byte(nil), b...)}
	if was.Decode() != nil || was.Type != stun.BindingRequest || !was.Contains(stun.AttrPriority) || !was.Contains(stun.AttrMessageIntegrity) {
		return nil
	}
	now := stun.New()
	now.Type, now.TransactionID = was.Type, was.TransactionID
	now.WriteHeader()
	for _, a := range was.Attributes {
		switch a.Type {
		case stun.AttrMessageIntegrity, stun.AttrFingerprint:
		case stun.AttrPriority:
			now.Add(a.Type, binary.BigEndian.AppendUint32(nil, prio))
		default:
			now.Add(a.Type, a.Value)
		}
	}
	if stun.NewShortTermIntegrity(pwd).AddTo(now) != nil || stun.Fingerprint.AddTo(now) != nil {
		return nil
	}
	return now.Raw
}

// markNet = jaringan sesi yang semua soketnya bertanda.
type markNet struct {
	transport.Net
	m *checkMark
}

func (n markNet) ListenUDP(network string, a *net.UDPAddr) (transport.UDPConn, error) {
	c, err := n.Net.ListenUDP(network, a)
	if err != nil {
		return c, err
	}
	return marked(c, a, n.m, 0), nil
}
