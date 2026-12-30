package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func Begin(name string, size int, more ...string) map[string]any {
	m := map[string]any{"t": "begin", "name": name, "size": size}
	for i := 0; i+1 < len(more); i += 2 {
		m[more[i]] = more[i+1]
	}
	return m
}

var (
	EndMsg = map[string]any{"t": "end"}
)

func SdAttrs(t *testing.T, sddl string) *windows.SecurityAttributes {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
}

func NamesIn(t *testing.T, p string) []string {
	t.Helper()
	ents, err := os.ReadDir(p)
	if err != nil {
		t.Error(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// Printed = yang ditulis fn ke stdout.
func Printed(t *testing.T, fn func()) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stdout.txt")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old; f.Close() }()
	fn()
	return ReadText(t, p)
}

// AsOwner menjalankan fn dengan pemilik bawaan berkas baru akun proses ini sendiri, bukan Administrators: kebijakan Windows bisa
// menyetelnya begitu. Untuk seluruh proses, karena host.json ditulis di thread lain.
func AsOwner(t *testing.T, fn func()) {
	t.Helper()
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &tok); err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	me, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	old := new([16]uint64) // TOKEN_OWNER beserta SID-nya, menunjuk ke dirinya sendiri
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(old)), uint32(unsafe.Sizeof(*old)), &n); err != nil {
		t.Fatal(err)
	}
	owner := struct{ sid *windows.SID }{me.User.Sid}
	if err := windows.SetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner))); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(me)
	defer windows.SetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(old)), uint32(unsafe.Sizeof(owner)))
	fn()
}

// OplockHold = permintaan oplock yang belum dijawab. Kernel menulis ke sini belakangan, jadi tidak pernah dibuang.
type OplockHold struct {
	Ov windows.Overlapped
	In struct { // REQUEST_OPLOCK_INPUT_BUFFER
		Version, Length uint16
		Level, Flags    uint32
	}
	Out [6]uint32 // REQUEST_OPLOCK_OUTPUT_BUFFER, 24 byte
	N   uint32
}

var OplockHolds []*OplockHold

// WhileHeld menjalankan fn selagi oplock dipegang. Kalau fn menunggu pemegangnya, tesnya gagal dan oplocknya dilepas supaya fn
// tetap selesai. Batasnya di atas SvcWork, tapi di bawah 10 detik: Windows Server 2025 mencabut sendiri oplock yang tidak
// dijawab selama itu, jadi dengan batas yang lebih longgar fn yang menunggu terlihat selesai sendiri.
func WhileHeld(t *testing.T, release func(), fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		stacks := make([]byte, 1<<20) // di mana ia menunggu
		t.Errorf("menunggu program yang menahan berkasnya\n%s", stacks[:runtime.Stack(stacks, true)])
		release()
		<-done
	}
}

// LetGo melepas oplock yang terakhir dipasang (release) late sesudah Windows memintanya.
func LetGo(release func(), late time.Duration) {
	asked := OplockHolds[len(OplockHolds)-1].Ov.HEvent
	go func() {
		windows.WaitForSingleObject(asked, windows.INFINITE)
		time.Sleep(late)
		release()
	}()
}

// Eventually menunggu ok: yang tadi tertahan selesai sendiri sesudah dilepas.
func Eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error(what)
}

// AsJSON = v seperti yang ditulis ke host.json.
func AsJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var (
	oplockAsks   []*OplockHold // seperti OplockHolds, untuk yang dipasang dari beberapa goroutine
	oplockAsksMu sync.Mutex
)

// AskAt meminta oplock lewat h: batch, atau (shared) Read-Handle, yang baru terganggu bila berkas atau foldernya dihapus atau diganti
// namanya dan juga berlaku untuk folder. asked = event yang menyala saat Windows memintanya dilepas.
func AskAt(h windows.Handle, shared bool) (asked windows.Handle, err error) {
	k := new(OplockHold)
	oplockAsksMu.Lock()
	oplockAsks = append(oplockAsks, k)
	oplockAsksMu.Unlock()
	if k.Ov.HEvent, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return 0, err
	}
	if shared { // FSCTL_REQUEST_OPLOCK, CACHE_READ | CACHE_HANDLE
		k.In.Version, k.In.Length, k.In.Level, k.In.Flags = 1, uint16(unsafe.Sizeof(k.In)), 0x1|0x2, 1
		err = windows.DeviceIoControl(h, 0x90240, (*byte)(unsafe.Pointer(&k.In)), uint32(unsafe.Sizeof(k.In)), (*byte)(unsafe.Pointer(&k.Out)), uint32(unsafe.Sizeof(k.Out)), &k.N, &k.Ov)
	} else { // FSCTL_REQUEST_BATCH_OPLOCK
		err = windows.DeviceIoControl(h, 0x90008, nil, 0, nil, 0, &k.N, &k.Ov)
	}
	if err == windows.ERROR_IO_PENDING {
		return k.Ov.HEvent, nil
	}
	return 0, fmt.Errorf("oplock tidak diberikan: %v", err)
}

const FileCreateRights = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.DELETE

var advapi32 = windows.NewLazySystemDLL("advapi32.dll")

// SetJunction menjadikan folder kosong yang terbuka di h (hak menulis dan menulis atribut) junction ke target.
func SetJunction(h windows.Handle, target string) error {
	sub, _ := windows.UTF16FromString(`\??\` + target)
	shown, _ := windows.UTF16FromString(target)
	// REPARSE_DATA_BUFFER jenis titik mount: tag, panjang data, letak & panjang kedua nama, lalu kedua namanya
	names := append(append([]uint16{}, sub...), shown...)
	buf := make([]uint32, 4+len(names)/2+1)
	w := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[0])), len(buf)*2)
	buf[0] = windows.IO_REPARSE_TAG_MOUNT_POINT
	w[2] = uint16(8 + len(names)*2)
	w[4], w[5] = 0, uint16((len(sub)-1)*2)
	w[6], w[7] = uint16(len(sub)*2), uint16((len(shown)-1)*2)
	copy(w[8:], names)
	var n uint32
	return windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, (*byte)(unsafe.Pointer(&buf[0])), uint32(16+len(names)*2), nil, 0, &n, nil)
}

// PlainToken = token pengguna ini tanpa hak Administrator dan dengan integritas medium, seperti milik aplikasi biasa.
func PlainToken(t *testing.T) windows.Token {
	t.Helper()
	var self, plain windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	const luaToken = 0x4
	if r, _, e := advapi32.NewProc("CreateRestrictedToken").Call(uintptr(self), luaToken, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&plain))); r == 0 {
		t.Skipf("token pengguna biasa tidak bisa dibuat: %v", e)
	}
	medium, err := windows.StringToSid("S-1-16-8192")
	if err != nil {
		t.Fatal(err)
	}
	l := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(plain, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&l)), uint32(unsafe.Sizeof(l))); err != nil {
		plain.Close()
		t.Skipf("integritas medium: %v", err)
	}
	return plain
}

// AsPlainUser menjalankan fn dengan hak PlainToken. Berguna di runner CI, yang prosesnya sendiri Administrator.
func AsPlainUser(t *testing.T, fn func()) {
	t.Helper()
	plain := PlainToken(t)
	defer plain.Close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, e := advapi32.NewProc("ImpersonateLoggedOnUser").Call(uintptr(plain)); r == 0 {
		t.Skipf("impersonasi: %v", e)
	}
	defer windows.RevertToSelf()
	fn()
}

func ReadText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func Exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
