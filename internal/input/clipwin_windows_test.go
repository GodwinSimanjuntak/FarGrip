package input

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Program lain yang terus membuka clipboard tanpa jendela tidak bisa merebutnya selagi FarGrip mengisinya. Sebelum 0.3.1 bisa: isinya
// sudah dikosongkan, lalu SetClipboardData gagal. Tes ini menimpa isi clipboard PC yang menjalankannya.
func TestClipboardNotStolen(t *testing.T) {
	stop, done := make(chan bool), make(chan int)
	go func() {
		runtime.LockOSThread()
		n := 0
		for {
			select {
			case <-stop:
				done <- n
				return
			default:
			}
			if r, _, _ := procCbOpen.Call(0); r != 0 {
				n++
				procCbClose.Call()
			}
			time.Sleep(50 * time.Microsecond)
		}
	}()
	bad, first := 0, ""
	for i := 0; i < 300; i++ {
		want := fmt.Sprintf("isi %d %s", i, strings.Repeat("x", 20000))
		err := WriteClipboardText(want)
		got := ""
		if err == nil {
			got, err = ReadClipboardText()
		}
		if err != nil || got != want {
			if bad++; first == "" {
				first = fmt.Sprintf("ke-%d: %v, terbaca %d dari %d huruf", i, err, len(got), len(want))
			}
		}
	}
	close(stop)
	n := <-done
	if bad > 0 {
		t.Errorf("%d dari 300 gagal, yang pertama %s", bad, first)
	}
	if n < 50 {
		t.Errorf("program lain hanya sempat membukanya %d kali: tidak menguji apa pun", n)
	}
	t.Logf("program lain membukanya %d kali", n)
}
