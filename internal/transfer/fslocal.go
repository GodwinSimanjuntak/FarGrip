package transfer

// API file lokal untuk jendela Transfer file (panel "PC ini" di jendela sesi aplikasi). Selain syarat LocalOnly
// (loopback, Host loopback, X-BD), setiap permintaan wajib membawa token acak milik proses aplikasi ini
// (X-BD-Token) yang hanya diberikan ke jendela aplikasinya sendiri: program lain atau pengguna Windows lain di PC
// ini tidak bisa membaca / menulis file lewat API ini. Tulis: file baru di folder yang dipilih, tidak pernah
// menimpa, tidak keluar dari folder itu, diberi tanda "dari internet" seperti unduhan browser (CreateUnique di fsops.go).

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/hub"
)

const fsChunkMax = 8 << 20 // potongan baca / tulis terbesar

// FsWrite = satu file yang sedang diunduh dari PC remote ke PC ini. mu dipegang selama disk-nya bekerja, jadi disk yang macet
// hanya menahan unduhannya sendiri.
type FsWrite struct {
	mu        sync.Mutex
	*Incoming           // nil: belum dibuat, sudah disimpan, atau sudah dibuang
	last      time.Time // potongan terakhir datang
}

type FsLocal struct {
	Token string
	mu    sync.Mutex // menjaga w dan ended; tidak pernah dipegang selama disk bekerja
	W     map[string]*FsWrite
	ended bool // aplikasi sedang keluar: tidak ada file baru
}

func NewFsLocal(token string) *FsLocal { return &FsLocal{Token: token, W: map[string]*FsWrite{}} }

func (fl *FsLocal) Guard(f http.HandlerFunc) http.HandlerFunc {
	return hub.LocalOnly(func(w http.ResponseWriter, r *http.Request) {
		if t := r.Header.Get("X-BD-Token"); fl.Token == "" || subtle.ConstantTimeCompare([]byte(t), []byte(fl.Token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		f(w, r)
	})
}

// Routes mendaftarkan semua endpoint /api/local/fs/*; unduhan yang ditinggal (jendela ditutup) dibersihkan.
func (fl *FsLocal) Routes(handle func(string, http.HandlerFunc)) {
	handle("/api/local/fs/ls", fl.Guard(fl.Ls))
	handle("/api/local/fs/walk", fl.Guard(fl.Walk))
	handle("/api/local/fs/read", fl.Guard(fl.Read))
	handle("/api/local/fs/open", fl.Guard(fl.Open))
	handle("/api/local/fs/chunk", fl.Guard(fl.Chunk))
	handle("/api/local/fs/close", fl.Guard(fl.Close))
	handle("/api/local/fs/mkdir", fl.Guard(fl.Mkdir))
	go func() {
		for range time.Tick(time.Minute) {
			fl.sweep(10 * time.Minute)
		}
	}()
}

func fsFail(w http.ResponseWriter, msg string) { common.WriteJSON(w, map[string]any{"err": msg}) }

// Ls: isi folder ?path= (kosong = drive & folder umum), bentuknya sama dengan jawaban "ls" host.
func (fl *FsLocal) Ls(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		common.WriteJSON(w, map[string]any{"path": "", "roots": FsRoots()})
		return
	}
	dir, err := AbsDir(p)
	if err != nil {
		common.WriteJSON(w, map[string]any{"path": p, "err": err.Error()})
		return
	}
	ents, more, err := ListDir(dir)
	if err != nil {
		common.WriteJSON(w, map[string]any{"path": dir, "err": FsErrText(err)})
		return
	}
	common.WriteJSON(w, map[string]any{"path": dir, "parent": FsParent(dir), "entries": ents, "more": more})
}

// Walk: isi folder ?path= beserta subfolder (folder dikirim utuh).
func (fl *FsLocal) Walk(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" || !filepath.IsAbs(p) {
		fsFail(w, "folder tidak valid")
		return
	}
	files, size, skipped, err := WalkFiles(filepath.Clean(p))
	if err != nil {
		fsFail(w, FsErrText(err))
		return
	}
	common.WriteJSON(w, map[string]any{"files": files, "size": size, "skipped": skipped})
}

