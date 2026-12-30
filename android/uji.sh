#!/usr/bin/env bash
# Tes bagian Java aplikasi Android di JVM (Robolectric), tanpa emulator. Sesudah android/build.sh, di image yang sama:
#   docker run --rm -v "$PWD:/src" -v "$HOME/fargrip-android-uji:/uji" fargrip-android-sdk android/uji.sh
# /uji berisi lib/ (junit 4.13.2 dan org.robolectric:robolectric:4.14.1 beserta turunannya) dan m2/ (Android-nya, diunduh sekali).
set -euo pipefail
cd "$(dirname "$0")"
LIB=${LIB:-/uji/lib}; M2=${M2:-/uji/m2}
rm -rf build/uji; mkdir -p build/uji/classes/com/android/tools
for a in "$LIB"/*.aar; do n=$(basename "$a" .aar); [[ -f $LIB/$n-classes.jar ]] || { ( cd build/uji && jar xf "$a" classes.jar && mv classes.jar "$LIB/$n-classes.jar" ); }; done
CP=$(echo "$LIB"/*.jar | tr ' ' ':'):${ANDROID_HOME:-/opt/android-sdk}/platforms/android-35/android.jar
cat > build/uji/classes/com/android/tools/test_config.properties <<P
android_merged_manifest=$PWD/AndroidManifest.xml
android_merged_assets=$PWD/build/assets
android_resource_apk=$PWD/build/isi.apk
android_custom_package=com.premanhosting.fargrip
P
javac --release 17 -nowarn -encoding UTF-8 -cp "$CP:build/classes" -d build/uji/classes $(find test -name '*.java')
java -Xmx1100m -Dmaven.repo.local="$M2" -Duser.home=/tmp $(for p in java.lang java.util java.io java.net java.nio java.text; do echo "--add-opens=java.base/$p=ALL-UNNAMED"; done) \
  -cp "build/uji/classes:build/classes:$CP" org.junit.runner.JUnitCore com.premanhosting.fargrip.ShellTest
