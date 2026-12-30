#!/usr/bin/env bash
# Terbitkan rilis FarGrip dari mesin rilis (mis. VPS hub): build dengan kunci rilis, taruh di folder -dist hub
# (hub langsung mengumumkannya, aplikasi menampilkan "Update tersedia"), dan bila diminta sekalian ganti hub-nya.
#
#   ./rilis.sh 1.4.0          terbitkan aplikasi 1.4.0 dari kode yang sedang di-checkout
#   ./rilis.sh 1.4.0 --hub    sekalian pasang binary hub dari build yang sama dan restart layanannya
#
# Pengaturan dibaca dari /root/.fargrip/rilis.env (atau berkas di RILIS_ENV), hanya boleh dibaca root:
#   BD_RELEASE_KEY=/root/.fargrip/rilis.key
#   BD_RELEASE_PUBKEY=<64 karakter hex, dari: release keygen / release pubkey>
#   BD_PUBLISH_DIR=/var/lib/fargrip/dist         (folder -dist hub)
#   BD_PUBLISH_URL=http://IP_VPS:8780/dl            (alamat folder itu dari luar)
#   BD_DEFAULT_HUB=http://IP_VPS:8780               (opsional: hub bawaan aplikasi, juga untuk cek update)
#   HUB_BIN=/opt/fargrip/fargrip-linux           (untuk --hub)
#   HUB_SERVICE=fargrip                            (untuk --hub: nama layanan systemd hub)
set -euo pipefail
cd "$(dirname "$0")"

VERSION="${1:-}"
if [[ -z "$VERSION" ]]; then
  echo "pakai: ./rilis.sh <versi> [--hub]" >&2
  exit 2
fi
ENVF="${RILIS_ENV:-/root/.fargrip/rilis.env}"
if [[ -z "${RILIS_ENV:-}" && ! -e "$ENVF" && -e /root/.bebasdesk/rilis.env ]]; then # nama lama: tetap dipakai
  ENVF=/root/.bebasdesk/rilis.env # nama lama
fi
if [[ ! -r "$ENVF" ]]; then
  echo "pengaturan $ENVF tidak ada atau tidak bisa dibaca" >&2
  exit 1
fi
set -a
# shellcheck disable=SC1090
. "$ENVF"
set +a
for v in BD_RELEASE_KEY BD_RELEASE_PUBKEY BD_PUBLISH_DIR BD_PUBLISH_URL; do
  if [[ -z "${!v:-}" ]]; then
    echo "$v belum diisi di $ENVF" >&2
    exit 1
  fi
done
# GPL-3.0: kode versi ini harus sudah terbuka untuk umum sebelum programnya dibagikan (tag v<versi>)
src=$(sed -n 's/^const SourceURL = "\([^"]*\)"$/\1/p' internal/common/lisensi.go)
if ! curl -fsSL --max-time 20 -o /dev/null "${src:?SourceURL tidak ditemukan di internal/common/lisensi.go}/tree/v$VERSION"; then
  echo "Kode versi $VERSION belum bisa dibuka di $src/tree/v$VERSION. Terbitkan dulu kodenya. Berhenti." >&2
  exit 1
fi
export VERSION
echo "Rilis $VERSION dari commit $(git rev-parse --short HEAD 2>/dev/null || echo '?')"
./build.sh

if [[ "${2:-}" == "--hub" ]]; then
  : "${HUB_BIN:?HUB_BIN belum diisi di $ENVF}" "${HUB_SERVICE:?HUB_SERVICE belum diisi di $ENVF}"
  if [[ -f "$HUB_BIN" ]]; then
    cp -p "$HUB_BIN" "$HUB_BIN.old" # kembali: mv -f "$HUB_BIN.old" "$HUB_BIN" lalu restart layanannya
  fi
  install -m 755 dist/fargrip-linux "$HUB_BIN.baru"
  mv -f "$HUB_BIN.baru" "$HUB_BIN"
  systemctl restart "$HUB_SERVICE"
  sleep 2
  systemctl --no-pager --lines=8 status "$HUB_SERVICE" || true
fi

hub="${BD_PUBLISH_URL%/}"
hub="${hub%/dl}"
echo "Yang diumumkan hub sekarang:"
curl -fsS --max-time 5 "$hub/api/version" || echo "(hub di $hub tidak menjawab)"
echo
