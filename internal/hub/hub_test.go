package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/input"
	"fargrip/internal/proto"
	"fargrip/internal/release"
)

func TestParseInputMsgShort(t *testing.T) {
	for _, in := range []string{`["k"]`, `["t"]`, `["c"]`, `["m"]`, `["b"]`, `["w",1]`, `["k",5,1]`} {
		m, ok := input.ParseInputMsg([]byte(in))
		if !ok {
			t.Fatalf("%s: ditolak", in)
		}
		_ = m.Str
		_ = m.N[2]
	}
	for _, in := range []string{`[]`, `{}`, `[1]`, `["",1]`, `null`, `not json`} {
		if _, ok := input.ParseInputMsg([]byte(in)); ok {
			t.Fatalf("%s: seharusnya ditolak", in)
		}
	}
	m, _ := input.ParseInputMsg([]byte(`["k","KeyA",1]`))
	if m.Op != "k" || m.Str != "KeyA" || m.N[1] != 1 {
		t.Fatalf("urai salah: %+v", m)
	}
}

func TestClientIPIgnoresSpoofedHeaders(t *testing.T) {
	h := NewHub(nil)
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.9:5555"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	r.Header.Set("CF-Connecting-IP", "5.6.7.8")
	if got := h.clientIP(r); got != "203.0.113.9" {
		t.Fatalf("tanpa -trust-proxy header harus diabaikan, dapat %s", got)
	}
	h.TrustProxy = true
	if got := h.clientIP(r); got != "203.0.113.9" {
		t.Fatalf("pemanggil publik tidak boleh dipercaya walau -trust-proxy, dapat %s", got)
	}
	r.RemoteAddr = "127.0.0.1:5555"
	// nginx dan Caddy meneruskan header Cloudflare yang ditulis pemanggil sendiri (KAM-21)
	if got := h.clientIP(r); got != "1.2.3.4" {
		t.Fatalf("CF-Connecting-IP dipercaya tanpa -trust-proxy=cf, dapat %s", got)
	}
	r.Header.Set("X-Forwarded-For", "9.9.9.9, 1.2.3.4")
	if got := h.clientIP(r); got != "1.2.3.4" {
		t.Fatalf("XFF: entri paling kanan, dapat %s", got)
	}
	r.Header.Add("X-Forwarded-For", "36.86.1.2") // proxy yang menambah baris baru, bukan menyambung yang ada
	if got := h.clientIP(r); got != "36.86.1.2" {
		t.Fatalf("XFF: baris terakhir, dapat %s", got)
	}
	h.TrustCF = true
	if got := h.clientIP(r); got != "5.6.7.8" {
		t.Fatalf("-trust-proxy=cf, dapat %s", got)
	}
	for v, want := range map[string]ProxyFlag{"true": {On: true}, "xff": {On: true}, "cf": {On: true, Cf: true}, "false": {}} {
		if p := (ProxyFlag{On: true, Cf: true}); p.Set(v) != nil || p != want {
			t.Errorf("-trust-proxy=%s: %+v", v, p)
		}
	}
	if new(ProxyFlag).Set("cloudflare") == nil {
		t.Error("-trust-proxy=cloudflare diterima")
	}
}

func TestRateLimiterPrunesInsteadOfReset(t *testing.T) {
	l := &access.RateLimiter{Hits: map[string][]time.Time{}, N: 2, Per: time.Minute}
	l.Allow("victim")
	l.Allow("victim")
	if l.Allow("victim") {
		t.Fatal("batas tidak berlaku")
	}
	for i := 0; i < 10050; i++ {
		l.Allow(strings.Repeat("x", i%7) + string(rune(i)))
	}
	if l.Allow("victim") {
		t.Fatal("membanjiri kunci lain tidak boleh menghapus hitungan korban")
	}
}

func TestHostKeysPersistClaim(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hosts.json")
	s, err := OpenHostKeys(p)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.claim("123456789", "kunci-asli-0123456789"); !ok {
		t.Fatal("klaim pertama harus diterima")
	}
	s.Flush()
	s2, err := OpenHostKeys(p) // seperti hub dimulai ulang
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s2.claim("123456789", "kunci-penyerang-99999"); ok {
		t.Fatal("ID tidak boleh diserobot setelah hub dimulai ulang")
	}
	if ok, _ := s2.claim("123456789", "kunci-asli-0123456789"); !ok {
		t.Fatal("pemilik asli harus tetap diterima")
	}
}

