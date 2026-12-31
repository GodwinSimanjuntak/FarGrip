#!/usr/bin/env bash
# APK FarGrip, tanpa Gradle. Dijalankan dari folder repo, di dalam image dari Dockerfile di folder ini:
#   docker build -t fargrip-android-sdk android/
#   docker run --rm --network none -v "$PWD:/src" -v /root/.bebasdesk:/keys:ro fargrip-android-sdk android/build.sh 0.2.0 200 2.0.5
# Argumen:
#   versionName    yang tampil di HP
#   versionCode    harus naik tiap rilis, kalau tidak Android menolak pembaruannya
#   versi tampilan versi FarGrip yang web/-nya ikut di dalam APK; hub yang lebih baru dari ini mengganti tampilannya (droid.js)
# Env: HUB_HOST, KEYSTORE, KEYSTORE_PASSFILE. LINT=1 menjalankan lint Android sesudahnya. BETA=1: halaman unduhan menyebutnya versi uji coba.
# Hasil: android/out/FarGrip-<versi>.apk, dan android.json untuk halaman unduhan hub (web/unduh.js)
set -euo pipefail
VER=${1:?versionName}; CODE=${2:?versionCode}; WEB=${3:?versi tampilan}
HOST=${HUB_HOST:-fargrip.com}
KEYSTORE=${KEYSTORE:-/keys/android-release.jks}; PASSFILE=${KEYSTORE_PASSFILE:-/keys/android-release.pass}
[[ $VER$WEB$HOST =~ ^[A-Za-z0-9.-]+$ && $CODE =~ ^[0-9]+$ ]] || { echo "Argumen tidak valid" >&2; exit 1; }
# Tidak pernah membuat kunci baru: APK dengan kunci lain tidak bisa memperbarui FarGrip yang sudah terpasang.
[[ -s $KEYSTORE && -s $PASSFILE ]] || { echo "Kunci tanda tangan tidak ada di $KEYSTORE" >&2; exit 1; }
SDK=${ANDROID_HOME:-/opt/android-sdk}; TOOLS=$SDK/build-tools/35.0.0; JAR=$SDK/platforms/android-35/android.jar
cd "$(dirname "$0")"
rm -rf build out; mkdir -p build/gen build/classes build/assets out

# Tampilannya: web/ tanpa halaman umum situs, admin hub, dan halaman penjaga
cp -r ../web build/assets/web
( cd build/assets/web && rm -rf situs situs.* unduh.* bantuan.html keamanan.html lisensi.html privasi.html syarat.html admin.* bangun.* google.* i18n-en-situs.js i18n-en-bangun.js i18n-en-google.js )
for f in $(grep -oE '(src|href)="[a-z0-9.-]+\.(js|css|woff2)"' build/assets/web/index.html | cut -d'"' -f2); do
  [[ -f build/assets/web/$f ]] || { echo "$f dipakai index.html tetapi tidak ikut" >&2; exit 1; }
done

G=build/gen/com/premanhosting/fargrip; mkdir -p $G
cat > $G/BuildInfo.java <<J
package com.premanhosting.fargrip;

final class BuildInfo {
    static final String VERSION = "$VER", WEB = "$WEB", HOST = "$HOST";
}
J
"$TOOLS/aapt2" compile --dir res -o build/res.zip
"$TOOLS/aapt2" link -o build/isi.apk -I "$JAR" --manifest AndroidManifest.xml -A build/assets \
  --version-name "$VER" --version-code "$CODE" --java build/gen build/res.zip
javac --release 11 -Xlint:all,-options -Werror -encoding UTF-8 -classpath "$JAR" -d build/classes $(find src build/gen -name '*.java')
"$TOOLS/d8" --release --min-api 26 --lib "$JAR" --output build $(find build/classes -name '*.class')
( cd build && jar --update --file isi.apk --no-manifest classes.dex )
"$TOOLS/zipalign" -f -p 4 build/isi.apk build/rata.apk
"$TOOLS/apksigner" sign --ks "$KEYSTORE" --ks-key-alias bebasdesk --ks-pass "file:$PASSFILE" --out "out/FarGrip-$VER.apk" build/rata.apk
"$TOOLS/apksigner" verify --min-sdk-version 26 "out/FarGrip-$VER.apk"
"$TOOLS/zipalign" -c -p 4 "out/FarGrip-$VER.apk"
rm -f out/*.idsig
cat > out/android.json <<J
{
  "version": "$VER",
  "date": "$(date -u +%F)",
  "file": "FarGrip-$VER.apk",
  "size": $(stat -c %s "out/FarGrip-$VER.apk"),
  "sha256": "$(sha256sum "out/FarGrip-$VER.apk" | cut -d' ' -f1)",
  "android": 8,
  "beta": $([[ -n ${BETA:-} ]] && echo true || echo false)
}
J
echo "OK: android/out/FarGrip-$VER.apk ($(stat -c %s "out/FarGrip-$VER.apk") byte)"

if [[ -n ${LINT:-} ]]; then
  jar --create --file build/classes.jar -C build/classes .
  cat > build/proyek.xml <<X
<project>
  <sdk dir="$SDK" />
  <module name="fargrip" android="true" library="false" compile-sdk-version="35">
    <manifest file="$PWD/AndroidManifest.xml" /><resource file="$PWD/res" />
    $(find "$PWD/src" "$PWD/build/gen" -name '*.java' -printf '<src file="%p" />') <classes jar="$PWD/build/classes.jar" />
  </module>
</project>
X
  # versinya dari argumen skrip ini; cadangannya dimatikan untuk semua versi Android
  "$SDK/cmdline-tools/latest/bin/lint" --project build/proyek.xml --exitcode --quiet --disable MissingVersion,DataExtractionRules,UnusedAttribute
fi
