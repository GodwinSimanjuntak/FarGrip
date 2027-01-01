// Menulis web/lisensi.txt: lisensi FarGrip dan lisensi semua yang dibawanya. Berkas itu ikut di dalam tiap program FarGrip dan
// tampil di jendela Tentang dan di halaman /license, jadi syarat "teks lisensinya ikut dibagikan" terpenuhi di semua salinan, juga
// PC yang diperbarui dari dalam aplikasi (yang diganti di sana hanya FarGrip.exe).
//
//	go run ./tools/licences        tulis ulang; perlu tiap kali go.mod atau versi komponen berubah (lisensi_test.go mengingatkan)
//	go run ./tools/licences -cek   gagal bila berkasnya sudah tidak cocok (build.sh)
//
// Pustaka Go-nya dari "go list", untuk semua program yang dibuat build.sh; yang lain dari daftar di bawah.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const hasil = "web/lisensi.txt"

// bagian = satu lisensi di berkas itu. web/shell.js memecahnya lagi di garis "=" (licParts).
type bagian struct {
	judul string
	jenis string   // nama pendek lisensinya
	ket   string   // asal dan kode sumbernya, bila perlu
	modul []string // pustaka Go yang memakai teks yang persis sama
	teks  string
}

func main() {
	out, err := susun()
	if err == nil && len(os.Args) > 1 && os.Args[1] == "-cek" {
		lama, _ := os.ReadFile(hasil)
		if !bytes.Equal(bytes.ReplaceAll(lama, []byte("\r\n"), []byte("\n")), out) {
			err = errors.New(hasil + " sudah tidak cocok. Jalankan: go run ./tools/licences")
		}
	} else if err == nil {
		err = os.WriteFile(hasil, out, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(1)
	}
}

func susun() ([]byte, error) {
	var gagal error
	baca := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil && gagal == nil {
			gagal = err
		}
		return rapi(string(b))
	}
	// nilai dari kode: satu tempat untuk versi dan alamatnya
	isi := func(file, pola string) string {
		m := regexp.MustCompile(pola).FindStringSubmatch(baca(file))
		if m == nil {
			if gagal == nil {
				gagal = fmt.Errorf("%s: %s tidak ditemukan", file, pola)
			}
			return ""
		}
		return m[1]
	}
	ffmpeg := isi("internal/media/ffmpeg_windows.go", `ffmpegPinnedVersion = "([^"]+)"`)
	obs := isi("internal/lend/camsetup.go", `ObsCamVersion = "([^"]+)"`)
	vdd := isi("internal/privacy/virtscreen.go", `vddVersion = "([^"]+)"`)
	sumber := isi("internal/common/lisensi.go", `SourceURL = "([^"]+)"`)

	semua := []bagian{
		{"FarGrip", "GNU GPL 3", "Copyright (C) 2026 Godwin Nathaniel Simanjuntak (Preman Hosting)\nSource code: " + sumber, nil, baca("LICENSE")},
		{"ffmpeg " + ffmpeg, "GNU GPL 3", "The unmodified \"essentials\" build by gyan.dev. FarGrip runs it as a separate program.\n" +
			"Build, and the list of libraries in it: https://github.com/GyanD/codexffmpeg/releases/tag/" + ffmpeg + "\n" +
			"Source code: https://github.com/FFmpeg/FFmpeg/tree/n" + ffmpeg, nil, baca("lisensi/GPL-3.0.txt")},
		{"FarGrip screen recorder", "GNU GPL 3", "perekam.exe, built from the folder perekam in FarGrip's source code. It contains:\n" +
			"ffmpeg " + isi("perekam/bangun.sh", `FFMPEG=(\S+)`) + " (libavcodec, libavfilter, libswscale, libavutil), GNU GPL 3, with the change in perekam/ddagrab.patch: https://ffmpeg.org\n" +
			"x264, GNU GPL 2 or any later version, commit " + isi("perekam/bangun.sh", `X264=(\S+)`) + ": https://code.videolan.org/videolan/x264\n" +
			"The libraries below, up to nv-codec-headers. Exact versions and checksums: perekam/bangun.sh", nil, baca("lisensi/GPL-3.0.txt")},
		{"Intel Video Processing Library " + isi("perekam/bangun.sh", `VPL=(\S+)`), "MIT", "Source code: https://github.com/intel/libvpl", nil, baca("lisensi/libvpl.txt")},
		{"AMD AMF headers " + isi("perekam/bangun.sh", ` AMF=(\S+)`), "MIT", "Source code: https://github.com/GPUOpen-LibrariesAndSDKs/AMF", nil, baca("lisensi/AMF.txt")},
		{"nv-codec-headers " + isi("perekam/bangun.sh", `NVH=(\S+)`), "MIT", "Source code: https://github.com/FFmpeg/nv-codec-headers", nil, baca("lisensi/nv-codec-headers.txt")},
		{"OBS Virtual Camera " + obs, "GNU GPL 2", "Part of OBS Studio, unmodified: obs-virtualcam-module64.dll, obs-virtualcam-module32.dll and placeholder.png.\n" +
			"Licensed under version 2 or any later version.\nSource code: https://github.com/obsproject/obs-studio/tree/" + obs, nil, baca("lisensi/GPL-2.0.txt")},
		{"Virtual Display Driver " + vdd, "MIT", "Unmodified: MttVDD.inf, MttVDD.cat and MttVDD.dll.\n" +
			"Source code: https://github.com/VirtualDrivers/Virtual-Display-Driver/tree/" + vdd, nil, baca("lisensi/MttVDD.txt")},
		{"xterm.js", "MIT", "", nil, baca("web/vendor/xterm/LICENSE")},
		{"Hanken Grotesk", "SIL OFL 1.1", "", nil, baca("web/hanken-OFL.txt")},
		{"Big Buck Bunny", "CC BY 3.0", "Copyright (C) 2008 Blender Foundation, https://www.bigbuckbunny.org\n" +
			"A short excerpt, cropped and scaled down, plays in the films on the FarGrip website (web/situs).", nil,
			"Licensed under the Creative Commons Attribution 3.0 licence:\nhttps://creativecommons.org/licenses/by/3.0/legalcode\n"},
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, err
	}
	semua = append(semua, bagian{"Go", "BSD", "", nil, baca(filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE"))})
	pustaka, err := modul(baca)
	if err != nil {
		return nil, err
	}
	// teks yang persis sama ditulis sekali, dengan semua yang memakainya; judulnya lalu pemiliknya, mis. github.com/pion
	for _, b := range pustaka {
		i := slices.IndexFunc(semua, func(s bagian) bool { return s.teks == b.teks })
		if i < 0 {
			semua = append(semua, b)
			continue
		}
		if s := &semua[i]; len(s.modul) > 0 && s.judul == s.modul[0] {
			s.judul = path.Dir(strings.Fields(s.judul)[0])
		}
		semua[i].modul = append(semua[i].modul, b.modul...)
	}
	if gagal != nil {
		return nil, gagal
	}

	var o strings.Builder
	o.WriteString(pembuka)
	for _, b := range semua {
		if b.jenis == "" {
			return nil, fmt.Errorf("lisensi %s tidak dikenal: periksa, lalu tambahkan ke jenis()", b.judul)
		}
		garis := strings.Repeat("=", 78)
		fmt.Fprintf(&o, "\n%s\n%s [%s]\n%s\n\n", garis, b.judul, b.jenis, garis)
		if b.ket != "" {
			o.WriteString(b.ket + "\n\n")
		}
		if len(b.modul) > 0 && b.modul[0] != b.judul {
			o.WriteString(strings.Join(b.modul, "\n") + "\n\n")
		}
		o.WriteString(b.teks)
	}
	return []byte(o.String()), nil
}

const pembuka = `FarGrip is free software under the GNU General Public License, version 3.
You may use, study, change and share it. Whoever shares a changed version has to
share its source code under the same licence. It comes without any warranty.

FarGrip adalah perangkat lunak bebas dengan lisensi GNU General Public License
versi 3. Kamu boleh memakai, mempelajari, mengubah, dan membagikannya. Yang
membagikan versi ubahannya wajib menyediakan kode sumbernya dengan lisensi yang
sama. Tanpa jaminan apa pun.

Below: that licence, then the licences of everything FarGrip is shipped with.
Di bawah: lisensi itu, lalu lisensi semua yang dibawa FarGrip.
`

// rapi: akhir baris LF, tanpa BOM, spasi di ujung baris, dan baris kosong di awal dan akhir.
func rapi(s string) string {
	s = strings.ReplaceAll(strings.TrimPrefix(s, "\ufeff"), "\r\n", "\n")
	b := strings.Split(s, "\n")
	for i := range b {
		b[i] = strings.TrimRight(b[i], " \t\f")
	}
	return strings.Trim(strings.Join(b, "\n"), "\n") + "\n"
}

type paket struct {
	Dir    string
	Module *struct {
		Path, Version, Dir string
		Main               bool
	}
}

var berkasLisensi = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice|copyright)(\.(txt|md))?$`)

// modul mengembalikan lisensi pustaka Go di dalam program Windows dan Linux: yang di akar modulnya, dan yang ada di folder paket yang
// dipakai (go-webview2 membawa WebView2Loader.dll milik Microsoft dengan lisensinya sendiri di sana).
func modul(baca func(string) string) ([]bagian, error) {
	berkas := map[string]string{} // alamat berkas lisensi -> nama modulnya
	for _, p := range [][2]string{{"windows", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"linux", "arm"}} {
		cmd := exec.Command("go", "list", "-deps", "-json=Dir,Module", ".")
		cmd.Env = append(os.Environ(), "GOOS="+p[0], "GOARCH="+p[1], "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list %v: %w", p, err)
		}
		for d := json.NewDecoder(bytes.NewReader(b)); ; {
			var k paket
			if err := d.Decode(&k); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if k.Module == nil || k.Module.Main {
				continue
			}
			nama, ada := k.Module.Path+" "+k.Module.Version, false
			akar, _ := os.ReadDir(k.Module.Dir)
			for _, e := range akar {
				if !e.IsDir() && berkasLisensi.MatchString(e.Name()) {
					berkas[filepath.Join(k.Module.Dir, e.Name())], ada = nama, true
				}
			}
			if !ada {
				return nil, fmt.Errorf("%s tidak punya berkas lisensi", nama)
			}
			if k.Dir == k.Module.Dir {
				continue
			}
			filepath.WalkDir(k.Dir, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && berkasLisensi.MatchString(d.Name()) {
					rel, _ := filepath.Rel(k.Module.Dir, filepath.Dir(p))
					berkas[p] = nama + ", " + filepath.ToSlash(rel)
				}
				return nil
			})
		}
	}
	var out []bagian
	for p, nama := range berkas {
		t := baca(p)
		out = append(out, bagian{nama, jenis(t), "", []string{nama}, t})
	}
	slices.SortFunc(out, func(a, b bagian) int { return strings.Compare(a.judul, b.judul) })
	return out, nil
}

// jenis mengenali lisensi dari teksnya; "" = tidak dikenal, dan berkasnya tidak dibuat sebelum orang memeriksanya.
func jenis(t string) string {
	t = strings.ToLower(strings.Join(strings.Fields(t), " "))
	for _, k := range [][2]string{
		{"gnu affero general public license", ""}, {"gnu general public license", ""}, {"gnu lesser general public license", ""}, {"mozilla public license", ""},
		{"apache license version 2.0", "Apache 2.0"},
		{"permission is hereby granted, free of charge", "MIT"},
		{"redistribution and use in source and binary forms", "BSD"},
		{"permission to use, copy, modify, and/or distribute this software for any purpose with or without fee", "ISC"},
	} {
		if strings.Contains(t, k[0]) {
			return k[1]
		}
	}
	return ""
}
