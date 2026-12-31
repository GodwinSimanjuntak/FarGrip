package host

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/config"
	hubpkg "fargrip/internal/hub"
	"fargrip/internal/install"
	"fargrip/internal/lend"
	"fargrip/internal/privacy"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/transfer"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"github.com/gorilla/websocket"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/account/acctclient_test.go

// fakeSMTP menerima email dari hub (mail.go); isi tiap email masuk ke msgs.
func fakeSMTP(t *testing.T) (*hubpkg.Mailer, chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs := make(chan string, 8)
	serve := func(nc net.Conn) {
		c := textproto.NewConn(nc)
		defer c.Close()
		c.PrintfLine("220 uji")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch verb, _, _ := strings.Cut(strings.ToUpper(line), " "); verb {
			case "DATA":
				c.PrintfLine("354 lanjut")
				b, _ := c.ReadDotBytes()
				msgs <- string(b)
				c.PrintfLine("250 ok")
			case "QUIT":
				c.PrintfLine("221 selesai")
				return
			default:
				c.PrintfLine("250 ok")
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	m, err := hubpkg.ParseMailer(ln.Addr().String() + "|||FarGrip <noreply@contoh.id>")
	if err != nil {
		t.Fatal(err)
	}
	return m, msgs
}

// hubPost = permintaan akun langsung ke hub, seperti aplikasi versi lama.
func hubPost(t *testing.T, hub, path, token string, body map[string]string) (int, map[string]any) {
	t.Helper()
	var out map[string]any
	code, err := proto.AcctDo("POST", hub, path, body, token, &out)
	if err != nil {
		t.Fatal(err)
	}
	return code, out
}

// from internal/hub/acctlive_test.go

// inbox = pesan dari hub untuk satu host, dibaca goroutine sendiri (batas waktu baca gorilla/websocket merusak
// koneksinya, jadi "tidak ada pesan" diperiksa lewat channel, bukan SetReadDeadline).
type inbox chan proto.Msg

func hubInbox(c *websocket.Conn) inbox {
	ch := make(inbox, 32)
	go func() {
		defer close(ch)
		for {
			var m proto.Msg
			if err := c.ReadJSON(&m); err != nil {
				return
			}
			ch <- m
		}
	}()
	return ch
}

// expect: pesan jenis want datang dalam 3 detik (pesan lain dilewati).
func (ch inbox) expect(t *testing.T, want string) proto.Msg {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				t.Fatalf("menunggu %q: koneksi tertutup", want)
			}
			if m.T == want {
				return m
			}
		case <-deadline:
			t.Fatalf("menunggu %q: tidak datang", want)
		}
	}
}

// none: tidak ada pesan jenis want dalam waktu d.
func (ch inbox) none(t *testing.T, want string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case m, ok := <-ch:
			if ok && m.T == want {
				t.Fatalf("pesan %q tidak diharapkan", want)
			}
			if !ok {
				return
			}
		case <-deadline:
			return
		}
	}
}

// from internal/account/acctrevoke_test.go

// revokeHub = hub sungguhan dengan akun dan email; code = kode dari email terakhir.
func revokeHub(t *testing.T) (srv *testkit.FakeHub, hub *hubpkg.Hub, code func() string) {
	t.Helper()
	// hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes: folder dibersihkan sendiri (t.TempDir gagal)
	dir, err := os.MkdirTemp("", "bd-cabut")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	mail, msgs := fakeSMTP(t)
	hub = hubpkg.NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	code = func() string {
		_, rest, _ := strings.Cut(<-msgs, "akun FarGrip Anda: ")
		return rest[:min(6, len(rest))]
	}
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), hub, code
}

// from internal/hub/acctstay_test.go

// remoteRevokes = cara akses akun PC HostIDForTest dicabut dari perangkat lain (token mine), lewat hub sungguhan.
func remoteRevokes() map[string]func(t *testing.T, srv *testkit.FakeHub, mine string) {
	post := func(path string, body map[string]string) func(*testing.T, *testkit.FakeHub, string) {
		return func(t *testing.T, srv *testkit.FakeHub, mine string) {
			t.Helper()
			if c, out := hubPost(t, srv.URL, path, mine, body); c != http.StatusOK {
				t.Fatalf("%s: %d %v", path, c, out)
			}
		}
	}
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	return map[string]func(*testing.T, *testkit.FakeHub, string){
		"ganti password": post("password", map[string]string{"password": auth, "new": newAuth}),
		"hapus akun":     post("delete", map[string]string{"password": auth}),
		"hapus PC":       post("devices", map[string]string{"id": testkit.HostIDForTest}),
	}
}

// from internal/config/configfile_test.go

