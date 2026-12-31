package release

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// ReleaseInfo = versi terbaru aplikasi yang diumumkan hub (flag -latest), untuk "Cek update".
type ReleaseInfo struct {
	Version string `json:"version"`
	URL     string `json:"url"`           // unduhan FarGrip.exe (https, atau http untuk rilis bertanda tangan)
	SHA256  string `json:"sha256"`        // wajib: aplikasi menolak berkas yang hash-nya tidak cocok
	Sig     string `json:"sig,omitempty"` // tanda tangan ed25519 kunci rilis atas versi + sha256 (lihat ReleaseMsg)
}

// ReleasePubKey = kunci publik rilis (hex ed25519), dipasang saat build: -ldflags "-X fargrip/internal/release.ReleasePubKey=...".
// Bila ada, setiap update WAJIB bertanda tangan kunci pasangannya, jadi hub yang dibobol tidak bisa menyebarkan
// exe palsu. Update lewat layanan (berjalan sebagai SYSTEM) hanya dikerjakan bila kunci ini ada.
var ReleasePubKey = ""

// ReleaseMsg = isi yang ditandatangani untuk satu rilis.
func ReleaseMsg(version, sha string) []byte {
	return []byte("bebasdesk-release-v1\n" + version + "\n" + strings.ToLower(sha))
}

// Spec = bentuk teks rilis untuk flag -latest hub.
func (r *ReleaseInfo) Spec() string {
	s := r.Version + "|" + r.URL + "|" + r.SHA256
	if r.Sig != "" {
		s += "|" + r.Sig
	}
	return s
}

// Verify memeriksa tanda tangan rilis dengan kunci rilis build ini. Build tanpa kunci rilis tidak memasang update
// otomatis sama sekali (requireSig tidak lagi membedakan; dipertahankan untuk pemanggil lama).
func (r *ReleaseInfo) Verify(requireSig bool) error {
	return verifyRelease(ReleasePubKey, r, requireSig)
}

func verifyRelease(pubHex string, r *ReleaseInfo, requireSig bool) error {
	if pubHex == "" && strings.HasPrefix(strings.ToLower(r.URL), "http://") {
		// tanpa kunci rilis, unduhan http tidak terlindung sama sekali
		return errors.New("update ini diunduh lewat http, jadi hanya bisa dipasang oleh FarGrip yang dibuat dengan kunci rilis. Pasang versi baru dengan installer-nya")
	}
	if pubHex == "" {
		// tanpa kunci rilis, satu-satunya pemeriksaan adalah hash dari hub yang sama yang menunjuk berkasnya:
		// hub palsu atau dibobol bisa memasang exe apa saja. Update otomatis ditolak; pasang manual.
		_ = requireSig
		return errors.New("versi FarGrip ini dibuat tanpa kunci rilis, jadi update otomatis tidak tersedia. Unduh dan pasang versi baru secara manual")
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("kunci rilis di versi ini rusak")
	}
	sig, err := hex.DecodeString(r.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("update dari server tidak bertanda tangan; dibatalkan")
	}
	if !ed25519.Verify(pub, ReleaseMsg(r.Version, r.SHA256), sig) {
		return errors.New("tanda tangan update tidak cocok; dibatalkan")
	}
	return nil
}

// ParseRelease membaca "1.4.0|https://contoh.com/FarGrip.exe|<sha256 hex>[|<tanda tangan hex>]"; "" = tidak ada.
func ParseRelease(spec string) (*ReleaseInfo, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	p := strings.Split(spec, "|")
	if len(p) != 3 && len(p) != 4 {
		return nil, errors.New(`format: "versi|https://url/FarGrip.exe|sha256[|tanda tangan]"`)
	}
	r := &ReleaseInfo{Version: strings.TrimPrefix(strings.TrimSpace(p[0]), "v"), URL: strings.TrimSpace(p[1]), SHA256: strings.ToLower(strings.TrimSpace(p[2]))}
	if len(p) == 4 {
		r.Sig = strings.ToLower(strings.TrimSpace(p[3]))
		if b, err := hex.DecodeString(r.Sig); err != nil || len(b) != ed25519.SignatureSize {
			return nil, errors.New("tanda tangan harus 128 karakter hex")
		}
	}
	if _, ok := versionParts(r.Version); !ok {
		return nil, errors.New("versi harus berupa angka, mis. 1.4.0")
	}
	// http:// hanya untuk rilis bertanda tangan (mis. diunduh dari hub sendiri lewat -dist): isinya tetap dijamin
	// tanda tangan + sha256, dan aplikasi tanpa kunci rilis menolaknya (verifyRelease)
	if u, err := url.Parse(r.URL); err != nil || u.Host == "" || !(u.Scheme == "https" || (u.Scheme == "http" && r.Sig != "")) {
		return nil, errors.New("url unduhan harus https:// (http:// hanya untuk rilis bertanda tangan)")
	}
	if b, err := hex.DecodeString(r.SHA256); err != nil || len(b) != 32 {
		return nil, errors.New("sha256 harus 64 karakter hex")
	}
	return r, nil
}

