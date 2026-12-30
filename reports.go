package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Laporan bug / saran dari aplikasi dan data diagnostik otomatis, disimpan di hub (VPS) pemiliknya dan dibaca lewat
// halaman /admin dengan akun hub yang terdaftar di -admin. Tidak ada layanan pihak ketiga, dan IP pengirim tidak
// disimpan (hanya dipakai pembatas laju di memori).
//
//	<dir>/laporan/<ref>.json      satu laporan tanpa log (teks, kontak, info sistem), ditulis atomik
//	<dir>/laporan/<ref>.log       log aplikasi yang disertakan pengirim
//	<dir>/laporan/<ref>-<n>.jpg   lampiran gambar (maks 3, JPEG)
//	<dir>/diag/<yyyy-mm-dd>.jsonl data diagnostik otomatis, satu event per baris; dibuang setelah 90 hari

const (
	fbMaxText  = 20000      // karakter teks laporan
	fbMaxLog   = 512 << 10  // byte log yang disertakan
	fbMaxImg   = 1536 << 10 // byte per gambar
	fbMaxImgs  = 3
	fbMaxBody  = 8 << 20
	dgMaxBody  = 256 << 10
	dgMaxEvent = 100 // event per kiriman
	dgKeepDays = 90
	dgMaxDays  = 90 // rentang ringkasan terpanjang

	// Siapa pun bisa mengirim tanpa masuk akun, jadi jatahnya dibatasi: yang membanjiri tidak boleh memenuhi disk hub (KAM-23) atau
	// mendorong keluar laporan orang lain (KAM-49)
	dgDay       = 10 << 20  // byte data diagnostik sehari, dan seluruhnya (hari tertua dibuang)
	dgTotal     = 200 << 20 //
	dgAddrDay   = 1 << 20   // dari satu alamat
	fbDay       = 100 << 20 // byte laporan sehari, dan dari satu alamat
	fbAddrDay   = 25 << 20
	fbDayCount  = 1000 // banyaknya laporan sehari, dan dari satu alamat
	fbAddrCount = 40
	fbKeep      = 90 * 24 * time.Hour  // laporan yang belum ditandai selesai tidak dibuang selama ini, juga saat tempatnya penuh
	fbOld       = 365 * 24 * time.Hour // sesudah ini semua laporan dibuang
	dgGroups    = 500                  // kelompok yang berbeda di satu ringkasan; sisanya digabung
	dgInstalls  = 100_000              // instalasi yang dihitung
	dgOther     = "(lainnya)"
)

var (
	refRe     = regexp.MustCompile(`^BD-[0-9]{8}-[2-9A-HJ-NP-Z]{6}$`)
	installRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	diagKeyRe = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,15}$`)
	dayFileRe = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2})\.jsonl$`)
)

// jenis event diagnostik yang diterima; jenis lain dibuang
var diagTypes = map[string]bool{"start": true, "crash": true, "jserr": true, "fail": true, "session": true}

// feedback = laporan yang disimpan (tanpa log; log di berkas tersendiri).
type feedback struct {
	Ref     string            `json:"ref"`
	At      int64             `json:"at"`
	Kind    string            `json:"kind"` // "bug" | "saran"
	Text    string            `json:"text"`
	Contact string            `json:"contact,omitempty"`
	Sys     map[string]string `json:"sys,omitempty"`
	HasLog  bool              `json:"hasLog,omitempty"`
	Images  int               `json:"images,omitempty"`
	Done    bool              `json:"done,omitempty"`
}

type feedbackIn struct {
	Kind    string            `json:"kind"`
	Text    string            `json:"text"`
	Contact string            `json:"contact"`
	Sys     map[string]string `json:"sys"`
	Log     string            `json:"log"`
	Images  []string          `json:"images"` // JPEG base64
}

// fbEntry = ringkasan laporan untuk daftar di halaman admin (disimpan di memori).
type fbEntry struct {
	Ref     string `json:"ref"`
	At      int64  `json:"at"`
	Kind    string `json:"kind"`
	Head    string `json:"head"`
	Version string `json:"version,omitempty"`
	Images  int    `json:"images,omitempty"`
	HasLog  bool   `json:"hasLog,omitempty"`
	Done    bool   `json:"done,omitempty"`
	size    int64
}

type diagIn struct {
	Install string           `json:"install"`
	Version string           `json:"version"`
	OS      string           `json:"os"`
	Events  []map[string]any `json:"events"`
}

