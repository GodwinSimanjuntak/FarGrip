package common

// DefaultHub = alamat server FarGrip yang ditanam di aplikasi (kosong = pakai alamat hub dari Pengaturan).
// Isi saat build, mis.: go build -ldflags "-X fargrip/internal/common.DefaultHub=https://desk.domainmu.com"
var DefaultHub = ""
