package config

import (
	"strings"
)

// InstTok = penanda permintaan aplikasi (flag -token): aplikasi hanya membaca hasil & progres miliknya sendiri,
// bukan sisa pemasangan sebelumnya.
var InstTok string

// InstOwner = flag -owner: pemilik akses tanpa pengawasan yang ditentukan Administrator; "" = lihat InstallFacts.owner.
var InstOwner string

// ReadInstallFile membaca berkas hasil / progres; "" bila tidak ada atau milik permintaan lain. Pemasang yang ternyata jalan
// tanpa hak Administrator menulisnya di folder data pengguna (openSvcLog).
func ReadInstallFile(name, tok string) string {
	if tok == "" {
		return ""
	}
	for _, open := range []func() *SafeDir{ReadSvcDir, OpenUserDir} {
		d := open()
		b, err := d.Read(name, 64<<10)
		d.Close()
		if t, msg, ok := strings.Cut(string(b), "\n"); err == nil && ok && t == tok {
			return msg
		}
	}
	return ""
}
