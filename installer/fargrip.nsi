; Installer FarGrip (NSIS 3). Dibuat oleh build.sh; bisa juga langsung:
;   makensis -DVERSION=1.2.0 -DVIVERSION=1.2.0.0 -DEXE=dist/FarGrip.exe -DOUTDIR=dist installer/fargrip.nsi
;
; Dijalankan sekali dengan izin Administrator, selagi pengguna ada di depan PC:
;   - menutup FarGrip yang sedang jalan, memasang FarGrip.exe di Program Files\FarGrip
;   - memasang ffmpeg (komponen video): sudah ada di dalam installer bila dibuat dengan -DFFMPEG=... (build.sh),
;     jadi tanpa unduhan terpisah dan tanpa internet; tanpa itu diunduh dengan progres yang terlihat   (No. 9)
;   - memasang dan menjalankan layanan layar kunci / PIN / UAC                    (No. 10, 18)
;   - memasang kamera virtual OBS yang ada di dalam FarGrip.exe (camsetup.go; hanya dengan -DCAMERA, build.sh). VB-CABLE untuk
;     mikrofonnya tidak dibawa: halaman terakhir hanya menawarkan membuka halaman pembuatnya
;   - mengizinkan FarGrip menerima sambungan di firewall Windows, hanya di jaringan Private dan Domain
;     dan hanya dari alamat jaringan lokal dan VPN; aturan masuk lama untuk exe itu dihapus dulu
;   - shortcut, jalan otomatis saat Windows mulai, uninstaller
; Update berikutnya dipasang oleh layanan itu sendiri (update_windows.go), jadi layanan tetap jalan setelah
; update (No. 19). Diam-diam: FarGrip-Setup-x.y.z.exe /S (semua komponen bawaan dipasang).
;
; Dipasang di atas pemasangan dengan nama lama: layanan dan programnya dihentikan di sini; datanya dipindah
; dan sisanya dihapus oleh langkah layanan (pindah.go).
;
; Dua bahasa: ditanya sekali di awal (Indonesia terpilih lebih dulu; /S selalu Indonesia), lalu diingat untuk pemasangan
; berikutnya dan uninstaller. Semua teksnya di bagian "teks" di bawah. Baris yang ditulis FarGrip.exe di rincian
; pemasangan tetap Indonesia. Nama layanan (SVC) dan aturan firewall (FWRULE) bukan teks: uninstaller, juga dari versi
; lain, mencari keduanya dengan nama itu, jadi tidak pernah diterjemahkan.

Unicode true
ManifestDPIAware true
!pragma warning error 6040 ; LangString yang belum ada di salah satu bahasa = gagal dibuat
!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "x64.nsh"
!include "StrFunc.nsh"
${StrStr}

!ifndef VERSION
  !error "Isi VERSION, mis. makensis -DVERSION=1.2.0 ..."
!endif
!ifndef VIVERSION
  !define VIVERSION "${VERSION}.0"
!endif
!ifndef EXE
  !define EXE "../dist/FarGrip.exe"
!endif
!ifndef OUTDIR
  !define OUTDIR "../dist"
!endif
!define COPYRIGHT "Copyright (C) 2026 Godwin Nathaniel Simanjuntak (Preman Hosting), GNU GPL 3"

!define APP "FarGrip"
!define SVC "FarGripHelper"
!define UNKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\FarGrip"
!define FWRULE "FarGrip (jaringan lokal)"
!define RUNKEY "Software\Microsoft\Windows\CurrentVersion\Run"
; nama lama, sampai Desember 2026. Datanya dipindah, dan pemasangan lamanya dihapus, oleh langkah layanan (pindah.go)
!define OLDAPP "BebasDesk" ; nama lama
!define OLDUNKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${OLDAPP}"

Var WasRunning ; 1 = FarGrip sedang terbuka saat installer mulai: dibuka lagi di akhir

Name "${APP}"
OutFile "${OUTDIR}/FarGrip-Setup-${VERSION}.exe"
; tetap di Program Files (tanpa halaman pilih folder): layanan berjalan sebagai SYSTEM dari folder ini, jadi
; folder itu harus folder yang hanya bisa ditulis Administrator
InstallDir "$PROGRAMFILES64\${APP}"
RequestExecutionLevel admin
SetCompressor /SOLID lzma
ShowInstDetails show
ShowUnInstDetails show
BrandingText "${APP} ${VERSION}"

