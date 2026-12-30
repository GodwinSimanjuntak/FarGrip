package desktop

// Brankas password untuk halaman aplikasi (No. 17). Password PC lain yang dicentang "Ingat" dienkripsi DPAPI
// Windows sebelum disimpan halaman aplikasi (localStorage WebView). DPAPI mengikat hasilnya ke akun Windows
// pengguna ini: berkas WebView yang disalin ke PC lain, dibaca akun lain, atau ikut tercadangkan tidak membuka
// password-nya.
//
//	POST /api/local/vault {"action":"seal","items":["password", ...]} -> {"items":["<base64>", ...]}
//	POST /api/local/vault {"action":"open","items":["<base64>", ...]} -> {"items":["password" | null, ...]}

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unsafe"

	"fargrip/internal/common"

	"golang.org/x/sys/windows"
)

// vaultEntropy membedakan isi brankas ini dari data DPAPI program lain milik pengguna yang sama.
var vaultEntropy = []byte("bebasdesk-vault-v1")

func dataBlob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

// takeBlob menyalin hasil DPAPI lalu membebaskan memorinya (dialokasikan Windows dengan LocalAlloc).
func takeBlob(d *windows.DataBlob) []byte {
	if d.Data == nil {
		return nil
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(d.Data)))
	return append([]byte(nil), unsafe.Slice(d.Data, d.Size)...)
}

func vaultSeal(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("kosong")
	}
	var out windows.DataBlob
	err := windows.CryptProtectData(dataBlob(plain), nil, dataBlob(vaultEntropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return nil, err
	}
	return takeBlob(&out), nil
}

func vaultOpen(sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return nil, errors.New("kosong")
	}
	var out windows.DataBlob
	err := windows.CryptUnprotectData(dataBlob(sealed), nil, dataBlob(vaultEntropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return nil, err
	}
	return takeBlob(&out), nil
}

func ServeVault(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action string   `json:"action"`
		Items  []string `json:"items"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in) != nil || len(in.Items) > 2000 ||
		(in.Action != "seal" && in.Action != "open") {
		w.WriteHeader(http.StatusBadRequest)
		common.WriteJSON(w, map[string]string{"error": "permintaan tidak valid"})
		return
	}
	out := make([]any, len(in.Items))
	for i, s := range in.Items {
		if in.Action == "seal" {
			b, err := vaultSeal([]byte(s))
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				common.WriteJSON(w, map[string]string{"error": "password tidak bisa dienkripsi: " + err.Error()})
				return
			}
			out[i] = base64.StdEncoding.EncodeToString(b)
			continue
		}
		// open: yang tidak bisa dibuka (rusak, dari akun Windows lain) = null; halaman melupakannya
		if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
			if b, err := vaultOpen(raw); err == nil {
				out[i] = string(b)
			}
		}
	}
	common.WriteJSON(w, map[string]any{"items": out})
}
