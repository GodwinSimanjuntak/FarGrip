package main

// API file lokal untuk jendela Transfer file (panel "PC ini" di jendela sesi aplikasi). Selain syarat LocalOnly
// (loopback, Host loopback, X-BD), setiap permintaan wajib membawa token acak milik proses aplikasi ini
// (X-BD-Token) yang hanya diberikan ke jendela aplikasinya sendiri: program lain atau pengguna Windows lain di PC
// ini tidak bisa membaca / menulis file lewat API ini. Tulis: file baru di folder yang dipilih, tidak pernah
// menimpa, tidak keluar dari folder itu, diberi tanda "dari internet" seperti unduhan browser (createUnique di fsops.go).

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
)

const fsChunkMax = 8 << 20 // potongan baca / tulis terbesar

// fsWrite = satu file yang sedang diunduh dari PC remote ke PC ini. mu dipegang selama disk-nya bekerja, jadi disk yang macet
// hanya menahan unduhannya sendiri.
type fsWrite struct {
	mu        sync.Mutex
	*incoming           // nil: belum dibuat, sudah disimpan, atau sudah dibuang
	last      time.Time // potongan terakhir datang
}

type fsLocal struct {
	token string
	mu    sync.Mutex // menjaga w dan ended; tidak pernah dipegang selama disk bekerja
	w     map[string]*fsWrite
	ended bool // aplikasi sedang keluar: tidak ada file baru
}

func newFsLocal(token string) *fsLocal { return &fsLocal{token: token, w: map[string]*fsWrite{}} }

func (fl *fsLocal) guard(f http.HandlerFunc) http.HandlerFunc {
	return LocalOnly(func(w http.ResponseWriter, r *http.Request) {
		if t := r.Header.Get("X-BD-Token"); fl.token == "" || subtle.ConstantTimeCompare([]byte(t), []byte(fl.token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		f(w, r)
	})
}

// routes mendaftarkan semua endpoint /api/local/fs/*; unduhan yang ditinggal (jendela ditutup) dibersihkan.
func (fl *fsLocal) routes(handle func(string, http.HandlerFunc)) {
	handle("/api/local/fs/ls", fl.guard(fl.ls))
	handle("/api/local/fs/walk", fl.guard(fl.walk))
	handle("/api/local/fs/read", fl.guard(fl.read))
	handle("/api/local/fs/open", fl.guard(fl.open))
	handle("/api/local/fs/chunk", fl.guard(fl.chunk))
	handle("/api/local/fs/close", fl.guard(fl.close))
	handle("/api/local/fs/mkdir", fl.guard(fl.mkdir))
	go func() {
		for range time.Tick(time.Minute) {
			fl.sweep(10 * time.Minute)
		}
	}()
}

func fsFail(w http.ResponseWriter, msg string) { writeJSON(w, map[string]any{"err": msg}) }

// ls: isi folder ?path= (kosong = drive & folder umum), bentuknya sama dengan jawaban "ls" host.
func (fl *fsLocal) ls(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		writeJSON(w, map[string]any{"path": "", "roots": fsRoots()})
		return
	}
	dir, err := absDir(p)
	if err != nil {
		writeJSON(w, map[string]any{"path": p, "err": err.Error()})
		return
	}
	ents, more, err := listDir(dir)
	if err != nil {
		writeJSON(w, map[string]any{"path": dir, "err": fsErrText(err)})
		return
	}
	writeJSON(w, map[string]any{"path": dir, "parent": fsParent(dir), "entries": ents, "more": more})
}

// walk: isi folder ?path= beserta subfolder (folder dikirim utuh).
func (fl *fsLocal) walk(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" || !filepath.IsAbs(p) {
		fsFail(w, "folder tidak valid")
		return
	}
	files, size, skipped, err := walkFiles(filepath.Clean(p))
	if err != nil {
		fsFail(w, fsErrText(err))
		return
	}
	writeJSON(w, map[string]any{"files": files, "size": size, "skipped": skipped})
}

// read: isi file ?path= mulai ?off= sepanjang ?len= (paling banyak fsChunkMax), untuk dikirim ke PC remote.
func (fl *fsLocal) read(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, fsErrText(err), http.StatusNotFound)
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

