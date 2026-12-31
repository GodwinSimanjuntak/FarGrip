package proto

import (
	"regexp"
	"strings"
	"time"
)

// AimSure (acctIn.Aim) = tidak masuk akun, hanya memastikan bahwa yang di depan browser pemilik akun yang sedang masuk. Untuk akun
// tanpa password akun, di tempat yang biasanya meminta password itu.
const AimSure = "sure"

const (
	AskApp = "app" // aplikasi Windows: 127.0.0.1 di PC yang sama
)

// BareToken: token yang didapat lewat Google, tanpa bukti password akun, jadi perangkat yang memegangnya tidak punya kunci akun. Tandanya
// huruf pertama token itu sendiri (token lain hex), supaya hub, aplikasi, dan browser menilainya sama tanpa mencatat apa pun lagi.
func BareToken(tok string) bool { return strings.HasPrefix(tok, BareMark) }

const BareMark = "g"

var (
	FlowRe   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	TicketRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const (
	GoogleExpired = "expired"                // tidak dikenal, sudah dipakai, atau terlalu lama
	GoogleLife    = GoogleWait + GoogleKnown // paling lama, berapa kali pun browsernya kembali
	GoogleKnown   = 20 * time.Minute         // sesudah itu: untuk mengetik password akun, atau menunggu kode dari email
	GoogleWait    = 10 * time.Minute         // dari tombolnya ditekan sampai browsernya kembali dari Google
	GoogleDenied  = "denied"                 // dibatalkan di halaman Google
	GoogleFailed  = "failed"                 // Google tidak bisa memastikan akunnya
	GoogleOther   = "other"                  // akun Google lain
	GoogleUnsure  = "email"                  // email akun Google itu belum diverifikasi
)

var GoogleSays = map[string]*AcctErr{
	GoogleExpired: {410, "Permintaan masuk itu sudah dipakai atau kedaluwarsa. Mulai lagi dari tombol Google."},
	GoogleDenied:  {400, "Masuk dengan Google dibatalkan."},
	GoogleFailed:  {502, "Google belum bisa memastikan akunmu. Coba lagi sebentar lagi."},
	GoogleUnsure:  {403, "Email akun Google itu belum diverifikasi di Google, jadi belum bisa dipakai untuk masuk."},
	GoogleOther:   {403, "Itu akun Google lain, bukan yang tersambung ke akun FarGrip ini."},
}