!define MUI_ICON "../assets/app.ico"
!define MUI_UNICON "../assets/app.ico"
!define MUI_ABORTWARNING
!define MUI_COMPONENTSPAGE_SMALLDESC

; pertanyaan bahasa: jawabannya disimpan di kunci uninstall (jadi ikut terhapus saat uninstall). Aplikasi membacanya sebagai
; bahasa pertamanya (lang.go: uninstallKey, installerLangValue)
!define MUI_LANGDLL_REGISTRY_ROOT HKLM
!define MUI_LANGDLL_REGISTRY_KEY "${UNKEY}"
!define MUI_LANGDLL_REGISTRY_VALUENAME "InstallerLanguage"
!define MUI_LANGDLL_ALLLANGUAGES ; tampilkan keduanya di Windows dengan codepage apa pun
!define MUI_LANGDLL_WINDOWTITLE "${APP}"
!define MUI_LANGDLL_INFO "Choose a language / Pilih bahasa:"

!define MUI_WELCOMEPAGE_TITLE "$(TxWelcomeTitle)"
!define MUI_WELCOMEPAGE_TEXT "$(TxWelcome)"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TEXT "$(TxDone)"
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_TEXT "$(TxRun)"
!define MUI_FINISHPAGE_RUN_FUNCTION RunApp
!define MUI_FINISHPAGE_SHOWREADME ""
!define MUI_FINISHPAGE_SHOWREADME_NOTCHECKED
!define MUI_FINISHPAGE_SHOWREADME_TEXT "$(TxCable)"
!define MUI_FINISHPAGE_SHOWREADME_FUNCTION OpenCable
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"
!insertmacro MUI_LANGUAGE "Indonesian"

; bahasa bawaan: Inggris, kecuali Windows-nya berbahasa Indonesia (sama dengan aplikasinya, lang.go). NSIS sendiri akan memilih bahasa
; pertama di daftar untuk Windows berbahasa lain
!macro DefaultLang
  System::Call 'kernel32::GetUserDefaultUILanguage() i .r0'
  IntOp $0 $0 & 0x3FF
  ${If} $0 = 0x21
    StrCpy $LANGUAGE ${LANG_INDONESIAN}
  ${Else}
    StrCpy $LANGUAGE ${LANG_ENGLISH}
  ${EndIf}
!macroend

VIProductVersion "${VIVERSION}"
VIAddVersionKey /LANG=${LANG_INDONESIAN} "ProductName" "${APP}"
VIAddVersionKey /LANG=${LANG_INDONESIAN} "ProductVersion" "${VERSION}"
VIAddVersionKey /LANG=${LANG_INDONESIAN} "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=${LANG_INDONESIAN} "FileDescription" "Pemasang ${APP}"
VIAddVersionKey /LANG=${LANG_INDONESIAN} "LegalCopyright" "${COPYRIGHT}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "ProductName" "${APP}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "ProductVersion" "${VERSION}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "FileDescription" "${APP} installer"
VIAddVersionKey /LANG=${LANG_ENGLISH} "LegalCopyright" "${COPYRIGHT}"

