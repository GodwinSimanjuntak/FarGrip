package main

// Kebijakan Ctrl+Alt+Del (SoftwareSASGeneration) dan catatan nilai asalnya. Aturannya di sini supaya dites juga di Linux;
// registry-nya di sas_windows.go.

import (
	"errors"
	"fmt"
	"strings"
)

// sasStore = kebijakan dan catatan nilai asalnya (sasReg di sas_windows.go; tes memakai tiruan).
type sasStore interface {
	policy() (v uint64, set bool, err error) // set = nilainya ada
	setPolicy(v uint32) error
	clearPolicy() error
	orig() (string, error) // "" bila belum ada catatan
	setOrig(s string) error
	clearOrig() error
}

// parseSASOrig mengurai catatan nilai asal: "none" (kebijakannya tadinya tidak ada) atau "0".."3". Selain itu "".
func parseSASOrig(s string) string {
	switch s = strings.TrimSpace(s); s {
	case "none", "0", "1", "2", "3":
		return s
	}
	return ""
}

// allowSAS menyalakan kebijakan supaya layanan boleh mengirim Ctrl+Alt+Del; change = perubahannya, "" bila sudah
// diizinkan. Nilai asalnya dicatat lebih dulu, sekali saja (yang pertama). Bila tidak bisa dicatat, kebijakannya tidak
// diubah: sesudah itu tidak ada lagi yang tahu nilai semulanya.
func allowSAS(s sasStore) (change string, err error) {
	v, set, err := s.policy()
	if err != nil {
		return "", fmt.Errorf("tidak terbaca: %w", err)
	}
	from, to := "none", uint32(1)
	if set && v <= 3 {
		if v&1 != 0 {
			return "", nil
		}
		from, to = fmt.Sprint(v), uint32(v)|1
	}
	rec, err := s.orig()
	if err == nil && parseSASOrig(rec) == "" {
		err = s.setOrig(from)
	}
	if err != nil {
		return "", fmt.Errorf("nilai asalnya tidak bisa dicatat, jadi tidak diubah: %w", err)
	}
	if err := s.setPolicy(to); err != nil {
		return "", fmt.Errorf("tidak bisa diubah: %w", err)
	}
	return fmt.Sprintf("%s -> %d", from, to), nil
}

// restoreSAS mengembalikan kebijakan ke nilai asalnya lalu menghapus catatannya. Catatan yang tidak sah dihapus tanpa
// mengubah kebijakan; bila kebijakannya tidak bisa dikembalikan, catatannya disimpan untuk percobaan berikutnya.
func restoreSAS(s sasStore) error {
	rec, err := s.orig()
	if err != nil || rec == "" {
		return err
	}
	switch o := parseSASOrig(rec); o {
	case "":
	case "none":
		err = s.clearPolicy()
	default:
		err = s.setPolicy(uint32(o[0] - '0'))
	}
	if err != nil {
		return err
	}
	return s.clearOrig()
}

// migrateSAS memindahkan nilai asal dari berkas versi lama (isinya body) ke catatan, kecuali catatannya sudah ada. nil =
// berkas itu tidak diperlukan lagi.
func migrateSAS(s sasStore, body string) error {
	o := parseSASOrig(body)
	if o == "" {
		return errors.New("isinya tidak sah")
	}
	rec, err := s.orig()
	if err == nil && parseSASOrig(rec) == "" {
		err = s.setOrig(o)
	}
	return err
}
