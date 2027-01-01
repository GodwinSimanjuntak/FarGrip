#!/usr/bin/env bash
# Build rilis FarGrip di Linux (mis. server build): exe Windows, program Linux (hub dan penjaga), dan installer Windows.
#
#   VERSION=1.2.0 ./build.sh
#
# Variabel opsional (sama dengan build.ps1):
#   BD_DEFAULT_HUB     hub bawaan, mis. https://desk.domainmu.com
#   BD_FFMPEG_SHA256   sha256 zip ffmpeg versi patokan
#   BD_RELEASE_PUBKEY  kunci publik rilis (dari: fargrip-linux release keygen). Tanpa ini, FarGrip yang
#                      dipasang lewat installer tidak bisa update otomatis (layanan SYSTEM hanya memasang rilis
#                      bertanda tangan).
#   BD_RELEASE_KEY + BD_RELEASE_URL
#                      berkas kunci privat rilis dan alamat unduhan FarGrip.exe: mencetak isi flag -latest hub
#   BD_PUBLISH_DIR + BD_PUBLISH_URL (dengan BD_RELEASE_KEY dan BD_RELEASE_PUBKEY)
#                      terbitkan rilis ke folder -dist hub: FarGrip-<versi>.exe dan installer-nya disalin ke sana,
#                      lalu latest.txt bertanda tangan ditulis. Hub langsung mengumumkannya (tanpa restart) dan
#                      aplikasi memberi tahu "Update tersedia". BD_PUBLISH_URL = alamat folder itu dari luar,
#                      mis. https://desk.domainmu.com/dl (https: unduhan pertama tidak bertanda tangan)
#                      Program Linux ikut disalin untuk penjaga (Raspberry Pi, NAS, router); pembaruannya manual.
#                      rilis.json untuk halaman unduhan ikut ditulis, dengan catatan dari catatan-rilis.json.
#
# Hasil di dist/:
#   FarGrip.exe                 exe ringan (±15 MB): isi installer dan paket update otomatis
#   FarGrip-portable.exe        satu file berisi ffmpeg (±52 MB), tanpa installer; ffmpeg dibongkar sekali di PC itu
#   FarGrip-Setup-<versi>.exe   installer berisi ffmpeg (butuh makensis: apt install nsis)
#   fargrip-linux               hub, dan penjaga di Linux x86-64
#   fargrip-linux-arm64, fargrip-linux-arm   program yang sama untuk ARM 64-bit dan 32-bit
#   SHA256SUMS
# ffmpeg = zip versi patokan (ffmpegPinnedVersion), dicek SHA-256 dan disimpan di cache. BD_NO_FFMPEG=1: tanpa ffmpeg
# (tanpa exe portable; installer mengunduhnya saat dipasang, seperti dulu).
# Kamera virtual OBS (DLL-nya saja, ±0,8 MB) dari zip resmi OBS Studio versi patokan (obsCamVersion di camsetup.go, ±235 MB) ikut di
# dalam kedua exe Windows. BD_NO_CAMERA=1: tanpa itu.
# Driver layar virtual (Virtual Display Driver, ±0,2 MB) dari rilis resminya (vddVersion di virtscreen.go) juga. BD_NO_VIRT=1: tanpa itu.
# Perekam layar sendiri (perekam/) juga. BD_NO_PEREKAM=1: tanpa itu, layarnya direkam ffmpeg.
# BD_PREPARE_ONLY=1: hanya siapkan ffmpeg.exe (dist/ffmpeg), kamera virtualnya (internal/lend/kameraembed), dan layar virtualnya (internal/privacy/layarembed), untuk
# tes di Windows.
set -euo pipefail
cd "$(dirname "$0")"

VERSION="${VERSION:-${BD_VERSION:-}}"
if [[ ! "$VERSION" =~ ^[0-9]+(\.[0-9]+){1,3}$ ]]; then
  echo "Isi VERSION berupa angka, mis. VERSION=1.2.0 ./build.sh (build tanpa versi = \"dev\", tidak ikut update otomatis)" >&2
  exit 1
