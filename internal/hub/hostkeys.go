package hub

// Kepemilikan ID host di hub: ID pertama kali didaftarkan dengan sebuah key, dan sejak itu hanya key yang sama
// yang boleh memakai ID tersebut. Di mode server data ini disimpan ke berkas, supaya setelah hub dimulai ulang
// orang lain tidak bisa "menyerobot" ID host yang sedang offline lalu menerima password dari client.

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"fargrip/internal/common"
)

const (
	hostKeyTTL = 400 * 24 * time.Hour // ID yang tidak terlihat selama ini boleh dipakai lagi
	maxHostIDs = 1_000_000
	// newKeyTTL: ID yang baru diklaim dan belum pernah bertahan online (hostConfirmAfter) hanya dipegang selama
	// ini, supaya klaim asal-asalan tidak memenuhi penyimpanan atau menahan ID selama 400 hari.
	newKeyTTL = 24 * time.Hour
)

type hostKey struct {
	Hash string `json:"hash"`          // SHA-256 key host (key aslinya tidak disimpan)
	Last int64  `json:"last"`          // terakhir terlihat (unix detik)
	New  bool   `json:"new,omitempty"` // klaim belum dikonfirmasi (host belum pernah bertahan online); data lama = terkonfirmasi
}

type hostKeyStore struct {
	mu     sync.Mutex
	path   string             // kosong = hanya di memori (hub lokal di PC)
	Hosts  map[string]hostKey `json:"hosts"`
	dirty  bool
	saving sync.Mutex // satu penulis berkas; dikunci sebelum mu
}

func newHostKeys() *hostKeyStore { return &hostKeyStore{Hosts: map[string]hostKey{}} }

// OpenHostKeys memuat berkas kepemilikan ID dan menyimpannya berkala (tiap 30 detik bila berubah).
func OpenHostKeys(path string) (*hostKeyStore, error) {
	s := newHostKeys()
	s.path = path
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, s); err != nil {
			return nil, err
		}
		if s.Hosts == nil {
			s.Hosts = map[string]hostKey{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	s.prune(time.Now())
	go func() {
		pruned := time.Now()
		for now := range time.Tick(30 * time.Second) {
			if now.Sub(pruned) >= time.Hour {
				pruned = now
				s.prune(now)
			}
			s.Flush()
		}
	}()
	return s, nil
}

func keyHash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// claim: true bila id belum dimiliki (lalu dicatat milik key ini) atau memang milik key ini.
// full=true bila penyimpanan sudah penuh dan id baru ditolak.
func (s *hostKeyStore) claim(id, key string) (ok, full bool) {
	h := keyHash(key)
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, exists := s.Hosts[id]; exists {
		if subtle.ConstantTimeCompare([]byte(k.Hash), []byte(h)) == 1 {
			if now-k.Last > 3600 { // cukup diperbarui sesekali
				k.Last = now
				s.Hosts[id] = k
				s.dirty = true
			}
			return true, false
		}
		if !k.stale(now) {
			return false, false
		}
		// klaim lama yang tidak pernah dikonfirmasi sudah kedaluwarsa: ID boleh dipakai key lain
	} else if len(s.Hosts) >= maxHostIDs {
		return false, true
	}
	s.Hosts[id] = hostKey{Hash: h, Last: now, New: true}
	s.dirty = true
	return true, false
}

// stale: klaim yang tidak pernah dikonfirmasi dan sudah lewat waktunya.
func (k hostKey) stale(now int64) bool { return k.New && now-k.Last > int64(newKeyTTL/time.Second) }

// owned: true bila id sudah dimiliki key lain atau key ini. Yang belum, atau klaimnya sudah lewat waktunya, dihitung klaim baru
// oleh pembatas di serveHost.
func (s *hostKeyStore) owned(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.Hosts[id]
	return ok && !k.stale(time.Now().Unix())
}

// confirm menandai klaim id sebagai sah: host-nya bertahan online cukup lama.
func (s *hostKeyStore) confirm(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, ok := s.Hosts[id]; ok && k.New {
		k.New = false
		s.Hosts[id] = k
		s.dirty = true
	}
}

// prune membuang klaim yang tidak pernah dikonfirmasi dan ID yang sudah sangat lama tidak terlihat, tiap jam: klaim karangan
// paling banyak claimDay sehari, jadi tidak pernah menumpuk sampai penuh (KAM-24).
func (s *hostKeyStore) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := now.Add(-hostKeyTTL).Unix()
	for id, k := range s.Hosts {
		if k.stale(now.Unix()) || k.Last < cut {
			delete(s.Hosts, id)
			s.dirty = true
		}
	}
}

// Flush menulis berkasnya bila ada yang berubah. mu tidak dipegang selama menulis: PC yang mendaftar tidak menunggu disk.
func (s *hostKeyStore) Flush() {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	if s.path == "" || !s.dirty {
		s.mu.Unlock()
		return
	}
	b, err := json.Marshal(s)
	s.dirty = false
	s.mu.Unlock()
	if err == nil {
		os.MkdirAll(filepath.Dir(s.path), 0o700)
		err = common.WriteFileAtomic(s.path, b)
	}
	if err != nil {
		log.Printf("[hub] gagal simpan kepemilikan ID: %v", err)
		s.mu.Lock()
		s.dirty = true // dicoba lagi di giliran berikutnya
		s.mu.Unlock()
	}
}