// save menulis c utuh ke config.json uji. Program sungguhan menyimpan lewat ConfigDisk miliknya.
func saveConfig(c *config.Config) { new(config.ConfigDisk).Save(c) }

func fastConfig(t *testing.T) {
	old := []time.Duration{config.ConfigLoadWait, config.ConfigSaveWait, config.ConfigHalfWait, config.ConfigAgain}
	config.ConfigLoadWait, config.ConfigSaveWait, config.ConfigHalfWait, config.ConfigAgain = 300*time.Millisecond, 300*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		config.ConfigLoadWait, config.ConfigSaveWait, config.ConfigHalfWait, config.ConfigAgain = old[0], old[1], old[2], old[3]
	})
}

func fullConfig() config.Config {
	return config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: "https://hub.contoh.id", AcctEmail: testkit.AcctMail,
		AcctToken: "tok", AcctKey: "kunci", WakeKeys: testkit.WolKey, Verify: "pw+ask", NoFiles: true, FileDir: `D:\Unduhan`,
		AcctLeft: []proto.AcctLeft{proto.NewLeft("https://hub.contoh.id", "tok-lalu", 5)}}
}

// from internal/account/connauth_test.go

func goClient(t *testing.T, base, mode, secret string) string {
	t.Helper()
	return goClientAs(t, base, mode, secret, "")
}

// goClientAs = goClient yang menyebut ID PC-nya sendiri (caller).
func goClientAs(t *testing.T, base, mode, secret, caller string) string {
	t.Helper()
	return goClientFor(t, base, mode, secret, caller, 5*time.Second)
}

// goClientFor = goClientAs yang menunggu paling lama limit.
func goClientFor(t *testing.T, base, mode, secret, caller string, limit time.Duration) string {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(limit))
	pc := proto.NewPakeClient(testkit.HostIDForTest, mode, "", "GO-UJI", proto.PakeW(mode, testkit.HostIDForTest, secret), nil)
	conn.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: mode, Name: "GO-UJI", Pake: hex.EncodeToString(pc.PA), Caller: caller})
	var keys proto.PakeKeys
	for {
		var m proto.Msg
		if err := conn.ReadJSON(&m); err != nil {
			return "putus: " + err.Error()
		}
		switch m.T {
		case "pake":
			k, ok := pc.Finish(m.Pake, m.Conf)
			if !ok {
				return "wrong"
			}
			keys = k
			conn.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
		case "offer":
			if !proto.SdpMACOK(keys.Ke, "offer", m.SDP, m.Mac) {
				return "tampered"
			}
			sdp := "v=0\r\na=fingerprint:sha-256 01:02\r\n"
			conn.WriteJSON(proto.Msg{T: "answer", SDP: sdp, Mac: proto.SdpMAC(keys.Ke, "answer", sdp)})
		case "done":
			return "ok"
		case "reject", "error":
			return m.Reason
		case "bye": // koneksi host ke hub putus di tengah percobaan ini: tidak akan ada jawaban lagi
			return "bye: " + m.Reason
		}
	}
}

// from internal/transfer/fslocal_test.go

type fsLocalT struct {
	t   *testing.T
	mux *http.ServeMux
	fl  *transfer.FsLocal
}

// useLocalToken memasang token API lokal (hub.go) selama satu tes.
func useLocalToken(t *testing.T, tok string) {
	old := hubpkg.LocalToken
	hubpkg.LocalToken = tok
	t.Cleanup(func() { hubpkg.LocalToken = old })
}

func newFsLocalT(t *testing.T) *fsLocalT {
	useLocalToken(t, "rahasia-uji")
	mux := http.NewServeMux()
	fl := &transfer.FsLocal{Token: "rahasia-uji", W: map[string]*transfer.FsWrite{}}
	for p, h := range map[string]http.HandlerFunc{
		"/api/local/fs/ls": fl.Ls, "/api/local/fs/walk": fl.Walk, "/api/local/fs/read": fl.Read, "/api/local/fs/open": fl.Open,
		"/api/local/fs/chunk": fl.Chunk, "/api/local/fs/close": fl.Close, "/api/local/fs/mkdir": fl.Mkdir,
	} {
		mux.HandleFunc(p, fl.Guard(h)) // tanpa goroutine pembersih routes(); sweep dipanggil langsung
	}
	return &fsLocalT{t, mux, fl}
}

// do = permintaan dari halaman aplikasi (loopback, Host loopback, X-BD, token); edit mengubahnya dulu.
func (x *fsLocalT) do(method, path string, body []byte, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8780"+path, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("X-BD", "1")
	r.Header.Set("X-BD-Token", "rahasia-uji")
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	x.mux.ServeHTTP(w, r)
	return w
}

func (x *fsLocalT) json(method, path string, body any) map[string]any {
	x.t.Helper()
	b, _ := json.Marshal(body)
	w := x.do(method, path, b, nil)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		x.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return m
}

