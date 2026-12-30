package network

// SessPath = yang ikut menentukan pengatur bitrate sebuah sesi: jalurnya dekat, tetapi bukan jaringan yang sama (apart), lewat relay,
// pengontrolnya melaporkan nasib tiap paket (FlowFor) dan HP, dan ukuran layar yang ditangkap.
type SessPath struct {
	Near, Apart, Relay, Able, Phone bool
	Agent                           bool // host SYSTEM: gambarnya selalu dari agen
	W, H                            int
	Cpu, Heavy                      bool // encodernya libx264; dan PC-nya pernah tidak sanggup karena bitrate-nya
}

// Lan: bitrate-nya memakai perlakuan LAN di mode ini.
func (p SessPath) Lan(mode string) bool { return LanRate(mode, p.Near, p.Apart, p.Able) }

const PhoneKbps = 10000 // Otomatis lewat internet ke HP, gambar dan ujiannya bersama-sama: 30 Mbps menghabiskan 13 GB kuota sejam untuk layar sebesar tangan

// PictureKbps = bitrate yang masih berguna untuk gambar w x h yang diperkecil sampai lebar maxW (0 = tidak): 1080p60 ±56 Mbps,
// 1440p60 ±100, 4K60 ±224, dan tidak lebih dari yang muat di penerimanya (fitFrame).
func PictureKbps(w, h, maxW, fps int) int {
	px := float64(w) * float64(h)
	if maxW > 0 && maxW < w {
		px *= float64(maxW) / float64(w) * float64(maxW) / float64(w)
	}
	return fitFrame(int(min(px*float64(fps)*autoBits/1000, pickTopKbps)), fps)
}

// Top = batas atas bitrate Otomatis dengan pilihan s, satu-satunya tempat yang menentukannya. Lewat LAN paling sedikit AutoLANKbps, dan
// tidak lebih dari itu untuk encoder CPU dan HP. Lewat internet paling banyak NetTopKbps. libx264 di sana mendapat seperempat dari yang
// berguna untuk gambarnya, karena pemakaian CPU-nya sebanding dengan bitrate-nya (1080p: di 12 Mbps satu setengah kali di 4 Mbps, di 56
// Mbps tiga kali); yang tidak sanggup, dan host SYSTEM, tetap di awalnya.
func (p SessPath) Top(s VideoSettings) int {
	top := PictureKbps(p.W, p.H, s.MaxWidth, s.FPS)
	if p.Lan(s.Mode) {
		if p.Cpu || p.Phone {
			return AutoLANKbps
		}
		return max(top, AutoLANKbps)
	}
	if p.Cpu {
		top /= 4
	}
	if p.Heavy || p.Agent { // sanggup tidaknya agen belum dinilai (BUG-80), dan yang tampil biasanya layar login
		top = 0 // FlowLevels: paling sedikit FlowStart
	}
	if p.Phone {
		top = min(top, PhoneKbps)
	}
	return min(top, NetTopKbps)
}

// Pad = paling banyak sekian kbps yang dikirim untuk menguji jalurnya (FlowCtl.pad); 0 = tidak dibatasi.
func (p SessPath) Pad(s VideoSettings) int {
	if p.Phone && s.BitrateKbps == 0 {
		return PhoneKbps
	}
	return 0
}