// versionParts: "1.4.0" -> [1 4 0]. ok=false untuk "dev" atau format lain.
func versionParts(v string) ([]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return nil, false
	}
	var out []int
	for _, s := range strings.Split(v, ".") {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || len(out) >= 4 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// Nomor lama: sebelum 0.3.0 FarGrip bernomor 2.0.0 sampai 2.0.10. Semua 2.0 karena itu lebih lama dari nomor lain, dan nomor baru
// yang kelak sampai ke 2 mulai dari 2.1.
//
// OldApps = nomor yang diumumkan ke aplikasi yang masih bernomor lama, berapa pun nomor rilisnya: aplikasi itu hanya memasang yang
// angkanya di atas 2.0.10. Tidak ada rilis bernama 2.0.11.
const OldApps = "2.0.11"

func oldNumber(v []int) bool { return len(v) > 1 && v[0] == 2 && v[1] == 0 }

// Announced = rilis yang diumumkan sebuah hub, dari jawaban /api/version-nya. "latest" ditulis untuk aplikasi bernomor lama, dan
// satu-satunya di hub sebelum 0.3.0. nil = belum ada.
func Announced(r io.Reader) (*ReleaseInfo, error) {
	var v struct {
		App    *ReleaseInfo `json:"app"`
		Latest *ReleaseInfo `json:"latest"`
	}
	if err := json.NewDecoder(r).Decode(&v); err != nil {
		return nil, err
	}
	if v.App != nil {
		return v.App, nil
	}
	return v.Latest, nil
}

// NewerVersion: true bila latest lebih baru dari cur. Build "dev" tidak pernah dianggap ketinggalan.
func NewerVersion(latest, cur string) bool {
	a, ok1 := versionParts(latest)
	b, ok2 := versionParts(cur)
	if !ok1 || !ok2 {
		return false
	}
	if x, y := oldNumber(a), oldNumber(b); x != y {
		return y
	}
	for i := 0; i < len(a) || i < len(b); i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// ---------- alat rilis (dijalankan pembuat rilis, di Linux maupun Windows) ----------
//
//	fargrip release keygen -out rilis.key
//	    buat pasangan kunci; simpan rilis.key baik-baik (JANGAN di server hub), kunci publiknya dipasang saat build
//	fargrip release sign -key rilis.key -version 1.4.0 -url https://domain/FarGrip.exe -file FarGrip.exe
//	    cetak isi flag -latest hub: "1.4.0|https://...|<sha256>|<tanda tangan>"
//	fargrip release pubkey -key rilis.key
//	    cetak kunci publik pasangan rilis.key (untuk dicocokkan dengan BD_RELEASE_PUBKEY)
//	fargrip release newer 1.4.1 1.4.0
//	    keluar 0 bila yang pertama lebih baru
//	fargrip release page -version 1.4.0 -url https://domain/dl -notes catatan-rilis.json windows-installer=berkas.exe ...
//	    cetak rilis.json untuk halaman unduhan (releasepage.go)
func RunRelease(args []string) {
	if len(args) == 0 {
		fmt.Println("pakai: fargrip release keygen -out rilis.key | release sign -key rilis.key -version 1.4.0 -url https://... -file FarGrip.exe | release pubkey -key rilis.key")
		os.Exit(2)
	}
	switch args[0] {
	case "pubkey":
		fs := flag.NewFlagSet("pubkey", flag.ExitOnError)
		key := fs.String("key", "rilis.key", "berkas kunci privat dari release keygen")
		fs.Parse(args[1:])
		priv, err := readReleaseKey(*key)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gagal:", err)
			os.Exit(1)
		}
		fmt.Println(hex.EncodeToString(priv.Public().(ed25519.PublicKey)))
	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ExitOnError)
		out := fs.String("out", "rilis.key", "berkas kunci privat yang dibuat")
		fs.Parse(args[1:])
		pub, err := ReleaseKeygen(*out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gagal:", err)
			os.Exit(1)
		}
		fmt.Printf("kunci privat: %s (simpan di tempat aman, jangan di server hub)\n", *out)
		fmt.Printf("kunci publik: %s\n", pub)
		fmt.Printf("build dengan: BD_RELEASE_PUBKEY=%s\n", pub)
	case "sign":
		fs := flag.NewFlagSet("sign", flag.ExitOnError)
		key := fs.String("key", "rilis.key", "berkas kunci privat dari release keygen")
		ver := fs.String("version", "", "versi rilis, mis. 1.4.0")
		u := fs.String("url", "", "alamat unduhan FarGrip.exe (https, atau http dari folder -dist hub)")
		file := fs.String("file", "FarGrip.exe", "berkas exe yang dirilis")
		fs.Parse(args[1:])
		spec, err := ReleaseSign(*key, *ver, *u, *file)
		if err != nil {
			fmt.Fprintln(os.Stderr, "gagal:", err)
			os.Exit(1)
		}
		fmt.Println(spec)
	case "newer":
		if len(args) != 3 || !NewerVersion(args[1], args[2]) {
			os.Exit(1)
		}
	case "page":
		fs := flag.NewFlagSet("page", flag.ExitOnError)
		ver := fs.String("version", "", "versi rilis, mis. 1.4.0")
		u := fs.String("url", "", "alamat folder unduhan dari luar, mis. https://domain/dl")
		notes := fs.String("notes", "catatan-rilis.json", "catatan perubahan tiap versi")
		fs.Parse(args[1:])
		p, err := BuildReleasePage(*ver, *u, *notes, fs.Args())
		if err != nil {
			fmt.Fprintln(os.Stderr, "gagal:", err)
			os.Exit(1)
		}
		if p.Date == "" {
			fmt.Fprintf(os.Stderr, "PERINGATAN: %s belum memuat versi %s, jadi halaman unduhan tampil tanpa catatan versi ini\n", *notes, p.Version)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		enc.Encode(p)
	default:
		fmt.Fprintln(os.Stderr, "perintah tidak dikenal:", args[0])
		os.Exit(2)
	}
}

// readReleaseKey membaca berkas kunci privat rilis (seed ed25519 hex dari ReleaseKeygen).
func readReleaseKey(keyFile string) (ed25519.PrivateKey, error) {
	kb, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(kb)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("berkas kunci tidak valid")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ReleaseKeygen membuat kunci ed25519 baru; berkas berisi seed hex. Mengembalikan kunci publik hex.
func ReleaseKeygen(out string) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err // termasuk bila berkasnya sudah ada: kunci lama tidak ditimpa
	}
	defer f.Close()
	if _, err := f.WriteString(hex.EncodeToString(priv.Seed()) + "\n"); err != nil {
		return "", err
	}
	return hex.EncodeToString(pub), nil
}

// ReleaseSign menandatangani berkas rilis dan mengembalikan spec untuk flag -latest hub.
func ReleaseSign(keyFile, ver, u, file string) (string, error) {
	priv, err := readReleaseKey(keyFile)
	if err != nil {
		return "", err
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		return "", err
	}
	r := &ReleaseInfo{Version: strings.TrimPrefix(ver, "v"), URL: u, SHA256: hex.EncodeToString(h.Sum(nil))}
	r.Sig = hex.EncodeToString(ed25519.Sign(priv, ReleaseMsg(r.Version, r.SHA256)))
	if _, err := ParseRelease(r.Spec()); err != nil { // versi angka, url https
		return "", err
	}
	return r.Spec(), nil
}