// redirectable = tautan link ke folder mine, dan folder lain yang punya sub/penting.txt.
func redirectable(t *testing.T) (link, mine, other string) {
	t.Helper()
	mine, other = t.TempDir(), t.TempDir()
	os.Mkdir(filepath.Join(mine, "sub"), 0o755)
	os.Mkdir(filepath.Join(other, "sub"), 0o755)
	os.WriteFile(filepath.Join(other, "sub", "penting.txt"), []byte("milik orang lain"), 0o644)
	link = filepath.Join(t.TempDir(), "tautan")
	makeJunction(t, link, mine)
	return link, mine, other
}

func redirect(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, link, target)
}

// from internal/transfer/fsops_test.go

// watchDir = folder tujuan sungguhan yang dihitung selama handle-nya terbuka; checked dipanggil setiap kali keadaannya selesai
// diperiksa.
type watchDir struct {
	transfer.TargetDir
	open    *int
	checked func()
}

func (d watchDir) Facts() (winapi.FileFacts, error) {
	defer d.checked()
	return d.TargetDir.Facts()
}

func (d watchDir) Sub(name string) (transfer.TargetDir, error) {
	k, err := d.TargetDir.Sub(name)
	if err != nil {
		return nil, err
	}
	*d.open++
	return watchDir{k, d.open, d.checked}, nil
}

func (d watchDir) Shut() {
	id := dirID(d.TargetDir)
	d.TargetDir.Shut()
	if dirID(d.TargetDir) != id { // foldernya yang dibandingkan: nomor handle-nya bisa langsung dipakai berkas lain
		*d.open--
	}
}

// watchDirs mengawasi semua folder tujuan selama tes ini. Hasilnya jumlah folder yang sedang terbuka.
func watchDirs(t *testing.T, checked func()) *int {
	open, plain := 0, transfer.OpenDir
	transfer.OpenDir = func(p string) (transfer.TargetDir, error) {
		d, err := plain(p)
		if err != nil {
			return nil, err
		}
		open++
		return watchDir{d, &open, checked}, nil
	}
	t.Cleanup(func() { transfer.OpenDir = plain })
	return &open
}

// from internal/hub/hub_bye_test.go

// hubExpect membaca pesan sampai bertemu jenis want (pesan lain dilewati), maks. 3 detik.
func hubExpect(t *testing.T, c *websocket.Conn, want string) proto.Msg {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var m proto.Msg
		if err := c.ReadJSON(&m); err != nil {
			t.Fatalf("menunggu %q: %v", want, err)
		}
		if m.T == want {
			return m
		}
	}
}

// from internal/lend/lend_test.go

var (
	endReal  = lend.AudioEnd{ID: "speaker", Name: "Speakers (Realtek(R) Audio)", Out: true, Default: true, Calls: true}
	endCable = lend.AudioEnd{ID: "cable", Name: "CABLE Input (VB-Audio Virtual Cable)", Out: true}
	endMic   = lend.AudioEnd{ID: "mic", Name: testkit.CableMic}
)

// lendRoom = PC tiruan: perangkatnya, dan catatan apa yang dibuka dan ditutup (log).
type lendRoom struct {
	mu     sync.Mutex
	devs   []lend.AudioEnd
	devErr error
	refuse map[string]bool // ujung putar yang menolak dibuka
	old    bool            // Windows-nya tidak bisa merekam semua suara kecuali dari satu proses
	block  bool            // proses pemutar tersendiri tidak bisa jalan
	leak   bool            // rekaman sesi ternyata tetap memuat suaranya
	slow   bool            // perangkatnya baru terbuka sesudah 800 ms; suaranya sudah datang selama itu
	still  string          // ujung yang dibisukan di Windows
	denied bool            // Windows melarang program memakai mikrofon
	here   bool
	busy   bool
	camErr error
	log    []string
	pull   func([]int16)
	lost   func(error)
	sink   *camSpy
	dec    *fakeDec
	hints  int
	adds   int
	addErr chan error // jawaban CamAdd; nil = program ini tidak membawa kameranya

	l *lend.Lender
}

type fakeDec struct {
	r      *lendRoom
	mu     sync.Mutex
	n      int
	failed func(error)
	ask    func()
}

func (d *fakeDec) Rtp(*rtp.Packet) { d.mu.Lock(); d.n++; d.mu.Unlock() }

func (d *fakeDec) count() int { d.mu.Lock(); defer d.mu.Unlock(); return d.n }

func (d *fakeDec) Close() { d.r.note("dekoder tutup") }

func (r *lendRoom) note(s string) { r.mu.Lock(); r.log = append(r.log, s); r.mu.Unlock() }

