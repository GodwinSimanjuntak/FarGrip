package input

// Teks di clipboard Windows, dan keadaan clipboard-nya. Lihat cliptext.go.

import (
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"fargrip/internal/winapi"
)

const (
	cfUnicodeText = 13
	cfHDrop       = 15
)

var (
	procCbCount   = CbUser32.NewProc("CountClipboardFormats")
	procCbOpenWin = CbUser32.NewProc("GetOpenClipboardWindow")
)

// ClipSeq = nomor urut isi clipboard, yang naik tiap kali isinya diubah siapa pun; 0 = tidak boleh dilihat.
func ClipSeq() uint32 {
	r, _, _ := winapi.ProcClipSeq.Call()
	return uint32(r)
}

// ClipKind = jenis isi clipboard, tanpa membukanya: "text", "image", "files", "other", atau "" bila kosong.
func ClipKind() string {
	n, _, _ := procCbCount.Call()
	switch {
	case cbAvail(cfUnicodeText):
		return "text"
	case cbAvail(cbFormatPNG()) || cbAvail(cfDIBV5) || cbAvail(CfDIB):
		return "image"
	case cbAvail(cfHDrop):
		return "files"
	case n > 0:
		return "other"
	}
	return ""
}

// ReadClipboardText = teks di clipboard; ErrClipboardNoText bila isinya bukan teks.
func ReadClipboardText() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !cbAvail(cfUnicodeText) {
		return "", ErrClipboardNoText
	}
	if err := CbOpen(); err != nil {
		return "", err
	}
	defer CbClose()
	h, _, _ := ProcCbGet.Call(cfUnicodeText)
	if h == 0 {
		return "", ErrClipboardNoText
	}
	size, _, _ := procCbGlobalSize.Call(h)
	p, _, _ := procCbGlobalLock.Call(h)
	if p == 0 {
		return "", ErrClipboardNoText
	}
	defer procCbGlobalUnlock.Call(h)
	u := unsafe.Slice((*uint16)(unsafe.Pointer(p)), int(size/2))
	for i, c := range u { // ukurannya dibulatkan ke atas: teksnya berakhir di nol yang pertama
		if c == 0 {
			u = u[:i]
			break
		}
	}
	if len(u) > ClipTextMax { // satu huruf paling sedikit satu byte
		return "", ErrClipboardBig
	}
	t := windows.UTF16ToString(u)
	if len(t) > ClipTextMax {
		return "", ErrClipboardBig
	}
	return t, nil
}

// WriteClipboardText mengisi clipboard dengan teks.
func WriteClipboardText(t string) error {
	if len(t) > ClipTextMax {
		return ErrClipboardBig
	}
	u, err := windows.UTF16FromString(strings.ReplaceAll(t, "\x00", ""))
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := CbOpen(); err != nil {
		return err
	}
	defer CbClose()
	if r, _, _ := ProcCbEmpty.Call(); r == 0 {
		return ErrClipboardBusy
	}
	return CbSet(cfUnicodeText, unsafe.Slice((*byte)(unsafe.Pointer(&u[0])), len(u)*2))
}

// ClipSettle menunggu program lain yang ikut membaca isi baru, mis. riwayat clipboard Windows, sampai mereka melepasnya. Program yang
// menempel tepat saat itu mendapati clipboard-nya terkunci, dan kebanyakan lalu tidak menempel apa pun.
func ClipSettle() {
	free := 0
	for end := time.Now().Add(250 * time.Millisecond); free < 4 && time.Now().Before(end); {
		time.Sleep(8 * time.Millisecond)
		if w, _, _ := procCbOpenWin.Call(); w == 0 {
			free++
		} else {
			free = 0
		}
	}
}
