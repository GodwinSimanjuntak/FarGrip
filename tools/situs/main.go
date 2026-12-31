// Mencetak halaman hub persis seperti yang disajikan servernya, untuk tes tampilan: halaman umumnya disusun kode Go (internal/hub/halaman.go),
// jadi berkas di web/ saja belum sama dengan yang dibuka pengunjung.
//
//	go run ./tools/situs / /id/ /login ...    JSON: {alamat: {status, headers, body}}
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"fargrip/internal/hub"
)

type page struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

func main() {
	dir, err := os.MkdirTemp("", "fargrip-situs-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	h := hub.NewHub(nil)
	h.Site = "https://desk.contoh.id"
	if err := h.EnableAccounts(filepath.Join(dir, "akun.json"), nil); err != nil {
		log.Fatal(err)
	}
	out := map[string]page{}
	for _, path := range os.Args[1:] {
		w := httptest.NewRecorder()
		h.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		p := page{Status: w.Code, Headers: map[string]string{}, Body: w.Body.String()}
		for k := range w.Header() {
			p.Headers[k] = w.Header().Get(k)
		}
		out[path] = p
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		log.Fatal(err)
	}
}