// did = yang tercatat sejak terakhir ditanya.
func (r *lendRoom) did() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := strings.Join(r.log, ", ")
	r.log = nil
	return s
}

func (r *lendRoom) set(f func()) { r.mu.Lock(); f(); r.mu.Unlock() }

func newLendRoom(t *testing.T, add bool, devs ...lend.AudioEnd) *lendRoom {
	r := &lendRoom{devs: devs, refuse: map[string]bool{}, here: true}
	g := lend.LendGear{
		Ends: func() ([]lend.AudioEnd, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.Clone(r.devs), r.devErr
		},
		Play: func(end lend.AudioEnd, apart bool, pull func([]int16), lost func(error)) (func(), error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			what := end.ID
			if apart {
				what += " tersendiri"
			}
			if r.refuse[end.ID] || apart && r.block {
				r.log = append(r.log, "ditolak "+what)
				return nil, errors.New("tidak bisa dibuka")
			}
			if r.slow {
				for i := range uint16(40) {
					r.l.Voice.Push(voiceOf(i))
				}
			}
			r.log = append(r.log, "putar "+what)
			r.pull, r.lost = pull, lost
			return func() { r.note("berhenti " + what) }, nil
		},
		Apart: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return !r.old },
		Heard: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.leak },
		Quiet: func(play, mic string) string {
			r.mu.Lock()
			defer r.mu.Unlock()
			switch {
			case r.denied:
				return "denied"
			case r.still == play || r.still == mic:
				return "muted"
			}
			return ""
		},
		CamHere: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.here },
		CamBusy: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.busy },
		CamHint: func() error { r.mu.Lock(); defer r.mu.Unlock(); r.hints++; return nil },
		CamOpen: func() (lend.CamSink, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.camErr != nil {
				return nil, r.camErr
			}
			r.log = append(r.log, "kamera buka")
			r.sink = &camSpy{}
			return r.sink, nil
		},
		Decode: func(_ lend.CamSink, ask func(), failed func(error)) lend.LendDecoder {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.log = append(r.log, "dekoder buka")
			r.dec = &fakeDec{r: r, failed: failed, ask: ask}
			return r.dec
		},
	}
	if add {
		r.addErr = make(chan error)
		g.CamAdd = func() error { r.mu.Lock(); r.adds++; r.mu.Unlock(); return <-r.addErr }
	}
	r.l = lend.NewLender(g)
	t.Cleanup(func() { r.l.Stop(time.Hour) })
	return r
}

// lendGuest = satu sesi pengontrol tiruan.
type lendGuest struct {
	t      *testing.T
	r      *lendRoom
	p      *lend.LendPeer
	mu     sync.Mutex
	got    []map[string]any
	view   bool
	refuse bool // sambungannya tidak bisa dibuat
	links  []*fakeLink
}

type fakeLink struct {
	offer string
	w     lend.LendWires
	mu    sync.Mutex
	ice   []string
	shut  bool
	asked int
}

func (f *fakeLink) AddICE(c string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ice = append(f.ice, c)
	return nil
}

func (f *fakeLink) AskKey() { f.mu.Lock(); f.asked++; f.mu.Unlock() }

func (f *fakeLink) Close() { f.mu.Lock(); f.shut = true; f.mu.Unlock() }

func (f *fakeLink) closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shut
}

func (r *lendRoom) guest(t *testing.T, who string) *lendGuest {
	g := &lendGuest{t: t, r: r}
	g.p = &lend.LendPeer{
		Who:  func() string { return who },
		View: func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.view },
		Send: func(m map[string]any) {
			for k, v := range m { // isinya harus terbaca halaman lama maupun baru: tidak pernah objek
				switch v.(type) {
				case string, bool, int:
				default:
					t.Errorf("isian %q berjenis %T", k, v)
				}
			}
			g.mu.Lock()
			g.got = append(g.got, m)
			g.mu.Unlock()
		},
		Dial: func(offer string, w lend.LendWires, answer func(string)) (lend.LendLink, error) {
			g.mu.Lock()
			no := g.refuse
			f := &fakeLink{offer: offer, w: w}
			if !no {
				g.links = append(g.links, f)
			}
			g.mu.Unlock()
			if no {
				return nil, errors.New("uji")
			}
			answer("jawaban untuk " + offer)
			return f, nil
		},
	}
	return g
}

func (g *lendGuest) say(format string, a ...any) {
	g.t.Helper()
	raw := []byte(fmt.Sprintf(`{"t":"mickam",`+format+`}`, a...))
	if !lend.IsLend(raw) {
		g.t.Fatalf("bukan pesan lender: %s", raw)
	}
	g.r.l.Message(g.p, raw)
	synctest.Wait()
}

