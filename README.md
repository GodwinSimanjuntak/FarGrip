<p align="center"><img src=".github/images/logo.svg" width="72" height="72" alt=""></p>
<h1 align="center">FarGrip</h1>
<p align="center">Free remote desktop for Windows, in the app or in a browser.</p>
<p align="center">
  <a href="https://fargrip.com">Website</a> ·
  <a href="https://fargrip.com/download">Download</a> ·
  <a href="https://fargrip.com/help">Help</a> ·
  <a href="https://fargrip.com/security">Security</a> ·
  <a href="https://fargrip.com/discord">Discord</a>
</p>

<p align="center"><img src=".github/images/session.webp" width="900" alt="A Windows PC controlled with FarGrip from a browser. Its desktop fills the window, and the control centre menu is open on the right."></p>
<p align="center"><sub>Controlling a Windows PC from a browser, with the control centre open.</sub></p>

## What you can do

- **Open your own PCs from one list.** Sign in with the same account on each PC, and you do not need their passwords.
- **Help someone else.** Ask for the ID and password shown on their PC. You need no account, but FarGrip there has to be signed in to one.
- **Get a smooth picture,** up to 240 fps with a bitrate of up to 500 Mbps, and hear that PC's sound. It is sent when that PC's screen changes, so a still screen uses almost no network.
- **Copy and paste both ways,** and send or fetch files during a session.
- **Switch your VPN during a session.** The picture pauses for a second or two, then the same session carries on. Both PCs need version 0.3.5 or later.
- **Answer the Windows sign-in screen** and administrator prompts remotely.
- **Hide what you are doing.** While you work, that PC's monitor can go black or show an animated scene, such as an aquarium or a sleeping cat, with your own words on it, or a picture of your own. Its keyboard and mouse are blocked, and its Start menu, notifications and mouse pointer stay hidden.
- **Work undisturbed.** Block that PC's own keyboard and mouse, so only your session can use it. People there can release them with Ctrl+Alt+Del.
- **Wake a PC from your phone** if it supports Wake-on-LAN and another FarGrip PC is on in the same network.

Sessions are encrypted end to end, and the password of your PC is never sent, not even to the server. [How that works](https://fargrip.com/security)

## The app and the phone

<p align="center"><img src=".github/images/app.webp" width="720" alt="The FarGrip app on Windows: a form to connect to another PC, and the ID of this PC."></p>
<p align="center"><sub>The Windows app shows the ID to share and connects to other PCs.</sub></p>

<p align="center"><img src=".github/images/phone.webp" width="720" alt="The same PC opened from a phone held sideways."></p>
<p align="center"><sub>The same PC on a phone, in the browser.</sub></p>

## Get FarGrip

[Download it for Windows](https://fargrip.com/download) and install it on the PC you want to open. The device you control it from only needs a browser. For Android phones there is also an app, still a test version. The same files are in the [latest release](https://github.com/GodwinSimanjuntak/FarGrip/releases/latest) here.

The installer is not signed for Windows yet, so Windows may warn you about it. Download it only from fargrip.com or from the releases of this repository.

## Build it yourself

You need Linux, [Go](https://go.dev/dl/) 1.21 or later (it fetches the exact version by itself), NSIS for the installer, and a compiler for the screen recorder: `apt install nsis g++-mingw-w64-x86-64-posix nasm make pkg-config`.

```bash
VERSION=1.0.0 ./build.sh
```

The results are in `dist/`: the Windows installer, a portable Windows app, and `fargrip-linux`, which is the server. The first build downloads ffmpeg and two other components and checks their hashes. It also builds the screen recorder in [`perekam/`](perekam) with the ffmpeg libraries, which takes a while. `BD_NO_PEREKAM=1` leaves it out, and FarGrip then records the screen with the ffmpeg program. The Android app is built with [android/build.sh](android/build.sh).

Run the tests with `go test ./...`. The comments in the code are in Indonesian, and those that mention `rencana/` point to design notes that are not published.

## Where things are

| Place | What it holds |
|---|---|
| [`main.go`](main.go) | The start. It picks the part to run: the app, the server, the Windows service or the wake helper |
| [`internal/`](internal) | The program, one folder per subject |
| [`web/`](web) | The pages: the window of the app, the browser client and the website |
| [`android/`](android) | The Android app |
| [`installer/`](installer) | The Windows installer |
| [`perekam/`](perekam) | The screen recorder, in C |
| [`tests/`](tests) | Tests of the pages. The tests of the Go code stand next to it |
| [`docs/`](docs) | Guides |

In `internal/`, start with [`app`](internal/app), the window on your PC, [`host`](internal/host), the PC being controlled, and [`hub`](internal/hub), the server. [`media`](internal/media) captures the screen and sound, [`network`](internal/network) finds the path and keeps the picture smooth on it, and [`proto`](internal/proto) is what they all say to each other. The `doc.go` in each folder says what it is for.

## Run your own server

The server at fargrip.com is free to use, but you do not depend on it. Yours is a single file without dependencies: [how to set it up](docs/server.md).

## Licence

FarGrip is free software under the [GNU General Public License, version 3.0](LICENSE). You may use it, study it, change it and share it. If you share a changed version, you have to share its source code under the same licence. It comes without any warranty.

FarGrip is shipped with ffmpeg and a screen recorder built from a changed version of it, OBS Virtual Camera, Virtual Display Driver and other open source work, each under its own licence: [all licence texts](web/lisensi.txt).

Copyright (C) 2026 Godwin Nathaniel Simanjuntak (Preman Hosting)

## Contact

<support@fargrip.com>

Found a security problem? Please send it by email instead of opening a public issue: [how to report it](SECURITY.md).