fi
X="-X fargrip/internal/common.Version=$VERSION"
if [[ -n "${BD_DEFAULT_HUB:-}" ]]; then X+=" -X fargrip/internal/common.DefaultHub=$BD_DEFAULT_HUB"; fi
if [[ -n "${BD_FFMPEG_SHA256:-}" ]]; then X+=" -X fargrip/internal/media.ffmpegZipSHA256=$BD_FFMPEG_SHA256"; fi
if [[ -n "${BD_RELEASE_PUBKEY:-}" ]]; then
  if [[ ! "$BD_RELEASE_PUBKEY" =~ ^[0-9a-f]{64}$ ]]; then echo "BD_RELEASE_PUBKEY harus 64 karakter hex" >&2; exit 1; fi
  X+=" -X fargrip/internal/release.ReleasePubKey=$BD_RELEASE_PUBKEY"
else
  echo "PERINGATAN: BD_RELEASE_PUBKEY kosong, jadi FarGrip yang dipasang lewat installer tidak bisa update otomatis." >&2
fi

# unduh <nama di cache> <alamat> <sha256>: sekali saja, dan hanya yang hash-nya cocok; letaknya di $zip
unduh() {
  local cache="${XDG_CACHE_HOME:-$HOME/.cache}/fargrip" got
  zip="$cache/$1"
  mkdir -p "$cache"
  if [[ ! -f "$zip" || "$(sha256sum "$zip" | cut -d' ' -f1)" != "$3" ]]; then
    echo "Mengunduh $1…"
    curl -fSL --retry 3 -o "$zip.part" "$2"
    mv -f "$zip.part" "$zip"
  fi
  got=$(sha256sum "$zip" | cut -d' ' -f1)
  if [[ "$got" != "$3" ]]; then
    echo "$1 tidak cocok (sha256 $got, harusnya $3). Berhenti." >&2
    exit 1
  fi
}
# ambil <nama di dalam $zip> <tujuan>
ambil() {
  if command -v unzip >/dev/null 2>&1; then
    unzip -p "$zip" "$1" > "$2"
  else
    python3 -I -c 'import sys, zipfile; open(sys.argv[3], "wb").write(zipfile.ZipFile(sys.argv[1]).read(sys.argv[2]))' "$zip" "$1" "$2"
  fi
  if [[ ! -s "$2" ]]; then
    echo "$1 tidak bisa diambil dari $zip" >&2
    exit 1
  fi
}

# Kamera virtual OBS untuk "FarGrip.exe setup kamera" (camsetup.go): DLL-nya tidak diubah; lisensi dan alamat kode sumbernya ikut.
CAM=""
CAMDIR=internal/lend/kameraembed
rm -rf "$CAMDIR"
if [[ -z "${BD_NO_CAMERA:-}" ]]; then
  OBS_VERSION=$(sed -n 's/^const ObsCamVersion = "\([^"]*\)".*$/\1/p' internal/lend/camsetup.go)
  case "$OBS_VERSION" in
    33.0.3) want=18a68c325adbda6f6082d5281021a8d1e35a6432842800618e8690b71925c107 ;;
    *) want="${OBS_ZIP_SHA256:-}" ;;
  esac
  if [[ -z "$want" ]]; then
    echo "Isi OBS_ZIP_SHA256 untuk zip OBS Studio $OBS_VERSION (atau BD_NO_CAMERA=1)" >&2
    exit 1
  fi
  unduh "obs-studio-$OBS_VERSION.zip" \
    "https://github.com/obsproject/obs-studio/releases/download/$OBS_VERSION/OBS-Studio-$OBS_VERSION-Windows-x64.zip" "$want"
  mkdir -p "$CAMDIR"
  for f in obs-virtualcam-module64.dll obs-virtualcam-module32.dll placeholder.png; do ambil "core/win-dshow/data/$f" "$CAMDIR/$f"; done
  ambil data/obs-studio/license/gplv2.txt "$CAMDIR/obs-LICENSE.txt"
  cat > "$CAMDIR/obs-SUMBER.txt" <<TXT