; ---------- teks (label yang juga ada di aplikasi memakai nama Inggris dari tests/i18n-glossary.json) ----------
LangString TxWelcomeTitle ${LANG_INDONESIAN} "Pasang ${APP} ${VERSION}"
LangString TxWelcomeTitle ${LANG_ENGLISH} "Install ${APP} ${VERSION}"
!ifdef FFMPEG ; komponen video ada di dalam installer
LangString TxSets ${LANG_INDONESIAN} "Installer ini memasang ${APP} dan komponen videonya di PC ini, lalu memasang layanan"
LangString TxSets ${LANG_ENGLISH} "This installer sets up ${APP} and its video component on this PC, then installs a service"
!else
LangString TxSets ${LANG_INDONESIAN} "Installer ini memasang ${APP} di PC ini, mengunduh komponen videonya, dan memasang layanan"
LangString TxSets ${LANG_ENGLISH} "This installer sets up ${APP} on this PC, downloads its video component, and installs a service"
!endif
LangString TxWelcome ${LANG_INDONESIAN} "$(TxSets) supaya layar kunci, PIN, dan jendela izin Administrator tetap bisa dikendalikan dari jauh.$\r$\n$\r$\n${APP} yang sedang terbuka akan ditutup dulu. ID, password, dan akun di PC ini tidak berubah.$\r$\n$\r$\nKlik Lanjut untuk memilih komponen."
LangString TxWelcome ${LANG_ENGLISH} "$(TxSets) so that the lock screen, PIN and Administrator permission windows can also be controlled remotely.$\r$\n$\r$\nIf ${APP} is open, it will be closed first. The ID, password and account on this PC don't change.$\r$\n$\r$\nClick Next to choose components."
LangString TxRun ${LANG_INDONESIAN} "Buka ${APP} sekarang"
LangString TxRun ${LANG_ENGLISH} "Open ${APP} now"
; di halaman terakhir paling banyak 5 baris, dan centangnya satu baris; keterangan komponen dua baris
LangString TxDone ${LANG_INDONESIAN} "${APP} sudah terpasang di PC ini.$\r$\n$\r$\nSupaya mikrofon perangkat lain bisa dipakai di PC ini, pasang juga VB-CABLE (gratis)."
LangString TxDone ${LANG_ENGLISH} "${APP} is installed on this PC.$\r$\n$\r$\nTo use another device's microphone on this PC, also install VB-CABLE (free)."
LangString TxCable ${LANG_INDONESIAN} "Buka halaman VB-CABLE"
LangString TxCable ${LANG_ENGLISH} "Open the VB-CABLE page"
LangString TxClosing ${LANG_INDONESIAN} "Menutup ${APP} yang sedang berjalan…"
LangString TxClosing ${LANG_ENGLISH} "Closing ${APP} if it is running…"
LangString TxFirewallOld ${LANG_INDONESIAN} "Aturan firewall masuk lain untuk $INSTDIR\FarGrip.exe dihapus, termasuk yang memblokir."
LangString TxFirewallOld ${LANG_ENGLISH} "Other inbound firewall rules for $INSTDIR\FarGrip.exe were removed, including blocking ones."
LangString TxFirewall ${LANG_INDONESIAN} "Aturan firewall tidak bisa ditambahkan (kode $0). ${APP} tetap jalan; Windows mungkin menanyakan izinnya nanti."
LangString TxFirewall ${LANG_ENGLISH} "The firewall rule couldn't be added (code $0). ${APP} still works; Windows may ask for permission later."

LangString SecVideo ${LANG_INDONESIAN} "Komponen video (ffmpeg)"
LangString SecVideo ${LANG_ENGLISH} "Video component (ffmpeg)"
!ifdef FFMPEG
LangString TxVideo ${LANG_INDONESIAN} "Komponen video (ffmpeg ${FFMPEG_VERSION})…"
LangString TxVideo ${LANG_ENGLISH} "Video component (ffmpeg ${FFMPEG_VERSION})…"
LangString DescVideo ${LANG_INDONESIAN} "Wajib supaya PC ini bisa diremote. Sudah ada di installer ini, tidak perlu internet."
LangString DescVideo ${LANG_ENGLISH} "Required for remote control of this PC. Included in this installer; no internet needed."
!else
LangString TxVideo ${LANG_INDONESIAN} "Komponen video (ffmpeg, ±100 MB)…"
LangString TxVideo ${LANG_ENGLISH} "Video component (ffmpeg, about 100 MB)…"
LangString TxVideoFail ${LANG_INDONESIAN} "Komponen video belum bisa diunduh (periksa koneksi internet). ${APP} bisa mengunduhnya nanti dari halaman utamanya, atau jalankan installer ini lagi."
LangString TxVideoFail ${LANG_ENGLISH} "The video component couldn't be downloaded (check the internet connection). ${APP} can download it later from its main page, or you can run this installer again."
LangString DescVideo ${LANG_INDONESIAN} "Wajib supaya PC ini bisa diremote. Diunduh sekarang (±100 MB)."
LangString DescVideo ${LANG_ENGLISH} "Required for remote control of this PC. Downloaded during installation (about 100 MB)."
!endif