type reportStore struct {
	dir    string
	admins map[string]bool

	mu       sync.Mutex
	idx      map[string]*fbEntry
	total    int64 // byte semua berkas laporan
	maxTotal int64
	maxCount int
	dgDay    int64 // byte data diagnostik sehari dan seluruhnya
	dgTotal  int64
	pruned   string // hari terakhir data diagnostik lama dibersihkan

	fbLim, dgLim *addrLimiter
	fbBytes      *dayShare
	fbCount      *dayShare
	dgBytes      *dayShare
	now          func() time.Time
}

// dayShare = jatah sehari (UTC) untuk semua orang. Satu alamat (IPv6: satu /48) mendapat paling banyak each, dan tidak pernah lebih
// dari seperempat yang masih tersisa: beberapa orang yang membanjir tidak bisa menghabiskannya, jadi yang datang sesudah mereka
// tetap kebagian (KAM-49).
type dayShare struct {
	mu        sync.Mutex
	day       string
	used      map[string]int64
	sum       int64
	max, each int64
}

func (q *dayShare) take(addr string, n int64, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if d := now.UTC().Format("2006-01-02"); d != q.day {
		q.day, q.used, q.sum = d, map[string]int64{}, 0
	}
	k := cmp.Or(wideKey(addr), limitKey(addr))
	mine, seen := q.used[k]
	if mine+n > min(q.each, (q.max-q.sum+mine)/4) || !seen && len(q.used) >= limiterKeys {
		return false
	}
	q.used[k] = mine + n
	q.sum += n
	return true
}

func openReports(dir string, admins []string) (*reportStore, error) {
	s := &reportStore{
		dir: dir, admins: map[string]bool{}, idx: map[string]*fbEntry{}, maxTotal: 1 << 30, maxCount: 5000, dgDay: dgDay, dgTotal: dgTotal,
		fbLim: limitAddrs(6, 24, 10*time.Minute), dgLim: limitAddrs(30, 120, time.Hour),
		fbBytes: &dayShare{max: fbDay, each: fbAddrDay}, fbCount: &dayShare{max: fbDayCount, each: fbAddrCount},
		dgBytes: &dayShare{max: dgDay, each: dgAddrDay},
		now:     time.Now,
	}
	for _, a := range admins {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			s.admins[a] = true
		}
	}
	for _, sub := range []string{"laporan", "diag"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	ents, err := os.ReadDir(filepath.Join(dir, "laporan"))
	if err != nil {
		return nil, err
	}
	for _, de := range ents {
		ref, ok := strings.CutSuffix(de.Name(), ".json")
		if !ok || !refRe.MatchString(ref) {
			continue
		}
		f, err := s.readFeedback(ref)
		if err != nil {
			log.Printf("laporan %s tidak terbaca, dilewati: %v", ref, err)
			continue
		}
		e := entryOf(f)
		for _, p := range s.files(ref) {
			if st, err := os.Stat(p); err == nil {
				e.size += st.Size()
			}
		}
		s.idx[ref] = e
		s.total += e.size
	}
	return s, nil
}

func entryOf(f *feedback) *fbEntry {
	return &fbEntry{Ref: f.Ref, At: f.At, Kind: f.Kind, Head: headOf(f.Text, 160), Version: f.Sys["versi"],
		Images: f.Images, HasLog: f.HasLog, Done: f.Done}
}

// headOf = awal teks dalam satu baris, maksimal n karakter.
func headOf(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// truncUTF8 memotong s menjadi paling banyak n byte tanpa memotong karakter.
func truncUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// writeFileAtomic mengganti path dengan b. Isinya sampai ke disk sebelum namanya diganti: tanpa itu, listrik yang padam bisa
// meninggalkan berkas kosong di tempat yang lama.
func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// files = semua berkas milik laporan ref (ref sudah dicek refRe, jadi tidak ada karakter glob).
func (s *reportStore) files(ref string) []string {
	m, _ := filepath.Glob(filepath.Join(s.dir, "laporan", ref+"*"))
	return m
}

func (s *reportStore) readFeedback(ref string) (*feedback, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, "laporan", ref+".json"))
	if err != nil {
		return nil, err
	}
	var f feedback
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Ref != ref {
		return nil, errors.New("isi tidak cocok dengan nama berkas")
	}
	return &f, nil
}