obs-virtualcam-module64.dll, obs-virtualcam-module32.dll, dan placeholder.png berasal dari OBS Studio $OBS_VERSION dan tidak diubah.
Kode sumbernya: https://github.com/obsproject/obs-studio/tree/$OBS_VERSION
Lisensinya GNU GPL versi 2: obs-LICENSE.txt

obs-virtualcam-module64.dll, obs-virtualcam-module32.dll and placeholder.png come from OBS Studio $OBS_VERSION, unmodified.
Source code: https://github.com/obsproject/obs-studio/tree/$OBS_VERSION
Licence: GNU GPL version 2, see obs-LICENSE.txt
TXT
  CAM=1
fi

# Layar virtual untuk "Matikan layar" (virtscreen.go): drivernya tidak diubah, dan tanda tangannya ada di MttVDD.cat.
VIRT=""
VIRTDIR=internal/privacy/layarembed
rm -rf "$VIRTDIR"
if [[ -z "${BD_NO_VIRT:-}" ]]; then
  VDD_VERSION=$(sed -n 's/^\tvddVersion = "\([^"]*\)".*$/\1/p' internal/privacy/virtscreen.go)
  case "$VDD_VERSION" in
    26.12.3) want=9238068c6288e05445381e7bfb111d71e1a554d44f5f9293d5156d181c83c066 ;;
    *) want="${VDD_ZIP_SHA256:-}" ;;
  esac
  if [[ -z "$want" ]]; then
    echo "Isi VDD_ZIP_SHA256 untuk zip Virtual Display Driver $VDD_VERSION (atau BD_NO_VIRT=1)" >&2
    exit 1
  fi
  unduh "VirtualDisplayDriver-$VDD_VERSION-x64.zip" \
    "https://github.com/VirtualDrivers/Virtual-Display-Driver/releases/download/$VDD_VERSION/VirtualDisplayDriver-x64.Driver.Only.zip" "$want"
  mkdir -p "$VIRTDIR"
  for f in MttVDD.inf MttVDD.cat MttVDD.dll; do ambil "$f" "$VIRTDIR/$f"; done
  cp lisensi/MttVDD.txt "$VIRTDIR/MttVDD-LICENSE.txt"
  cat > "$VIRTDIR/MttVDD-SUMBER.txt" <<TXT
MttVDD.inf, MttVDD.cat, dan MttVDD.dll berasal dari Virtual Display Driver $VDD_VERSION dan tidak diubah.
Kode sumbernya: https://github.com/VirtualDrivers/Virtual-Display-Driver/tree/$VDD_VERSION
Lisensinya MIT: MttVDD-LICENSE.txt

MttVDD.inf, MttVDD.cat and MttVDD.dll come from Virtual Display Driver $VDD_VERSION, unmodified.
Source code: https://github.com/VirtualDrivers/Virtual-Display-Driver/tree/$VDD_VERSION
Licence: MIT, see MttVDD-LICENSE.txt
TXT
  VIRT=1
fi

# Perekam layar (perekam/): program kecil dari kode sendiri dan pustaka ffmpeg. Dibangun di mesin yang punya mingw-w64, nasm, dan make; di
# mesin lain cukup salin perekam.exe dan perekam.exe.sumber dari sana ke folder $cache di bawah. Yang dibangun dari kode lain ditolak.
REKAM=""
REKAMDIR=internal/media/perekamembed
rm -rf "$REKAMDIR"
if [[ -z "${BD_NO_PEREKAM:-}" ]]; then
  cache="${XDG_CACHE_HOME:-$HOME/.cache}/fargrip/perekam"
  sumber=$(perekam/bangun.sh sumber)
  if [[ "$(cat "$cache/perekam.exe.sumber" 2>/dev/null)" != "$sumber" ]]; then
    if ! command -v "${AWALAN:-x86_64-w64-mingw32-}g++" >/dev/null 2>&1; then
      echo "Perekam layar untuk kode ini belum ada di $cache. Bangun dengan perekam/bangun.sh di mesin yang punya mingw-w64 (atau BD_NO_PEREKAM=1)" >&2
      exit 1
    fi
    perekam/bangun.sh "$cache"
  fi
  mkdir -p "$REKAMDIR"
  gzip -9 -n -c "$cache/perekam.exe" > "$REKAMDIR/perekam.exe.gz"
  sha256sum "$cache/perekam.exe" | cut -d' ' -f1 > "$REKAMDIR/perekam.exe.sha256"
  REKAM=1