LangString TxWebview ${LANG_INDONESIAN} "Komponen jendela (Microsoft Edge WebView2)…"
LangString TxWebview ${LANG_ENGLISH} "Window component (Microsoft Edge WebView2)…"
LangString TxWebviewFail ${LANG_INDONESIAN} "Microsoft Edge WebView2 belum bisa dipasang (kode $0). ${APP} menawarkannya lagi waktu dibuka."
LangString TxWebviewFail ${LANG_ENGLISH} "Microsoft Edge WebView2 couldn't be installed yet (code $0). ${APP} offers it again when you open it."
LangString SecService ${LANG_INDONESIAN} "Layanan FarGrip (layar kunci, UAC, akses setelah restart)"
LangString SecService ${LANG_ENGLISH} "FarGrip service (lock screen, UAC, access after a restart)"
LangString TxService ${LANG_INDONESIAN} "Memasang layanan FarGrip…"
LangString TxService ${LANG_ENGLISH} "Installing the FarGrip service…"
LangString TxServiceFail ${LANG_INDONESIAN} "Layanan FarGrip gagal dipasang. Rinciannya ada di C:\ProgramData\FarGrip\service.log, atau di Event Viewer (sumber FarGripHelper). Bisa dicoba lagi dari ${APP}: tombol Pasang pada pemberitahuan layanan di dasbor."
LangString TxServiceFail ${LANG_ENGLISH} "The FarGrip service couldn't be installed. See C:\ProgramData\FarGrip\service.log or Event Viewer (source FarGripHelper) for details. You can try again in ${APP}: click Install in the service notice on the dashboard."
LangString SecAutorun ${LANG_INDONESIAN} "Jalankan saat Windows mulai"
LangString SecAutorun ${LANG_ENGLISH} "Run when Windows starts"
LangString SecDesktop ${LANG_INDONESIAN} "Shortcut di Desktop"
LangString SecDesktop ${LANG_ENGLISH} "Desktop shortcut"

LangString DescApp ${LANG_INDONESIAN} "Aplikasi ${APP} di Program Files."
LangString DescApp ${LANG_ENGLISH} "The ${APP} app in Program Files."
LangString DescService ${LANG_INDONESIAN} "Wajib. Layar kunci, PIN, UAC, dan jendela Administrator (mis. Task Manager) PC ini bisa dikendalikan dari jauh, dan PC ini tetap bisa diremote setelah restart atau keluar dari Windows."
LangString DescService ${LANG_ENGLISH} "Required. The lock screen, PIN, UAC and Administrator windows (e.g. Task Manager) of this PC can be controlled remotely, and this PC can still be controlled after a restart or after signing out of Windows."
LangString DescAutorun ${LANG_INDONESIAN} "${APP} berjalan di latar saat Windows mulai, supaya PC ini bisa diremote tanpa dibuka dulu."
LangString DescAutorun ${LANG_ENGLISH} "${APP} runs in the background when Windows starts, so this PC can be controlled without opening it first."
LangString DescDesktop ${LANG_INDONESIAN} "Shortcut ${APP} di Desktop."
LangString DescDesktop ${LANG_ENGLISH} "A ${APP} shortcut on the desktop."

!ifdef CAMERA
LangString SecCamera ${LANG_INDONESIAN} "Kamera dari perangkat lain"
LangString SecCamera ${LANG_ENGLISH} "Camera from another device"
LangString TxCamera ${LANG_INDONESIAN} "Kamera virtual OBS…"
LangString TxCamera ${LANG_ENGLISH} "OBS virtual camera…"
LangString TxCameraFail ${LANG_INDONESIAN} "Kamera virtual tidak bisa dipasang (kode $0). ${APP} tetap jalan; bisa dicoba lagi dari Mikrofon & kamera di jendela sesi."
LangString TxCameraFail ${LANG_ENGLISH} "The virtual camera couldn't be installed (code $0). ${APP} still works; you can try again from Microphone & camera in the session window."
LangString DescCamera ${LANG_INDONESIAN} "Kamera virtual OBS: Zoom di PC ini bisa memakai kamera perangkat yang mengendalikannya."
LangString DescCamera ${LANG_ENGLISH} "The OBS virtual camera: Zoom on this PC can use the camera of the device controlling it."
!endif

LangString TxRemoving ${LANG_INDONESIAN} "Menghapus layanan…"
LangString TxRemoving ${LANG_ENGLISH} "Removing the service…"