// checkFeedback memeriksa laporan dari aplikasi; hasilnya laporan siap simpan dan gambar JPEG-nya.
func checkFeedback(in *feedbackIn) (*feedback, [][]byte, *acctErr) {
	if in.Kind != "bug" && in.Kind != "saran" {
		return nil, nil, &acctErr{400, "Jenis laporan tidak dikenal"}
	}
	text := strings.TrimSpace(strings.ToValidUTF8(in.Text, "�"))
	if text == "" {
		return nil, nil, &acctErr{400, "Isi laporan kosong"}
	}
	if utf8.RuneCountInString(text) > fbMaxText {
		return nil, nil, &acctErr{400, "Isi laporan terlalu panjang (maksimal 20.000 karakter)"}
	}
	contact := strings.TrimSpace(strings.ToValidUTF8(in.Contact, "�"))
	if len(contact) > 200 {
		return nil, nil, &acctErr{400, "Kontak terlalu panjang"}
	}
	if len(in.Log) > fbMaxLog {
		return nil, nil, &acctErr{400, "Log terlalu besar"}
	}
	if len(in.Sys) > 40 {
		return nil, nil, &acctErr{400, "Info sistem terlalu banyak"}
	}
	sys := map[string]string{}
	for k, v := range in.Sys {
		if k == "" || len(k) > 40 || len(v) > 500 {
			return nil, nil, &acctErr{400, "Info sistem tidak valid"}
		}
		sys[strings.ToValidUTF8(k, "�")] = strings.ToValidUTF8(v, "�")
	}
	if len(in.Images) > fbMaxImgs {
		return nil, nil, &acctErr{400, "Maksimal 3 gambar"}
	}
	var imgs [][]byte
	for _, s := range in.Images {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || !bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}) {
			return nil, nil, &acctErr{400, "Lampiran harus gambar JPEG"}
		}
		if len(b) > fbMaxImg {
			return nil, nil, &acctErr{400, "Gambar terlalu besar (maksimal 1,5 MB)"}
		}
		imgs = append(imgs, b)
	}
	return &feedback{Kind: in.Kind, Text: text, Contact: contact, Sys: sys, HasLog: in.Log != "", Images: len(imgs)}, imgs, nil
}

const refChars = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"

func randRef(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = refChars[int(b[i])%len(refChars)]
	}
	return string(b)
}

// addFeedback menyimpan laporan baru dan mengembalikan nomornya (mis. BD-20261218-K3F9QZ).
func (s *reportStore) addFeedback(in *feedbackIn) (string, *acctErr) {
	f, imgs, e := checkFeedback(in)
	if e != nil {
		return "", e
	}
	logText := strings.ToValidUTF8(in.Log, "�")
	size := int64(len(f.Text) + len(logText) + 1024)
	for _, img := range imgs {
		size += int64(len(img))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if !s.roomLocked(size, now) {
		log.Printf("laporan ditolak: tempatnya penuh (%d laporan, %d MB). Hapus atau tandai selesai yang sudah dibaca di /admin", len(s.idx), s.total>>20)
		return "", &acctErr{507, "Tempat laporan di server ini sedang penuh."}
	}
	f.At = now.Unix()
	for {
		f.Ref = "BD-" + now.UTC().Format("20060102") + "-" + randRef(6)
		if _, dup := s.idx[f.Ref]; !dup {
			break
		}
	}
	dir := filepath.Join(s.dir, "laporan")
	var written []string
	fail := func(err error) (string, *acctErr) {
		for _, p := range written {
			os.Remove(p)
		}
		log.Printf("laporan: gagal menyimpan: %v", err)
		return "", &acctErr{500, "Server gagal menyimpan laporan"}
	}
	put := func(name string, b []byte) error {
		p := filepath.Join(dir, name)
		if err := writeFileAtomic(p, b); err != nil {
			return err
		}
		written = append(written, p)
		return nil
	}
	for i, img := range imgs {
		if err := put(fmt.Sprintf("%s-%d.jpg", f.Ref, i), img); err != nil {
			return fail(err)
		}
	}
	if logText != "" {
		if err := put(f.Ref+".log", []byte(logText)); err != nil {
			return fail(err)
		}
	}
	b, _ := json.Marshal(f)
	if err := put(f.Ref+".json", b); err != nil { // terakhir: laporan baru "ada" setelah semua lampirannya ada
		return fail(err)
	}
	ent := entryOf(f)
	for _, p := range written {
		if st, err := os.Stat(p); err == nil {
			ent.size += st.Size()
		}
	}
	s.idx[f.Ref] = ent
	s.total += ent.size
	return f.Ref, nil
}

// sortedLocked = laporan dari yang terbaru.
func (s *reportStore) sortedLocked() []*fbEntry {
	list := make([]*fbEntry, 0, len(s.idx))
	for _, e := range s.idx {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].At != list[j].At {
			return list[i].At > list[j].At
		}
		return list[i].Ref > list[j].Ref
	})
	return list
}