fi
EMBED="${CAM:+kameraembed}"
EMBED+="${VIRT:+${EMBED:+,}layarembed}"
EMBED+="${REKAM:+${EMBED:+,}perekamembed}"

mkdir -p dist
rm -f dist/FarGrip-Setup-*.exe dist/FarGrip-portable.exe
FFDIR=internal/media/ffembed
rm -rf dist/ffmpeg "$FFDIR"
# ffmpeg (komponen video) untuk installer dan exe portable: pasang tanpa unduhan terpisah dan tanpa internet.
HAVE_FF=""
if [[ -z "${BD_NO_FFMPEG:-}" ]]; then
  FFMPEG_VERSION=$(sed -n 's/^var ffmpegPinnedVersion = "\(.*\)"$/\1/p' internal/media/ffmpeg_windows.go)
  want="${FFMPEG_ZIP_SHA256:-$(sed -n 's/^var ffmpegZipSHA256 = "\(.*\)"$/\1/p' internal/media/ffmpeg_windows.go)}"
  if [[ -z "$want" ]]; then
    echo "Isi FFMPEG_ZIP_SHA256 untuk zip ffmpeg $FFMPEG_VERSION (atau BD_NO_FFMPEG=1)" >&2
    exit 1
  fi
  base="ffmpeg-$FFMPEG_VERSION-essentials_build"
  unduh "$base.zip" "https://github.com/GyanD/codexffmpeg/releases/download/$FFMPEG_VERSION/$base.zip" "$want"
  mkdir -p dist/ffmpeg
  ambil "$base/bin/ffmpeg.exe" dist/ffmpeg/ffmpeg.exe
  ambil "$base/LICENSE" dist/ffmpeg/LICENSE.txt
  HAVE_FF=1
fi
if [[ -n "${BD_PREPARE_ONLY:-}" ]]; then exit 0; fi

go run ./tools/licences -cek # teks lisensi di dalam program = yang benar-benar dibawanya
go run github.com/akavel/rsrc@v0.10.2 -ico assets/app.ico -arch amd64 -o rsrc_windows_amd64.syso
GOOS=windows GOARCH=amd64 go build ${EMBED:+-tags $EMBED} -trimpath -ldflags "-H windowsgui -s -w $X" -o dist/FarGrip.exe .
# hub: statis (tanpa glibc), jadi jalan di VPS Linux mana pun, termasuk yang glibc-nya lebih lama dari mesin build
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w $X" -o dist/fargrip-linux .
# penjaga di Raspberry Pi, NAS, dan router. GOARM=5: jalan di semua ARM 32-bit, juga yang tanpa unit pecahan
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w $X" -o dist/fargrip-linux-arm64 .
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=5 go build -trimpath -ldflags "-s -w $X" -o dist/fargrip-linux-arm .
if [[ -n "$HAVE_FF" ]]; then
  # exe portable: ffmpeg.exe (gzip) + SHA-256-nya ditanam lewat build tag ffembed (ffembed_windows.go); di PC
  # pengguna dibongkar sekali ke %LOCALAPPDATA%\FarGrip\ffmpeg dan dicek dulu hash-nya (ffembed.go)
  mkdir -p "$FFDIR"
  gzip -9 -n -c dist/ffmpeg/ffmpeg.exe > "$FFDIR/ffmpeg.exe.gz"
  sha256sum dist/ffmpeg/ffmpeg.exe | cut -d' ' -f1 > "$FFDIR/ffmpeg.exe.sha256"
  GOOS=windows GOARCH=amd64 go build -tags "ffembed${EMBED:+,$EMBED}" -trimpath -ldflags "-H windowsgui -s -w $X" -o dist/FarGrip-portable.exe .
fi

