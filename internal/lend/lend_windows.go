package lend

// Mikrofon dan kamera pengontrol (lend.go) disambungkan ke perangkat PC ini dan ke sesinya. Hanya di proses yang jalan di sesi Windows
// penggunanya, yaitu aplikasi dan "FarGrip.exe host": memori kamera virtual berlaku per sesi Windows. Host SYSTEM tidak punya lender.

import (
	"os/exec"
	"time"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// CamFilled: program lain sedang mengisi kamera virtual: nomor gambarnya bertambah. Memorinya tidak dipegang di antara keduanya.
func CamFilled(name string) bool {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	was, ok := camNumber(n)
	if !ok {
		return false
	}
	time.Sleep(100 * time.Millisecond)
	now, ok := camNumber(n)
	return ok && now != was
}

// TameFFmpeg menyembunyikan jendela ffmpeg dan mengikatnya ke umur proses ini.
func TameFFmpeg(cmd *exec.Cmd) (started func()) {
	winapi.HideWindow(cmd)
	return func() { winapi.JobAssign(cmd.Process.Pid) }
}
