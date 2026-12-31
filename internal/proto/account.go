package proto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

var AcctClient = &http.Client{Timeout: 15 * time.Second}

type AcctRep struct {
	Email string `json:"email"`
	Token string `json:"token"`
	Error string `json:"error"`
	Why   string `json:"why"`   // sebab tokennya tidak berlaku (AcctExpired, AcctEnded), atau lupa passwordnya ditolak; hub versi lama tidak menyebutnya
	Reset string `json:"reset"` // forgot/check: tiket untuk menyimpan password barunya

	Google bool `json:"google"` // me, forgot: tersambung ke Google
	NoPw   bool `json:"noPw"`   // me: belum punya password akun
	Cut    bool `json:"cut"`    // forgot: Google-nya terputus oleh password baru itu
}

func TokenKey(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

const (
	TokenTTL = 90 * 24 * time.Hour
)

type AcctErr struct {
	Code int
	Msg  string
}

// Reason = pesan untuk halaman saat hub menolak; missing = hub itu belum punya fiturnya (404 / 405).
func (r AcctRep) Reason(code int, missing string) string {
	switch {
	case code == http.StatusNotFound || code == http.StatusMethodNotAllowed:
		return missing
	case r.Error != "":
		return r.Error
	}
	return "Server menolak permintaan (" + http.StatusText(code) + ")"
}

// AcctDo memanggil hub dengan metode tertentu dan mendekode balasan JSON ke into.
func AcctDo(method, hub, path string, body any, token string, into any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, hub+"/api/account/"+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := AcctClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into)
	return resp.StatusCode, nil
}

// AcctSess = akun yang sedang masuk di PC ini (email, token hub, kunci perangkat); kosong = belum masuk.
type AcctSess struct{ Email, Token, Key string }

// SessCred = dengan apa sebuah sambungan lolos verifikasi (AuthGate): mode "pw" | "acct" | "ask", dan untuk mode akun hash
// kunci akunnya. Sesi menyimpannya supaya bisa diputus saat kredensial itu dicabut.
type SessCred struct {
	Mode string
	key  [sha256.Size]byte
	Back string // SID sesi yang terbukti milik pengontrol yang sama: ini sambungan ulangnya (sessafter.go)
}

func NewSessCred(mode, acctKey string) SessCred {
	c := SessCred{Mode: mode}
	if mode == "acct" {
		c.key = sha256.Sum256([]byte(acctKey))
	}
	return c
}

// AcctRevoked = pesan hub -> host: token yang dipakai koneksi ini mendaftar tidak (lagi) berlaku.
const AcctRevoked = "acct-revoked"

const (
	AcctExpired = "expired" // umurnya habis: PC itu terlalu lama tidak tersambung ke hub
	AcctEnded   = "ended"   // diakhiri dari tempat lain: password akun diganti, akunnya dihapus, atau PC itu dikeluarkan
)

// AcctGone: masuk dengan kunci akun yang bukan lagi kunci akun PC ini (acctKey; "" = PC ini tidak masuk akun).
func (c SessCred) AcctGone(acctKey string) bool {
	return c.Mode == "acct" && (acctKey == "" || c.key != sha256.Sum256([]byte(acctKey)))
}