Function .onInit
  SetRegView 64
  ; dialognya tidak tampil lagi bila jawabannya sudah tersimpan
  !insertmacro DefaultLang
  ${IfNot} ${Silent}
    ReadRegStr $0 HKLM "${UNKEY}" "${MUI_LANGDLL_REGISTRY_VALUENAME}"
    ReadRegStr $1 HKLM "${OLDUNKEY}" "${MUI_LANGDLL_REGISTRY_VALUENAME}"
    ${If} $0 == ""
    ${AndIf} $1 != "" ; sudah dijawab saat memasang dengan nama lama
      StrCpy $LANGUAGE $1
    ${Else}
      !insertmacro MUI_LANGDLL_DISPLAY
    ${EndIf}
  ${EndIf}
  ${IfNot} ${RunningX64}
    ; di dalam .onInit, $(teks) masih mengikuti bahasa Windows: pilihannya baru berlaku sesudah fungsi ini
    ${If} $LANGUAGE == ${LANG_ENGLISH}
      MessageBox MB_OK|MB_ICONSTOP "${APP} only runs on 64-bit Windows." /SD IDOK
    ${Else}
      MessageBox MB_OK|MB_ICONSTOP "${APP} hanya untuk Windows 64-bit." /SD IDOK
    ${EndIf}
    Abort
  ${EndIf}
FunctionEnd