// roomLocked menyediakan tempat untuk laporan baru sebesar size. Yang boleh dibuang untuknya hanya yang sudah ditandai selesai, lalu
// yang lebih lama dari fbKeep, mulai dari yang tertua; laporan lain tidak pernah tergusur, dan yang baru ditolak (KAM-49).
func (s *reportStore) roomLocked(size int64, now time.Time) bool {
	full := func() bool { return len(s.idx) >= s.maxCount || s.total+size > s.maxTotal }
	if !full() {
		return true
	}
	list := s.sortedLocked()
	slices.Reverse(list)
	old := now.Add(-fbKeep).Unix()
	for _, may := range []func(*fbEntry) bool{func(e *fbEntry) bool { return e.Done }, func(e *fbEntry) bool { return e.At < old }} {
		for _, e := range list {
			if !full() {
				return true
			}
			if may(e) && s.idx[e.Ref] != nil {
				log.Printf("laporan %s dibuang: batas penyimpanan laporan tercapai", e.Ref)
				s.removeLocked(e.Ref)
			}
		}
	}
	return !full()
}

func (s *reportStore) removeLocked(ref string) {
	e, ok := s.idx[ref]
	if !ok {
		return
	}
	// .json dulu: laporan yang setengah terhapus tidak muncul lagi setelah hub dimulai ulang
	os.Remove(filepath.Join(s.dir, "laporan", ref+".json"))
	for _, p := range s.files(ref) {
		os.Remove(p)
	}
	delete(s.idx, ref)
	s.total -= e.size
}

func (s *reportStore) list() []*fbEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.sortedLocked()
	out := make([]*fbEntry, len(list))
	for i, e := range list {
		c := *e
		out[i] = &c
	}
	return out
}

// detail = laporan lengkap beserta log-nya.
func (s *reportStore) detail(ref string) (*feedback, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.idx[ref]; !ok {
		return nil, "", false
	}
	f, err := s.readFeedback(ref)
	if err != nil {
		return nil, "", false
	}
	var logText string
	if f.HasLog {
		b, _ := os.ReadFile(filepath.Join(s.dir, "laporan", ref+".log"))
		logText = string(b)
	}
	return f, logText, true
}

// setDone menandai laporan selesai / belum.
func (s *reportStore) setDone(ref string, done bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.idx[ref]
	if !ok {
		return false
	}
	f, err := s.readFeedback(ref)
	if err != nil {
		return false
	}
	f.Done = done
	b, _ := json.Marshal(f)
	p := filepath.Join(s.dir, "laporan", ref+".json")
	old, _ := os.Stat(p)
	if err := writeFileAtomic(p, b); err != nil {
		log.Printf("laporan %s: gagal menyimpan status: %v", ref, err)
		return false
	}
	if st, err := os.Stat(p); err == nil && old != nil {
		e.size += st.Size() - old.Size()
		s.total += st.Size() - old.Size()
	}
	e.Done = done
	return true
}

func (s *reportStore) remove(ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.idx[ref]; !ok {
		return false
	}
	s.removeLocked(ref)
	return true
}

// cleanDiagEvent menyaring satu event dari aplikasi: hanya jenis yang dikenal, kunci pendek, nilai teks / angka /
// benar-salah dengan panjang terbatas.
func cleanDiagEvent(ev map[string]any) (map[string]any, bool) {
	t, _ := ev["t"].(string)
	if !diagTypes[t] || len(ev) > 24 {
		return nil, false
	}
	out := map[string]any{"t": t}
	for k, v := range ev {
		if !diagKeyRe.MatchString(k) {
			continue
		}
		switch x := v.(type) {
		case string:
			limit := 2000
			if k == "stack" {
				limit = 32 << 10
			}
			out[k] = truncUTF8(strings.ToValidUTF8(x, "�"), limit)
		case float64:
			if !math.IsNaN(x) && !math.IsInf(x, 0) {
				out[k] = x
			}
		case bool:
			out[k] = x
		}
	}
	return out, true
}

