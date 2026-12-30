package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// rilis.json di folder -dist = satu berkas untuk halaman unduhan: versi terbaru, berkas yang bisa diunduh, dan catatan
// perubahannya. Halaman di situs mana pun boleh membacanya (lihat distStore.serve), jadi situs itu tidak perlu diubah
// tiap ada rilis, juga tidak saat nama berkasnya berubah. Aplikasi sendiri tetap memakai latest.txt yang bertanda tangan.
const distPage = "rilis.json"

// releaseNote = satu versi di catatan-rilis.json (akar repo). Versi terbaru di urutan pertama.
type releaseNote struct {
	Version string   `json:"version"`
	Date    string   `json:"date"` // 2026-12-24
	ID      []string `json:"id"`   // yang berubah, satu kalimat per butir
	EN      []string `json:"en"`
}

type releaseFile struct {
	Kind   string `json:"kind"` // windows-installer, windows-portable, linux-amd64, linux-arm64, linux-arm
	File   string `json:"file"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type releasePage struct {
	Name    string        `json:"name"`
	Version string        `json:"version"`
	Date    string        `json:"date,omitempty"`
	Files   []releaseFile `json:"files"`
	Notes   []releaseNote `json:"notes"`
}

// readReleaseNotes membaca catatan-rilis.json. Berkas yang tidak ada = belum ada catatan.
func readReleaseNotes(p string) ([]releaseNote, error) {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var notes []releaseNote
	if err := json.Unmarshal(b, &notes); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
	}
	for i, n := range notes {
		if _, ok := versionParts(n.Version); !ok {
			return nil, fmt.Errorf("%s: versi %q harus berupa angka, mis. 1.4.0", filepath.Base(p), n.Version)
		}
		if i > 0 && !newerVersion(notes[i-1].Version, n.Version) {
			return nil, fmt.Errorf("%s: %s harus di atas %s (versi terbaru di urutan pertama)", filepath.Base(p), n.Version, notes[i-1].Version)
		}
	}
	return notes, nil
}

// buildReleasePage menyusun rilis.json. files: "jenis=berkas"; base = alamat folder unduhan dari luar.
func buildReleasePage(version, base, notesFile string, files []string) (*releasePage, error) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if _, ok := versionParts(version); !ok {
		return nil, errors.New("versi harus berupa angka, mis. 1.4.0")
	}
	all, err := readReleaseNotes(notesFile)
	if err != nil {
		return nil, err
	}
	p := &releasePage{Name: appName, Version: version, Files: []releaseFile{}, Notes: []releaseNote{}}
	for _, n := range all {
		if newerVersion(n.Version, version) {
			continue // belum terbit
		}
		if !newerVersion(version, n.Version) {
			p.Date = n.Date
		}
		p.Notes = append(p.Notes, n)
	}
	for _, f := range files {
		kind, path, ok := strings.Cut(f, "=")
		if !ok || kind == "" || path == "" {
			return nil, fmt.Errorf("%q: tulis jenis=berkas", f)
		}
		size, sum, err := fileSum(path)
		if err != nil {
			return nil, err
		}
		name := filepath.Base(path)
		p.Files = append(p.Files, releaseFile{Kind: kind, File: name, URL: strings.TrimSuffix(base, "/") + "/" + name, Size: size, SHA256: sum})
	}
	return p, nil
}

func fileSum(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