func (g *lendGuest) on(id string, mic, cam bool) *fakeLink {
	g.t.Helper()
	g.say(`"a":"on","id":%q,"mic":%v,"cam":%v,"sdp":"v=0"`, id, mic, cam)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.links) == 0 {
		return nil
	}
	return g.links[len(g.links)-1]
}

// heard = pesan sejak terakhir ditanya, diringkas.
func (g *lendGuest) heard() string {
	synctest.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, m := range g.got {
		s := fmt.Sprint(m["a"])
		switch m["a"] {
		case "state":
			s = fmt.Sprintf("mic %s, cam %s", m["mic"], m["cam"])
			if m["use"] != "" {
				s += ", dipakai " + fmt.Sprint(m["use"])
			}
			if m["self"] == true {
				s += ", terdengar sendiri"
			}
			if m["quiet"] != "" {
				s += ", " + fmt.Sprint(m["quiet"])
			}
			if m["mic"] != "missing" && m["mic"] != "failed" && m["micname"] == "" || m["camname"] != lend.CamName {
				g.t.Errorf("nama perangkatnya: %v", m)
			}
		case "off", "added":
			s += " " + fmt.Sprint(m["why"])
		}
		out = append(out, s)
	}
	g.got = nil
	return strings.Join(out, "; ")
}

func (g *lendGuest) want(what, heard, did string) {
	g.t.Helper()
	if h, d := g.heard(), g.r.did(); h != heard || d != did {
		g.t.Fatalf("%s:\n  pengontrol membaca %q\n  di PC ini %q\nseharusnya\n  %q\n  %q", what, h, d, heard, did)
	}
}

// did melupakan yang tercatat sampai sekarang.
func (g *lendGuest) did(string) { g.heard(); g.r.did() }

func voiceOf(num uint16) []byte { return voicePacket(num, 0, tone(440)) }

// from internal/lend/lendcam_test.go

// camSpy = kamera virtual tiruan: gambar terakhir dan jumlahnya.
type camSpy struct {
	mu    sync.Mutex
	pic   []byte
	n     int
	at    time.Time
	blank int
	shut  int
}

func (c *camSpy) Put(p lend.CamPic) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pic, c.n, c.at = append(c.pic[:0], p.Data...), c.n+1, time.Now()
}

func (c *camSpy) Neutral() { c.mu.Lock(); c.blank++; c.mu.Unlock() }

func (c *camSpy) Close() { c.mu.Lock(); c.shut++; c.mu.Unlock() }

func (c *camSpy) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// yuv = warna di titik x, y gambar terakhir.
func (c *camSpy) yuv(x, y int) [3]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pic) == 0 {
		return [3]int{}
	}
	at := lend.CamW*lend.CamH + y/2*lend.CamW + x/2*2
	return [3]int{int(c.pic[y*lend.CamW+x]), int(c.pic[at]), int(c.pic[at+1])}
}

// from internal/lend/lendpeer_test.go

// lendCaller = pengontrol tiruan dari pion, dengan penawaran dan media seperti halamannya (web/mickam.js).
type lendCaller struct {
	pc   *webrtc.PeerConnection
	dc   *webrtc.DataChannel
	rtp  *webrtc.TrackLocalStaticRTP
	keys atomic.Int32 // keyframe yang diminta PC itu
	open chan struct{}
	gone chan struct{} // kanal suaranya ditutup dari sana
	to   func([]byte)  // pesan ke PC itu lewat kanal ctrl; jawabannya datang ke heard
	id   string
	off  chan string

	mu    sync.Mutex
	order []string
	early []webrtc.ICECandidateInit
}

func newLendCaller(t *testing.T, id string, drop *testkit.Lossy) *lendCaller {
	t.Helper()
	m, ir := &webrtc.MediaEngine{}, &interceptor.Registry{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	ir.Add(drop) // yang pertama: paling dekat ke jaringan, juga untuk kiriman ulang
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	c := &lendCaller{pc: pc, id: id, open: make(chan struct{}), gone: make(chan struct{}), off: make(chan string, 9)}
	no, zero := false, uint16(0)
	if c.dc, err = pc.CreateDataChannel(lend.LendVoiceLabel, &webrtc.DataChannelInit{Ordered: &no, MaxRetransmits: &zero}); err != nil {
		t.Fatal(err)
	}
	c.dc.OnOpen(func() { close(c.open) })
	c.dc.OnClose(func() { close(c.gone) })
	c.rtp, _ = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8}, "kamera", "kamera")
	tx, err := pc.AddTransceiverFromTrack(c.rtp, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			list, _, err := tx.Sender().ReadRTCP()
			if err != nil {
				return
			}
			for _, p := range list {
				if _, ok := p.(*rtcp.PictureLossIndication); ok {
					c.keys.Add(1)
				}
			}
		}
	}()
	pc.OnICECandidate(func(i *webrtc.ICECandidate) {
		if i != nil {
			b, _ := json.Marshal(i.ToJSON())
			c.say(map[string]any{"a": "ice", "c": string(b)})
		}
	})
	return c
}