// open: POST {dir, rel, size} = mulai menulis file baru dir/rel (subfolder dibuat, nama yang sudah ada diberi
// " (1)"). Jawaban {id, path}; isinya dikirim lewat chunk lalu ditutup dengan close.
func (fl *fsLocal) open(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dir  string `json:"dir"`
		Rel  string `json:"rel"`
		Size int64  `json:"size"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil || in.Size < 0 {
		fsFail(w, "permintaan tidak valid")
		return
	}
	dir, err := absDir(in.Dir)
	if err != nil {
		fsFail(w, err.Error())
		return
	}
	if free := freeSpace(dir); free >= 0 && in.Size > free-(512<<20) { // sisakan 512 MB
		fsFail(w, "ruang disk PC ini tidak cukup")
		return
	}
	// didaftarkan sebelum file-nya dibuat: abort yang datang di tengahnya menunggu, lalu membuangnya
	id, fw := randHex(12), &fsWrite{last: time.Now()}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fl.mu.Lock()
	ended := fl.ended
	if !ended {
		fl.w[id] = fw
	}
	fl.mu.Unlock()
	if ended {
		fsFail(w, "FarGrip sedang ditutup")
		return
	}
	if fw.incoming, err = createUnique(dir, in.Rel, in.Size); err != nil {
		fl.forget(id)
		fsFail(w, fsErrText(err))
		return
	}
	writeJSON(w, map[string]any{"id": id, "path": fw.path})
}

// chunk: POST ?id= dengan isi berikutnya (paling banyak fsChunkMax). Lebih dari ukuran yang diumumkan = batal.
func (fl *fsLocal) chunk(w http.ResponseWriter, r *http.Request) {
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
	if err := fw.write(b); err != nil {
		fl.end(id, fw, false)
		fsFail(w, err.Error())
		return
	}
	fw.last = time.Now()
	writeJSON(w, map[string]any{"got": fw.got})
}

// close: POST {id, ok}. ok dan ukurannya pas = file disimpan (diberi tanda "dari internet"); selain itu dihapus.
func (fl *fsLocal) close(w http.ResponseWriter, r *http.Request) {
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
	path := fw.path
	if !fl.end(in.ID, fw, in.OK) {
		writeJSON(w, map[string]any{"removed": true})
		return
	}
	writeJSON(w, map[string]any{"path": path})
}

// mkdir: POST {dir, rel} = folder baru di dalam dir.
func (fl *fsLocal) mkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dir string `json:"dir"`
		Rel string `json:"rel"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil {
		fsFail(w, "permintaan tidak valid")
		return
	}
	dir, err := absDir(in.Dir)
	if err != nil {
		fsFail(w, err.Error())
		return
	}
	p, err := makeFolder(dir, in.Rel)
	if err != nil {
		fsFail(w, fsErrText(err))
		return
	}
	writeJSON(w, map[string]any{"path": p})
}

// hold memegang unduhan id sampai pemanggilnya melepas fw.mu; nil bila tidak ada, atau sudah selesai selagi ditunggu.
func (fl *fsLocal) hold(id string) *fsWrite {
	fl.mu.Lock()
	fw := fl.w[id]
	fl.mu.Unlock()
	if fw == nil {
		return nil
	}
	fw.mu.Lock()
	if fw.incoming == nil {
		fw.mu.Unlock()
		return nil
	}
	return fw
}

// end menyimpan atau membuang unduhan yang sedang dipegang (incoming.close).
func (fl *fsLocal) end(id string, fw *fsWrite, keep bool) (saved bool) {
	saved = fw.close(keep)
	fw.incoming = nil
	fl.forget(id)
	return saved
}

func (fl *fsLocal) forget(id string) {
	fl.mu.Lock()
	delete(fl.w, id)
	fl.mu.Unlock()
}

// sweep membuang unduhan yang ditinggal: tidak bergerak lebih dari age (jendela sesi ditutup / putus di tengah). Yang disk-nya sedang
// bekerja tidak ditinggal, jadi dilewati. Pembersihan berkala tidak menunggu hasilnya (gone): disk yang macet tidak boleh menahan
// pembersihan disk lain.
func (fl *fsLocal) sweep(age time.Duration) (gone *sync.WaitGroup) {
	gone = new(sync.WaitGroup)
	fl.mu.Lock()
	defer fl.mu.Unlock()
	for id, fw := range fl.w {
		if !fw.mu.TryLock() {
			continue
		}
		if fw.incoming == nil || time.Since(fw.last) <= age {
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

// drop membuang semua unduhan, juga yang disk-nya masih bekerja: yang itu ditunggu. Semuanya bersamaan, supaya disk yang macet tidak
// menahan yang lain.
func (fl *fsLocal) drop() {
	var wg sync.WaitGroup
	fl.mu.Lock()
	for id := range fl.w {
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

// abort dipanggil saat aplikasi keluar.
func (fl *fsLocal) abort() {
	fl.mu.Lock()
	fl.ended = true
	fl.mu.Unlock()
	fl.drop()
}
