#!/usr/bin/env bash
# Membangun perekam.exe: perekam layar FarGrip (perekam.c) dengan pustaka ffmpeg yang tertanam di dalamnya. Dijalankan di Linux:
#   perekam/bangun.sh [folder kerja]        hasilnya <folder kerja>/perekam.exe, dan perekam.exe.sumber: dari kode mana ia dibangun
#   perekam/bangun.sh sumber                kode sekarang, untuk dibandingkan dengan perekam.exe.sumber (build.sh)
# Perlu: mingw-w64 (gcc dan g++ x86_64, varian posix), nasm, make, pkg-config, curl. Sumber pustakanya versi tetap yang dicek SHA-256-nya.
# Tanpa "make" pustaka lagi bila sudah pernah dibangun di folder kerja yang sama.
set -euo pipefail
cd "$(dirname "$0")"
SINI=$PWD
sumber() { cat bangun.sh ddagrab.patch gerbang.h perekam.h perekam.c perekam.rc | sha256sum | cut -d' ' -f1; }
if [[ ${1:-} == sumber ]]; then sumber; exit; fi
KERJA=${1:-${XDG_CACHE_HOME:-$HOME/.cache}/fargrip/perekam}
mkdir -p "$KERJA"; KERJA=$(cd "$KERJA" && pwd)
AWAL=${AWALAN:-x86_64-w64-mingw32-}
N=${N:-$(nproc)}
A=$KERJA/pasang

FFMPEG=8.1.2 VPL=2.18.0 NVH=13.0.19.1 AMF=1.5.3 X264=b35605ace3ddf7c1a5d67a2eb553f034aef41d55

ambil() { # <berkas> <alamat> <sha256>
  local f=$KERJA/sumber/$1
  mkdir -p "$KERJA/sumber"
  if [[ ! -f $f || $(sha256sum "$f" | cut -d' ' -f1) != "$3" ]]; then
    curl -fSL --retry 3 -o "$f.part" "$2"
    mv -f "$f.part" "$f"
  fi
  [[ $(sha256sum "$f" | cut -d' ' -f1) == "$3" ]] || { echo "$1 tidak cocok dengan SHA-256-nya. Berhenti." >&2; exit 1; }
  tar -xf "$f" -C "$KERJA/sumber"
}