func (c *lendCaller) say(m map[string]any) {
	m["t"], m["id"] = "mickam", c.id
	b, _ := json.Marshal(m)
	c.to(b)
}

func (c *lendCaller) call(t *testing.T, mic, cam bool) {
	t.Helper()
	offer, err := c.pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	c.say(map[string]any{"a": "on", "mic": mic, "cam": cam, "sdp": offer.SDP})
	if err := c.pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
}

// heard = satu pesan dari PC itu.
func (c *lendCaller) heard(m map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := fmt.Sprint(m["a"])
	c.order = append(c.order, a)
	switch a {
	case "answer":
		c.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m["sdp"].(string)})
		for _, i := range c.early {
			c.pc.AddICECandidate(i)
		}
	case "ice":
		var i webrtc.ICECandidateInit
		json.Unmarshal([]byte(m["c"].(string)), &i)
		if c.pc.RemoteDescription() == nil {
			c.early = append(c.early, i)
			return
		}
		c.pc.AddICECandidate(i)
	case "off":
		c.off <- fmt.Sprint(m["why"])
	}
}

func (c *lendCaller) wait(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case why := <-c.off:
		t.Fatalf("%s: PC itu menjawab off %s", what, why)
	case <-time.After(20 * time.Second):
		t.Fatalf("menunggu: %s (pc %s)", what, c.pc.ConnectionState())
	}
}

// stream mengirim yang dikirim halamannya sampai quit ditutup: 50 potongan suara (nada 440 Hz) dan 30 gambar per detik.
func (c *lendCaller) stream(clip [][]byte, quit chan struct{}, wg *sync.WaitGroup) {
	wg.Go(func() {
		for i, start := 0, time.Now(); ; i++ {
			select {
			case <-quit:
				return
			case <-time.After(time.Until(start.Add(time.Duration(i) * 20 * time.Millisecond))):
			}
			c.dc.Send(voicePacket(uint16(i), i*lend.VoicePkt, tone(440)))
		}
	})
	wg.Go(func() {
		s := testkit.Vp8Send{}
		for i := 0; ; i++ {
			if i == len(clip) || i > 0 && c.keys.Swap(0) > 0 {
				i = 0 // keyframe-nya gambar pertama
			}
			for _, p := range s.Packets(clip[i]) {
				c.rtp.WriteRTP(p)
			}
			select {
			case <-quit:
				return
			case <-time.After(time.Second / 30):
			}
		}
	})
}

// lendCard = kabel tiruan yang mengambil suaranya seperti kartu suara: 10 ms tiap 10 ms.
func lendCard(hear func([]int16)) func(lend.AudioEnd, bool, func([]int16), func(error)) (func(), error) {
	return func(_ lend.AudioEnd, _ bool, pull func([]int16), _ func(error)) (func(), error) {
		quit, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			b := make([]int16, 10*lend.VoiceMs)
			for n, start := 1, time.Now(); ; n++ {
				select {
				case <-quit:
					return
				case <-time.After(time.Until(start.Add(time.Duration(n) * 10 * time.Millisecond))):
				}
				pull(b)
				hear(b)
			}
		}()
		return func() { close(quit); <-done }, nil
	}
}

// from internal/lend/lendvoice_test.go

func voicePacket(num uint16, at int, f func(i int) float64) []byte {
	b := make([]byte, lend.VoiceMsg)
	binary.LittleEndian.PutUint16(b, num)
	for i := range lend.VoicePkt {
		binary.LittleEndian.PutUint16(b[2+2*i:], uint16(int16(math.Round(f(at+i)*32767))))
	}
	return b
}

func tone(hz float64) func(int) float64 {
	return func(i int) float64 { return 0.5 * math.Sin(2*math.Pi*hz*float64(i)/lend.VoiceRate) }
}

// clicks menghitung patahan pada nada hz: dua turunan berturut-turut jauh lebih besar daripada yang mungkin pada nada itu. gaps = potongan
// sunyi sedikitnya 5 ms sesudah suaranya mulai.
func clicks(out []int16, hz float64) (n, gaps int) {
	w := 2 * math.Pi * hz / lend.VoiceRate
	limit := 0.5*32767*w*w*3 + 40
	quiet, started := 0, false
	for i := 2; i < len(out); i++ {
		if d := float64(out[i]) - 2*float64(out[i-1]) + float64(out[i-2]); math.Abs(d) > limit {
			n++
		}
		if out[i] == 0 {
			if quiet++; quiet == 5*lend.VoiceMs && started {
				gaps++
			}
		} else {
			quiet, started = 0, true
		}
	}
	return n, gaps
}

