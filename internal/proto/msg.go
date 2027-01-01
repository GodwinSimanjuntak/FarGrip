package proto

import (
	"encoding/json"
	"regexp"
	"strings"
)

type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// Msg adalah pesan signaling antara hub, host dan client.
type Msg struct {
	T         string          `json:"t"`
	ID        string          `json:"id,omitempty"`
	SID       string          `json:"sid,omitempty"`
	Key       string          `json:"key,omitempty"`
	Name      string          `json:"name,omitempty"`
	SDP       string          `json:"sdp,omitempty"`
	Candidate json.RawMessage `json:"candidate,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	Action    string          `json:"action,omitempty"` // connect tanpa sesi: lock/sleep/restart/shutdown/kick
	Token     string          `json:"token,omitempty"`  // token akun: host (register) atau client (connect)
	Acct      bool            `json:"acct,omitempty"`   // hub -> host: pemanggil membawa token akun yang sama (aksi kunci-bangun)
	Count     int             `json:"count,omitempty"`  // host -> hub (status): jumlah sesi
	Macs      []string        `json:"macs,omitempty"`   // host -> hub (register): MAC untuk Wake-on-LAN; hub -> host (wol)

	// Wake-on-LAN (wol.go); peer lama mengabaikannya
	Nets []string `json:"nets,omitempty"` // host -> hub (register): tanda jaringan PC ini, satu per kunci bangunnya
	Net  string   `json:"net,omitempty"`  // hub -> host (wol): tanda jaringan PC tujuan
	Sig  string   `json:"sig,omitempty"`  // tanda tangan PC tujuan atas daftar MAC-nya (register dan wol)
	By   string   `json:"by,omitempty"`   // hub -> host (wol): tanda tangan PC pengirim, di samping Sig
	Wol  string   `json:"wol,omitempty"`  // host -> hub (register): peran penjaga, "relay" / "off"; "guard" = bukan PC (bangun.go)
	// jeda dalam detik. host -> hub (register): yang terlama yang dikenal penjaga ini; hub -> host (wol): tunggu selama ini
	// sebelum mengirim, dan By-nya mencakup jeda ini
	Delay int `json:"delay,omitempty"`

	// verifikasi v2 (pake.go): hub hanya meneruskan, tidak bisa membaca atau memalsukan
	V    int    `json:"v,omitempty"`    // versi protokol sambung (2 = PAKE)
	Mode string `json:"mode,omitempty"` // "pw" | "acct" | "ask"
	Pake string `json:"pake,omitempty"` // titik SPAKE2 (client: PA, host: PB)
	Conf string `json:"conf,omitempty"` // MAC konfirmasi (host: cB, client: CA)
	Mac  string `json:"mac,omitempty"`  // HMAC fingerprint DTLS pada offer / answer
	// client -> hub -> host, di "pake-ok" bersama bukti kunci sesi lamanya (Mac): teruskan sesi itu, dan cari hanya jalur barunya. Hub atau
	// host versi lama tidak mengenalnya, dan membuka sesi baru seperti biasa
	Resume bool   `json:"resume,omitempty"`
	Pub    string `json:"pub,omitempty"`  // host -> hub (register): kunci identitas PC ini (pakeid.go)
	Idp    string `json:"idp,omitempty"`  // host -> client (pake, mode akun): bukti memegang kunci identitas itu
	From   string `json:"from,omitempty"` // hub -> host: alamat client menurut hub (untuk pembatas percobaan)
	// client -> hub -> host: ID FarGrip PC pemanggil, disebut pemanggil sendiri. Host menolak kendali balik dari
	// PC yang sedang dikendalikannya (reverse.go).
	Caller string `json:"caller,omitempty"`

	// relay bawaan hub (relay.go) dengan kunci khusus sesi ini: hub -> host ("connect") dan hub -> client
	// ("offer", hanya setelah host memverifikasi client)
	ICE []ICEServer `json:"ice,omitempty"`

	Cred SessCred `json:"-"` // hanya di dalam host: diisi AuthGate untuk pemanggil yang lolos, tidak pernah dari jaringan
}

// CleanMacs menyaring daftar MAC dari pihak luar: maksimal 4, format baku, tanpa duplikat.
func CleanMacs(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range in {
		m = strings.ToLower(strings.TrimSpace(m))
		if MacRe.MatchString(m) && !seen[m] && len(out) < 4 {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// MacRe = alamat MAC dalam format aa:bb:cc:dd:ee:ff.
var MacRe = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// Fits: isi pesan pengontrol tidak lebih besar daripada yang pernah dikirim FarGrip. Yang diteruskan ke host belum diverifikasi siapa
// pun, jadi yang kebesaran berhenti di sini (KAM-25).
func (m *Msg) Fits() bool {
	for _, f := range []struct{ n, max int }{{len(m.ID), 32}, {len(m.Name), 256}, {len(m.Mode), 8}, {len(m.Action), 32}, {len(m.Token), 256},
		{len(m.Caller), 32}, {len(m.Pake), 256}, {len(m.Conf), 128}, {len(m.Mac), 128}, {len(m.SDP), 64 << 10}, {len(m.Candidate), 4 << 10}} {
		if f.n > f.max {
			return false
		}
	}
	return true
}