// addDiag menyimpan satu kiriman data diagnostik; hasilnya jumlah event yang disimpan.
func (s *reportStore) addDiag(in *diagIn) (int, *acctErr) {
	if !installRe.MatchString(in.Install) {
		return 0, &acctErr{400, "ID instalasi tidak valid"}
	}
	if len(in.Version) > 32 || len(in.OS) > 120 {
		return 0, &acctErr{400, "Data tidak valid"}
	}
	if len(in.Events) > dgMaxEvent {
		return 0, &acctErr{400, "Terlalu banyak event dalam satu kiriman"}
	}
	now := s.now()
	var buf bytes.Buffer
	n := 0
	for _, ev := range in.Events {
		line, ok := cleanDiagEvent(ev)
		if !ok {
			continue
		}
		// diisi hub, menimpa isian aplikasi dengan nama yang sama
		line["at"], line["install"] = now.Unix(), in.Install
		line["ver"] = strings.ToValidUTF8(in.Version, "�")
		line["os"] = strings.ToValidUTF8(in.OS, "�")
		b, _ := json.Marshal(line)
		buf.Write(b)
		buf.WriteByte('\n')
		n++
	}
	if n == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	day := now.UTC().Format("2006-01-02")
	f, err := os.OpenFile(filepath.Join(s.dir, "diag", day+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("diagnostik: %v", err)
		return 0, &acctErr{500, "Server gagal menyimpan data"}
	}
	if st, err := f.Stat(); err == nil && st.Size()+int64(buf.Len()) > s.dgDay {
		f.Close()
		return 0, &acctErr{507, "Tempat data hari ini sudah penuh"}
	}
	_, err = f.Write(buf.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		log.Printf("diagnostik: %v", err)
		return 0, &acctErr{500, "Server gagal menyimpan data"}
	}
	if s.pruned != day {
		s.pruned = day
		s.pruneDiagLocked(now)
	}
	return n, nil
}

// expire membuang laporan yang lebih tua dari fbOld dan data diagnostik yang lebih tua dari dgKeepDays, juga bila tidak ada kiriman
// baru: halaman /privacy menjanjikannya.
func (s *reportStore) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for ref, e := range s.idx {
		if e.At < now.Add(-fbOld).Unix() {
			s.removeLocked(ref)
		}
	}
	s.pruneDiagLocked(now)
}

// pruneDiagLocked membuang berkas diagnostik yang lebih tua dari dgKeepDays, lalu hari-hari tertua sampai seluruhnya muat, dengan
// ruang untuk hari ini.
func (s *reportStore) pruneDiagLocked(now time.Time) {
	cut, total := now.UTC().AddDate(0, 0, -dgKeepDays).Format("2006-01-02"), s.dgDay
	ents, _ := os.ReadDir(filepath.Join(s.dir, "diag")) // urut nama, jadi urut hari
	for _, de := range slices.Backward(ents) {
		m := dayFileRe.FindStringSubmatch(de.Name())
		if m == nil || m[1] == now.UTC().Format("2006-01-02") {
			continue
		}
		if st, err := de.Info(); err == nil {
			total += st.Size()
		}
		if m[1] < cut || total > s.dgTotal {
			os.Remove(filepath.Join(s.dir, "diag", de.Name()))
		}
	}
}

// ---------- ringkasan untuk halaman admin ----------

type kvCount struct {
	K string `json:"k"`
	N int    `json:"n"`
}

type diagDay struct {
	Day      string `json:"day"`
	Installs int    `json:"installs"`
	Crashes  int    `json:"crashes"`
	Fails    int    `json:"fails"`
	Sessions int    `json:"sessions"`
}

type diagGroup struct {
	Sig      string   `json:"sig"`
	N        int      `json:"n"`
	Installs int      `json:"installs"`
	Versions []string `json:"versions"`
	Last     int64    `json:"last"`
	Example  string   `json:"example"`
	Where    string   `json:"where,omitempty"` // proses / jendela
}

type diagPath struct {
	Via     string  `json:"via"`
	N       int     `json:"n"`
	DurMed  float64 `json:"durMed"`  // detik
	RttMed  float64 `json:"rttMed"`  // ms
	FpsMed  float64 `json:"fpsMed"`  // frame/detik
	KbpsMed float64 `json:"kbpsMed"` // kbit/detik
}

type diagSummary struct {
	Days     int         `json:"days"`
	Installs int         `json:"installs"`
	Versions []kvCount   `json:"versions"` // versi → jumlah instalasi
	Daily    []diagDay   `json:"daily"`
	Crashes  []diagGroup `json:"crashes"`
	JSErrors []diagGroup `json:"jsErrors"`
	Fails    []kvCount   `json:"fails"` // alasan → jumlah
	Sessions []diagPath  `json:"sessions"`
}

var (
	sigHexRe = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	sigNumRe = regexp.MustCompile(`[0-9]+`)
)

// crashSig = tanda pengenal crash Go: pesan panic / fatal error (angka diseragamkan) + fungsi pertama di goroutine
// yang crash, di luar runtime. Crash yang sama dari PC dan versi berbeda jatuh ke satu kelompok.
func crashSig(stack string) string {
	lines := strings.Split(stack, "\n")
	msg, frame := "", ""
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if msg == "" && (strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ")) {
			msg = sigNumRe.ReplaceAllString(sigHexRe.ReplaceAllString(l, "0x…"), "#")
		}
		if strings.HasPrefix(l, "goroutine ") && strings.HasSuffix(l, "]:") {
			for _, f := range lines[i+1:] {
				f = strings.TrimSpace(f)
				if f == "" || strings.Contains(f, ".go:") || strings.HasPrefix(f, "runtime.") || strings.HasPrefix(f, "panic(") ||
					strings.HasPrefix(f, "created by ") || strings.HasPrefix(f, "main.guard") {
					continue
				}
				if j := strings.LastIndex(f, "("); j > 0 {
					f = f[:j]
				}
				frame = f
				break
			}
			break
		}
	}
	sig := msg
	if frame != "" {
		if sig != "" {
			sig += " @ "
		}
		sig += frame
	}
	if sig == "" {
		sig = headOf(stack, 120)
	}
	return truncUTF8(sig, 300)
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sort.Float64s(v)
	m := len(v) / 2
	if len(v)%2 == 1 {
		return v[m]
	}
	return (v[m-1] + v[m]) / 2
}