// Yang gagal ditulis dicoba lagi, dan PC tetap bisa mendaftar selama berkasnya ditulis.
func TestHostKeysSaveRetried(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hosts.json")
	s := newHostKeys()
	s.path = p
	s.claim("123456789", "kunci-asli-0123456789")
	if err := os.Mkdir(p+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	s.Flush()
	if _, err := os.Stat(p); err == nil || !s.dirty {
		t.Fatal("penulisan yang gagal harus tetap ditandai belum tersimpan")
	}
	os.Remove(p + ".tmp")
	s.Flush()
	if b, err := os.ReadFile(p); err != nil || s.dirty || !strings.Contains(string(b), "123456789") {
		t.Fatalf("giliran berikutnya tidak menyimpannya: %v %q", err, b)
	}
	s.claim("987654321", "kunci-lain-0123456789")
	s.saving.Lock() // penulisan sedang berjalan
	done := make(chan bool, 1)
	go func() { ok, _ := s.claim("555666777", "kunci-ketiga-0123456"); done <- ok }()
	select {
	case ok := <-done:
		if !ok {
			t.Error("klaim ditolak")
		}
	case <-time.After(5 * time.Second):
		t.Error("PC yang mendaftar menunggu berkasnya selesai ditulis")
	}
	s.saving.Unlock()
}

func TestTurnCredsFormat(t *testing.T) {
	h := NewHub(ParseICE("turn:1.2.3.4:3478,turn:5.6.7.8:3478|u|p"))
	h.TurnSecret = "rahasia"
	list := h.iceServers()
	if len(list) != 3 {
		t.Fatalf("jumlah ICE %d", len(list))
	}
	if !strings.HasSuffix(list[1].Username, ":bebasdesk") || list[1].Credential == "" {
		t.Fatalf("TURN tanpa user harus diberi kredensial sementara: %+v", list[1])
	}
	if list[2].Username != "u" || list[2].Credential != "p" {
		t.Fatalf("TURN dengan user tetap tidak boleh diubah: %+v", list[2])
	}
	if h.ice[1].Username != "" {
		t.Fatal("daftar asli tidak boleh ikut berubah")
	}
	// vektor dari dokumentasi TURN REST: HMAC-SHA1 base64
	u, c := turnCreds("rahasia", time.Unix(1700000000, 0))
	if u != "1700000000:bebasdesk" || len(c) != 28 {
		t.Fatalf("format kredensial: %s %s", u, c)
	}
}

func TestAccountDeviceRemovalRevokesToken(t *testing.T) {
	st, err := openAccounts(filepath.Join(t.TempDir(), "acc.json"))
	if err != nil {
		t.Fatal(err)
	}
	tokA, e := st.Register("a@contoh.id", "password-kuat")
	if e != nil {
		t.Fatal(e.Msg)
	}
	tokB, _, e := st.Login("a@contoh.id", "password-kuat")
	if e != nil {
		t.Fatal(e.Msg)
	}
	if prev, _ := st.TouchDevice("a@contoh.id", "111222333", "PC-B", tokB, nil); prev != "" {
		t.Fatalf("touchDevice: pindah dari %q", prev)
	}
	st.removeDevice("a@contoh.id", "111222333", tokA)
	if st.Who(tokB) != "" {
		t.Fatal("token mesin yang dihapus harus dicabut")
	}
	if st.Who(tokA) == "" {
		t.Fatal("token mesin lain tidak boleh ikut dicabut")
	}
	if st.Owns("a@contoh.id", "111222333") {
		t.Fatal("mesin masih tercatat")
	}
}

func TestAccountPasswordChangeAndDelete(t *testing.T) {
	st, _ := openAccounts(filepath.Join(t.TempDir(), "acc.json"))
	tok, _ := st.Register("b@contoh.id", "password-lama")
	if !st.CheckPw("b@contoh.id", "password-lama") || st.CheckPw("b@contoh.id", "salah-salah") {
		t.Fatal("checkPw")
	}
	nt, e := st.setPassword("b@contoh.id", "password-baru")
	if e != nil {
		t.Fatal(e.Msg)
	}
	if st.Who(tok) != "" || st.Who(nt) == "" {
		t.Fatal("ganti password harus mencabut token lama dan memberi token baru")
	}
	if _, _, e := st.Login("b@contoh.id", "password-lama"); e == nil {
		t.Fatal("password lama masih diterima")
	}
	st.deleteAccount("b@contoh.id")
	if st.Who(nt) != "" {
		t.Fatal("token akun yang dihapus masih berlaku")
	}
	if _, _, e := st.Login("b@contoh.id", "password-baru"); e == nil {
		t.Fatal("akun yang dihapus masih bisa masuk")
	}
}

func TestAccountResetCode(t *testing.T) {
	st, _ := openAccounts(filepath.Join(t.TempDir(), "acc.json"))
	st.Register("c@contoh.id", "password-lama")
	if e := st.startReset("c@contoh.id"); e == nil || e.Code != 501 {
		t.Fatal("tanpa SMTP harus 501")
	}
	// pasang kode langsung (tanpa SMTP)
	st.Mu.Lock()
	st.Resets["c@contoh.id"] = acctReset{Hash: st.codeHash("c@contoh.id", "123456"), Exp: time.Now().Add(time.Minute).Unix()}
	st.Mu.Unlock()
	for i := 0; i < 5; i++ {
		if _, e := st.finishReset("c@contoh.id", "000000", "password-baru"); e == nil {
			t.Fatal("kode salah diterima")
		}
	}
	if _, e := st.finishReset("c@contoh.id", "123456", "password-baru"); e == nil {
		t.Fatal("setelah 5 kali salah kode harus hangus")
	}
	st.Mu.Lock()
	st.Resets["c@contoh.id"] = acctReset{Hash: st.codeHash("c@contoh.id", "654321"), Exp: time.Now().Add(time.Minute).Unix()}
	st.Mu.Unlock()
	if _, e := st.finishReset("c@contoh.id", "654321", "password-baru"); e != nil {
		t.Fatal(e.Msg)
	}
	if _, _, e := st.Login("c@contoh.id", "password-baru"); e != nil {
		t.Fatal("password baru tidak diterima")
	}
}

func TestParseMailer(t *testing.T) {
	if m, err := ParseMailer(""); m != nil || err != nil {
		t.Fatal("kosong = tanpa email")
	}
	if _, err := ParseMailer("smtp.x.id:587|u|p|FarGrip <noreply@x.id>"); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseMailer("smtp.x.id|u|p|noreply@x.id"); err == nil {
		t.Fatal("tanpa port harus ditolak")
	}
}

func TestReleaseAndVersions(t *testing.T) {
	if r, err := release.ParseRelease(""); r != nil || err != nil {
		t.Fatal("kosong harus nil")
	}
	sum := strings.Repeat("ab", 32)
	r, err := release.ParseRelease("v1.4.0|https://contoh.id/FarGrip.exe|" + strings.ToUpper(sum))
	if err != nil || r.Version != "1.4.0" || r.SHA256 != sum {
		t.Fatalf("parse: %+v %v", r, err)
	}
	for _, bad := range []string{"1.4|http://contoh.id/a.exe|" + sum, "1.x|https://contoh.id/a.exe|" + sum, "1.4|https://contoh.id/a.exe|abc", "1.4|https://contoh.id/a.exe"} {
		if _, err := release.ParseRelease(bad); err == nil {
			t.Fatalf("harus ditolak: %s", bad)
		}
	}
	cases := []struct {
		a, b string
		want bool
	}{{"1.4.0", "1.3.9", true}, {"1.4", "1.4.0", false}, {"1.10.0", "1.9.0", true}, {"1.4.1", "dev", false}, {"dev", "1.0", false}, {"2.0", "2.0.1", false},
		// nomor lama 2.0.x, sebelum 0.3.0
		{"0.3.0", "2.0.10", true}, {"2.0.10", "0.3.0", false}, {release.OldApps, "0.3.0", false}, {release.OldApps, "2.0.10", true}, {"2.0.10", "2.0.9", true},
		{"0.3.1", "0.3.0", true}, {"0.10.0", "0.9.0", true}, {"1.0.0", "0.9.0", true}, {"1.0.0", "2.0.10", true}, {"2.1.0", "1.9.0", true}, {"2.1.0", "2.0.10", true}, {"0.3.0", "dev", false},
		// BebasDesk 0.1.0 sampai 0.3.0 ditandatangani dengan kunci rilis yang sama: tidak satu pun boleh dianggap lebih baru
		{"0.1.0", "0.3.0", false}, {"0.2.3", "0.3.0", false}, {"0.3.0", "0.3.0", false}}
	for _, c := range cases {
		if got := release.NewerVersion(c.a, c.b); got != c.want {
			t.Fatalf("newerVersion(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func TestCleanMacs(t *testing.T) {
	got := proto.CleanMacs([]string{"AA:BB:CC:DD:EE:FF", "aa:bb:cc:dd:ee:ff", "zz:bb:cc:dd:ee:ff", "11:22:33:44:55", "01:02:03:04:05:06", "01:02:03:04:05:07", "01:02:03:04:05:08", "01:02:03:04:05:09"})
	if len(got) != 4 || got[0] != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("cleanMacs: %v", got)
	}
}

func TestParseInviteAndProxy(t *testing.T) {
	id, pw := common.ParseInvite("ID: 123 456 789\nPassword: ab12cd34")
	if id != "123456789" || pw != "ab12cd34" {
		t.Fatalf("invite: %q %q", id, pw)
	}
	if id, _ := common.ParseInvite("Nomor rekening 123456789"); id != "" {
		t.Fatal("teks lain tidak boleh dikenali sebagai undangan")
	}
	for in, want := range map[string]string{"": "", "1.2.3.4:8080": "http://1.2.3.4:8080", "socks5://proxy.lan:1080": "socks5://proxy.lan:1080"} {
		if got, err := common.CheckProxy(in); err != nil || got != want {
			t.Fatalf("checkProxy(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"ftp://a:1", "http://tanpa-port", "socks5://"} {
		if _, err := common.CheckProxy(bad); err == nil {
			t.Fatalf("harus ditolak: %s", bad)
		}
	}
	if !common.PrivateHost("192.168.1.5:8780") || !common.PrivateHost("127.0.0.1") || !common.PrivateHost("100.101.1.2") || common.PrivateHost("8.8.8.8:443") || common.PrivateHost("hub.contoh.id") {
		t.Fatal("privateHost salah")
	}
}

// Klaim ID yang tidak pernah dikonfirmasi kedaluwarsa, klaim terkonfirmasi tetap milik key-nya (temuan judge F5).
func TestHostKeyUnconfirmedClaimExpires(t *testing.T) {
	s := newHostKeys()
	if ok, _ := s.claim("555000111", "kunci-penyerobot-0123"); !ok {
		t.Fatal("klaim pertama ditolak")
	}
	if ok, _ := s.claim("555000111", "kunci-pemilik-asli-01"); ok {
		t.Fatal("klaim baru langsung bisa direbut")
	}
	k := s.Hosts["555000111"]
	k.Last -= int64(newKeyTTL/time.Second) + 1
	s.Hosts["555000111"] = k
	if ok, _ := s.claim("555000111", "kunci-pemilik-asli-01"); !ok {
		t.Fatal("klaim kedaluwarsa tidak bisa dipakai lagi")
	}
	s.confirm("555000111")
	k = s.Hosts["555000111"]
	k.Last -= int64(newKeyTTL/time.Second) + 1
	s.Hosts["555000111"] = k
	if ok, _ := s.claim("555000111", "kunci-penyerobot-0123"); ok {
		t.Fatal("ID terkonfirmasi bisa direbut")
	}
}

// Soket yang tidak mengirim pesan pertama ditutup, dan satu IP tidak bisa membuka soket tanpa batas (F5).
func TestHubIdleSocketsClosedAndCapped(t *testing.T) {
	h := NewHub(nil)
	for i := 0; i < maxConnsPerIP; i++ {
		if !h.openConn("6.6.6.6") {
			t.Fatalf("soket ke-%d ditolak", i+1)
		}
	}
	if h.openConn("6.6.6.6") {
		t.Fatal("soket di atas batas per IP diterima")
	}
	if !h.openConn("10.0.0.2") {
		t.Fatal("IP lain ikut ditolak")
	}
	h.closeConn("6.6.6.6")
	if !h.openConn("6.6.6.6") {
		t.Fatal("soket yang ditutup tidak mengembalikan jatah")
	}
}

func TestListenIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:18780": true, "[::1]:8780": true, "localhost:8780": true,
		":8780": false, "0.0.0.0:8780": false, "100.101.102.103:8780": false} {
		if got := ListenIsLoopback(addr); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

func TestCheckNewPwRules(t *testing.T) {
	for pw, ok := range map[string]bool{"12345678": false, "password-akun": true, "Bismillah123": false, "kopi pagi di teras": true} {
		if got := checkNewPw(pw) == nil; got != ok {
			t.Errorf("%q: diterima=%v", pw, got)
		}
	}
}

func TestSameNet(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"203.0.113.173", "203.0.113.102", true},
		{"203.0.113.173", "198.51.100.204", false},
		{"2001:db8:1:2::5", "2001:db8:1:2:aa::9", true},
		{"2001:db8:1:2::5", "2001:db8:1:3::5", false},
		{"203.0.113.173", "2001:db8:1:2::5", true}, // tidak bisa dibandingkan: ditanyakan
		{"", "203.0.113.173", false},
	} {
		if got := sameNet(c.a, c.b); got != c.want {
			t.Errorf("sameNet(%q, %q) = %v, mau %v", c.a, c.b, got, c.want)
		}
	}
}

func TestWebBuildInVersion(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/version")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Web string }
	json.NewDecoder(resp.Body).Decode(&out)
	if len(out.Web) != 16 || out.Web != webBuild() {
		t.Fatalf("web = %q, mau %q", out.Web, webBuild())
	}
}
