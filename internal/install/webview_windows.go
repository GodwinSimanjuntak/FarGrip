package install

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/jchv/go-webview2/webviewloader"

	"fargrip/internal/common"
	"fargrip/internal/winapi"
)

// HasWebView: WebView2 Runtime ada di PC ini, untuk semua akun atau untuk akun ini. Yang tidak terbaca dianggap ada: startWeb yang menjelaskannya.
func HasWebView() bool {
	v, err := webviewloader.GetInstalledVersion()
	return err != nil || v != ""
}

// GetWebView mengunduh pemasangnya ke folder dir lalu menjalankannya sampai selesai. quiet = tanpa jendela; kalau tidak, jendela Microsoft-nya
// sendiri yang menunjukkan kemajuannya. Dengan hak Administrator ia terpasang untuk semua akun, tanpa itu untuk akun ini saja. dir harus hanya
// bisa ditulis yang berhak sebesar pemasangnya.
func GetWebView(dir string, quiet bool) error {
	file := filepath.Join(dir, "webview2-setup.exe")
	if err := fetchWebView(file); err != nil {
		return err
	}
	defer os.Remove(file)
	args := []string{"/install"}
	if quiet {
		args = []string{"/silent", "/install"}
	}
	cmd := exec.Command(file, args...)
	if quiet {
		winapi.HideWindow(cmd)
	}
	if err := cmd.Run(); err != nil && !HasWebView() {
		return fmt.Errorf("%s: %w", filepath.Base(webviewSetup), err)
	}
	if !HasWebView() {
		return errors.New(common.Lt("pemasangnya selesai, tapi komponennya belum ada", "its installer finished, but the component still isn't there"))
	}
	return nil
}

const webviewSetup = "MicrosoftEdgeWebview2Setup.exe"

func fetchWebView(file string) error {
	client := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 8 || !fromMicrosoft(r.URL) {
			return fmt.Errorf("dialihkan ke luar Microsoft: %s", r.URL.Host)
		}
		return nil
	}}
	resp, err := client.Get(webviewURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Microsoft: %s", resp.Status)
	}
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	const most = 32 << 20
	n, err := io.Copy(f, io.LimitReader(resp.Body, most+1))
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && (n < 100<<10 || n > most || resp.ContentLength > 0 && n != resp.ContentLength) {
		err = fmt.Errorf("unduhannya tidak utuh (%d byte)", n)
	}
	if err != nil {
		os.Remove(file)
	}
	return err
}

// SetupWebView = "FarGrip.exe setup webview", dari installer: tanpa komponen itu jendelanya tidak bisa tampil.
func SetupWebView() int {
	if HasWebView() {
		fmt.Println("Microsoft Edge WebView2 sudah ada.")
		return 0
	}
	fmt.Println("Memasang Microsoft Edge WebView2 dari Microsoft. Bisa beberapa menit…")
	if err := GetWebView(winapi.ExeDir(), true); err != nil { // Program Files: hanya Administrator yang bisa mengganti berkasnya sebelum dijalankan
		fmt.Println("Belum terpasang:", err)
		return 1
	}
	fmt.Println("Microsoft Edge WebView2 terpasang.")
	return 0
}