func num(ev map[string]any, k string) (float64, bool) {
	x, ok := ev[k].(float64)
	return x, ok
}

func str(ev map[string]any, k string) string {
	x, _ := ev[k].(string)
	return x
}

type groupAcc struct {
	g        diagGroup
	installs map[string]bool
	versions map[string]bool
}

// groupKey = k, atau dgOther bila m sudah penuh dan belum mengenal k: isinya ditulis pengirim, jadi jumlahnya bisa tak terbatas.
func groupKey[T any](m map[string]T, k string) string {
	if _, ok := m[k]; !ok && len(m) >= dgGroups {
		return dgOther
	}
	return k
}

func addGroup(m map[string]*groupAcc, sig, install, ver, example, where string, at int64) {
	sig = groupKey(m, sig)
	a := m[sig]
	if a == nil {
		a = &groupAcc{g: diagGroup{Sig: sig, Example: truncUTF8(example, 8<<10), Where: where}, installs: map[string]bool{}, versions: map[string]bool{}}
		m[sig] = a
	}
	a.g.N++
	mark(a.installs, install)
	a.versions[groupKey(a.versions, ver)] = true
	if at > a.g.Last {
		a.g.Last = at
	}
}

func mark(m map[string]bool, k string) {
	if len(m) < dgInstalls {
		m[k] = true
	}
}

func groupsOf(m map[string]*groupAcc) []diagGroup {
	out := make([]diagGroup, 0, len(m))
	for _, a := range m {
		g := a.g
		g.Installs = len(a.installs)
		for v := range a.versions {
			g.Versions = append(g.Versions, v)
		}
		sort.Strings(g.Versions)
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Last > out[j].Last
	})
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

func countsOf(m map[string]int) []kvCount {
	out := make([]kvCount, 0, len(m))
	for k, n := range m {
		out = append(out, kvCount{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].K < out[j].K
	})
	return out
}

// summary merangkum data diagnostik `days` hari terakhir (termasuk hari ini).
func (s *reportStore) summary(days int) *diagSummary {
	if days < 1 {
		days = 1
	}
	if days > dgMaxDays {
		days = dgMaxDays
	}
	sum := &diagSummary{Days: days}
	installs := map[string]bool{}
	verInst := map[string]map[string]bool{}
	crashes, jsErrs := map[string]*groupAcc{}, map[string]*groupAcc{}
	fails := map[string]int{}
	type pathAcc struct{ dur, rtt, fps, kbps []float64 }
	paths := map[string]*pathAcc{}
	now := s.now().UTC()
	for d := days - 1; d >= 0; d-- {
		day := now.AddDate(0, 0, -d).Format("2006-01-02")
		dd := diagDay{Day: day}
		dayInst := map[string]bool{}
		s.scanDay(day, func(ev map[string]any) {
			inst, ver := str(ev, "install"), str(ev, "ver")
			at, _ := num(ev, "at")
			mark(installs, inst)
			mark(dayInst, inst)
			ver = groupKey(verInst, ver)
			if verInst[ver] == nil {
				verInst[ver] = map[string]bool{}
			}
			mark(verInst[ver], inst)
			switch str(ev, "t") {
			case "crash":
				dd.Crashes++
				st := str(ev, "stack")
				addGroup(crashes, crashSig(st), inst, ver, st, str(ev, "role"), int64(at))
			case "jserr":
				src := str(ev, "src")
				if i := strings.LastIndexAny(src, "/\\"); i >= 0 {
					src = src[i+1:]
				}
				if j := strings.IndexAny(src, "?#"); j >= 0 {
					src = src[:j]
				}
				line, _ := num(ev, "line")
				sig := truncUTF8(headOf(str(ev, "msg"), 200)+" @ "+src+":"+strconv.Itoa(int(line)), 300)
				ex := str(ev, "msg")
				if stk := str(ev, "stack"); stk != "" {
					ex += "\n" + stk
				}
				addGroup(jsErrs, sig, inst, ver, ex, str(ev, "where"), int64(at))
			case "fail":
				dd.Fails++
				r := str(ev, "reason")
				if r == "" {
					r = "(tanpa alasan)"
				}
				fails[groupKey(fails, truncUTF8(r, 60))]++
			case "session":
				dd.Sessions++
				via := str(ev, "via")
				if via == "" {
					via = "?"
				}
				via = groupKey(paths, via)
				p := paths[via]
				if p == nil {
					p = &pathAcc{}
					paths[via] = p
				}
				if len(p.dur) < 100000 {
					if x, ok := num(ev, "dur"); ok {
						p.dur = append(p.dur, x)
					}
					if x, ok := num(ev, "rtt"); ok {
						p.rtt = append(p.rtt, x)
					}
					if x, ok := num(ev, "fps"); ok {
						p.fps = append(p.fps, x)
					}
					if x, ok := num(ev, "kbps"); ok {
						p.kbps = append(p.kbps, x)
					}
				}
			}
		})
		dd.Installs = len(dayInst)
		sum.Daily = append(sum.Daily, dd)
	}
	sum.Installs = len(installs)
	vc := map[string]int{}
	for v, set := range verInst {
		vc[v] = len(set)
	}
	sum.Versions = countsOf(vc)
	sum.Crashes = groupsOf(crashes)
	sum.JSErrors = groupsOf(jsErrs)
	sum.Fails = countsOf(fails)
	for via, p := range paths {
		n := len(p.dur)
		if len(p.rtt) > n {
			n = len(p.rtt)
		}
		sum.Sessions = append(sum.Sessions, diagPath{Via: via, N: n, DurMed: median(p.dur), RttMed: median(p.rtt), FpsMed: median(p.fps), KbpsMed: median(p.kbps)})
	}
	sort.Slice(sum.Sessions, func(i, j int) bool { return sum.Sessions[i].N > sum.Sessions[j].N })
	return sum
}