Section "${APP}" SecApp
  SectionIn RO
  SetShellVarContext all
  DetailPrint "$(TxClosing)"
  StrCpy $WasRunning 0
  ; aplikasi milik pengguna saja (agen & host SYSTEM juga bernama FarGrip.exe)
  nsExec::ExecToStack '"$SYSDIR\tasklist.exe" /FI "IMAGENAME eq FarGrip.exe" /FI "USERNAME ne NT AUTHORITY\SYSTEM" /NH'
  Pop $0
  Pop $1
  ${StrStr} $2 $1 "FarGrip.exe"
  ${If} $2 != ""
    StrCpy $WasRunning 1
  ${EndIf}
  nsExec::ExecToStack '"$SYSDIR\tasklist.exe" /FI "IMAGENAME eq ${OLDAPP}.exe" /FI "USERNAME ne NT AUTHORITY\SYSTEM" /NH'
  Pop $0
  Pop $1
  ${StrStr} $2 $1 "${OLDAPP}.exe"
  ${If} $2 != ""
    StrCpy $WasRunning 1
  ${EndIf}
  ; layanan dulu (ia menjalankan agen dan host SYSTEM dari folder ini), lalu semua proses FarGrip.exe.
  ; net stop menunggu sampai layanan benar-benar berhenti: kalau prosesnya ikut dibunuh selagi masih berhenti,
  ; Windows menganggapnya crash dan menjalankannya lagi 5 detik kemudian, dari exe yang sedang diganti
  nsExec::Exec '"$SYSDIR\net.exe" stop ${SVC}'
  Pop $0
  nsExec::Exec '"$SYSDIR\net.exe" stop ${OLDAPP}Helper'
  Pop $0
  nsExec::Exec '"$SYSDIR\taskkill.exe" /F /T /IM FarGrip.exe'
  Pop $0
  nsExec::Exec '"$SYSDIR\taskkill.exe" /F /T /IM ${OLDAPP}.exe'
  Pop $0
  Sleep 1500
  SetOutPath "$INSTDIR"
  File "/oname=FarGrip.exe" "${EXE}"
  File "/oname=LICENSES.txt" "../web/lisensi.txt" ; lisensi FarGrip dan semua komponennya; ada juga di dalam FarGrip.exe (Tentang)
  Delete "$INSTDIR\FarGrip.old*.exe"
  Delete "$INSTDIR\FarGrip.update*.tmp"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  ; aturan firewall: isinya di firewall.go, karena layanan memasangnya juga sesudah update dari dalam aplikasi. Kode 3 = aturan
  ; masuk lain untuk exe ini dihapus
  nsExec::Exec '"$INSTDIR\FarGrip.exe" setup firewall'
  Pop $0
  ${If} $0 == 3
    DetailPrint "$(TxFirewallOld)"
  ${ElseIf} $0 != 0
    DetailPrint "$(TxFirewall)"
  ${EndIf}
  CreateShortcut "$SMPROGRAMS\${APP}.lnk" "$INSTDIR\FarGrip.exe"
  ; jalan otomatis yang sudah ada (mis. dari exe lepas di folder Unduhan) diarahkan ke salinan terpasang
  ReadRegStr $0 HKCU "${RUNKEY}" "${APP}"
  ReadRegStr $1 HKCU "${RUNKEY}" "${OLDAPP}"
  ${If} "$0$1" != ""
    WriteRegStr HKCU "${RUNKEY}" "${APP}" '"$INSTDIR\FarGrip.exe" -minimized'
    DeleteRegValue HKCU "${RUNKEY}" "${OLDAPP}"
  ${EndIf}
  ; bahasa yang dipilih dulu: bahasa pertama aplikasinya, selama belum pernah diganti di sana
  ReadRegStr $0 HKLM "${UNKEY}" "${MUI_LANGDLL_REGISTRY_VALUENAME}"
  ReadRegStr $1 HKLM "${OLDUNKEY}" "${MUI_LANGDLL_REGISTRY_VALUENAME}"
  ${If} $0 == ""
  ${AndIf} $1 != ""
    WriteRegStr HKLM "${UNKEY}" "${MUI_LANGDLL_REGISTRY_VALUENAME}" $1
  ${EndIf}

  WriteRegStr HKLM "${UNKEY}" "DisplayName" "${APP}"
  WriteRegStr HKLM "${UNKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNKEY}" "Publisher" "${APP}"
  WriteRegStr HKLM "${UNKEY}" "DisplayIcon" "$INSTDIR\FarGrip.exe"
  WriteRegStr HKLM "${UNKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKLM "${UNKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKLM "${UNKEY}" "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
  WriteRegDWORD HKLM "${UNKEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNKEY}" "NoRepair" 1
SectionEnd

!ifdef FFMPEG
Section "$(SecVideo)" SecFFmpeg
  DetailPrint "$(TxVideo)"
  SetOutPath "$INSTDIR"
  ; ffmpeg lama yang sedang dipakai (mis. layar kunci lewat layanan) dibiarkan: tidak gagal di tengah pemasangan
  SetOverwrite try
  File "/oname=ffmpeg.exe" "${FFMPEG}"
  SetOverwrite on
  File "/oname=ffmpeg-LICENSE.txt" "${FFMPEG_LICENSE}" ; GPL: lisensi ffmpeg ikut dipasang
SectionEnd
!else
Section "$(SecVideo)" SecFFmpeg
  DetailPrint "$(TxVideo)"
  nsExec::ExecToLog '"$INSTDIR\FarGrip.exe" setup ffmpeg'
  Pop $0
  ${If} $0 != 0
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(TxVideoFail)" /SD IDOK
  ${EndIf}
SectionEnd
!endif

Section "$(SecService)" SecSvc
  SectionIn RO ; wajib: tanpa layanan, layar kunci / UAC / jendela Administrator tidak bisa dikendalikan
  DetailPrint "$(TxService)"
  nsExec::ExecToLog '"$INSTDIR\FarGrip.exe" service install'
  Pop $0
  ${If} $0 != 0
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(TxServiceFail)" /SD IDOK
  ${EndIf}
SectionEnd

; Windows 10 dan 11 sudah membawa WebView2, Windows Server belum. Tanpa itu jendela aplikasinya tidak bisa tampil (install/webview.go)
Section "-webview"
  DetailPrint "$(TxWebview)"
  nsExec::ExecToLog '"$INSTDIR\FarGrip.exe" setup webview'
  Pop $0
  ${If} $0 != 0 ; mis. tanpa internet: bukan alasan menggagalkan pemasangan
    DetailPrint "$(TxWebviewFail)"
  ${EndIf}
SectionEnd

!ifdef CAMERA
Section "$(SecCamera)" SecCam
  DetailPrint "$(TxCamera)"
  nsExec::ExecToLog '"$INSTDIR\FarGrip.exe" setup kamera'
  Pop $0
  ${If} $0 != 0 ; bukan alasan menggagalkan pemasangan
    DetailPrint "$(TxCameraFail)"
  ${EndIf}
SectionEnd
!endif

Section "$(SecAutorun)" SecAuto
  ; sama dengan Pengaturan › Umum di aplikasi (berlaku untuk pengguna yang menjalankan installer ini)
  WriteRegStr HKCU "${RUNKEY}" "${APP}" '"$INSTDIR\FarGrip.exe" -minimized'
SectionEnd

Section "$(SecDesktop)" SecDesk
  SetShellVarContext all
  CreateShortcut "$DESKTOP\${APP}.lnk" "$INSTDIR\FarGrip.exe"
SectionEnd

Section "-jalankan lagi"
  ; layanan yang sudah terpasang sebelumnya (dihentikan di awal) jalan lagi walau komponennya tidak dipilih ulang
  nsExec::Exec '"$SYSDIR\sc.exe" start ${SVC}'
  Pop $0
  ; FarGrip yang tadi ditutup dibuka lagi (penting bila installer dijalankan dari sesi remote / diam-diam)
  ${If} $WasRunning == 1
    Exec '"$WINDIR\explorer.exe" "$INSTDIR\FarGrip.exe"'
  ${EndIf}
SectionEnd

!insertmacro MUI_FUNCTION_DESCRIPTION_BEGIN
  !insertmacro MUI_DESCRIPTION_TEXT ${SecApp} "$(DescApp)"
  !insertmacro MUI_DESCRIPTION_TEXT ${SecFFmpeg} "$(DescVideo)"
  !insertmacro MUI_DESCRIPTION_TEXT ${SecSvc} "$(DescService)"
!ifdef CAMERA
  !insertmacro MUI_DESCRIPTION_TEXT ${SecCam} "$(DescCamera)"
!endif
  !insertmacro MUI_DESCRIPTION_TEXT ${SecAuto} "$(DescAutorun)"
  !insertmacro MUI_DESCRIPTION_TEXT ${SecDesk} "$(DescDesktop)"
!insertmacro MUI_FUNCTION_DESCRIPTION_END

Function RunApp
  ; lewat Explorer supaya berjalan sebagai pengguna biasa, bukan sebagai Administrator
  ${If} $WasRunning != 1 ; sudah dibuka lagi di akhir pemasangan
    Exec '"$WINDIR\explorer.exe" "$INSTDIR\FarGrip.exe"'
  ${EndIf}
FunctionEnd

Function OpenCable
  Exec '"$WINDIR\explorer.exe" "https://vb-audio.com/Cable/"'
FunctionEnd

Function un.onInit
  SetRegView 64
  ; dipasang versi lama atau dengan /S = tidak ada jawaban yang tersimpan: menurut Windows, tidak ditanya
  !insertmacro DefaultLang
  ReadRegStr $0 HKLM "${UNKEY}" "${MUI_LANGDLL_REGISTRY_VALUENAME}"
  ${If} $0 == ${LANG_ENGLISH}
  ${OrIf} $0 == ${LANG_INDONESIAN}
    StrCpy $LANGUAGE $0
  ${EndIf}
FunctionEnd

Section "Uninstall"
  SetShellVarContext all
  ; sebelum "service uninstall", yang menghapusnya juga: kabarnya jadi dalam bahasa uninstaller
  nsExec::Exec '"$SYSDIR\netsh.exe" advfirewall firewall delete rule name="${FWRULE}"'
  Pop $0
  nsExec::Exec '"$SYSDIR\netsh.exe" advfirewall firewall delete rule name=all dir=in program="$INSTDIR\FarGrip.exe"'
  Pop $0
  ${If} $0 == 0
    DetailPrint "$(TxFirewallOld)"
  ${EndIf}
  DetailPrint "$(TxRemoving)"
  nsExec::ExecToLog '"$INSTDIR\FarGrip.exe" service uninstall'
  Pop $0
  nsExec::Exec '"$SYSDIR\taskkill.exe" /F /T /IM FarGrip.exe'
  Pop $0
  Sleep 1000
  Delete "$INSTDIR\FarGrip.exe"
  Delete "$INSTDIR\FarGrip.old*.exe"
  Delete "$INSTDIR\FarGrip.update*.tmp"
  Delete "$INSTDIR\ffmpeg.exe"
  Delete "$INSTDIR\LICENSES.txt"
  Delete "$INSTDIR\ffmpeg-LICENSE.txt"
  Delete "$INSTDIR\perekam-*"
  Delete "$INSTDIR\ffmpeg.exe.sha256" ; penanda ffmpeg yang dibongkar exe portable saat memasang layanan
  ; host.json memuat password dan kunci PC ini. Versi lama menaruhnya langsung di folder aplikasi
  Delete "$INSTDIR\host.json"
  Delete "$INSTDIR\host.json.tmp"
  Delete "$INSTDIR\host.json.lock"
  Delete "$INSTDIR\host\host.json"
  Delete "$INSTDIR\host\host.json.tmp"
  RMDir "$INSTDIR\host"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\${APP}.lnk"
  Delete "$DESKTOP\${APP}.lnk"
  DeleteRegValue HKCU "${RUNKEY}" "${APP}"
  DeleteRegKey HKLM "${UNKEY}"
  ; data pengguna (%APPDATA%\FarGrip: ID, password, akun) sengaja disimpan: dipasang lagi = ID PC tetap sama
SectionEnd
