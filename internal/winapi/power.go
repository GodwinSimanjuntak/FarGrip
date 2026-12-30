package winapi

const (
	PbtSuspend         uint32 = 0x04 // PC akan tidur; Windows menunggu ±2 detik
	PbtResumeAutomatic uint32 = 0x12 // bangun; selalu dikirim sekali tiap bangun
	PbtResumeSuspend   uint32 = 0x07 // bangun karena / lalu disentuh orang; menyusul PbtResumeAutomatic, bisa lama sesudahnya
)