// scanDay membaca semua event di satu berkas harian (baris rusak dilewati).
func (s *reportStore) scanDay(day string, f func(map[string]any)) {
	fh, err := os.Open(filepath.Join(s.dir, "diag", day+".jsonl"))
	if err != nil {
		return
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			f(ev)
		}
	}
}

// ---------- HTTP ----------

// counted menghitung byte yang dibaca.
type counted struct {
	r io.ReadCloser
	n int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *counted) Close() error { return c.r.Close() }

// adminCSP: halaman admin hanya memuat berkasnya sendiri (teks laporan selalu dipasang sebagai teks, bukan HTML).
const adminCSP = "default-src 'self'; img-src 'self' blob: data:; style-src 'self'; script-src 'self'; connect-src 'self'; " +
	"frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

// EnableReports mengaktifkan penerimaan laporan & data diagnostik dan halaman /admin di hub ini (mode server; akun
// harus sudah aktif lewat EnableAccounts).
func (h *Hub) EnableReports(dir string, admins []string) error {
	if h.accts == nil {
		return errors.New("akun belum aktif")
	}
	st, err := openReports(dir, admins)
	if err != nil {
		return err
	}
	h.reports = st
	h.accts.keep = func(email string) bool { return st.admins[email] }
	go func() {
		for {
			st.expire()
			time.Sleep(6 * time.Hour)
		}
	}()
	fail := func(w http.ResponseWriter, e *acctErr) {
		w.WriteHeader(e.code)
		writeJSON(w, map[string]string{"error": e.msg})
	}
	decode := func(w http.ResponseWriter, r *http.Request, limit int64, into any) *acctErr {
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(into)
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			return &acctErr{413, "Laporan terlalu besar"}
		case err != nil:
			return &acctErr{400, "Data tidak terbaca"}
		}
		return nil
	}
	h.mux.HandleFunc("/api/feedback", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, &acctErr{405, "Metode tidak didukung"})
			return
		}
		ip := h.clientIP(r)
		if !st.fbLim.allow(ip) {
			fail(w, &acctErr{429, "Terlalu banyak laporan dari jaringan ini. Coba lagi beberapa menit lagi."})
			return
		}
		var in feedbackIn
		if e := decode(w, r, fbMaxBody, &in); e != nil {
			fail(w, e)
			return
		}
		if _, _, e := checkFeedback(&in); e != nil { // sebelum jatahnya: yang ditolak tidak disimpan
			fail(w, e)
			return
		}
		size := int64(len(in.Text) + len(in.Log))
		for _, x := range in.Images {
			size += int64(len(x))
		}
		if now := st.now(); !st.fbCount.take(ip, 1, now) || !st.fbBytes.take(ip, size, now) {
			fail(w, &acctErr{429, "Laporan hari ini sudah terlalu banyak. Coba lagi besok."})
			return
		}
		ref, e := st.addFeedback(&in)
		if e != nil {
			fail(w, e)
			return
		}
		log.Printf("laporan %s masuk (%s, versi %s)", ref, in.Kind, truncUTF8(logText(in.Sys["versi"]), 40))
		writeJSON(w, map[string]string{"ref": ref})
	})
	h.mux.HandleFunc("/api/diag", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, &acctErr{405, "Metode tidak didukung"})
			return
		}
		ip := h.clientIP(r)
		if !st.dgLim.allow(ip) {
			fail(w, &acctErr{429, "Terlalu sering"})
			return
		}
		body := &counted{r: r.Body}
		r.Body = body
		var in diagIn
		if e := decode(w, r, dgMaxBody, &in); e != nil {
			fail(w, e)
			return
		}
		if !st.dgBytes.take(ip, body.n, st.now()) {
			fail(w, &acctErr{429, "Terlalu banyak data dari jaringan ini hari ini"})
			return
		}
		n, e := st.addDiag(&in)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, map[string]int{"saved": n})
	})
	// admin = hanya akun hub ini yang terdaftar di -admin (token dari /api/account/login)
	admin := func(f func(w http.ResponseWriter, r *http.Request, email string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			email := h.accts.who(bearer(r))
			h.accts.notPC(bearer(r))
			switch {
			case email == "":
				fail(w, &acctErr{401, "Sesi berakhir, silakan masuk lagi"})
			case len(st.admins) == 0:
				fail(w, &acctErr{403, "Admin hub belum diatur. Jalankan hub dengan -admin " + email + " lalu mulai ulang."})
			case !st.admins[email]:
				fail(w, &acctErr{403, "Akun " + email + " bukan admin hub ini."})
			default:
				f(w, r, email)
			}
		}
	}
	h.mux.HandleFunc("/api/admin/me", admin(func(w http.ResponseWriter, r *http.Request, email string) {
		writeJSON(w, map[string]string{"email": email})
	}))
	h.mux.HandleFunc("/api/admin/reports", admin(func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, st.list())
	}))
	h.mux.HandleFunc("/api/admin/report", admin(func(w http.ResponseWriter, r *http.Request, email string) {
		if r.Method == http.MethodPost {
			var in struct {
				Ref    string `json:"ref"`
				Done   *bool  `json:"done"`
				Delete bool   `json:"delete"`
			}
			if e := decode(w, r, 1<<12, &in); e != nil {
				fail(w, e)
				return
			}
			ok := refRe.MatchString(in.Ref)
			switch {
			case ok && in.Delete:
				ok = st.remove(in.Ref)
				if ok {
					log.Printf("laporan %s dihapus lewat /admin", in.Ref)
				}
			case ok && in.Done != nil:
				ok = st.setDone(in.Ref, *in.Done)
			default:
				ok = false
			}
			if !ok {
				fail(w, &acctErr{404, "Laporan tidak ditemukan"})
				return
			}
			writeJSON(w, map[string]bool{"ok": true})
			return
		}
		ref := r.URL.Query().Get("ref")
		if !refRe.MatchString(ref) {
			fail(w, &acctErr{404, "Laporan tidak ditemukan"})
			return
		}
		f, logText, ok := st.detail(ref)
		if !ok {
			fail(w, &acctErr{404, "Laporan tidak ditemukan"})
			return
		}
		writeJSON(w, struct {
			*feedback
			Log string `json:"log,omitempty"`
		}{f, logText})
	}))
	h.mux.HandleFunc("/api/admin/report/img", admin(func(w http.ResponseWriter, r *http.Request, _ string) {
		ref := r.URL.Query().Get("ref")
		n, err := strconv.Atoi(r.URL.Query().Get("n"))
		if !refRe.MatchString(ref) || err != nil || n < 0 || n >= fbMaxImgs {
			http.NotFound(w, r)
			return
		}
		st.mu.Lock()
		e, ok := st.idx[ref]
		ok = ok && n < e.Images
		st.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(filepath.Join(st.dir, "laporan", fmt.Sprintf("%s-%d.jpg", ref, n)))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Write(b)
	}))
	h.mux.HandleFunc("/api/admin/diag", admin(func(w http.ResponseWriter, r *http.Request, _ string) {
		days, _ := strconv.Atoi(r.URL.Query().Get("days"))
		if days == 0 {
			days = 7
		}
		writeJSON(w, st.summary(days))
	}))
	h.mux.HandleFunc("/admin", func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile("web/admin.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", adminCSP)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		io.Copy(w, bytes.NewReader(b))
	})
	return nil
}
