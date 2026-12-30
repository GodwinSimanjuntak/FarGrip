package proto

const (
	ByeLost  = "koneksi pengontrol ke hub putus"
	ByeAgain = "koneksi diganti sambungan ulang"
)

// ByeOff = alasan "bye" ke pengontrol saat Windows di PC ini dimatikan (Host.sayOff): jendela sesinya langsung tertutup, tanpa mencoba
// menyambung ulang. Saat Windows dimulai ulang tidak ada kabar: di sana pengontrolnya memang harus menyambung ulang sendiri.
const ByeOff = "pc dimatikan"

// ByeQuit = alasan "bye" ke pengontrol saat orang di PC ini menutup FarGrip (Host.SayQuit): jendela sesinya langsung tertutup, dengan
// sebabnya (REASONS di web/app.js). Pengontrol versi lama tidak mengenalnya, dan mengakhiri sesinya juga: "Sesi ditutup oleh PC itu".
const ByeQuit = "fargrip ditutup"

// MayReturn: sesi yang berakhir dengan alasan ini putus karena jaringan, jadi pengontrolnya mungkin menyambung ulang sendiri.
// "koneksi closed" tidak termasuk: pengontrolnya menutup koneksinya dengan rapi, mis. halamannya ditinggalkan.
func MayReturn(reason string) bool {
	switch reason {
	case "koneksi failed", "timeout menyambung", ByeLost, ByeAgain:
		return true
	}
	return false
}