if command -v makensis >/dev/null 2>&1; then
  NSIS_FF=()
  if [[ -n "$HAVE_FF" ]]; then
    NSIS_FF=(-DFFMPEG="$PWD/dist/ffmpeg/ffmpeg.exe" -DFFMPEG_LICENSE="$PWD/dist/ffmpeg/LICENSE.txt" -DFFMPEG_VERSION="$FFMPEG_VERSION")
  fi
  IFS=. read -ra P <<<"$VERSION"
  makensis -V2 -DVERSION="$VERSION" -DVIVERSION="${P[0]}.${P[1]:-0}.${P[2]:-0}.${P[3]:-0}" \
    -DEXE="$PWD/dist/FarGrip.exe" -DOUTDIR="$PWD/dist" ${CAM:+-DCAMERA} "${NSIS_FF[@]}" installer/fargrip.nsi
else
  echo "makensis tidak ada: installer dilewati (apt install nsis)" >&2
fi

(cd dist && sha256sum FarGrip.exe fargrip-linux fargrip-linux-arm64 fargrip-linux-arm $(ls FarGrip-portable.exe FarGrip-Setup-*.exe 2>/dev/null) > SHA256SUMS && cat SHA256SUMS)
# kunci privat harus pasangan kunci publik yang ditanam di exe; kalau tidak, semua update akan ditolak aplikasi
if [[ -n "${BD_RELEASE_KEY:-}" && -n "${BD_RELEASE_PUBKEY:-}" ]]; then
  if [[ "$(./dist/fargrip-linux release pubkey -key "$BD_RELEASE_KEY")" != "$BD_RELEASE_PUBKEY" ]]; then
    echo "BD_RELEASE_KEY bukan pasangan BD_RELEASE_PUBKEY: rilis ini akan ditolak aplikasi. Berhenti." >&2
    exit 1
  fi
fi
if [[ -n "${BD_RELEASE_KEY:-}" && -n "${BD_RELEASE_URL:-}" ]]; then
  echo "Isi -latest untuk hub (atau BD_LATEST):"
  ./dist/fargrip-linux release sign -key "$BD_RELEASE_KEY" -version "$VERSION" -url "$BD_RELEASE_URL" -file dist/FarGrip.exe
