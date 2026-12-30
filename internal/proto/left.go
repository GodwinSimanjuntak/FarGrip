package proto

import (
	"log"
	"net/http"
	"slices"
	"time"
)

// acctLeftMax = pesan keluar terbanyak yang disimpan; yang paling lama dibuang.
const acctLeftMax = 5

// AcctLeft = satu pesan keluar yang belum sampai. Alamat hub yang diatur saat keluar ikut disimpan, jadi
// mengganti alamatnya sesudah itu tidak membelokkan pesannya. Alamat yang diganti sebelum keluar tidak tertangani: hub asal
// token belum dicatat (KAM-27), jadi pesannya pergi ke hub yang baru dan data di hub lama tertinggal.
type AcctLeft struct {
	Hub string `json:"hub"`
	Tok string `json:"tok"` // hash tokennya (TokenKey): menunjuk token di hub, tidak membuktikan apa pun
	Out string `json:"out"` // rahasia keluar token itu (LogoutSecret)
	At  int64  `json:"at"`  // kapan keluar dari akun (detik Unix)

	Old  string `json:"accountToken,omitempty"` // bentuk sebelum cdbe2e4 menyimpan tokennya; dikosongkan SettleLeft
	live string // token dari Old, hanya di memori sampai aplikasi ditutup
}

// Same: pesan yang sama di berkas. live tidak pernah tersimpan.
func (l AcctLeft) Same(o AcctLeft) bool {
	l.live, o.live = "", ""
	return l == o
}

// LogoutSecret = rahasia keluar token tok. Labelnya memisahkannya dari TokenKey; dari hash token, rahasia ini tidak bisa
// dihitung, dan rahasia ini bukan token.
func LogoutSecret(tok string) string { return TokenKey("logout\n" + tok) }

func NewLeft(hub, tok string, at int64) AcctLeft {
	return AcctLeft{Hub: hub, Tok: TokenKey(tok), Out: LogoutSecret(tok), At: at}
}

// SettleLeft (LoadConfig) mengubah pesan dari dua bentuk lama, yang hanya ada di build uji; true = config.json harus ditulis
// ulang. Yang berisi token menjadi bentuk sekarang, dan tokennya hilang dari berkas dalam tulisan yang sama. Selama aplikasi
// masih jalan pesannya tetap dikirim dengan token itu: hub yang diperbarui sesudah PC ini keluar tidak pernah melihat tokennya
// lagi, jadi tidak punya hash rahasianya. Yang hanya berisi hash token (cdbe2e4) tidak membuktikan apa pun bagi hub dan
// dibuang; tokennya habis sendiri di hub (TokenTTL).
func SettleLeft(list []AcctLeft) ([]AcctLeft, bool) {
	var keep []AcctLeft
	changed := false
	for _, l := range list {
		switch {
		case l.Old != "":
			tok := l.Old
			l, changed = NewLeft(l.Hub, tok, l.At), true
			l.live = tok
		case l.Out == "":
			log.Printf("akun: pesan keluar yang tertunda dibuang: bentuk lamanya tidak lagi diterima hub")
			changed = true
			continue
		}
		keep = append(keep, l)
	}
	return keep, changed
}

// Send mengirim pesan keluar yang tersimpan. true = hub memastikannya dengan "left". Jawaban lain berarti pesannya belum
// sampai, juga 404 dan 405: hub yang memberi token ini pasti punya fitur akun, jadi itu jawaban proxy di depannya selagi hub
// mati, atau pengalihan ke alamat baru yang mengubah POST menjadi GET. {ok:true} saja datang dari hub versi lama; itu cukup
// hanya bila pesannya dikirim dengan tokennya sendiri (live), seperti keluar akun biasa.
func (l AcctLeft) Send() bool {
	var out struct{ OK, Left bool }
	code, err := AcctDo(http.MethodPost, l.Hub, "logout", map[string]string{"tok": l.Tok, "out": l.Out}, l.live, &out)
	return err == nil && code == http.StatusOK && (out.Left || l.live != "" && out.OK)
}

// Retry mengulang pesan keluar yang tersimpan. done bukan kosong = tidak perlu disimpan lagi, dan isinya untuk log. Hub
// yang tidak pernah kembali tidak ditanya selamanya: sesudah TokenTTL tokennya sudah kedaluwarsa sendiri di hub.
func (l AcctLeft) Retry(now time.Time) (done string) {
	switch {
	case l.Send():
		return "sudah sampai ke hub"
	case now.Sub(time.Unix(l.At, 0)) > TokenTTL:
		return "dibuang: tokennya sudah kedaluwarsa"
	}
	return ""
}

func AddLeft(list []AcctLeft, l AcctLeft) []AcctLeft {
	list = append(slices.Clone(list), l)
	return list[max(0, len(list)-acctLeftMax):]
}

func DropLeft(list []AcctLeft, l AcctLeft) []AcctLeft {
	return slices.DeleteFunc(slices.Clone(list), func(x AcctLeft) bool { return x == l })
}