if [[ ! -f $A/lib/libavcodec.a || $(cat "$A/tambalan.sha256" 2>/dev/null) != "$(cat ddagrab.patch perekam.h gerbang.h | sha256sum)" ]]; then
  ambil "ffmpeg-$FFMPEG.tar.xz" "https://ffmpeg.org/releases/ffmpeg-$FFMPEG.tar.xz" 464beb5e7bf0c311e68b45ae2f04e9cc2af88851abb4082231742a74d97b524c
  mkdir -p "$A/lib/pkgconfig" "$A/include"

  if [[ ! -f $A/lib/libvpl.a ]]; then # penghubung ke encoder Intel (Quick Sync)
    ambil "libvpl-$VPL.tar.gz" "https://github.com/intel/libvpl/archive/refs/tags/v$VPL.tar.gz" 94c7cec85c81564f5d3c2f0226dfd74c72cdcc35ab881a4b143d27ec6c2028be
    ( cd "$KERJA/sumber/libvpl-$VPL"
      cp -r api/vpl "$A/include/"
      mkdir -p o && rm -f o/*
      for f in libvpl/src/windows/*.cpp libvpl/src/*.cpp libvpl/src/mfx_config_interface/*.cpp; do
        echo "${AWAL}g++ -O2 -DNDEBUG -DWIN32 -D_WIN32 -DUNICODE -D_UNICODE -DMFX_DEPRECATED_OFF -D_WIN32_WINNT=0x0A00 -Iapi -Ilibvpl -Ilibvpl/src -c $f -o o/$(basename "${f%.cpp}").o"
      done | xargs -P "$N" -I{} sh -c '{}'
      rm -f "$A/lib/libvpl.a"; "${AWAL}ar" rcs "$A/lib/libvpl.a" o/*.o )
    printf 'Name: vpl\nDescription: Intel Video Processing Library\nVersion: 2.18\nLibs: -L%s/lib -lvpl -lstdc++ -lole32 -lgdi32 -luuid -ladvapi32\nCflags: -I%s/include -I%s/include/vpl\n' "$A" "$A" "$A" > "$A/lib/pkgconfig/vpl.pc"
  fi
  if [[ ! -f $A/lib/pkgconfig/ffnvcodec.pc ]]; then # NVIDIA: hanya tajuknya
    ambil "nv-codec-headers-$NVH.tar.gz" "https://github.com/FFmpeg/nv-codec-headers/archive/refs/tags/n$NVH.tar.gz" c293161bd92dac53f2f8fab08abcd4f96773c3644a57b23c2260b4be2311ab2f
    make -s -C "$KERJA/sumber/nv-codec-headers-n$NVH" PREFIX="$A" install
  fi
  if [[ ! -d $A/include/AMF ]]; then # AMD: hanya tajuknya
    ambil "amf-headers-$AMF.tar.gz" "https://github.com/GPUOpen-LibrariesAndSDKs/AMF/releases/download/v$AMF/AMF-headers-v$AMF.tar.gz" 0f521ad98041f8001147cded4a660127f18b1c27a801a5cd691bda1fa48381be
    cp -r "$KERJA/sumber/amf-headers-v$AMF/AMF" "$A/include/AMF"
  fi
  if [[ ! -f $A/lib/libx264.a ]]; then # PC tanpa encoder kartu grafis
    ambil "x264-$X264.tar.gz" "https://code.videolan.org/videolan/x264/-/archive/$X264/x264-$X264.tar.gz" cd71a7515b0e9a012e1ac9b1f8415bebcaf6fc97d4db32286642ac4c0fbe24f9
    ( cd "$KERJA/sumber/x264-$X264"
      ./configure --host=x86_64-w64-mingw32 --cross-prefix="$AWAL" --prefix="$A" --enable-static --disable-cli --disable-opencl \
        --disable-interlaced --bit-depth=8 --chroma-format=420 --extra-cflags="-D_WIN32_WINNT=0x0A00" > /dev/null
      make -s -j"$N" && make -s install )
  fi

  ( cd "$KERJA/sumber/ffmpeg-$FFMPEG"
    tar -xf "../ffmpeg-$FFMPEG.tar.xz" -C .. "ffmpeg-$FFMPEG/libavfilter/vsrc_ddagrab.c" # tanpa tambalan sebelumnya
    patch -s -p1 < "$SINI/ddagrab.patch"
    cp "$SINI/perekam.h" "$SINI/gerbang.h" libavfilter/
    PKG_CONFIG_LIBDIR=$A/lib/pkgconfig ./configure --prefix="$A" --target-os=mingw32 --arch=x86_64 --cross-prefix="$AWAL" --enable-cross-compile \
      --pkg-config=pkg-config --pkg-config-flags=--static --extra-cflags="-I$A/include -D_WIN32_WINNT=0x0A00 -DWINVER=0x0A00" --extra-ldflags="-L$A/lib -static" \
      --enable-gpl --enable-version3 --disable-everything --disable-autodetect --disable-programs --disable-doc --disable-debug --disable-network \
      --disable-avformat --disable-avdevice --disable-swresample --enable-static --disable-shared --enable-w32threads \
      --enable-d3d11va --enable-libvpl --enable-ffnvcodec --enable-nvenc --enable-amf --enable-libx264 \
      --enable-encoder=h264_qsv,h264_nvenc,h264_amf,libx264 \
      --enable-filter=ddagrab,hwmap,hwdownload,hwupload,format,scale,scale_qsv,vpp_qsv,scale_d3d11,null > "$KERJA/configure.log"
    make -s -j"$N" && make -s install )
  cat ddagrab.patch perekam.h gerbang.h | sha256sum > "$A/tambalan.sha256"
fi

"${AWAL}windres" -O coff -o "$KERJA/perekam.res" perekam.rc
"${AWAL}gcc" -std=gnu17 -O2 -Wall -Wextra -Wno-unused-parameter -D_WIN32_WINNT=0x0A00 -DWINVER=0x0A00 -I"$A/include" -I. \
  -o "$KERJA/perekam.exe" perekam.c "$KERJA/perekam.res" -static -mconsole \
  $(PKG_CONFIG_LIBDIR=$A/lib/pkgconfig pkg-config --static --libs libavfilter libavcodec libswscale libavutil) -ldxgi -ld3d11 -ldxguid -lavrt -lwinmm -lole32 -luuid -lstdc++
"${AWAL}strip" "$KERJA/perekam.exe"
sumber > "$KERJA/perekam.exe.sumber"
ls -l "$KERJA/perekam.exe"