// Read: isi file ?path= mulai ?off= sepanjang ?len= (paling banyak fsChunkMax), untuk dikirim ke PC remote.
func (fl *FsLocal) Read(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := filepath.Clean(q.Get("path"))
	off, err1 := strconv.ParseInt(q.Get("off"), 10, 64)
	n, err2 := strconv.ParseInt(q.Get("len"), 10, 64)
	if q.Get("path") == "" || !filepath.IsAbs(p) || err1 != nil || err2 != nil || off < 0 || n <= 0 || n > fsChunkMax {
		http.Error(w, "permintaan tidak valid", http.StatusBadRequest)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.Error(w, FsErrText(err), http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.Error(w, "bukan file", http.StatusBadRequest)
		return
	}
	off = min(off, st.Size())
	n = min(n, st.Size()-off)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	w.Header().Set("Cache-Control", "no-store")
	io.Copy(w, io.NewSectionReader(f, off, n))
}

// Open: POST {dir, rel, size} = mulai menulis file baru dir/rel (subfolder dibuat, nama yang sudah ada diberi
// " (1)"). Jawaban {id, path}; isinya dikirim lewat chunk lalu ditutup dengan close.
func (fl *FsLocal) Open(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dir  string `json:"dir"`
		Rel  string `json:"rel"`
		Size int64  `json:"size"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil || in.Size < 0 {
		fsFail(w, "permintaan tidak valid")
		return
	}
	dir, err := AbsDir(in.Dir)
	if err != nil {
		fsFail(w, err.Error())
		return
	}
	if free := freeSpace(dir); free >= 0 && in.Size > free-(512<<20) { // sisakan 512 MB
		fsFail(w, "ruang disk PC ini tidak cukup")
		return
	}
	// didaftarkan sebelum file-nya dibuat: abort yang datang di tengahnya menunggu, lalu membuangnya
	id, fw := common.RandHex(12), &FsWrite{last: time.Now()}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fl.mu.Lock()
	ended := fl.ended
	if !ended {
		fl.W[id] = fw
	}
	fl.mu.Unlock()
	if ended {
		fsFail(w, "FarGrip sedang ditutup")
		return
	}
	if fw.Incoming, err = CreateUnique(dir, in.Rel, in.Size); err != nil {
		fl.forget(id)
		fsFail(w, FsErrText(err))
		return
	}
	common.WriteJSON(w, map[string]any{"id": id, "path": fw.Path})
}

// Chunk: POST ?id= dengan isi berikutnya (paling banyak fsChunkMax). Lebih dari ukuran yang diumumkan = batal.
func (fl *FsLocal) Chunk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fsFail(w, "permintaan tidak valid")
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, fsChunkMax+1))
	if err != nil || len(b) > fsChunkMax {
		fsFail(w, "potongan tidak valid")
		return
	}
	id := r.URL.Query().Get("id")
	fw := fl.hold(id)
	if fw == nil {
		fsFail(w, "unduhan ini sudah dihentikan, coba lagi")
		return
	}
	defer fw.mu.Unlock()
	if err := fw.Write(b); err != nil {
		fl.end(id, fw, false)
		fsFail(w, err.Error())
		return
	}
	fw.last = time.Now()
	common.WriteJSON(w, map[string]any{"got": fw.got})
}

// Close: POST {id, ok}. ok dan ukurannya pas = file disimpan (diberi tanda "dari internet"); selain itu dihapus.
func (fl *FsLocal) Close(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
		OK bool   `json:"ok"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil {
		fsFail(w, "permintaan tidak valid")
		return
	}
	fw := fl.hold(in.ID)
	if fw == nil {
		fsFail(w, "unduhan ini sudah dihentikan, coba lagi")
		return
	}
	defer fw.mu.Unlock()
	path := fw.Path
	if !fl.end(in.ID, fw, in.OK) {
		common.WriteJSON(w, map[string]any{"removed": true})
		return
	}
	common.WriteJSON(w, map[string]any{"path": path})
}

// Mkdir: POST {dir, rel} = folder baru di dalam dir.
func (fl *FsLocal) Mkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dir string `json:"dir"`
		Rel string `json:"rel"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil {
		fsFail(w, "permintaan tidak valid")
		return
	}
	dir, err := AbsDir(in.Dir)
	if err != nil {
		fsFail(w, err.Error())
		return
	}
	p, err := MakeFolder(dir, in.Rel)
	if err != nil {
		fsFail(w, FsErrText(err))
		return
	}
	common.WriteJSON(w, map[string]any{"path": p})
}

// hold memegang unduhan id sampai pemanggilnya melepas fw.mu; nil bila tidak ada, atau sudah selesai selagi ditunggu.
func (fl *FsLocal) hold(id string) *FsWrite {
	fl.mu.Lock()
	fw := fl.W[id]
	fl.mu.Unlock()
	if fw == nil {
		return nil
	}
	fw.mu.Lock()
	if fw.Incoming == nil {
		fw.mu.Unlock()
		return nil
	}
	return fw
}

// end menyimpan atau membuang unduhan yang sedang dipegang (incoming.close).
func (fl *FsLocal) end(id string, fw *FsWrite, keep bool) (saved bool) {
	saved = fw.Close(keep)
	fw.Incoming = nil
	fl.forget(id)
	return saved
}

func (fl *FsLocal) forget(id string) {
	fl.mu.Lock()
	delete(fl.W, id)
	fl.mu.Unlock()
}

// sweep membuang unduhan yang ditinggal: tidak bergerak lebih dari age (jendela sesi ditutup / putus di tengah). Yang disk-nya sedang
// bekerja tidak ditinggal, jadi dilewati. Pembersihan berkala tidak menunggu hasilnya (gone): disk yang macet tidak boleh menahan
// pembersihan disk lain.
func (fl *FsLocal) sweep(age time.Duration) (gone *sync.WaitGroup) {
	gone = new(sync.WaitGroup)
	fl.mu.Lock()
	defer fl.mu.Unlock()
	for id, fw := range fl.W {
		if !fw.mu.TryLock() {
			continue
		}
		if fw.Incoming == nil || time.Since(fw.last) <= age {
			fw.mu.Unlock()
			continue
		}
		gone.Go(func() {
			defer fw.mu.Unlock()
			fl.end(id, fw, false)
		})
	}
	return gone
}

// Drop membuang semua unduhan, juga yang disk-nya masih bekerja: yang itu ditunggu. Semuanya bersamaan, supaya disk yang macet tidak
// menahan yang lain.
func (fl *FsLocal) Drop() {
	var wg sync.WaitGroup
	fl.mu.Lock()
	for id := range fl.W {
		wg.Go(func() {
			if fw := fl.hold(id); fw != nil {
				defer fw.mu.Unlock()
				fl.end(id, fw, false)
			}
		})
	}
	fl.mu.Unlock()
	wg.Wait()
}

// Abort dipanggil saat aplikasi keluar.
func (fl *FsLocal) Abort() {
	fl.mu.Lock()
	fl.ended = true
	fl.mu.Unlock()
	fl.Drop()
}
