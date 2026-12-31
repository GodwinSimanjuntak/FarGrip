package common

const AppName = "FarGrip"

// Version diisi saat build: go build -ldflags "-X fargrip/internal/common.Version=1.2.3"
var Version = "dev"

// DefaultHub = alamat server FarGrip yang ditanam di aplikasi (kosong = pakai alamat hub dari Pengaturan), dan alamat umum hub ini
// sendiri bila -site tidak diisi. Isi saat build, mis.: go build -ldflags "-X fargrip/internal/common.DefaultHub=https://desk.domainmu.com"
var DefaultHub = ""

// BuiltinHub = isi Config.AcctHub untuk hub bawaan; alamatnya sendiri bisa berganti bersama build.
const BuiltinHub = "bawaan"

// StaysOnHub: akun yang ditolak hub berarti dicabut dari tempat lain dan PC ini tetap di hub bawaan, bila alamat hub di
// Pengaturan (hub) kosong dan akunnya memang dari hub bawaan. Akun dari hub lain (acctHub) ditolak karena hub bawaan tidak
// mengenalnya: orang di PC ini mengosongkan alamat hubnya, dan PC itu tidak boleh menjadi terjangkau lewat hub bawaan.
func StaysOnHub(hub, acctHub string) bool {
	return hub == "" && (acctHub == "" || acctHub == BuiltinHub)
}
