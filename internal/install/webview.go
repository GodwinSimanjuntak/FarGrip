package install

import (
	"net/url"
	"strings"
)

// WebView2 Runtime = komponen Microsoft yang menampilkan jendela FarGrip. Windows 10 dan 11 sudah membawanya, Windows Server dan Windows 10
// lama belum. Pemasangnya (±2 MB) mengunduh sisanya sendiri dari Microsoft. Installer FarGrip memasangnya diam-diam ("setup webview"), dan
// aplikasinya menawarkannya saat dibuka tanpa komponen itu.
const webviewURL = "https://go.microsoft.com/fwlink/p/?LinkId=2124703"

// fromMicrosoft: alamat unduhan itu, juga sesudah dialihkan, tetap di situs Microsoft lewat https.
func fromMicrosoft(u *url.URL) bool {
	return u.Scheme == "https" && strings.HasSuffix("."+strings.ToLower(u.Hostname()), ".microsoft.com")
}