// pitch = frekuensi rata-rata menurut jumlah pergantian tanda ke atas; 0 = belum satu gelombang pun.
func pitch(out []int16) float64 {
	n, first, last := 0, -1, 0
	for i := 1; i < len(out); i++ {
		if out[i-1] < 0 && out[i] >= 0 {
			if first < 0 {
				first = i
			} else {
				n++
			}
			last = i
		}
	}
	if n == 0 {
		return 0
	}
	return float64(n) * lend.VoiceRate / float64(last-first)
}

// from internal/privacy/monoff_test.go

type fakeHolder struct {
	w     *switchWorld
	end   chan struct{}
	say   func(privacy.MonReport)
	clean bool
}

// switchWorld = proses pemegang tiruan: mencatat urutannya, dan gagal bila dua pemegang jalan bersamaan.
type switchWorld struct {
	t    *testing.T
	mu   sync.Mutex
	log  []string
	live *fakeHolder
	slow time.Duration
	fail error
	told []privacy.MonReport
}

func (w *switchWorld) add(s string) { w.mu.Lock(); w.log = append(w.log, s); w.mu.Unlock() }

func (w *switchWorld) saw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.log, " ")
}

func (w *switchWorld) start(say func(privacy.MonReport)) (privacy.MonHolder, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fail != nil {
		return nil, w.fail
	}
	if w.live != nil {
		w.t.Error("dua pemegang jalan bersamaan")
	}
	w.log = append(w.log, "mati")
	w.live = &fakeHolder{w: w, end: make(chan struct{}), say: say, clean: true}
	return w.live, nil
}

func (h *fakeHolder) Poke() { h.w.add("ubah") }

func (h *fakeHolder) Blind() { h.w.add("buta") }

func (h *fakeHolder) Ended() <-chan struct{} { return h.end }

func (h *fakeHolder) Release() bool {
	time.Sleep(h.w.slow)
	h.die("nyala")
	return h.clean
}

func (h *fakeHolder) die(what string) {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	if h.w.live == h {
		h.w.live = nil
		h.w.log = append(h.w.log, what)
		close(h.end)
	}
}

func newSwitch(t *testing.T) (*privacy.MonSwitch, *switchWorld) {
	w := &switchWorld{t: t}
	return &privacy.MonSwitch{Start: w.start, Heal: func() { w.add("pulih") }, Tell: func(r privacy.MonReport) {
		w.mu.Lock()
		w.told = append(w.told, r)
		w.mu.Unlock()
	}}, w
}

func (w *switchWorld) wait(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("%s: %q, kabar %+v", what, w.saw(), w.told)
		}
	}
}

func (w *switchWorld) idle(m *privacy.MonSwitch, what, want string) {
	w.t.Helper()
	w.wait(what, func() bool {
		m.Mu.Lock()
		busy := m.Busy
		m.Mu.Unlock()
		return !busy && w.saw() == want
	})
}

// from internal/privacy/privowner_test.go

// fakeScreen = jendela privasi tiruan. Masa tunggu dijalankan tes sendiri lewat timers.
type fakeScreen struct {
	log    []string // "buka", "ganti", "tutup"
	open   bool
	rest   bool // tidak ada lagi sesi di baliknya
	gen    uint64
	spec   privacy.OverlaySpec
	err    error
	timers []func()
}

func (f *fakeScreen) Show(sp privacy.OverlaySpec) (uint64, bool, error) {
	if f.err != nil {
		f.open = false
		return 0, false, f.err
	}
	f.spec = sp
	if f.open {
		f.log = append(f.log, "ganti")
		return f.gen, true, nil
	}
	f.open = true
	f.gen++
	f.log = append(f.log, "buka")
	return f.gen, true, nil
}

func (f *fakeScreen) Hide() { f.open = false; f.log = append(f.log, "tutup") }

func (f *fakeScreen) Left(on bool) { f.rest = on }

func (f *fakeScreen) Redraw(privacy.OverlaySpec) { f.log = append(f.log, "gambar ulang") }

func (f *fakeScreen) saw(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(f.log, " "); got != want {
		t.Fatalf("jendela: %q, harusnya %q", got, want)
	}
}

var (
	testBlack = privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"}
)

// from internal/access/sessafter_test.go

// afterPC = PC tiruan dengan "password baru setiap sesi selesai" dan "kunci setelah sesi" menyala. Waktu tunggunya habis lewat
// lapse, tanpa jam.
type afterPC struct {
	*access.SessAfter
	sess  []string
	pw    string
	fixed bool // password tidak diganti sesudah sesi
	locks int
	asked int // kunci yang diminta pengontrol
	timer []func()
}

