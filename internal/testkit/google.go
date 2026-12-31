package testkit

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

const (
	GClient = "123-uji.apps.googleusercontent.com"
	GSecret = "rahasia-klien-uji"
	GSub    = "104857600000000000001"
	GMail   = "orang@contoh.id"
)

// FakeGoogle: token() memberi token identitas berisi claims untuk kode yang dibuat pick.
type FakeGoogle struct {
	*httptest.Server
	Mu    sync.Mutex
	Codes map[string]url.Values // kode -> permintaan otorisasinya
	N     int
	Edit  func(map[string]any) // mengubah isi tokennya, untuk jawaban yang salah
	Down  bool
}

func NewFakeGoogle(t *testing.T) *FakeGoogle {
	g := &FakeGoogle{Codes: map[string]url.Values{}}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		defer g.Mu.Unlock()
		r.ParseForm()
		q, ok := g.Codes[r.PostForm.Get("code")]
		delete(g.Codes, r.PostForm.Get("code")) // sekali pakai
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		bad := ""
		switch {
		case g.Down:
			w.WriteHeader(503)
			return
		case !ok:
			bad = "invalid_grant"
		case r.PostForm.Get("client_id") != GClient || r.PostForm.Get("client_secret") != GSecret:
			bad = "invalid_client"
		case r.PostForm.Get("redirect_uri") != q.Get("redirect_uri") || r.PostForm.Get("grant_type") != "authorization_code":
			bad = "redirect_uri_mismatch"
		case base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") || q.Get("code_challenge_method") != "S256":
			bad = "invalid_grant"
		}
		if bad != "" {
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"error":%q}`, bad)
			return
		}
		c := map[string]any{"iss": "https://accounts.google.com", "aud": GClient, "azp": GClient, "sub": q.Get("x-sub"), "email": q.Get("x-email"),
			"email_verified": true, "nonce": q.Get("nonce"), "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()}
		if g.Edit != nil {
			g.Edit(c)
		}
		b, _ := json.Marshal(c)
		enc := base64.RawURLEncoding.EncodeToString
		json.NewEncoder(w).Encode(map[string]any{"access_token": "akses-uji", "id_token": enc([]byte(`{"alg":"RS256"}`)) + "." + enc(b) + "." + enc([]byte("tanda"))})
	}))
	t.Cleanup(g.Close)
	return g
}

func With(in map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	maps.Copy(out, in)
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}
