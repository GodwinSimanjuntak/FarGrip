package host

// Dialog Peluncur Cepat di pengontrol meminta daftar aplikasi PC ini tanpa membuka sesi (aksi AppsAction). Jawabannya lewat hub, jadi
// disegel dengan kunci sesi pembuktiannya: hub yang meneruskannya tidak bisa membacanya, dan yang diubah di jalan tidak terbuka.

import (
	"crypto/rand"
	"encoding/base64"

	"fargrip/internal/desktop"
	"fargrip/internal/proto"
)

const (
	AppsAction = "apps"
	appsLabel  = "bebasdesk-daftar-aplikasi"
	appsPart   = 48 << 10 // per pesan: di internet yang lambat, pesan lain tidak menunggu lama di belakangnya
)

// needAsk: pemanggil dengan cara masuk mode harus disetujui dulu oleh orang di PC ini.
func needAsk(verify, mode string) bool {
	return mode == "ask" || (verify == "pw+ask" || verify == "ask") && mode != "acct"
}

// appsReply = jawabannya, dipotong-potong; yang terakhir "done".
func appsReply(sid string, ke []byte, list []desktop.App) (out []proto.Msg) {
	g := proto.Sealer(ke, appsLabel)
	n := make([]byte, g.NonceSize())
	rand.Read(n)
	s := base64.StdEncoding.EncodeToString(g.Seal(n, n, desktop.PackApps(list), nil))
	for ; len(s) > appsPart; s = s[appsPart:] {
		out = append(out, proto.Msg{T: "pending", SID: sid, Reason: AppsAction, SDP: s[:appsPart]})
	}
	return append(out, proto.Msg{T: "done", SID: sid, Reason: AppsAction, SDP: s})
}