func newAfterPC() *afterPC {
	p := &afterPC{pw: testkit.PwOnce}
	p.SessAfter = access.NewSessAfter(func() int { return len(p.sess) }, func() string {
		if p.fixed {
			return ""
		}
		return p.pw
	}, func(asked bool) bool {
		p.locks++
		if asked {
			p.asked++
		}
		return true
	}, func(was string) {
		if !p.fixed && (was == "" || was == p.pw) {
			p.pw = "baru-" + p.pw
		}
	})
	p.After = func(d time.Duration, f func()) {
		if d != access.BackWait {
			panic(d)
		}
		p.timer = append(p.timer, f)
	}
	return p
}

func (p *afterPC) open(sid, back string, ke string) (lock bool, old []any) {
	return p.Opened(sid, back, sid, []byte(ke), func() { p.sess = append(p.sess, sid) })
}

func (p *afterPC) end(sid, reason string, lock bool) { p.endAs(sid, reason, true, lock) }

// endAs = end; may = false untuk sesi yang tidak menyambung ulang sendiri (Terminal).
func (p *afterPC) endAs(sid, reason string, may, lock bool) {
	p.Closed(sid, proto.MayReturn(reason), may, lock, func() int {
		p.sess = slices.DeleteFunc(p.sess, func(s string) bool { return s == sid })
		return len(p.sess)
	})
}

func (p *afterPC) lapse(i int) { p.timer[i]() }

// want: berapa kali password dan kunci dikerjakan sejauh ini.
func (p *afterPC) want(t *testing.T, when string, n int) {
	t.Helper()
	pw := strings.Repeat("baru-", n) + testkit.PwOnce
	if p.locks != n || p.pw != pw {
		t.Fatalf("%s: dikunci %d kali, password %q; harusnya %d kali, %q", when, p.locks, p.pw, n, pw)
	}
}

// from internal/install/updresult_test.go

// sumOf = ExeID berkas p; kosong bila tidak terbaca.
func sumOf(p string) install.ExeID {
	f, err := os.Open(p)
	if err != nil {
		return install.ExeID{}
	}
	defer f.Close()
	id, _ := install.ReadExe(f, -1)
	return id
}

func fileSHA256(p string) string { return sumOf(p).Sum }

// from internal/lend/virtcam_test.go

// camReader meniru pembaca memori di kamera virtual OBS langkah demi langkah (video_queue_state, video_queue_read, dan
// VCamFilter::Frame): kapan memorinya dibuka, dilepas, dan ditahan. Itu yang menentukan apakah penulis bisa mulai lagi.
type camReader struct {
	open  func() ([]byte, func()) // membuka memorinya; nil = belum ada
	mem   []byte
	drop  func()
	state uint32 // keadaan terakhir yang dilihat, juga sesudah memorinya dilepas
	last  uint32
	same  int
}

func (r *camReader) release() {
	if r.mem != nil {
		r.drop()
	}
	r.mem = nil
}

// read = satu gambar untuk program yang memakai kameranya; false = gambar kosong milik OBS.
func (r *camReader) read() (pic []byte, ok bool) {
	if r.mem == nil {
		if r.mem, r.drop = r.open(); r.mem != nil {
			r.last, r.same = 0, 0
		}
	}
	state := uint32(0)
	if r.mem != nil {
		state = atomic.LoadUint32(lend.CamWord(r.mem, 8))
	}
	if state != r.state {
		if state == 3 {
			r.release()
		}
		r.state = state
	}
	if state != 2 {
		return nil, false
	}
	n := atomic.LoadUint32(lend.CamWord(r.mem, 4))
	if n == r.last {
		if r.same++; r.same == 10 {
			r.release()
			return nil, false
		}
	} else {
		r.last, r.same = n, 0
	}
	le := binary.LittleEndian
	w, h := int(le.Uint32(r.mem[28:])), int(le.Uint32(r.mem[32:]))
	off := int(le.Uint32(r.mem[12+4*(n%3):])) + 32
	return bytes.Clone(r.mem[off : off+w*h*3/2]), true
}

// from internal/wake/wol_test.go

var (
	wolRing  = wake.OpenRing(testkit.WolKey)
	wolAlien = wake.OpenRing(testkit.WolKeyAlien)
)

func testNet(ip, gw string, bits int) wake.HomeNet {
	return wake.HomeNet{Wired: true, Ip: net.ParseIP(ip), Gw: net.ParseIP(gw), Bits: bits}
}

// testHome = jaringan di belakang router tiruan; testTag = tandanya dengan kunci uji.
func testHome(gwLast byte) string {
	return wake.HomeID(testNet("192.0.2.10", "192.0.2.1", 24), net.HardwareAddr{2, 0, 0, 0, 1, gwLast})
}