fi
if [[ -n "${BD_PUBLISH_DIR:-}" ]]; then
  if [[ -z "${BD_RELEASE_KEY:-}" || -z "${BD_RELEASE_PUBKEY:-}" || -z "${BD_PUBLISH_URL:-}" ]]; then
    echo "BD_PUBLISH_DIR butuh BD_RELEASE_KEY, BD_RELEASE_PUBKEY, dan BD_PUBLISH_URL" >&2
    exit 1
  fi
  if [[ ! -d "$BD_PUBLISH_DIR" ]]; then
    echo "BD_PUBLISH_DIR $BD_PUBLISH_DIR tidak ada" >&2
    exit 1
  fi
  # versi yang tidak lebih baru dari yang sudah diumumkan tidak akan dipasang siapa pun
  cur=""
  if [[ -f "$BD_PUBLISH_DIR/latest.txt" ]]; then
    cur=$(cut -d'|' -f1 "$BD_PUBLISH_DIR/latest.txt" | tr -d '[:space:]')
    if [[ -n "$cur" ]] && ! ./dist/fargrip-linux release newer "$VERSION" "$cur"; then
      echo "Versi $VERSION tidak lebih baru dari rilis yang sudah diumumkan ($cur). Naikkan VERSION." >&2
      exit 1
    fi
  fi
  exe="FarGrip-$VERSION.exe"
  install -m 644 dist/FarGrip.exe "$BD_PUBLISH_DIR/$exe"
  if [[ -f "dist/FarGrip-Setup-$VERSION.exe" ]]; then
    install -m 644 "dist/FarGrip-Setup-$VERSION.exe" "$BD_PUBLISH_DIR/"
    install -m 644 "dist/FarGrip-Setup-$VERSION.exe" "$BD_PUBLISH_DIR/FarGrip-Setup.exe" # selalu yang terbaru, untuk pemasangan baru
  fi
  if [[ -f dist/FarGrip-portable.exe ]]; then # satu file tanpa installer; update otomatisnya tetap FarGrip.exe di atas
    install -m 644 dist/FarGrip-portable.exe "$BD_PUBLISH_DIR/FarGrip-$VERSION-portable.exe"
    install -m 644 dist/FarGrip-portable.exe "$BD_PUBLISH_DIR/FarGrip-portable.exe"
  fi
  # penjaga di Linux: selalu yang terbaru, diunduh dan dipasang dengan tangan
  install -m 644 dist/fargrip-linux dist/fargrip-linux-arm64 dist/fargrip-linux-arm "$BD_PUBLISH_DIR/"
  # tautan yang sudah beredar sejak nama lama tetap memberi yang terbaru, bukan BebasDesk terakhir (nama lama)
  for pair in BebasDesk-Setup.exe:FarGrip-Setup.exe BebasDesk-portable.exe:FarGrip-portable.exe bebasdesk-linux:fargrip-linux \
      bebasdesk-linux-arm64:fargrip-linux-arm64 bebasdesk-linux-arm:fargrip-linux-arm; do # nama lama
    if [[ -f "$BD_PUBLISH_DIR/${pair%%:*}" && -f "$BD_PUBLISH_DIR/${pair#*:}" ]]; then
      install -m 644 "$BD_PUBLISH_DIR/${pair#*:}" "$BD_PUBLISH_DIR/${pair%%:*}"
    fi
  done
  umumkan() { # umumkan <berkas> <nomor>: tulis pengumuman bertanda tangan untuk exe ini
    local spec
    spec=$(./dist/fargrip-linux release sign -key "$BD_RELEASE_KEY" -version "$2" -url "${BD_PUBLISH_URL%/}/$exe" -file dist/FarGrip.exe)
    printf '%s\n' "$spec" > "$BD_PUBLISH_DIR/$1.tmp"
    chmod 644 "$BD_PUBLISH_DIR/$1.tmp"
    mv -f "$BD_PUBLISH_DIR/$1.tmp" "$BD_PUBLISH_DIR/$1"
  }
  # Hub yang pernah menerbitkan 2.0.x: aplikasi bernomor itu hanya memasang yang angkanya lebih tinggi, jadi rilis yang sama juga
  # diumumkan kepadanya sebagai OldApps (release.go). Aplikasi yang lebih baru membaca latest.txt.
  if [[ "$cur" == 2.0.* || -f "$BD_PUBLISH_DIR/latest-2.0.txt" ]]; then
    umumkan latest-2.0.txt "$(sed -n 's/^const OldApps = "\([^"]*\)"$/\1/p' internal/release/release.go)"
  fi
  umumkan latest.txt "$VERSION"
  # halaman unduhan: versi, berkas, dan catatan perubahan dalam satu berkas (releasepage.go)
  page=()
  if [[ -f "$BD_PUBLISH_DIR/FarGrip-Setup-$VERSION.exe" ]]; then page+=("windows-installer=$BD_PUBLISH_DIR/FarGrip-Setup-$VERSION.exe"); fi
  if [[ -f "$BD_PUBLISH_DIR/FarGrip-$VERSION-portable.exe" ]]; then page+=("windows-portable=$BD_PUBLISH_DIR/FarGrip-$VERSION-portable.exe"); fi
  page+=("linux-amd64=$BD_PUBLISH_DIR/fargrip-linux" "linux-arm64=$BD_PUBLISH_DIR/fargrip-linux-arm64" "linux-arm=$BD_PUBLISH_DIR/fargrip-linux-arm")
  ./dist/fargrip-linux release page -version "$VERSION" -url "$BD_PUBLISH_URL" -notes catatan-rilis.json "${page[@]}" > "$BD_PUBLISH_DIR/rilis.json.tmp"
  chmod 644 "$BD_PUBLISH_DIR/rilis.json.tmp"
  mv -f "$BD_PUBLISH_DIR/rilis.json.tmp" "$BD_PUBLISH_DIR/rilis.json"
  echo "Rilis $VERSION terbit: ${BD_PUBLISH_URL%/}/$exe"
  echo "Aplikasi memberi tahu \"Update tersedia\" saat cek berikutnya (2 menit setelah dibuka, lalu tiap 6 jam)."
fi
