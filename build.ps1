# Build final FarGrip.exe: ikon tertanam + tanpa jendela console.
# Jalankan: powershell -ExecutionPolicy Bypass -File build.ps1
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
$go = "$env:LOCALAPPDATA\Programs\go-sdk\go\bin"
if (Test-Path $go) { $env:PATH = "$go;$env:PATH" }

Get-Process FarGrip -ErrorAction SilentlyContinue | Stop-Process -Force
go run github.com/akavel/rsrc@v0.10.2 -ico assets/app.ico -arch amd64 -o rsrc_windows_amd64.syso
# variabel build opsional dari env: BD_VERSION, BD_DEFAULT_HUB, BD_FFMPEG_SHA256, BD_RELEASE_PUBKEY (lihat README).
# Rilis untuk dibagikan sebaiknya dibuat dengan build.sh (Linux): sekalian installer-nya.
$x = ''
if ($env:BD_VERSION) { $x += " -X fargrip/internal/common.Version=$env:BD_VERSION" }
else { Write-Warning 'BD_VERSION kosong: ini build "dev" yang tidak ikut update otomatis' }
if ($env:BD_DEFAULT_HUB) { $x += " -X fargrip/internal/common.DefaultHub=$env:BD_DEFAULT_HUB" }
if ($env:BD_FFMPEG_SHA256) { $x += " -X fargrip/internal/media.ffmpegZipSHA256=$env:BD_FFMPEG_SHA256" }
if ($env:BD_RELEASE_PUBKEY) { $x += " -X fargrip/internal/release.ReleasePubKey=$env:BD_RELEASE_PUBKEY" }
go build -ldflags "-H windowsgui -s -w$x" -o FarGrip.exe .
$env:GOOS = 'linux'; go build -ldflags "-s -w$x" -o fargrip-linux .; Remove-Item Env:GOOS
Write-Host "Selesai: FarGrip.exe (aplikasi) dan fargrip-linux (hub VPS)"
