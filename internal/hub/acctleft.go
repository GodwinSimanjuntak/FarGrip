package hub

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

// serveLeft (hub) melayani pesan keluar yang tertunda, {"tok": hash token, "out": rahasia keluarnya}. "left" di jawabannya =
// token itu tidak berlaku lagi. Isian lain, juga {"left": hash token} dari cdbe2e4, dijawab seperti hub lama: {ok:true}
// tanpa mencabut apa pun.
func (s *AccountStore) serveLeft(w http.ResponseWriter, r *http.Request) {
	var in struct{ Tok, Out string }
	json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in)
	out := map[string]bool{"ok": true}
	if in.Tok != "" && in.Out != "" && s.revokeLeft(in.Tok, in.Out) {
		out["left"] = true
	}
	common.WriteJSON(w, out)
}

// revokeLeft mencabut token berhash key bila secret memang rahasia keluarnya. true = token itu tidak ada (lagi). false juga
// untuk token dari hub versi lama yang belum dipakai sejak hub diperbarui (Out kosong): haknya tidak bisa diperiksa. Token yang
// sudah tidak ada tidak punya rahasia lagi; yang masih dikerjakan hanya menghapus MAC PC-nya (logoutKey).
func (s *AccountStore) revokeLeft(key, secret string) bool {
	s.Mu.Lock()
	t, ok := s.Tokens[key]
	s.Mu.Unlock()
	if ok && subtle.ConstantTimeCompare([]byte(t.Out), []byte(proto.TokenKey(secret))) != 1 {
		return false
	}
	s.logoutKey(key)
	return true
}
