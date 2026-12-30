package main

// Distribusi update dari hub sendiri (opsi -dist): folder berisi FarGrip-<versi>.exe, installer, dan latest.txt
// (spec rilis bertanda tangan, ditulis build.sh lewat BD_PUBLISH_DIR). /dl/<berkas> menyajikan berkasnya, dan
// /api/version mengumumkan isi latest.txt, yang dibaca ulang setiap kali berkasnya berubah: rilis baru tidak perlu
// me-restart hub.

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// distNameRe = nama berkas yang boleh diunduh: satu nama tanpa folder, tidak diawali titik.
var distNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type distStore struct {
	dir string

	mu   sync.Mutex
	mod  time.Time
	size int64
	rel  *releaseInfo
}

// latest = rilis di latest.txt; nil bila tidak ada atau tidak valid (yang tidak valid tidak diumumkan).
func (d *distStore) latest() *releaseInfo {
	p := filepath.Join(d.dir, "latest.txt")
	st, err := os.Stat(p)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.rel, d.mod, d.size = nil, time.Time{}, 0
		return nil
	}
	if st.ModTime().Equal(d.mod) && st.Size() == d.size {
		return d.rel
	}
	d.mod, d.size, d.rel = st.ModTime(), st.Size(), nil
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	rel, err := parseRelease(string(b))
	if err != nil {
		log.Printf("[hub] %s tidak valid, tidak diumumkan: %v", p, err)
		return nil
	}
	if rel != nil {
		log.Printf("[hub] rilis terbaru diumumkan: %s", rel.Version)
	}
	d.rel = rel
	return rel
}

// serve menyajikan /dl/<berkas> dari folder dist. Tanpa daftar isi folder dan tanpa subfolder.
func (d *distStore) serve(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/dl/")
	if !distNameRe.MatchString(name) || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(d.dir, name)
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	if strings.HasSuffix(name, ".apk") { // tidak bergantung pada daftar jenis berkas mesinnya: tanpa itu APK dikira zip
		w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	}
	if name == distPage { // dibaca halaman unduhan di situs lain, seperti /api/version
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	http.ServeFile(w, r, p)
}
